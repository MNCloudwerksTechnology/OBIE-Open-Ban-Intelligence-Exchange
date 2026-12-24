package mesh

import (
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// TestExcludedPeersTakeNoPart: an excluded peer is refused and its events are
// ignored, in an open and in a closed mesh, although it is listed; a reload
// that excludes a peer disconnects it.
func TestExcludedPeersTakeNoPart(t *testing.T) {
	for _, membership := range []config.Membership{config.MembershipOpen, config.MembershipClosed} {
		t.Run(string(membership), func(t *testing.T) {
			idHub, idPeer := newIdentity(t), newIdentity(t)
			hub := startMesh(t, idHub, quick(Options{Membership: membership, Trust: trusting(idPeer)}))
			startMesh(t, idPeer, quick(Options{Bootstrap: []string{addrOf(t, hub, idHub, codeTCP)}}))
			waitFor(t, 5*time.Second, "the peer to connect", func() bool { return connectedTo(hub, idPeer) })
			err := hub.SetPeers(Peering{Membership: membership, Trust: trusting(idPeer), Excluded: []string{idPeer.PeerID()},
				Bootstrap: []string{"/ip4/127.0.0.1/tcp/1/p2p/" + idPeer.PeerID()}})
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "the peer to be disconnected", func() bool { return !connectedTo(hub, idPeer) })
			stays(t, "the exclusion", func() bool { return !connectedTo(hub, idPeer) })
			if hub.gate.admitsPublisher(idPeer.PeerID()) || !hub.gate.admitsPublisher(idHub.PeerID()) {
				t.Error("its events are admitted, or the node's own are not")
			}
			if known := hub.KnownPeers(); len(known) != 0 {
				t.Errorf("KnownPeers = %+v", known)
			}
		})
	}
}

// TestExternalPublishersMayNotConnect: the events of an external publisher
// are taken in, but the node neither lets it connect nor dials it; a reload
// that marks a connected peer disconnects it.
func TestExternalPublishersMayNotConnect(t *testing.T) {
	idHub, idPeer := newIdentity(t), newIdentity(t)
	hub := startMesh(t, idHub, quick(Options{Membership: config.MembershipClosed, Trust: trusting(idPeer)}))
	startMesh(t, idPeer, quick(Options{Bootstrap: []string{addrOf(t, hub, idHub, codeTCP)}}))
	waitFor(t, 5*time.Second, "the peer to connect", func() bool { return connectedTo(hub, idPeer) })
	trust := trusting(idPeer)
	trust.Publishers[0].External = true
	if err := hub.SetPeers(Peering{Membership: config.MembershipClosed, Trust: trust,
		Bootstrap: []string{"/ip4/127.0.0.1/tcp/1/p2p/" + idPeer.PeerID()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the peer to be disconnected", func() bool { return !connectedTo(hub, idPeer) })
	stays(t, "the refusal", func() bool { return !connectedTo(hub, idPeer) })
	if !hub.gate.admitsPublisher(idPeer.PeerID()) {
		t.Error("its events are refused")
	}
	if c := hub.PeerCounts(); c.Configured != 0 {
		t.Errorf("the node dials %d peers, want none", c.Configured)
	}
	if known := hub.KnownPeers(); len(known) != 1 || !known[0].Publisher || known[0].Connected {
		t.Errorf("KnownPeers = %+v, want the publisher, not connected", known)
	}
}
