package sovereignty

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// TestPeerKeepsItsLastKnownAddress: a bootstrap peer whose name does not
// resolve, at start or at a reload, stays protected where it was last known
// to be, and is looked up again without a reload (WP-4191).
func TestPeerKeepsItsLastKnownAddress(t *testing.T) {
	const peer = "/dns4/seed.example.org/tcp/4001/p2p/" + peerID
	newFixture := func(t *testing.T) *namedFixture {
		f := newNamedFixture(t)
		f.cfg.Allowlist = config.Default().Allowlist
		f.cfg.Mesh.Bootstrap = []string{peer, "/ip4/185.0.6.1/tcp/4001/p2p/" + peerID}
		return f
	}
	build := func(f *namedFixture) *Allowlist {
		a := f.build()
		if err := SaveLearned(f.dir, a.Learned()); err != nil {
			t.Fatal(err)
		}
		return a
	}
	for name, answer := range map[string]struct {
		addrs []string
		err   error
	}{"error": {err: errors.New("server misbehaving")}, "no address": {}, "placeholder": {addrs: []string{"0.0.0.0", "127.0.0.1"}}} {
		for _, restart := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				if a := build(f); a.PeersPending() {
					t.Error("a resolved peer is pending")
				}
				f.addrs, f.err = answer.addrs, answer.err
				for range 2 { // the second start knows it from the file the first one wrote
					if restart {
						f.restart()
					}
					f.logs.Reset()
					a := build(f)
					f.want("unresolved", a, "185.0.5.1 185.0.6.1")
					if !a.PeersPending() || len(a.Warnings()) != 0 {
						t.Errorf("pending %v, warnings %+v; want pending and an address known", a.PeersPending(), a.Warnings())
					}
				}
				if restart && !strings.Contains(f.logs.String(), "its last known addresses stay protected") {
					t.Errorf("no warning:\n%s", f.logs.String())
				}

				a := build(f)
				f.addrs, f.err = []string{"185.0.5.2"}, nil
				a, changed := f.refresh(a)
				f.want("resolved again", a, "185.0.5.2 185.0.6.1", "185.0.5.1")
				if a.PeersPending() || len(changed) != 2 || len(a.Learned().Names["ip4 seed.example.org"]) != 1 {
					t.Errorf("pending %v, changed %v, learned %+v", a.PeersPending(), changed, a.Learned())
				}
				if !strings.Contains(f.logs.String(), "resolves again") {
					t.Errorf("not logged:\n%s", f.logs.String())
				}
			})
		}
	}
	t.Run("never known", func(t *testing.T) {
		f := newFixture(t)
		f.err = errors.New("no such host")
		a := build(f)
		if w := a.Warnings(); len(w) != 1 || w[0].Source != SourceBootstrap || !a.PeersPending() {
			t.Errorf("warnings %+v, pending %v", w, a.PeersPending())
		}
		f.err = nil
		a, _ = f.refresh(a)
		f.want("resolved at last", a, "185.0.5.1")
		if e, ok := a.MatchProtected(netip.MustParsePrefix("185.0.5.1/32")); !ok || e.Label != peer || len(a.Warnings()) != 0 {
			t.Errorf("entry %+v, warnings %+v", e, a.Warnings())
		}
	})
	t.Run("resolved ones are left alone", func(t *testing.T) {
		f := newFixture(t)
		a := build(f)
		f.env.LookupIP = func(context.Context, string, string) ([]netip.Addr, error) {
			t.Error("looked up")
			return nil, nil
		}
		if _, changed := f.refresh(a); len(changed) != 0 {
			t.Errorf("changed = %v", changed)
		}
	})
}
