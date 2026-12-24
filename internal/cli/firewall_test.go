package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/daemon"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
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

// TestRestoreFirewall: the boot step says in one line what it did, touches
// nothing where the node does not block, and fails with a next step.
func TestRestoreFirewall(t *testing.T) {
	const enforcing = "node:\n  mode: enforce\nenforce:\n  backend: nftables\n"
	for _, tt := range []struct {
		name, config string
		err          error
		wantCode     int
		wantCalls    int
		wantErr      string
	}{
		{"restores", enforcing, nil, ExitOK, 1, "table inet obie holds 3 stored blocks"},
		{"observe mode", "enforce:\n  backend: nftables\n", nil, ExitOK, 0, "nothing to restore"},
		{"dryrun backend", "node:\n  mode: enforce\nenforce:\n  backend: dryrun\n", nil, ExitOK, 0, "nothing to restore"},
		{"invalid configuration", "trust:\n  default_weight: 8\n", nil, ExitInvalidConfig, 0, "is invalid"},
		{"stopped", enforcing, daemon.ErrStopped, ExitOK, 1, "blocking is stopped until you release it"},
		{"failure", enforcing, errors.New("store: boom"), ExitFailure, 1, "the stored blocks were not restored: store: boom"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			orig := restoreFirewall
			restoreFirewall = func(context.Context, *config.Config, *logging.Factory) (int, error) { calls++; return 3, tt.err }
			t.Cleanup(func() { restoreFirewall = orig })
			code, stdout, stderr := runObied(t, "restore-firewall", "--config", writeConfig(t, tt.config))
			if code != tt.wantCode || calls != tt.wantCalls || stdout != "" || !strings.Contains(stderr, tt.wantErr) {
				t.Errorf("code %d, calls %d, stdout %q, stderr %q", code, calls, stdout, stderr)
			}
		})
	}
}

// TestRestoreFirewallReadsTheRoster: the peers of the roster files count and
// their addresses are protected at boot as they are in the running node.
func TestRestoreFirewallReadsTheRoster(t *testing.T) {
	const peer = "12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd"
	roster := filepath.Join(t.TempDir(), "roster.yaml")
	if err := os.WriteFile(roster, []byte("peers:\n  - {peer_id: "+peer+", name: a, weight: 1, addresses: [/ip4/85.10.0.2/tcp/4001]}\n...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got *config.Config
	orig := restoreFirewall
	restoreFirewall = func(_ context.Context, cfg *config.Config, _ *logging.Factory) (int, error) { got = cfg; return 0, nil }
	t.Cleanup(func() { restoreFirewall = orig })
	code, _, stderr := runObied(t, "restore-firewall", "--config",
		writeConfig(t, "node:\n  mode: enforce\nenforce:\n  backend: nftables\nroster: {files: ["+roster+"]}\n"))
	if code != ExitOK || got == nil {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	if want := []string{"/ip4/85.10.0.2/tcp/4001/p2p/" + peer}; !slices.Equal(got.Mesh.Bootstrap, want) {
		t.Errorf("mesh.bootstrap = %q, want %q", got.Mesh.Bootstrap, want)
	}
	if trusted := got.Trust.Trusted(); !slices.Equal(trusted, []string{peer}) {
		t.Errorf("trusted publishers = %q, want the roster's peer", trusted)
	}
}
