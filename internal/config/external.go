package config

import (
	"fmt"
	"slices"

	ma "github.com/multiformats/go-multiaddr"
)

// ExportPolicy is whose events a node passes on to its external peers.
type ExportPolicy string

// Values of external.export.
const (
	// ExportNone passes on nobody's events.
	ExportNone ExportPolicy = "none"
	// ExportOptedIn passes on those of the publishers listed with
	// Publisher.Export.
	ExportOptedIn ExportPolicy = "opted_in"
	// ExportAll passes on those of every publisher of the mesh.
	ExportAll ExportPolicy = "all"
)

// External is a second group of peers next to the mesh: nodes of somebody
// else, such as another operator. The node keeps the two apart and passes
// between them only what Export and Import allow (ADR 0056).
type External struct {
	// Listen are the multiaddrs the node listens on for them, without /p2p;
	// empty for no such group.
	Listen []string `yaml:"listen"`
	// Peers are the external peers. No one else is admitted there, and none
	// of them to the mesh, whatever else lists it.
	Peers []ExternalPeer `yaml:"peers"`
	// Export is whose events go to them.
	Export ExportPolicy `yaml:"export"`
	// Import takes in the events they signed.
	Import bool `yaml:"import"`
}

// ExternalPeer is a node of the external group, or a publisher whose events
// such a node passes on.
type ExternalPeer struct {
	PeerID string  `yaml:"peer_id,required"`
	Name   string  `yaml:"name,required"`
	Weight float64 `yaml:"weight,required"`
	// Group is Publisher.Group.
	Group string `yaml:"group,omitempty"`
	// Addresses are where the node dials the peer; see RosterPeer.
	Addresses []string `yaml:"addresses,omitempty"`
}

// Enabled reports whether the node has an external group.
func (e *External) Enabled() bool { return len(e.Listen) > 0 }

// PeerIDs returns the canonical peer IDs of the external peers.
func (e *External) PeerIDs() []string {
	ids := make([]string, len(e.Peers))
	for i, p := range e.Peers {
		ids[i] = canonicalOr(p.PeerID)
	}
	return ids
}

// Dialed returns the addresses to dial the external peers at, each ending in
// the peer's /p2p/<peer-id>.
func (e *External) Dialed() []string {
	var out []string
	for _, p := range e.Peers {
		id := canonicalOr(p.PeerID)
		for _, addr := range p.Addresses {
			var v validator // validate checked the address
			if a := v.rosterAddr("", addr, id); !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// Dialed returns every address the node dials a peer at: mesh.bootstrap and
// those of the external peers.
func (c *Config) Dialed() []string { return slices.Concat(c.Mesh.Bootstrap, c.External.Dialed()) }

// Listens returns every address the node listens on for peers.
func (c *Config) Listens() []string { return slices.Concat(c.Mesh.Listen, c.External.Listen) }

// external checks the section external against the mesh of c.
func (v *validator) external(c *Config) {
	e := &c.External
	for i, addr := range e.Listen {
		path := fmt.Sprintf("external.listen[%d]", i)
		v.listenAddr(path, addr)
		if slices.Contains(c.Mesh.Listen, addr) {
			v.addf(path, "%q is in mesh.listen too; the external peers need an address of their own, such as another port", addr)
		}
	}
	if len(e.Peers) > 0 && !e.Enabled() {
		v.addf("external.listen", "must name an address, such as /ip4/0.0.0.0/tcp/4002, when external.peers lists peers")
	}
	// In an open mesh anybody may take part, an external peer's other node
	// among them, and would get everything.
	if e.Enabled() && c.Mesh.Membership != MembershipClosed {
		v.addf("mesh.membership", "must be closed when external.listen is set: an open mesh lets anybody in, and with them out what external.export holds back")
	}
	v.oneOf("external.export", string(e.Export), string(ExportNone), string(ExportOptedIn), string(ExportAll))
	first := make(map[string]int, len(e.Peers))
	for i, p := range e.Peers {
		prefix := fmt.Sprintf("external.peers[%d]", i)
		v.nonEmpty(prefix+".name", p.Name)
		v.weight(prefix+".weight", p.Weight)
		v.group(prefix+".group", p.Group)
		if !v.peerID(prefix+".peer_id", p.PeerID) {
			continue
		}
		id := canonicalOr(p.PeerID)
		if j, dup := first[id]; dup {
			v.addf(prefix+".peer_id", "duplicate peer %s (already listed as external.peers[%d])", p.PeerID, j)
		} else {
			first[id] = i
		}
		for j, addr := range p.Addresses {
			v.rosterAddr(fmt.Sprintf("%s.addresses[%d]", prefix, j), addr, id)
		}
	}
	for i, addr := range c.Mesh.Bootstrap {
		if j, ok := first[peerOfAddr(addr)]; ok {
			v.addf(fmt.Sprintf("mesh.bootstrap[%d]", i), "names external.peers[%d]; a peer is either in the mesh or external", j)
		}
	}
}

// externalPublisher checks the entry at prefix, which has external: true,
// against the mesh of c.
func (v *validator) externalPublisher(prefix string, c *Config, id string, export bool) {
	if c.Mesh.Membership != MembershipClosed {
		v.addf(prefix+".external", "needs mesh.membership: closed: an open mesh lets anybody in, that peer's operator under another peer ID, too")
	}
	if export {
		v.addf(prefix+".export", "must not be set with external: true: only publishers of the mesh are exported")
	}
	for i, addr := range c.Mesh.Bootstrap {
		if peerOfAddr(addr) == canonicalOr(id) {
			v.addf(prefix+".external", "contradicts mesh.bootstrap[%d], which names the same peer; a peer is either in the mesh or external", i)
		}
	}
}

// peerOfAddr returns the peer ID addr ends in, or "".
func peerOfAddr(addr string) string {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		return ""
	}
	if _, last := ma.SplitLast(m); last != nil && last.Code() == ma.P_P2P {
		return last.Value()
	}
	return ""
}
