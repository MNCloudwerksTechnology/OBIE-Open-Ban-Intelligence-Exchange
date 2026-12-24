package sovereignty

import (
	"context"
	"net/netip"
	"slices"
)

// peerStatus is the state of a mesh.bootstrap address.
type peerStatus struct {
	// address is the multiaddr; key is the lookup network and the name in
	// it, empty if it has none.
	address string
	key     [2]string
	// addrs are the protected addresses the name stands for.
	addrs []netip.Addr
	// err is why the name does not resolve now, nil if it does. addrs are
	// then the last known ones.
	err error
}

// peerState is what is known about the name of a bootstrap peer.
type peerState struct {
	addrs  []netip.Addr
	warned bool
}

// placeholder reports whether addr is one that some resolvers answer for a
// name they block or do not know.
func placeholder(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsUnspecified() || addr.IsLoopback()
}

// resolvePeers resolves the names in the bootstrap addresses. A name that
// does not resolve keeps its last known addresses.
func (n *Named) resolvePeers(ctx context.Context, bootstrap []string, env Env) []peerStatus {
	out := make([]peerStatus, 0, len(bootstrap))
	for _, s := range bootstrap {
		p := peerStatus{address: s}
		if network, host, ok := multiaddrDNS(s); ok {
			p.key = [2]string{network, host}
		}
		out = append(out, p)
	}
	return n.resolvePeersAgain(ctx, out, env, func(peerStatus) bool { return true })
}

// resolvePeersAgain returns peers with the names of those that match
// resolved anew.
func (n *Named) resolvePeersAgain(ctx context.Context, peers []peerStatus, env Env, match func(peerStatus) bool) []peerStatus {
	peers = slices.Clone(peers)
	var names [][2]string
	for _, p := range peers {
		if p.key[1] != "" && match(p) {
			names = append(names, p.key)
		}
	}
	answers := lookupAll(ctx, env, names)

	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range peers {
		p := &peers[i]
		if a := answers[p.key]; a != nil {
			p.addrs, p.err = n.peerResolved(p, a)
		}
	}
	return peers
}

// peerResolved takes in the answer for the name of the bootstrap peer p, and
// returns the addresses to protect.
func (n *Named) peerResolved(p *peerStatus, a *lookupAnswer) ([]netip.Addr, error) {
	key := nameKey(p.key[0], p.key[1])
	s := n.peers[key]
	if s == nil {
		s = &peerState{}
		n.peers[key] = s
	}
	err := a.err
	if err == nil {
		// A peer may run on this host, so a loopback address counts unless
		// it would replace a real one.
		known := slices.ContainsFunc(s.addrs, func(a netip.Addr) bool { return !placeholder(a) })
		if len(a.addrs) == 0 || (known && !slices.ContainsFunc(a.addrs, func(a netip.Addr) bool { return !placeholder(a) })) {
			err = errNoAddress
		}
	}
	if err != nil {
		if !s.warned {
			s.warned = true
			next := "check the name: getent hosts " + p.key[1] + "; the node tries again by itself"
			if len(s.addrs) > 0 {
				n.log.Warn("cannot resolve a bootstrap peer for the allow-list; its last known addresses stay protected",
					"address", p.address, "addresses", s.addrs, "error", err, "next", next)
			} else {
				n.log.Warn("cannot resolve a bootstrap peer for the allow-list; it is not protected until it resolves",
					"address", p.address, "error", err, "next", next)
			}
		}
		return s.addrs, err
	}
	if s.warned {
		s.warned = false
		n.log.Info("a bootstrap peer of the allow-list resolves again", "address", p.address)
	}
	addrs := make([]netip.Addr, 0, len(a.addrs))
	for _, addr := range a.addrs {
		addrs = append(addrs, addr.Unmap())
	}
	s.addrs = addrs
	return addrs, nil
}

// bootstrapEntries returns the entries of peers, and a warning for every name
// of which no address is known.
func bootstrapEntries(peers []peerStatus) ([]Entry, []Warning) {
	var out []Entry
	var warnings []Warning
	for _, p := range peers {
		for _, addr := range slices.Concat(multiaddrIPs(p.address), p.addrs) {
			out = append(out, hostEntry(addr, SourceBootstrap, p.address))
		}
		if p.err != nil && len(p.addrs) == 0 {
			warnings = append(warnings, Warning{Source: SourceBootstrap, Subject: p.address, Err: p.err})
		}
	}
	return out, warnings
}

// peerNames returns what a restart needs to know of peers: nil for a name of
// which nothing is known.
func peerNames(peers []peerStatus) map[string][]netip.Addr {
	names := map[string][]netip.Addr{}
	for _, p := range peers {
		if p.key[1] != "" {
			names[nameKey(p.key[0], p.key[1])] = p.addrs
		}
	}
	return names
}

func (p peerStatus) unresolved() bool { return p.err != nil }

// PeersPending reports whether the name of a bootstrap peer does not
// resolve, so that it is worth trying again soon.
func (a *Allowlist) PeersPending() bool {
	return a != nil && slices.ContainsFunc(a.peers, peerStatus.unresolved)
}
