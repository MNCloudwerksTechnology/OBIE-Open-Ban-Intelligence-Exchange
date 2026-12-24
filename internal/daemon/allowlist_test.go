package daemon

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/verdicts"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Addresses of a CDN and of a payment service, whose real published lists
// name them.
const (
	cdnAddr     = "104.16.0.10"
	paymentAddr = "54.187.174.10"

	publisherA = "12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf"
	publisherB = "12D3KooWPjceQrSwdWXPyLLeABRXmuqt69Rg3sBYbU1Nft9HyQ6X"
)

// TestAllowlistedProvidersAreNeverBlocked: whatever source allows a CDN and
// a payment provider, and whether it is there at start or comes with a
// reload or a refresh, trusted peers' verdicts on them do not block and the
// node does not report them.
func TestAllowlistedProvidersAreNeverBlocked(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	set := func(name, cidr string) string {
		return "name: " + name + "\nsource: https://" + name + ".example/ips\nupdated: 2026-12-24\ncidrs: [" + cidr + "]\n...\n"
	}
	setPath := write("cdn.yaml", set("cdn", "185.0.0.0/24")) // not the address yet
	payPath := write("pay.yaml", set("pay", "54.187.174.0/24"))
	tests := []struct {
		name   string
		apply  func(a *config.Allowlist)
		change func(f *reloadFixture)
		source sovereignty.Source
	}{
		{name: "networks", source: sovereignty.SourceConfig,
			apply: func(a *config.Allowlist) { a.CIDRs = []string{"104.16.0.0/13", paymentAddr + "/32"} }},
		{name: "file", source: sovereignty.SourceFile,
			apply: func(a *config.Allowlist) {
				a.Files = []string{write("allow.txt", "104.16.0.0/13 # CDN\n"+paymentAddr+"\n")}
			}},
		{name: "hosts", source: sovereignty.SourceHost,
			apply: func(a *config.Allowlist) {
				a.Hosts = []config.AllowHost{{Name: "CDN", Host: "cdn.example"}, {Name: "Payments", Host: "pay.example"}}
			}},
		{name: "sets", source: sovereignty.SourceSet,
			apply: func(a *config.Allowlist) { a.Sets = []string{setPath, payPath} },
			change: func(f *reloadFixture) {
				write("cdn.yaml", set("cdn", "104.16.0.0/13"))
				f.rl.refreshAllowlist(context.Background())
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newReloadFixture(t)
			f.rl.env.LookupIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(map[string]string{"cdn.example": cdnAddr, "pay.example": paymentAddr}[host])}, nil
			}
			f.rl.env.Named = sovereignty.NewNamed(t.TempDir(), f.rl.log)
			f.next.Trust.Publishers = []config.Publisher{{PeerID: publisherA, Name: "a", Weight: 1}, {PeerID: publisherB, Name: "b", Weight: 1}}
			if err := f.rl.reload(context.Background()); err != nil {
				t.Fatal(err)
			}
			for i, addr := range []string{cdnAddr, paymentAddr} {
				f.putAs(t, fmt.Sprintf("01900000-0000-7000-8000-0000000000a%d", i), addr, publisherA)
				f.putAs(t, fmt.Sprintf("01900000-0000-7000-8000-0000000000b%d", i), addr, publisherB)
				wantState(t, f, addr, decision.StateBlock)
			}
			tt.apply(&f.next.Allowlist)
			if err := f.rl.reload(context.Background()); err != nil {
				t.Fatal(err)
			}
			if tt.change != nil {
				tt.change(f)
			}
			report := verdicts.New(verdicts.Options{Store: f.st, Signer: signer{}, DefaultTTL: time.Hour, MaxTTL: time.Hour, Allowlist: f.engine.Allowlist}, f.rl.log)
			for _, addr := range []string{cdnAddr, paymentAddr} {
				wantState(t, f, addr, decision.StateAllowed)
				if d := f.explain(t, addr); d.Sovereignty.Source != tt.source {
					t.Errorf("%s allowed by %+v", addr, d.Sovereignty)
				}
				if _, err := report.Report(context.Background(), verdicts.Report{Indicator: ipv4(addr), Protocol: "ssh", Reason: "bruteforce", Events: 1}); err == nil ||
					!strings.Contains(err.Error(), "allow-listed") {
					t.Errorf("%s reported: %v", addr, err)
				}
			}
			if blocks := f.engine.Decisions(decision.StateBlock); len(blocks) != 0 {
				t.Errorf("blocks = %+v", blocks)
			}
		})
	}
}

// signer signs nothing: the reports of the test are refused before.
type signer struct{ obieproto.Signer }

func (signer) PeerID() string { return self }

func ipv4(addr string) obieproto.Indicator {
	return obieproto.Indicator{Kind: obieproto.KindIPv4, Value: addr, Scope: "/32"}
}

// wantState checks the decision the node keeps on addr.
func wantState(t *testing.T, f *reloadFixture, addr string, want decision.State) {
	t.Helper()
	f.engine.Flush()
	if d, ok := f.engine.Decision(ipv4(addr).Key()); !ok || d.State != want {
		t.Fatalf("decision on %s = %s, %v; want %s", addr, d.State, ok, want)
	}
}

// TestRefreshSchedule: the node looks again only if there is something to
// look at, and sooner after a failure.
func TestRefreshSchedule(t *testing.T) {
	f := newReloadFixture(t)
	if _, ok := f.rl.refreshAfter(); ok {
		t.Error("a node without hosts and sets refreshes")
	}
	f.rl.env.Named = sovereignty.NewNamed(t.TempDir(), f.rl.log)
	fail := true
	f.rl.env.LookupIP = func(context.Context, string, string) ([]netip.Addr, error) {
		if fail {
			return nil, context.DeadlineExceeded
		}
		return []netip.Addr{netip.MustParseAddr(cdnAddr)}, nil
	}
	f.next.Allowlist.Hosts = []config.AllowHost{{Name: "CDN", Host: "cdn.example"}}
	if err := f.rl.reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if wait, ok := f.rl.refreshAfter(); !ok || wait != 30*time.Second {
		t.Errorf("after a failure: %v, %v", wait, ok)
	}
	fail = false
	f.rl.refreshAllowlist(context.Background())
	if wait, ok := f.rl.refreshAfter(); !ok || wait != 5*time.Minute {
		t.Errorf("after a success: %v, %v", wait, ok)
	}
	if e := f.engine.Allowlist().Hosts(); len(e) != 1 || len(e[0].Addrs) != 1 {
		t.Errorf("hosts = %+v", e)
	}
}

// TestUnresolvedPeerStaysProtected: name resolution fails at a restart or at
// a reload; the peer's last known address stays protected, whatever trusted
// publishers report, and the node resolves the name again by itself
// (WP-4191).
func TestUnresolvedPeerStaysProtected(t *testing.T) {
	const peer = "/dns4/peer.example.org/tcp/4001/p2p/" + publisherB
	for _, restart := range []bool{true, false} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			dir := t.TempDir()
			newNode := func(lookup error) *reloadFixture {
				f := newReloadFixture(t)
				f.rl.env.Named = sovereignty.NewNamed(dir, f.rl.log)
				f.rl.learned = func(a *sovereignty.Allowlist) { saveLearned(dir, a, f.rl.log) }
				f.resolve(cdnAddr, lookup)
				f.next.Mesh.Bootstrap = []string{peer}
				f.next.Trust.Publishers = []config.Publisher{{PeerID: publisherA, Name: "a", Weight: 1}, {PeerID: publisherB, Name: "b", Weight: 1}}
				if err := f.rl.reload(context.Background()); err != nil {
					t.Fatal(err)
				}
				return f
			}
			f := newNode(nil)
			if _, ok := f.rl.refreshAfter(); ok {
				t.Error("a node whose peers resolve refreshes")
			}
			failure := context.DeadlineExceeded
			if restart {
				f = newNode(failure)
			} else {
				f.resolve("", failure)
				if err := f.rl.reload(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			for i, addr := range []string{cdnAddr, paymentAddr} {
				f.putAs(t, fmt.Sprintf("01900000-0000-7000-8000-0000000000a%d", i), addr, publisherA)
				f.putAs(t, fmt.Sprintf("01900000-0000-7000-8000-0000000000b%d", i), addr, publisherB)
			}
			wantState(t, f, cdnAddr, decision.StateAllowed)
			wantState(t, f, paymentAddr, decision.StateBlock)
			if !strings.Contains(f.logs.String(), "its last known addresses stay protected") {
				t.Errorf("no warning:\n%s", f.logs)
			}
			if wait, ok := f.rl.refreshAfter(); !ok || wait != allowRetry.Std() {
				t.Errorf("next try in %v, %v", wait, ok)
			}

			f.resolve(paymentAddr, nil) // the peer has moved
			f.rl.refreshAllowlist(context.Background())
			wantState(t, f, cdnAddr, decision.StateBlock)
			wantState(t, f, paymentAddr, decision.StateAllowed)
			if _, ok := f.rl.refreshAfter(); ok {
				t.Error("still refreshing")
			}
			if l, err := sovereignty.LoadLearned(dir); err != nil || fmt.Sprint(l.Names["ip4 peer.example.org"]) != "["+paymentAddr+"]" {
				t.Errorf("recorded %+v, %v", l, err)
			}
		})
	}
}

// resolve makes every name resolve to addr, or fail with err.
func (f *reloadFixture) resolve(addr string, err error) {
	f.rl.env.LookupIP = func(context.Context, string, string) ([]netip.Addr, error) {
		if err != nil {
			return nil, err
		}
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
}
