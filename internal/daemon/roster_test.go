package daemon

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// fleet returns a roster of n peers with a DNS address each, the most
// expensive form: every name is resolved for the allow-list.
func fleet(tb testing.TB, n int) string {
	tb.Helper()
	var b strings.Builder
	b.WriteString("peers:\n")
	for i := range n {
		_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			tb.Fatal(err)
		}
		id, err := peer.IDFromPublicKey(pub)
		if err != nil {
			tb.Fatal(err)
		}
		fmt.Fprintf(&b, "  - peer_id: %s\n    name: node-%04d\n    weight: 0.8\n    addresses: [/dns4/node-%d.example.org/tcp/4001]\n", id, i, i)
	}
	b.WriteString("...\n")
	return b.String()
}

// TestReloadOfALargeRoster: 5,000 peers reload in under 5 seconds, also
// while DNS takes 20 ms per name. The time counts without the race detector
// only, which measures the detector and how busy the machine is: make
// test-timing.
func TestReloadOfALargeRoster(t *testing.T) {
	f := newReloadFixture(t)
	f.rl.log = slog.New(slog.DiscardHandler)
	f.rl.env.LookupIP = func(context.Context, string, string) ([]netip.Addr, error) {
		time.Sleep(20 * time.Millisecond)
		return []netip.Addr{netip.MustParseAddr("198.18.1.1")}, nil
	}
	dir := t.TempDir()
	roster, main := filepath.Join(dir, "roster.yaml"), filepath.Join(dir, "obie.yaml")
	writeRoster(t, roster, fleet(t, 5000))
	if err := os.WriteFile(main, []byte("mesh: {membership: closed}\nroster: {files: ["+roster+"]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.rl.load = func() (*config.File, error) { return config.LoadFile(main) }
	start := time.Now()
	if err := f.rl.reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second && !raceDetector {
		t.Errorf("the reload took %v, want under 5s", took)
	} else {
		t.Logf("the reload took %v", took)
	}
	if n := len(f.mesh.peers.Bootstrap); n != 5000 {
		t.Errorf("the mesh got %d addresses, want 5000", n)
	}
}
