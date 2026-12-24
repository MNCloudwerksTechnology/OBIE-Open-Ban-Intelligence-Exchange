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
	manet "github.com/multiformats/go-multiaddr/net"
)

// refusal is why the gate refused a connection: the reason label of
// obie_peers_refused_total. A label names no peer and no address.
type refusal string

// Reasons for refusing a connection.
const (
	admitted refusal = ""
	// notListed: the mesh is closed and the peer is not one of its members.
	notListed refusal = "not_listed"
	// connectionLimit: mesh.connections.max_inbound, or for a dial the
	// limit of outbound connections, is reached.
	connectionLimit refusal = "connection_limit"
	// addressLimit: mesh.connections.per_address is reached.
	addressLimit refusal = "address_limit"
	// addressRate: the address opens connections too fast.
	addressRate refusal = "address_rate"
	// peerLimit: the peer has too many connections already.
	peerLimit refusal = "peer_limit"
	// strangersFull: the rest of the connections is kept for the peers the
	// configuration lists.
	strangersFull refusal = "kept_for_listed"
	// handshakeSlow: the handshake hung while others waited.
	handshakeSlow refusal = "handshake_slow"
	// otherLimit is any other limit of go-libp2p.
	otherLimit refusal = "other_limit"
)

// refusals lists every reason, to initialize the metric.
var refusals = [...]refusal{notListed, connectionLimit, addressLimit, addressRate, peerLimit, strangersFull, handshakeSlow, otherLimit}

// refusalLogInterval is the shortest time between two logged refusals:
// strangers must not fill the log.
const refusalLogInterval = 10 * time.Second

// gate is the one place that decides who takes part in the mesh (ADR
// 0038): go-libp2p asks it about every connection, as its connection
// gater, and the gossip validator about the publisher of every event. A
// further rule about who may connect belongs into connection, with its own
// refusal. The limits on how many may are those of the resource manager,
// which reports its refusals here (refusalCounter).
type gate struct {
	self  peer.ID
	peers *atomic.Pointer[peerSet]
	log   *slog.Logger
	// room keeps connections for the listed peers.
	room room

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
	if !peers.closed && len(peers.excluded) == 0 {
		return true
	}
	id, err := peer.Decode(publisher)
	return err == nil && (id == g.self || peers.admitsPublisher(id))
}

// refuse counts a connection refused for the reason why and logs it, at
// most one per refusalLogInterval. The peer id is empty before the
// handshake.
func (g *gate) refuse(dir network.Direction, id peer.ID, addr ma.Multiaddr, why refusal) {
	label := directionInbound
	if dir == network.DirOutbound {
		label = directionOutbound
	}
	peersRefused.WithLabelValues(label, string(why)).Inc()
	if dir == network.DirInbound && id == "" {
		g.room.unidentified(why)
	}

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
	attrs := []any{"direction", label, "reason", string(why), "not_logged_before", more}
	if addr != nil {
		attrs = append([]any{"address", addr.String()}, attrs...)
	}
	if id != "" {
		attrs = append([]any{"peer_id", id.String()}, attrs...)
	}
	g.log.Info("connection refused", attrs...)
}

// InterceptPeerDial refuses to dial a peer that is not admitted.
func (g *gate) InterceptPeerDial(id peer.ID) bool {
	why := g.connection(id)
	if why != admitted {
		g.refuse(network.DirOutbound, id, nil, why)
	}
	return why == admitted
}

// InterceptAddrDial allows every address of a peer that may be dialed.
func (g *gate) InterceptAddrDial(peer.ID, ma.Multiaddr) bool { return true }

// InterceptAccept allows every inbound connection to start its handshake,
// which proves the peer ID. It ends handshakes that hang if there is no room
// for another one. A QUIC connection comes here after its handshake, for
// which QUIC itself allows five seconds.
func (g *gate) InterceptAccept(c network.ConnMultiaddrs) bool {
	conn, ok := c.(manet.Conn)
	if !ok || !g.peers.Load().expects {
		return true
	}
	for _, slow := range g.room.accepted(conn) {
		g.refuse(network.DirInbound, "", slow.conn.RemoteMultiaddr(), handshakeSlow)
		_ = slow.conn.Close()
	}
	return true
}

// InterceptSecured closes a connection right after the handshake, before
// any stream, if the peer is not admitted.
func (g *gate) InterceptSecured(dir network.Direction, id peer.ID, _ network.ConnMultiaddrs) bool {
	why := g.connection(id)
	if why != admitted {
		g.refuse(dir, id, nil, why)
	}
	return why == admitted
}

// InterceptUpgraded allows every connection InterceptSecured let pass.
func (g *gate) InterceptUpgraded(network.Conn) (allow bool, reason control.DisconnectReason) {
	return true, 0
}

// notifiee closes a connection that was opened while a reload removed its
// peer: it passed the gate before, and is in the host's list only after
// SetPeers closed the peer's connections. A listed peer that found the
// connections taken makes the node close one of a stranger.
func (g *gate) notifiee() network.Notifiee {
	return &network.NotifyBundle{ConnectedF: func(n network.Network, c network.Conn) {
		// Close waits for the notifications.
		if g.connection(c.RemotePeer()) != admitted {
			go func() { _ = c.Close() }()
		} else if g.room.excess() > 0 {
			go g.makeRoom(n)
		}
	}}
}
