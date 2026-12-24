package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// fakeTeardown replaces the nftables teardown for the test, counting calls
// and returning err. There is a table to remove on the first call only.
func fakeTeardown(t *testing.T, err error) *int {
	t.Helper()
	calls := 0
	orig := teardownFirewall
	teardownFirewall = func(context.Context) (bool, error) { calls++; return err == nil && calls == 1, err }
	t.Cleanup(func() { teardownFirewall = orig })
	return &calls
}

func TestTeardownFirewall(t *testing.T) {
	calls := fakeTeardown(t, nil)
	code, stdout, stderr := runObied(t, "teardown-firewall")
	if code != ExitOK || *calls != 1 || stdout != "" || !strings.Contains(stderr, "table inet obie removed") {
		t.Errorf("code %d, calls %d, stdout %q, stderr %q", code, *calls, stdout, stderr)
	}
	// Nothing is left to remove: the message says so, and it is no failure.
	code, stdout, stderr = runObied(t, "teardown-firewall")
	if code != ExitOK || *calls != 2 || stdout != "" || !strings.Contains(stderr, "there is no table inet obie") ||
		strings.Contains(stderr, "removed") {
		t.Errorf("without a table: code %d, calls %d, stdout %q, stderr %q", code, *calls, stdout, stderr)
	}
}

func TestTeardownFirewallOnStop(t *testing.T) {
	tests := []struct {
		name      string
		config    string
		wantCalls int
		wantErr   string
	}{
		{"default keeps the blocks", "enforce:\n  backend: nftables\n", 0, "keeping table inet obie"},
		{"teardown_on_stop", "enforce:\n  backend: nftables\n  nftables:\n    teardown_on_stop: true\n", 1, "removed"},
		{"other backend", "enforce:\n  backend: dryrun\n  nftables:\n    teardown_on_stop: true\n", 0, "keeping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeTeardown(t, nil)
			code, _, stderr := runObied(t, "teardown-firewall", "--on-stop", "--config", writeConfig(t, tt.config))
			if code != ExitOK || *calls != tt.wantCalls || !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("code %d, calls %d, stderr %q", code, *calls, stderr)
			}
		})
	}
}

// TestTeardownFollowsTheRunningNode: the setting the node started with
// decides, whatever the configuration file says when it stops; without a
// record, the file does.
func TestTeardownFollowsTheRunningNode(t *testing.T) {
	const on, off = "enforce:\n  backend: nftables\n  nftables:\n    teardown_on_stop: true\n", "enforce:\n  backend: nftables\n"
	const broken = on + "trust:\n  default_weight: 8\n"
	tests := []struct {
		name          string
		ran, atStop   string
		record        string // replaces what the node recorded
		wantCode      int
		wantTeardowns int
	}{
		{"file broken since the start", on, broken, "", ExitOK, 1},
		{"file gone", on, "", "", ExitOK, 1},
		{"switched off since the start", on, off, "", ExitOK, 1},
		{"switched on since the start", off, on, "", ExitOK, 0},
		{"off and broken", off, broken, "", ExitOK, 0},
		{"no record", "", on, "", ExitOK, 1},
		{"no record and broken", "", broken, "", ExitInvalidConfig, 0},
		{"half a record", on, off, "tr", ExitOK, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("RUNTIME_DIRECTORY", dir+":/run/other")
			if tt.ran != "" {
				cfg, err := config.Load(writeConfig(t, tt.ran))
				if err != nil {
					t.Fatal(err)
				}
				recordTeardown(cfg, slog.New(slog.DiscardHandler))
			}
			if tt.record != "" {
				if err := os.WriteFile(filepath.Join(dir, teardownRecord), []byte(tt.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(dir, "missing.yaml")
			if tt.atStop != "" {
				file = writeConfig(t, tt.atStop)
			}
			calls := fakeTeardown(t, nil)
			code, _, stderr := runObied(t, "teardown-firewall", "--on-stop", "--config", file)
			if code != tt.wantCode || *calls != tt.wantTeardowns {
				t.Errorf("code %d, teardowns %d, want %d and %d; stderr %q", code, *calls, tt.wantCode, tt.wantTeardowns, stderr)
			}
		})
	}
}

func TestTeardownFirewallErrors(t *testing.T) {
	calls := fakeTeardown(t, errors.New("netlink: boom"))
	if code, _, stderr := runObied(t, "teardown-firewall"); code != ExitFailure || !strings.Contains(stderr, "netlink: boom") {
		t.Errorf("failed teardown: code %d, stderr %q", code, stderr)
	}
	code, _, stderr := runObied(t, "teardown-firewall", "--on-stop", "--config", writeConfig(t, "enforce:\n  backend: iptables\n"))
	if code != ExitInvalidConfig || !strings.Contains(stderr, "enforce.backend") {
		t.Errorf("invalid config: code %d, stderr %q", code, stderr)
	}
	if code, _, _ := runObied(t, "teardown-firewall", "extra"); code != ExitUsage {
		t.Errorf("extra argument: code %d", code)
	}
	if *calls != 1 {
		t.Errorf("teardown called %d times, want 1", *calls)
	}
}

// TestTeardownFirewallNeedsCapNetAdmin runs the real teardown
// unprivileged: the error names the missing capability.
func TestTeardownFirewallNeedsCapNetAdmin(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("needs an unprivileged user on Linux")
	}
	code, _, stderr := runObied(t, "teardown-firewall")
	if code != ExitFailure || !strings.Contains(stderr, "CAP_NET_ADMIN") {
		t.Errorf("code %d, stderr %q", code, stderr)
	}
}
