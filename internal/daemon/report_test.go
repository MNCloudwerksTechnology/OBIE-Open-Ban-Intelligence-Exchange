package daemon

import (
	"context"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
)

// TestReportsFollowTheAllowlist runs a node and reports addresses the
// decision side allows: its own, a bootstrap peer's and, after a reload,
// new entries of allowlist.cidrs and allowlist.files, and a host name's
// address, which changes while the node runs. None is reported; an
// entry a reload removes can be reported again.
func TestReportsFollowTheAllowlist(t *testing.T) {
	// Unix socket paths are limited to about 100 bytes; t.TempDir can exceed that.
	dir, err := os.MkdirTemp("", "obie")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	allowFile := filepath.Join(dir, "allow.txt")
	if err := os.WriteFile(allowFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	newConfig := func(cidrs ...string) *config.Config {
		cfg := config.Default()
		cfg.Node.StateDir = filepath.Join(dir, "state")
		cfg.Admin.Socket = filepath.Join(dir, "obie.sock")
		cfg.Admin.SocketGroup = "obie-test-no-such-group"
		cfg.Mesh.Listen = []string{"/ip4/0.0.0.0/tcp/0"}
		// The name resolves in env below only, so the mesh dials nobody.
		cfg.Mesh.Bootstrap = []string{"/dns4/peer.invalid/tcp/4001/p2p/" + self}
		cfg.Allowlist.CIDRs = cidrs
		cfg.Allowlist.Files = []string{allowFile}
		cfg.Allowlist.Hosts = []config.AllowHost{{Name: "Office", Host: "office.invalid"}}
		return &cfg
	}
	officeAddr := atomic.Pointer[netip.Addr]{}
	office := func(s string) {
		a := netip.MustParseAddr(s)
		officeAddr.Store(&a)
	}
	office("203.0.113.70")
	env := sovereignty.Env{
		InterfaceAddrs: func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("203.0.113.5")}, nil },
		LookupIP: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host == "office.invalid" {
				return []netip.Addr{*officeAddr.Load()}, nil
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.6")}, nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan struct{})
	next := newConfig("198.51.100.0/28")
	logs := &syncBuffer{}
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		cfg := newConfig("198.51.100.0/28")
		done <- Run(ctx, cfg, logging.New(logs, slog.LevelInfo), Options{Env: env, Reload: reload,
			LoadConfig: func() (*config.File, error) { return &config.File{Config: next}, nil },
			Testing: Testing{AllowDocumentationRanges: true, AllowlistRefresh: 20 * time.Millisecond, MetricsListen: "127.0.0.1:0",
				Started: func(Endpoints) { close(started) }}})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("Run returned before starting: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the node did not start")
	}

	client := admin.NewClient(filepath.Join(dir, "obie.sock"))
	// report returns why the node refused to report ip, "" if it did not.
	report := func(ip string) string {
		t.Helper()
		_, err := client.Report(ctx, admin.ReportRequest{IP: ip, Protocol: "ssh", Reason: "bruteforce", Events: 1})
		if err != nil {
			return err.Error()
		}
		return ""
	}
	check := func(when string, refused map[string]string) {
		t.Helper()
		for ip, want := range refused {
			got := report(ip)
			if (want == "") != (got == "") || !strings.Contains(got, want) {
				t.Errorf("%s: report on %s refused with %q, want %q", when, ip, got, want)
			}
		}
	}
	check("at start", map[string]string{
		"203.0.113.5":  "overlaps this node's own address 203.0.113.5",
		"203.0.113.6":  "overlaps the bootstrap peer address 203.0.113.6",
		"198.51.100.1": "overlaps the allow-listed network 198.51.100.0/28",
		"203.0.113.70": "overlaps the allow-listed network 203.0.113.70/32 (Office, office.invalid)",
		"192.0.2.10":   "",
		"192.0.2.129":  "",
	})

	// The office gets another address: without a reload it is not reported.
	office("203.0.113.71")
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(logs.String(), "allow-list refreshed"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the allow-list was not refreshed:\n%s", logs.String())
		}
	}
	check("after an address change", map[string]string{
		"203.0.113.71": "overlaps the allow-listed network 203.0.113.71/32 (Office, office.invalid)",
	})

	if err := os.WriteFile(allowFile, []byte("192.0.2.128/25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	next = newConfig("192.0.2.0/28")
	reload <- struct{}{}
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(logs.String(), "configuration reloaded"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the configuration was not reloaded:\n%s", logs.String())
		}
	}
	check("after the reload", map[string]string{
		"203.0.113.5":  "overlaps this node's own address 203.0.113.5",
		"203.0.113.6":  "overlaps the bootstrap peer address 203.0.113.6",
		"192.0.2.10":   "overlaps the allow-listed network 192.0.2.0/28 (allowlist.cidrs)",
		"192.0.2.129":  "overlaps the allow-listed network 192.0.2.128/25 (" + allowFile + ":1)",
		"198.51.100.1": "",
	})

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
}
