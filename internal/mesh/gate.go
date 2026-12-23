package mesh

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
)

// refusal is why the gate refused a connection: the reason label of
// obie_peers_refused_total. A label names no peer and no address.
type refusal string

// Reasons for refusing a connection.
const (
	admitted refusal = ""
	// notListed: the mesh is closed and the peer is not one of its members.
	notListed refusal = "not_listed"
)

// refusals lists every reason, to initialize the metric.
var refusals = [...]refusal{notListed}

// refusalLogInterval is the shortest time between two logged refusals:
// strangers must not fill the log.
const refusalLogInterval = 10 * time.Second

// gate is the one place that decides who takes part in the mesh (ADR
// 0037): go-libp2p asks it about every connection, as its connection
// gater, and the gossip validator about the publisher of every event. A
// further rule for connections, such as a limit per network, belongs into
// connection, with its own refusal.
type gate struct {
	self  peer.ID
	peers *atomic.Pointer[peerSet]
	log   *slog.Logger

	// logMu guards when a refusal was last logged and how many were not
	// since.
	logMu      sync.Mutex
	loggedAt   time.Time
	suppressed int
}

var _ connmgr.ConnectionGater = (*gate)(nil)

// connection decides on a connection with peer id, whose identity the
// handshake proved or, for a dial, will prove.
func (g *gate) connection(id peer.ID) refusal {
	if !g.peers.Load().admits(id) {
		return notListed
	}
	return admitted
}

// admitsPublisher reports whether events signed by the peer ID publisher
// are stored and relayed.
func (g *gate) admitsPublisher(publisher string) bool {
	peers := g.peers.Load()
	if !peers.closed {
		return true
	}
	id, err := peer.Decode(publisher)
	return err == nil && (id == g.self || peers.admits(id))
}

// refuse counts a connection refused for the reason why and logs it, at
// most one per refusalLogInterval.
func (g *gate) refuse(dir network.Direction, id peer.ID, why refusal) {
	label := directionInbound
	if dir == network.DirOutbound {
		label = directionOutbound
	}
	peersRefused.WithLabelValues(label, string(why)).Inc()

	now := time.Now()
	g.logMu.Lock()
	if now.Sub(g.loggedAt) < refusalLogInterval {
		g.suppressed++
		g.logMu.Unlock()
		return
	}
	more := g.suppressed
	g.loggedAt, g.suppressed = now, 0
	g.logMu.Unlock()
	g.log.Info("connection refused", "peer_id", id.String(), "direction", label, "reason", string(why), "not_logged_before", more)
}

// InterceptPeerDial refuses to dial a peer that is not admitted.
func (g *gate) InterceptPeerDial(id peer.ID) bool {
	why := g.connection(id)
	if why != admitted {
		g.refuse(network.DirOutbound, id, why)
	}
	return why == admitted
}

// InterceptAddrDial allows every address of a peer that may be dialed.
func (g *gate) InterceptAddrDial(peer.ID, ma.Multiaddr) bool { return true }

// InterceptAccept allows every inbound connection to start its handshake,
// which proves the peer ID.
func (g *gate) InterceptAccept(network.ConnMultiaddrs) bool { return true }

// InterceptSecured closes a connection right after the handshake, before
// any stream, if the peer is not admitted.
func (g *gate) InterceptSecured(dir network.Direction, id peer.ID, _ network.ConnMultiaddrs) bool {
	why := g.connection(id)
	if why != admitted {
		g.refuse(dir, id, why)
	}
	return why == admitted
}

// InterceptUpgraded allows every connection InterceptSecured let pass.
func (g *gate) InterceptUpgraded(network.Conn) (allow bool, reason control.DisconnectReason) {
	return true, 0
}

// notifiee closes a connection that was opened while a reload removed its
// peer: it passed the gate before, and is in the host's list only after
// SetPeers closed the peer's connections.
func (g *gate) notifiee() network.Notifiee {
	return &network.NotifyBundle{ConnectedF: func(_ network.Network, c network.Conn) {
		if g.connection(c.RemotePeer()) != admitted {
			go func() { _ = c.Close() }() // Close waits for the notifications.
		}
	}}
}
