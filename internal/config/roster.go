package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	ma "github.com/multiformats/go-multiaddr"
)

// rosterFilesKey is the key that names the roster files.
const rosterFilesKey = "roster.files"

// maxRosterProblems bounds the mistakes reported per roster file: one
// mistake of the program that writes it repeats on every entry.
const maxRosterProblems = 20

// documentEnd is YAML's end-of-document marker. A roster file and a provider
// set must end with it: a file cut off after a complete entry is valid YAML,
// and would otherwise remove every entry behind the cut (ADR 0038).
const documentEnd = "..."

// Roster names the files that list the node's peers (ADR 0038).
type Roster struct {
	// Files are absolute paths; they are read at start and on every reload
	// (SIGHUP).
	Files []string `yaml:"files"`
}

// RosterPeer is an entry of a roster file: a peer the node admits to a
// closed mesh and whose verdicts it trusts with Weight.
type RosterPeer struct {
	PeerID string  `yaml:"peer_id,required"`
	Name   string  `yaml:"name,required"`
	Weight float64 `yaml:"weight,required"`
	// Group is Publisher.Group.
	Group string `yaml:"group,omitempty"`
	// Export is Publisher.Export.
	Export bool `yaml:"export,omitempty"`
	// External is Publisher.External.
	External bool `yaml:"external,omitempty"`
	// Addresses are where the node dials the peer, as transport multiaddrs
	// with or without the peer's own /p2p/<peer-id>; without any, the peer
	// connects to this node.
	Addresses []string `yaml:"addresses"`
}

// rosterDoc is the content of a roster file.
type rosterDoc struct {
	Peers []RosterPeer `yaml:"peers,required"`
}

// rosterFile is a roster file as it was read, with canonical peer IDs and
// with addresses that end in them.
type rosterFile struct {
	path  string
	peers []RosterPeer
}

// RosterLoad counts the peers read from a roster file.
type RosterLoad struct {
	Path  string
	Peers int
}

// Rosters returns the roster files that were read, in the order of
// roster.files.
func (f *File) Rosters() []RosterLoad {
	if f == nil {
		return nil
	}
	out := make([]RosterLoad, len(f.rosters))
	for i, r := range f.rosters {
		out[i] = RosterLoad{Path: r.path, Peers: len(r.peers)}
	}
	return out
}

// RosterError is a roster file that cannot be read.
type RosterError struct {
	Path string
	Err  error
}

func (e *RosterError) Error() string { return fmt.Sprintf("read roster file: %v", e.Err) }

// Unwrap returns why the file cannot be read.
func (e *RosterError) Unwrap() error { return e.Err }

// Effective returns the configuration the node runs with: that of the file
// with the peers of its roster files added to trust.publishers and their
// addresses to mesh.bootstrap. The file itself wins: the name and weight of
// a peer that trust.publishers lists are those given there, and so is its
// group if it gives one, else the roster's still applies: servers of one
// group must not count apart because one of them got its own weight. A
// roster never removes an address of mesh.bootstrap. A publisher that both
// list is exported only if both say so, and is external if either does; an
// external one is never dialed. The external peers are added to
// trust.publishers in the same way, with the addresses to dial them left in
// External (ADR 0056). The result shares nothing that a later reload
// changes; it is f.Config itself without roster entries and external peers.
func (f *File) Effective() *Config {
	n := 0
	for _, r := range f.rosters {
		n += len(r.peers)
	}
	if n == 0 && len(f.Config.External.Peers) == 0 {
		return f.Config
	}
	cfg := *f.Config
	cfg.Trust.Publishers = slices.Grow(slices.Clone(cfg.Trust.Publishers), n+len(cfg.External.Peers))
	cfg.Mesh.Bootstrap = slices.Clone(cfg.Mesh.Bootstrap)
	index := make(map[string]int, len(cfg.Trust.Publishers)) // of the file's own entries
	for i, p := range f.Config.Trust.Publishers {
		index[canonicalOr(p.PeerID)] = i
	}
	inRoster := map[string]bool{}
	dialed := make(map[string]bool, len(cfg.Mesh.Bootstrap))
	for _, addr := range cfg.Mesh.Bootstrap {
		dialed[addr] = true
	}
	for _, r := range f.rosters {
		for _, p := range r.peers {
			if i, listed := index[p.PeerID]; !listed {
				cfg.Trust.Publishers = append(cfg.Trust.Publishers, Publisher{PeerID: p.PeerID, Name: p.Name, Weight: p.Weight, Group: p.Group, Export: p.Export, External: p.External})
				inRoster[p.PeerID] = true
			} else {
				if cfg.Trust.Publishers[i].Group == "" {
					cfg.Trust.Publishers[i].Group = p.Group
				}
				cfg.Trust.Publishers[i].Export = cfg.Trust.Publishers[i].Export && p.Export
				if cfg.Trust.Publishers[i].External = cfg.Trust.Publishers[i].External || p.External; cfg.Trust.Publishers[i].External {
					continue
				}
			}
			for _, addr := range p.Addresses {
				if !dialed[addr] {
					dialed[addr] = true
					cfg.Mesh.Bootstrap = append(cfg.Mesh.Bootstrap, addr)
				}
			}
		}
	}
	for _, p := range cfg.External.Peers {
		id := canonicalOr(p.PeerID)
		if i, listed := index[id]; listed {
			cfg.Trust.Publishers[i].PeerID = id
		} else if !inRoster[id] {
			cfg.Trust.Publishers = append(cfg.Trust.Publishers, Publisher{PeerID: id, Name: p.Name, Weight: p.Weight, Group: p.Group})
		}
	}
	return &cfg
}

// Overruled counts the roster entries whose name, weight, group, export or
// external the configuration file changes in trust.publishers.
func (f *File) Overruled() int {
	own, n := f.ownPublishers(), 0
	for _, r := range f.rosters {
		for _, p := range r.peers {
			if o, ok := own[p.PeerID]; ok && (o.Name != p.Name || o.Weight != p.Weight || (o.Group != "" && o.Group != p.Group) || o.Export != p.Export || (o.External && !p.External)) {
				n++
			}
		}
	}
	return n
}

// ownPublishers returns trust.publishers of the file by canonical peer ID.
func (f *File) ownPublishers() map[string]Publisher {
	own := make(map[string]Publisher, len(f.Config.Trust.Publishers))
	for _, p := range f.Config.Trust.Publishers {
		own[canonicalOr(p.PeerID)] = p
	}
	return own
}

// canonicalOr returns id in its canonical form, or id itself if it is no
// peer ID.
func canonicalOr(id string) string {
	if c, err := canonicalPeerID(id); err == nil {
		return c
	}
	return id
}

// readRosters reads the roster files at paths. They are accepted or
// rejected together: a peer may be listed only once in all of them. A file
// that cannot be read is a *RosterError if there is no other problem. cfg is
// the configuration that names them.
func readRosters(cfg *Config, paths []string) ([]rosterFile, error) {
	var files []rosterFile
	var all problems
	var unreadable *RosterError
	listed := map[string]string{} // canonical peer ID to where it is listed
	for _, path := range paths {
		data, err := os.ReadFile(path) // #nosec G304 G703 -- the operator names the roster files.
		if err != nil {
			unreadable = &RosterError{Path: path, Err: err}
			all = append(all, ProblemsOf(unreadable)...)
			continue
		}
		peers, ps := parseRoster(cfg, data, path, listed)
		all = append(all, limitProblems(ps, path)...)
		files = append(files, rosterFile{path: path, peers: peers})
	}
	if unreadable != nil && len(all) == 1 {
		return nil, unreadable
	}
	if err := all.err(); err != nil {
		return nil, err
	}
	return files, nil
}

// parseRoster decodes and checks the roster file read from path, adding
// its peers to listed.
func parseRoster(cfg *Config, data []byte, path string, listed map[string]string) ([]RosterPeer, problems) {
	if !documentComplete(data) {
		return nil, incompleteDocument()
	}
	var doc rosterDoc
	lines, ps, err := decode(data, &doc)
	var invalid *Error
	switch {
	case errors.As(err, &invalid):
		return nil, invalid.Problems
	case err != nil:
		return nil, problems{{Path: "(document)", Message: err.Error()}}
	}
	if _, ok := lines["peers"]; !ok && len(ps) == 0 {
		return nil, problems{{Path: "peers", Message: "required key is missing"}}
	}
	v := &validator{lines: lines, problems: ps, reported: make(map[string]bool, len(ps))}
	for _, p := range ps {
		v.reported[p.Path] = true
	}
	for i := range doc.Peers {
		v.rosterPeer(fmt.Sprintf("peers[%d]", i), &doc.Peers[i], path, listed)
		if p := &doc.Peers[i]; p.External {
			v.externalPublisher(fmt.Sprintf("peers[%d]", i), cfg, p.PeerID, p.Export)
			if len(p.Addresses) > 0 {
				v.addf(fmt.Sprintf("peers[%d].addresses", i), "must be empty with external: true: the node never connects to that peer")
			}
		}
	}
	return doc.Peers, v.problems
}

// incompleteDocument is the mistake of a file that does not end with
// documentEnd.
func incompleteDocument() problems {
	return problems{{Path: "(document)", Message: `the file does not end with a line "` + documentEnd +
		`", so it may be cut off; whoever writes the file must end it with that line`}}
}

// documentComplete reports whether the last line of data that is neither
// blank nor a comment is documentEnd.
func documentComplete(data []byte) bool {
	lines := strings.Split(string(data), "\n")
	for _, line := range slices.Backward(lines) {
		if line = strings.TrimRight(line, " \t\r"); line != "" && !strings.HasPrefix(line, "#") {
			return line == documentEnd
		}
	}
	return false
}

// rosterPeer checks the entry p at prefix of the roster file path, and
// writes its peer ID and addresses in their canonical form.
func (v *validator) rosterPeer(prefix string, p *RosterPeer, path string, listed map[string]string) {
	v.nonEmpty(prefix+".name", p.Name)
	v.weight(prefix+".weight", p.Weight)
	v.group(prefix+".group", p.Group)
	if !v.peerID(prefix+".peer_id", p.PeerID) {
		return
	}
	p.PeerID, _ = canonicalPeerID(p.PeerID) // peerID checked it
	if first, dup := listed[p.PeerID]; dup {
		v.addf(prefix+".peer_id", "duplicate peer %s (already listed as %s)", p.PeerID, first)
	} else {
		listed[p.PeerID] = prefix + " of " + path
	}
	for i, addr := range p.Addresses {
		p.Addresses[i] = v.rosterAddr(fmt.Sprintf("%s.addresses[%d]", prefix, i), addr, p.PeerID)
	}
}

// rosterAddr checks an address of the peer id and returns it with
// /p2p/<id> at its end.
func (v *validator) rosterAddr(path, addr, id string) string {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		v.addf(path, "invalid multiaddr: %v", err)
		return addr
	}
	transport, last := ma.SplitLast(m)
	if last == nil || last.Code() != ma.P_P2P {
		transport = m
	} else if last.Value() != id {
		v.addf(path, "address %q ends in another peer's ID than the entry's peer_id", addr)
		return addr
	}
	if _, err := transport.ValueForProtocol(ma.P_P2P); len(transport) == 0 || err == nil {
		v.addf(path, "address %q must be a transport address, optionally ending in the entry's own /p2p/<peer-id>", addr)
		return addr
	}
	return transport.String() + "/p2p/" + id
}

// canonicalPeerID returns id as events and connections write it.
func canonicalPeerID(id string) (string, error) {
	c, err := ma.NewComponent("p2p", id)
	if err != nil {
		return "", err
	}
	return c.Value(), nil
}

// limitProblems keeps the first maxRosterProblems of ps, says how many
// more there are, and names the file they are in.
func limitProblems(ps problems, path string) problems {
	if more := len(ps) - maxRosterProblems; more > 0 {
		ps = append(slices.Clip(ps[:maxRosterProblems]), Problem{Path: "(document)", Message: fmt.Sprintf("%d more problems", more)})
	}
	for i := range ps {
		ps[i].File = path
	}
	return ps
}
