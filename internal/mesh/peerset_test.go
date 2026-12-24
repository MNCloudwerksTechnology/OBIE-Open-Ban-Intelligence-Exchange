package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/gossip"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
)

// quick returns o with a loopback listener and short delays.
func quick(o Options) Options {
	o.Listen = []string{"/ip4/127.0.0.1/tcp/0", "/ip4/127.0.0.1/udp/0/quic-v1"}
	o.InitialBackoff, o.MaxBackoff = 50*time.Millisecond, 200*time.Millisecond
	o.DialTimeout, o.PingInterval = time.Second, 100*time.Millisecond
	return o
}

// trusting returns trust settings that list ids with weight 0: membership
// needs no trust.
func trusting(ids ...*identity.Key) config.Trust {
	var trust config.Trust
	for i, id := range ids {
		trust.Publishers = append(trust.Publishers, config.Publisher{PeerID: id.PeerID(), Name: fmt.Sprintf("n%d", i)})
	}
	return trust
}

// addrOf returns the bootstrap address of m over the protocol code.
func addrOf(t *testing.T, m *Mesh, id *identity.Key, code int) string {
	t.Helper()
	return listenAddr(t, m, code) + "/p2p/" + id.PeerID()
}

func connectedTo(m *Mesh, id *identity.Key) bool {
	_, ok := peerIDs(m)[id.PeerID()]
	return ok
}

// stays checks that cond holds for a while.
func stays(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if !cond() {
			t.Fatalf("%s did not last", what)
		}
	}
}

const codeTCP, codeQUIC = 6, 461 // multiaddr protocol codes

// TestClosedMeshAdmitsMembersOnly: a closed mesh refuses a peer that is
// not listed over TCP and QUIC and counts it, and admits one that is, with
// weight 0. A reload admits another peer and, removing it, closes its
// connection; the other connection stays the same one throughout.
func TestClosedMeshAdmitsMembersOnly(t *testing.T) {
	for name, code := range map[string]int{"tcp": codeTCP, "quic": codeQUIC} {
		t.Run(name, func(t *testing.T) {
			idHub, idMember, idLate := newIdentity(t), newIdentity(t), newIdentity(t)
			hub := startMesh(t, idHub, quick(Options{Membership: config.MembershipClosed, Trust: trusting(idMember)}))
			refused := peersRefused.WithLabelValues("inbound", "not_listed")
			before := testutil.ToFloat64(refused)
			dial := Options{Bootstrap: []string{addrOf(t, hub, idHub, code)}}
			startMesh(t, idMember, quick(dial))
			startMesh(t, idLate, quick(dial))

			waitFor(t, 5*time.Second, "the member to connect", func() bool { return connectedTo(hub, idMember) })
			waitFor(t, 5*time.Second, "a refusal", func() bool { return testutil.ToFloat64(refused) > before })
			stays(t, "the refusal", func() bool { return !connectedTo(hub, idLate) })
			since := peerIDs(hub)[idMember.PeerID()].ConnectedSince

			if err := hub.SetPeers(Peering{Membership: config.MembershipClosed, Trust: trusting(idMember, idLate)}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "the added peer to connect", func() bool { return connectedTo(hub, idLate) })
			if err := hub.SetPeers(Peering{Membership: config.MembershipClosed, Trust: trusting(idMember)}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "the removed peer to be disconnected", func() bool { return !connectedTo(hub, idLate) })
			stays(t, "the removal", func() bool { return !connectedTo(hub, idLate) })
			if now := peerIDs(hub)[idMember.PeerID()].ConnectedSince; !now.Equal(since) {
				t.Errorf("the member's connection was replaced: opened %v, then %v", since, now)
			}
		})
	}
}

// TestClosedMeshAdmitsBootstrapPeers: a bootstrap peer need not be listed
// as a publisher, neither to be dialed nor to connect itself.
func TestClosedMeshAdmitsBootstrapPeers(t *testing.T) {
	idA, idB := newIdentity(t), newIdentity(t)
	a := startMesh(t, idA, quick(Options{}))
	b := startMesh(t, idB, quick(Options{Membership: config.MembershipClosed, Bootstrap: []string{addrOf(t, a, idA, codeTCP)}}))
	waitFor(t, 5*time.Second, "B to connect to A", func() bool { return connectedTo(b, idA) })

	// The other way round: B lists an address where A is not.
	addr := addrOf(t, b, idB, codeTCP)
	if err := b.SetPeers(Peering{Membership: config.MembershipClosed, Bootstrap: []string{"/ip4/127.0.0.1/tcp/1/p2p/" + idA.PeerID()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the connection B opened to be kept", func() bool { return connectedTo(b, idA) })
	if err := a.SetPeers(Peering{Bootstrap: []string{addr}}); err != nil {
		t.Fatal(err)
	}
	stays(t, "the connection", func() bool { return connectedTo(b, idA) })
}

// TestSetPeersClosesOpenMesh: switching a running mesh to closed
// disconnects the peers that are not listed.
func TestSetPeersClosesOpenMesh(t *testing.T) {
	idA, idB, idC := newIdentity(t), newIdentity(t), newIdentity(t)
	a := startMesh(t, idA, quick(Options{}))
	dial := Options{Bootstrap: []string{addrOf(t, a, idA, codeTCP)}}
	startMesh(t, idB, quick(dial))
	startMesh(t, idC, quick(dial))
	waitFor(t, 5*time.Second, "B and C to connect", func() bool { return connectedTo(a, idB) && connectedTo(a, idC) })
	if err := a.SetPeers(Peering{Membership: config.MembershipClosed, Trust: trusting(idB)}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "C to be disconnected", func() bool { return !connectedTo(a, idC) })
	stays(t, "B's connection", func() bool { return connectedTo(a, idB) && !connectedTo(a, idC) })
}

// TestSetPeersDialsAndLeaves: a reload dials an added bootstrap peer,
// leaves a removed one, and follows a changed address, without touching
// other connections. It also works while the mesh is open.
func TestSetPeersDialsAndLeaves(t *testing.T) {
	idA, idB, idNode := newIdentity(t), newIdentity(t), newIdentity(t)
	a, b := startMesh(t, idA, quick(Options{})), startMesh(t, idB, quick(Options{}))
	addrA, addrB := addrOf(t, a, idA, codeTCP), addrOf(t, b, idB, codeTCP)
	node := startMesh(t, idNode, quick(Options{Bootstrap: []string{addrA}}))
	waitFor(t, 5*time.Second, "A", func() bool { return connectedTo(node, idA) })
	since := peerIDs(node)[idA.PeerID()].ConnectedSince

	// B is first listed at an address where it does not answer.
	if err := node.SetPeers(Peering{Bootstrap: []string{addrA, "/ip4/127.0.0.1/tcp/1/p2p/" + idB.PeerID()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "a failed dial of B", func() bool { return knownPeers(t, node)[idB.PeerID()].DialError != "" })
	if err := node.SetPeers(Peering{Bootstrap: []string{addrA, addrB}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "B at its new address", func() bool { return connectedTo(node, idB) })
	if c := node.PeerCounts(); c != (PeerCounts{Connected: 2, Bootstrap: 2, Configured: 2}) {
		t.Errorf("PeerCounts = %+v, want both", c)
	}
	if !peerIDs(node)[idA.PeerID()].ConnectedSince.Equal(since) {
		t.Error("adding B replaced the connection to A")
	}

	if err := node.SetPeers(Peering{Bootstrap: []string{addrB}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "A to be left", func() bool { return !connectedTo(node, idA) })
	stays(t, "leaving A", func() bool { return !connectedTo(node, idA) && connectedTo(node, idB) })
	if _, ok := knownPeers(t, node)[idA.PeerID()]; ok {
		t.Error("the removed peer A is still known")
	}
	if err := node.SetPeers(Peering{Bootstrap: []string{"/ip4/127.0.0.1/tcp/1"}}); err == nil {
		t.Error("SetPeers accepted an address without a peer ID")
	}
	stays(t, "B after a failed SetPeers", func() bool { return connectedTo(node, idB) })
}

// TestClosedMeshIgnoresUnlistedPublishers: an open relay connects a
// stranger with a closed hub. The hub neither stores nor relays the
// stranger's events, takes the relay's own, and does not penalize it.
func TestClosedMeshIgnoresUnlistedPublishers(t *testing.T) {
	idHub, idRelay, idStranger := newIdentity(t), newIdentity(t), newIdentity(t)
	storeHub, storeRelay := newStore(t), newStore(t)
	hub := startMesh(t, idHub, quick(Options{Store: storeHub, Membership: config.MembershipClosed, Trust: trusting(idRelay),
		ScoreInspectInterval: 50 * time.Millisecond}))
	relay := startMesh(t, idRelay, quick(Options{Store: storeRelay, Bootstrap: []string{addrOf(t, hub, idHub, codeTCP)}}))
	stranger := startMesh(t, idStranger, quick(Options{Bootstrap: []string{addrOf(t, relay, idRelay, codeTCP)}}))
	waitFor(t, 5*time.Second, "both on the topic", func() bool { return relay.TopicPeers() == 2 && hub.TopicPeers() == 1 })

	// Publish until the relay forwards one: it does so only once GossipSub
	// has built its mesh.
	relayID := idRelay.PeerID()
	var foreign []string
	seen := func() bool { return knownPeers(t, hub)[relayID].Events[gossip.UnlistedPublisher] > 0 }
	for n := 0; n < 50 && !seen(); n++ {
		ev := signedVerdict(t, idStranger, n)
		if err := stranger.Publish(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		foreign = append(foreign, ev.ID)
		time.Sleep(200 * time.Millisecond)
	}
	if !seen() {
		t.Fatal("the hub never saw an event of the stranger")
	}
	own := signedVerdict(t, idRelay, 1000)
	if err := relay.Publish(context.Background(), own); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the relay's own event", func() bool { _, err := storeHub.Get(own.ID); return err == nil })
	for _, id := range foreign {
		if _, err := storeHub.Get(id); err == nil {
			t.Errorf("the hub stored the stranger's event %s", id)
		}
	}
	waitFor(t, 5*time.Second, "a score of the relay", func() bool { return peerIDs(hub)[relayID].GossipScore != nil })
	if s := peerIDs(hub)[relayID].GossipScore; s.Score < 0 || s.InvalidMessageDeliveries != 0 {
		t.Errorf("the relay was penalized: %+v", s)
	}
}

// TestPublisherGate: a closed mesh admits the publishers it lists and this
// node itself; an open one admits any.
func TestPublisherGate(t *testing.T) {
	self, member, boot, stranger := newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t)
	m, err := New(self, Options{Store: newStore(t)}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if !m.gate.admitsPublisher(stranger.PeerID()) {
		t.Error("an open mesh refused a publisher")
	}
	if err := m.SetPeers(Peering{Membership: config.MembershipClosed, Trust: trusting(member),
		Bootstrap: []string{"/ip4/192.0.2.1/tcp/4001/p2p/" + boot.PeerID()}}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{self.PeerID(): true, member.PeerID(): true, boot.PeerID(): true, stranger.PeerID(): false, "nope": false} {
		if got := m.gate.admitsPublisher(id); got != want {
			t.Errorf("admitsPublisher(%s) = %v, want %v", id, got, want)
		}
	}
}

// TestRefusalsAreLoggedSparsely: strangers cannot fill the log, and the
// next line says how many refusals it left out.
func TestRefusalsAreLoggedSparsely(t *testing.T) {
	var out strings.Builder
	m, err := New(newIdentity(t), Options{Store: newStore(t), Membership: config.MembershipClosed}, slog.New(slog.NewJSONHandler(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "the mesh is closed and no peer is listed") {
		t.Errorf("no warning about an empty closed mesh: %s", out.String())
	}
	out.Reset()
	id := m.gate.self // any ID the mesh does not list
	for range 5 {
		if m.gate.InterceptPeerDial(id) {
			t.Fatal("dialing an unlisted peer was allowed")
		}
	}
	m.gate.loggedAt = time.Now().Add(-time.Minute)
	m.gate.InterceptPeerDial(id)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || len(lines) != 2 || last["not_logged_before"] != 4.0 {
		t.Errorf("logged %q, %v; want two lines, the second leaving out 4", lines, err)
	}
}
