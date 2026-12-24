package setup

import (
	"slices"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
)

// asked are the settings the answers hold; From keeps every other one.
var asked = []string{"node.state_dir", "node.mode", "mesh.bootstrap", "trust.publishers", "allowlist.cidrs",
	"enforce.backend", "enforce.nftables.forward", "audit.path"}

// From returns the answers that write the configuration of file again: its
// values for what the assistant asks about, and every other setting that
// differs from its default in Kept.
func From(file *config.File) Answers {
	cfg := file.Config
	a := Answers{StateDir: cfg.Node.StateDir, AuditLog: cfg.Audit.Path, Mode: cfg.Node.Mode,
		Forward: cfg.Enforce.NFTables.Forward, Peers: peersOf(cfg)}
	// A default that observe mode does not use is nobody's choice: kept, it
	// would leave the node blocking nothing once it is switched to enforce.
	if cfg.Node.Mode == config.ModeEnforce || file.Sets("enforce.backend") {
		a.Backend = cfg.Enforce.Backend
	}
	for _, s := range cfg.Allowlist.CIDRs {
		if p, err := ParseAllow(s); err == nil { // it is valid: the file was loaded
			a.AddAllow(p)
		}
	}
	defaults := config.Default()
	for _, key := range config.Changed(&defaults, cfg) {
		if !slices.Contains(asked, key) {
			a.Kept = append(a.Kept, Kept{Key: key, YAML: cfg.YAML(key)})
		}
	}
	// A file that cannot be read now protects nothing for certain.
	a.covered, _ = sovereignty.ReadFiles(cfg.Allowlist.Files)
	a.covered = append(a.covered, peerEntries(file.Effective().Dialed())...)
	return a
}

// peersOf returns the peers of cfg: those it connects to, then those it only
// trusts.
func peersOf(cfg *config.Config) []Peer {
	var peers []Peer
	find := func(id string) *Peer {
		if i := slices.IndexFunc(peers, func(p Peer) bool { return p.PeerID == id }); i >= 0 {
			return &peers[i]
		}
		return nil
	}
	for _, addr := range cfg.Mesh.Bootstrap {
		p, err := ParsePeerAddress(addr)
		if err != nil {
			continue // it is valid: the file was loaded
		}
		if known := find(p.PeerID); known != nil {
			known.More = append(known.More, addr)
			continue
		}
		p.Address, p.Untrusted = addr, true
		peers = append(peers, p)
	}
	for _, pub := range cfg.Trust.Publishers {
		p := find(pub.PeerID)
		if p == nil {
			peers = append(peers, Peer{PeerID: pub.PeerID})
			p = &peers[len(peers)-1]
		}
		p.Name, p.Weight, p.Group, p.Export, p.External, p.Untrusted = pub.Name, pub.Weight, pub.Group, pub.Export, pub.External, false
	}
	return peers
}

// Losses names what replacing the configuration old with next takes away or
// changes, one setting per line; what next only adds is left out.
func Losses(old, next *config.Config) []string {
	var out []string
	for _, key := range config.Changed(old, next) {
		was, _ := old.Value(key)
		is, _ := next.Value(key)
		if !was.List {
			out = append(out, key+": "+was.Text+" becomes "+is.Text)
			continue
		}
		for _, item := range was.Items {
			if !slices.ContainsFunc(is.Items, func(other string) bool { return sameItem(key, item, other) }) {
				out = append(out, key+": without "+item)
			}
		}
	}
	return out
}

// sameItem reports whether a and b are the same entry of the list key; a
// network counts as the same however it is written, such as 2001:DB8::/32.
func sameItem(key, a, b string) bool {
	if key != "allowlist.cidrs" {
		return a == b
	}
	pa, errA := ParseAllow(a)
	pb, errB := ParseAllow(b)
	return errA == nil && errB == nil && pa == pb
}
