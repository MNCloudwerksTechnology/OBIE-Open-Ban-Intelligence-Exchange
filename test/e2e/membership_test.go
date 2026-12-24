package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestClosedMeshFollowsRoster runs a hub with a closed mesh and a roster
// file, and two servers that connect to it. Only the listed server gets in
// and exchanges verdicts with the hub; adding the other to the roster and
// removing the first take effect with a reload.
func TestClosedMeshFollowsRoster(t *testing.T) {
	c := &cluster{byName: map[string]*node{}}
	hub, first, second := newNode(t, "hub"), newNode(t, "first"), newNode(t, "second")
	c.nodes = []*node{hub, first, second}
	t.Cleanup(func() { c.stopAll(t) })
	hub.reload = make(chan struct{}, 1)
	roster := filepath.Join(hub.dir, "roster.yaml")

	list := func(peers ...*node) {
		t.Helper()
		text := "peers:\n"
		for _, p := range peers {
			text += fmt.Sprintf("  - {peer_id: %s, name: %s, weight: 0.5}\n", p.peerID, p.name)
		}
		if err := os.WriteFile(roster+".new", []byte(text+"...\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(roster+".new", roster); err != nil {
			t.Fatal(err)
		}
	}
	configure := func(n *node, mesh, rest string) {
		t.Helper()
		text := fmt.Sprintf("node: {state_dir: %s}\nadmin: {socket: %s, socket_group: obie-e2e-no-such-group}\n"+
			"mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\n%slog: {level: debug}\n%s",
			filepath.Join(n.dir, "state"), filepath.Join(n.dir, "obie.sock"), mesh, rest)
		if err := os.WriteFile(n.config, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// connected checks that the hub is connected to want and to nobody else.
	connected := func(what string, want ...*node) {
		t.Helper()
		within(t, 10*time.Second, what, func(ctx context.Context) error {
			resp, err := hub.client.Peers(ctx)
			if err != nil {
				return err
			}
			have := map[string]float64{}
			for _, p := range resp.Peers {
				have[p.PeerID] = p.TrustWeight
			}
			for _, n := range want {
				if have[n.peerID] != 0.5 {
					return fmt.Errorf("%s is not connected with weight 0.5: %v", n.name, have)
				}
			}
			if len(have) != len(want) {
				return errors.New("another peer is connected")
			}
			return nil
		})
	}

	list(first)
	configure(hub, "  membership: closed\n", "roster: {files: ["+roster+"]}\n")
	hub.start(t)
	for _, n := range []*node{first, second} {
		configure(n, fmt.Sprintf("  bootstrap: [%s/p2p/%s]\n", hub.endpoints.Mesh[0], hub.peerID), "")
		n.start(t)
	}
	connected("only the listed server at the hub", first)
	c.awaitMesh(t, first, hub)
	c.awaitMesh(t, hub, first)

	list(first, second)
	hub.reload <- struct{}{}
	connected("both servers at the hub", first, second)

	list(second)
	hub.reload <- struct{}{}
	connected("only the second server at the hub", second)
	c.awaitMesh(t, second, hub)
}
