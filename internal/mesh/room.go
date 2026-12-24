package mesh

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

// room shares out the inbound connections of a node whose configuration lists
// peers (ADR 0058). Who connects shows only after the
// handshake, but go-libp2p counts a connection from the start: strangers who
// hold all of them would lock out a listed peer. So an open mesh keeps a quarter free:
// strangers beyond the rest are refused after their handshake, a listed peer
// takes the place of one. In every mesh, a handshake that hangs makes way for
// the next, and those that cannot be ended, over QUIC, get a quarter of the
// room.
// The zero value, a node without limits, does nothing.
type room struct {
	// inbound is the most inbound connections, handshakes how many of them
	// may be in their handshake.
	inbound, handshakes int

	mu sync.Mutex
	// open counts the inbound connections, proven those of them that proved
	// their peer ID.
	open, proven int
	// pending are the TCP connections in their handshake, oldest first.
	pending []handshake
	// quic counts the QUIC connections in their handshake, which the node
	// cannot end.
	quic int
	// refusals count those before the peer ID was known, by minute, the
	// newest last.
	refusals []refusedMinute
	last     Refused
}

type handshake struct {
	conn manet.Conn
	from string
	at   time.Time
}

// handshakeTime is what a connection gets for its handshake while others
// wait: enough for five round trips around the world.
const handshakeTime = 2 * time.Second

// forStrangers returns how many connections of peers with a proven ID there
// may be before strangers are refused.
func (r *room) forStrangers() int { return r.inbound - r.inbound/4 }

// mayBeginQUIC reports whether another QUIC connection may begin its handshake
// and counts it if so; endQUIC takes it back.
func (r *room) mayBeginQUIC() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inbound > 0 && r.quic >= max(1, r.forHandshakes()/4) {
		return false
	}
	r.quic++
	return true
}

// endQUIC counts a QUIC handshake as over.
func (r *room) endQUIC() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.quic--
}

// forHandshakes returns how many connections may be in their handshake now.
// The caller holds r.mu.
func (r *room) forHandshakes() int { return min(r.handshakes, r.inbound-r.proven) }

// accepted notes a connection before its handshake and returns those to
// close for it: the oldest handshakes, if three quarters of the connections
// that may be in one are, and only those that had their time.
func (r *room) accepted(conn manet.Conn) (slow []handshake) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inbound == 0 {
		return nil
	}
	over := r.open - r.proven + 1 - r.forHandshakes()*3/4
	n := 0
	for n < len(r.pending) && n < over && now.Sub(r.pending[n].at) >= handshakeTime {
		n++
	}
	slow = slices.Clone(r.pending[:n])
	r.pending = append(slices.Delete(r.pending, 0, n), handshake{conn, conn.RemoteMultiaddr().String(), now})
	return slow
}

// settled forgets the handshake of the connection from addr. The caller
// holds r.mu.
func (r *room) settled(addr ma.Multiaddr) {
	from := addr.String()
	if i := slices.IndexFunc(r.pending, func(h handshake) bool { return h.from == from }); i >= 0 {
		r.pending = slices.Delete(r.pending, i, i+1)
	}
}

// opened counts an inbound connection from addr, or forgets it if it was
// refused.
func (r *room) opened(addr ma.Multiaddr, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok {
		r.open++
	} else {
		r.settled(addr)
	}
}

// prove counts a connection from addr whose peer ID is known now, unless it
// is a stranger's for whom there is no room.
func (r *room) prove(addr ma.Multiaddr, stranger bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled(addr)
	if stranger && r.inbound > 0 && r.proven >= r.forStrangers() {
		return false
	}
	r.proven++
	return true
}

// closed counts a connection from addr as gone.
func (r *room) closed(addr ma.Multiaddr, proven bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open--
	if proven {
		r.proven--
	} else {
		r.settled(addr)
	}
}

// excess returns how many connections of strangers have to go.
func (r *room) excess() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inbound == 0 {
		return 0
	}
	return r.proven - r.forStrangers()
}

// makeRoom closes connections of strangers, the newest first, if the listed
// peers need them.
func (g *gate) makeRoom(n network.Network) {
	peers := g.peers.Load()
	excess := g.room.excess()
	if excess <= 0 || !peers.keepsRoom {
		return
	}
	conns := slices.DeleteFunc(n.Conns(), func(c network.Conn) bool {
		return c.Stat().Direction != network.DirInbound || c.IsClosed() || peers.lists(c.RemotePeer())
	})
	slices.SortFunc(conns, func(a, b network.Conn) int {
		return cmp.Compare(b.Stat().Opened.UnixNano(), a.Stat().Opened.UnixNano())
	})
	for _, c := range conns[:min(excess, len(conns))] {
		peersTrimmed.WithLabelValues(trimmedForListed).Inc()
		_ = c.CloseWithError(network.ConnGarbageCollected)
	}
}

// refusedWindow is how long a refusal is remembered: longer than a peer
// waits between two dials (DefaultMaxBackoff).
const refusedWindow = 10 * time.Minute

type refusedMinute struct {
	minute int64
	count  int
}

// Refused sums up the inbound connections the node refused within the last
// ten minutes before it knew whose they were. A trusted peer may be among
// them.
type Refused struct {
	Count int
	// LastAt and LastReason describe the last one; the reason is one of
	// obie_peers_refused_total.
	LastAt     time.Time
	LastReason string
}

// unidentified remembers a refusal, without the address.
func (r *room) unidentified(why refusal) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	minute := now.Unix() / 60
	if n := len(r.refusals); n == 0 || r.refusals[n-1].minute != minute {
		r.refusals = append(r.recent(now), refusedMinute{minute: minute})
	}
	r.refusals[len(r.refusals)-1].count++
	r.last = Refused{LastAt: now, LastReason: string(why)}
}

// recent returns the refusals within refusedWindow of now. The caller holds
// r.mu.
func (r *room) recent(now time.Time) []refusedMinute {
	oldest := now.Add(-refusedWindow).Unix() / 60
	i := slices.IndexFunc(r.refusals, func(m refusedMinute) bool { return m.minute > oldest })
	if i < 0 {
		return nil
	}
	return slices.Clone(r.refusals[i:])
}

// Refused returns the refusals of the last ten minutes.
func (m *Mesh) Refused() Refused {
	r := &m.gate.room
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.last
	for _, minute := range r.recent(time.Now()) {
		out.Count += minute.count
	}
	if out.Count == 0 {
		return Refused{}
	}
	return out
}
