package mesh

import (
	"context"
	"fmt"
	"slices"

	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// Peering is what the configuration says about the node's peers; a reload
// replaces it as a whole (SetPeers).
type Peering struct {
	// Bootstrap are the peers to stay connected to (mesh.bootstrap and the
	// addresses of the roster files).
	Bootstrap []string
	// Trust names peers and assigns their trust weight.
	Trust config.Trust
	// Membership is closed to admit only the peers listed in Bootstrap or
	// Trust.Publishers (mesh.membership); empty is open.
	Membership config.Membership
	// Excluded are peer IDs that take no part, whatever else lists them: in
	// the node's own mesh, those of the external peers (ADR 0056).
	Excluded []string
}

// peerSet is a parsed Peering. It never changes: SetPeers replaces it.
type peerSet struct {
	publishers    map[peer.ID]config.Publisher
	defaultWeight float64
	closed        bool
	excluded      map[peer.ID]bool
	// external are the publishers that may not connect: their events come
	// over other peers (config.Publisher.External).
	external map[peer.ID]bool
	// expects is set if a peer is listed that may connect. keepsRoom is set
	// if connections are kept for it: strangers may connect as well.
	expects, keepsRoom bool
	// bootstrap are the peers to dial without this node, in the order of
	// the configuration; dialed is the same by peer ID.
	bootstrap []peer.AddrInfo
	dialed    map[peer.ID]peer.AddrInfo
	// self are the addresses that named this node itself.
	self []ma.Multiaddr
}

// newPeerSet parses p for the node with the peer ID self.
func newPeerSet(p Peering, self string) (*peerSet, error) {
	s := &peerSet{publishers: make(map[peer.ID]config.Publisher, len(p.Trust.Publishers)), defaultWeight: p.Trust.DefaultWeight,
		dialed: make(map[peer.ID]peer.AddrInfo, len(p.Bootstrap)), excluded: make(map[peer.ID]bool, len(p.Excluded)),
		external: map[peer.ID]bool{}}
	switch p.Membership {
	case config.MembershipOpen, "":
	case config.MembershipClosed:
		s.closed = true
	default:
		return nil, fmt.Errorf("unknown membership %q", p.Membership)
	}
	for _, ext := range p.Excluded {
		id, err := peer.Decode(ext)
		if err != nil {
			return nil, fmt.Errorf("external peer %q: %w", ext, err)
		}
		s.excluded[id] = true
	}
	for _, pub := range p.Trust.Publishers {
		id, err := peer.Decode(pub.PeerID)
		if err != nil {
			return nil, fmt.Errorf("trusted publisher %q: %w", pub.PeerID, err)
		}
		if s.excluded[id] {
			continue
		}
		s.publishers[id] = pub
		if pub.External {
			s.external[id] = true
		}
	}
	bootstrap, err := bootstrapPeers(p.Bootstrap)
	if err != nil {
		return nil, err
	}
	for _, pi := range bootstrap {
		if pi.ID.String() == self {
			s.self = pi.Addrs
			continue
		}
		if s.excluded[pi.ID] || s.external[pi.ID] {
			continue
		}
		s.bootstrap = append(s.bootstrap, pi)
		s.dialed[pi.ID] = pi
	}
	s.expects = len(s.dialed) > 0 || s.listsOther(self)
	s.keepsRoom = s.expects && !s.closed
	return s, nil
}

// bootstrapPeers parses /…/p2p/<peer-id> addresses, merging the addresses
// of one peer. The peers are in the order of their first address.
func bootstrapPeers(addrs []string) ([]peer.AddrInfo, error) {
	var peers []peer.AddrInfo
	index := make(map[peer.ID]int, len(addrs))
	for _, s := range addrs {
		addr, err := ma.NewMultiaddr(s)
		if err != nil {
			return nil, fmt.Errorf("bootstrap address %q: %w", s, err)
		}
		pi, err := peer.AddrInfoFromP2pAddr(addr)
		if err != nil {
			return nil, fmt.Errorf("bootstrap address %q: %w", s, err)
		}
		i, ok := index[pi.ID]
		if !ok {
			index[pi.ID] = len(peers)
			peers = append(peers, *pi)
			continue
		}
		peers[i].Addrs = append(peers[i].Addrs, pi.Addrs...)
	}
	return peers, nil
}

// lists reports whether the configuration names peer id.
func (s *peerSet) lists(id peer.ID) bool {
	_, dialed := s.dialed[id]
	_, publisher := s.publishers[id]
	return dialed || publisher
}

// admits reports whether peer id may connect: everybody in an open mesh, the
// listed peers in a closed one, whatever their weight; never an excluded or
// an external one.
func (s *peerSet) admits(id peer.ID) bool { return s.admitsPublisher(id) && !s.external[id] }

// admitsPublisher reports whether the events peer id signed are taken in,
// whoever delivers them.
func (s *peerSet) admitsPublisher(id peer.ID) bool {
	return !s.excluded[id] && (!s.closed || s.lists(id))
}

// dialer keeps the node connected to one bootstrap peer.
type dialer struct {
	pi     peer.AddrInfo
	cancel context.CancelFunc
	// changed receives a value whenever the peer's connectedness changes.
	changed chan struct{}
	// done is closed when the dialer stopped.
	done chan struct{}
}

// SetPeers replaces the node's peers, e.g. after a configuration reload:
// their names and trust weights, whom the node dials, and who may take part
// in the mesh. While the mesh runs, it dials added peers at once and stops
// dialing removed ones, closing the connections it opened to them; in a
// closed mesh it closes every connection of a peer that is no longer
// listed. No other connection is touched: a peer whose address changed
// keeps its connection and is dialed at the new address after losing it.
// It fails, changing nothing, when a peer ID or an address is invalid.
func (m *Mesh) SetPeers(p Peering) error {
	next, err := newPeerSet(p, m.id.PeerID())
	if err != nil {
		return err
	}
	if next.closed && len(next.dialed) == 0 && !next.listsOther(m.id.PeerID()) {
		if m.opts.External {
			m.log.Warn("no external peer is listed: every connection to external.listen is refused",
				"next", "list the peers in external.peers and reload, or empty external.listen and restart")
		} else {
			m.log.Warn("the mesh is closed and no peer is listed: every connection is refused",
				"next", "list the peers in a roster file (roster.files) or in trust.publishers and reload, or set mesh.membership: open")
		}
	}
	for _, addr := range next.self {
		m.log.Info("ignoring bootstrap peer: it is this node", "address", addr.String())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peers.Store(next)
	m.forgetUnlisted(next)
	if m.host != nil {
		m.applyPeers(m.host, next)
	}
	return nil
}

// listsOther reports whether a publisher other than self is listed that may
// connect.
func (s *peerSet) listsOther(self string) bool {
	for id := range s.publishers {
		if id.String() != self && !s.external[id] {
			return true
		}
	}
	return false
}

// applyPeers makes the running host h follow next. The caller holds m.mu;
// what may block runs in the background.
func (m *Mesh) applyPeers(h host.Host, next *peerSet) {
	m.protectKnown(h, next)
	for id, d := range m.dialers {
		pi, ok := next.dialed[id]
		if ok && sameAddrs(pi.Addrs, d.pi.Addrs) {
			continue
		}
		m.stopDialer(h, d)
		if !ok {
			m.wg.Go(func() {
				<-d.done // it may have been about to connect
				closeOutbound(h, id)
			})
		}
	}
	for _, pi := range next.bootstrap {
		if _, ok := m.dialers[pi.ID]; !ok {
			m.startDialer(h, pi)
		}
	}
	if next.closed || len(next.excluded)+len(next.external) > 0 {
		for _, id := range h.Network().Peers() {
			if !next.admits(id) {
				m.log.Info("disconnecting a peer that is not listed", "peer_id", id.String())
				m.wg.Go(func() { _ = h.Network().ClosePeer(id) })
			}
		}
	}
	m.wg.Go(func() { m.gate.makeRoom(h.Network()) })
	m.configuredGauge().Set(float64(len(next.bootstrap)))
}

// protectKnown keeps the connection manager from trimming the peers next
// names, however full the node is. The caller holds m.mu.
func (m *Mesh) protectKnown(h host.Host, next *peerSet) {
	for id := range m.protected {
		if !next.lists(id) {
			h.ConnManager().Unprotect(id, knownTag)
			delete(m.protected, id)
		}
	}
	protect := func(id peer.ID) {
		h.ConnManager().Protect(id, knownTag)
		m.protected[id] = struct{}{}
	}
	for id := range next.dialed {
		protect(id)
	}
	for id := range next.publishers {
		protect(id)
	}
}

// startDialer keeps the node connected to pi until stopDialer or Stop. The
// caller holds m.mu.
func (m *Mesh) startDialer(h host.Host, pi peer.AddrInfo) {
	h.Peerstore().AddAddrs(pi.ID, pi.Addrs, peerstore.PermanentAddrTTL)
	ctx, cancel := context.WithCancel(m.running)
	d := &dialer{pi: pi, cancel: cancel, changed: make(chan struct{}, 1), done: make(chan struct{})}
	m.dialers[pi.ID] = d
	m.wg.Go(func() {
		defer close(d.done)
		defer cancel()
		m.keepConnected(ctx, h, pi, d.changed)
	})
}

// stopDialer stops d and forgets the addresses it dialed. The caller holds
// m.mu.
func (m *Mesh) stopDialer(h host.Host, d *dialer) {
	d.cancel()
	delete(m.dialers, d.pi.ID)
	h.Peerstore().SetAddrs(d.pi.ID, d.pi.Addrs, 0)
}

// dialerOf returns the dialer of peer id; nil if the node does not dial it.
func (m *Mesh) dialerOf(id peer.ID) *dialer {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dialers[id]
}

// closeOutbound closes the connections this node opened to peer id. One
// the peer opened is its own choice, which an open mesh allows.
func closeOutbound(h host.Host, id peer.ID) {
	for _, c := range h.Network().ConnsToPeer(id) {
		if c.Stat().Direction == network.DirOutbound {
			_ = c.Close()
		}
	}
}

// sameAddrs reports whether a and b hold the same addresses in any order.
func sameAddrs(a, b []ma.Multiaddr) bool {
	missingIn := func(list []ma.Multiaddr) func(ma.Multiaddr) bool {
		return func(addr ma.Multiaddr) bool { return !slices.ContainsFunc(list, addr.Equal) }
	}
	return !slices.ContainsFunc(a, missingIn(b)) && !slices.ContainsFunc(b, missingIn(a))
}
