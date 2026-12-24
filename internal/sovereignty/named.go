package sovereignty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// NamedFile is the file in node.state_dir that keeps the last known
// addresses of allowlist.hosts and the last good content of allowlist.sets
// (ADR 0046).
const NamedFile = "allowlist.json"

// HostGrace is how long an address stays protected after its host name last
// resolved to it: names of large services give a different part of their
// addresses each time.
const HostGrace = time.Hour

// maxHostAddrs bounds the addresses kept for a host name.
const maxHostAddrs = 256

var errNoAddress = errors.New("the name has no address")

// SetInfo names the provider set an entry comes from; the zero value is an
// entry of another source.
type SetInfo struct {
	// Name and Source are the provider and where its list was taken from.
	Name, Source string
	// UpdatedAt is when the list was current; MaxAge how long it counts as
	// such.
	UpdatedAt time.Time
	MaxAge    time.Duration
}

// maxAhead is how far in the future a set may be dated, for clocks and time
// zones that differ.
const maxAhead = 24 * time.Hour

// Stale reports whether the list is older at now than it may be, or dated
// in the future, so that its age says nothing.
func (s SetInfo) Stale(now time.Time) bool {
	return now.Sub(s.UpdatedAt) > s.MaxAge || s.UpdatedAt.Sub(now) > maxAhead
}

// HostStatus is the state of an entry of allowlist.hosts.
type HostStatus struct {
	Name, Host string
	// Addrs are the protected addresses, ordered.
	Addrs []netip.Addr
	// ResolvedAt is when the name last resolved; zero for never.
	ResolvedAt time.Time
	// Err is why it does not resolve now, nil if it does. Addrs are then
	// the last known ones.
	Err error
}

// SetStatus is the state of a file of allowlist.sets.
type SetStatus struct {
	Path string
	// SetInfo and Entries, the number of networks, describe the content
	// last read successfully; zero if there never was one.
	SetInfo
	Entries int
	// Err is why the file cannot be used now, nil if it can. The networks
	// last read then stay protected.
	Err error
}

// Named resolves allowlist.hosts and the names of the bootstrap peers and
// reads allowlist.sets, and remembers
// what it last found, so that neither a failed lookup nor a missing or
// damaged file ends a protection. A Named is safe for concurrent use.
type Named struct {
	// path is where the state is kept; empty for nowhere.
	path string
	now  func() time.Time
	log  *slog.Logger

	mu    sync.Mutex
	hosts map[string]*hostState
	sets  map[string]*setState
	// peers holds the bootstrap peers' names by nameKey. LearnedFile keeps
	// their addresses.
	peers map[string]*peerState
	// kept is what the file at path says, without its times; saveFailed is
	// set while it cannot be written.
	kept       string
	saveFailed bool
}

// hostState is what is known about a host name.
type hostState struct {
	// Seen is when the name last resolved to each address.
	Seen map[netip.Addr]time.Time `json:"addresses"`
	// ResolvedAt is when it last resolved.
	ResolvedAt time.Time `json:"resolved_at"`
	err        error
	warned     bool
}

// setState is what is known about a provider set.
type setState struct {
	Name      string         `json:"name"`
	Source    string         `json:"source"`
	UpdatedAt time.Time      `json:"updated_at"`
	MaxAge    time.Duration  `json:"max_age_ns"`
	Prefixes  []netip.Prefix `json:"cidrs"`
	err       error
	// warned is the state last logged.
	warned string
}

// namedState is the content of NamedFile.
type namedState struct {
	Hosts map[string]*hostState `json:"hosts"`
	Sets  map[string]*setState  `json:"sets"`
}

// NewNamed returns a Named that starts with what an earlier one saved in
// stateDir; with an empty stateDir it starts empty and saves nothing. A
// damaged file is logged and ignored.
func NewNamed(stateDir string, log *slog.Logger) *Named { return newNamed(stateDir, time.Now, log) }

func newNamed(stateDir string, now func() time.Time, log *slog.Logger) *Named {
	n := &Named{now: now, log: log, hosts: map[string]*hostState{}, sets: map[string]*setState{}, peers: map[string]*peerState{}}
	if stateDir == "" {
		return n
	}
	if l, err := LoadLearned(stateDir); err == nil { // else nothing is known
		for name, addrs := range l.Names {
			n.peers[name] = &peerState{addrs: addrs}
		}
	}
	n.path = filepath.Join(stateDir, NamedFile)
	data, err := os.ReadFile(n.path)
	if errors.Is(err, fs.ErrNotExist) {
		return n
	}
	var s namedState
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		log.Warn("the last known addresses of the allow-list cannot be read; starting without them", "path", n.path, "error", err,
			"next", "nothing to do if every host name resolves and every provider set can be read; the node writes the file anew")
		return n
	}
	started := n.now().UTC()
	for host, h := range s.Hosts {
		if h != nil && len(h.Seen) > 0 {
			// The file says when an address was found, not when it was last
			// seen again: its hour starts anew, or the first answer of a
			// name that rotates its addresses would end all the others.
			for addr := range h.Seen {
				h.Seen[addr] = started
			}
			n.hosts[host] = h
		}
	}
	for path, set := range s.Sets {
		if set != nil && !slices.ContainsFunc(set.Prefixes, func(p netip.Prefix) bool { return !p.IsValid() }) {
			n.sets[path] = set
		}
	}
	n.kept = n.content()
	return n
}

// content is what the file at path should say, without the times of the
// lookups: they alone are not worth a write to the disk.
func (n *Named) content() string {
	hosts := make(map[string][]netip.Addr, len(n.hosts))
	for host, s := range n.hosts {
		hosts[host] = s.addrs()
	}
	data, _ := json.Marshal([]any{hosts, n.sets}) // plain data always encodes
	return string(data)
}

// named is what load found.
type named struct {
	entries  []Entry
	warnings []Warning
	hosts    []HostStatus
	sets     []SetStatus
}

// load resolves the hosts and reads the sets of cfg.
func (n *Named) load(ctx context.Context, cfg config.Allowlist, env Env) named {
	var names [][2]string
	for _, h := range cfg.Hosts {
		names = append(names, [2]string{"ip", h.Host})
	}
	answers := lookupAll(ctx, env, names)

	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now().UTC()
	var out named
	for i, h := range cfg.Hosts {
		s := n.resolved(h, answers[names[i]], now)
		st := HostStatus{Name: h.Name, Host: h.Host, Addrs: s.addrs(), ResolvedAt: s.ResolvedAt, Err: s.err}
		for _, a := range st.Addrs {
			out.entries = append(out.entries, hostEntry(a, SourceHost, h.Name+", "+h.Host))
		}
		if len(st.Addrs) == 0 {
			out.warnings = append(out.warnings, Warning{Source: SourceHost, Subject: h.Name + " (" + h.Host + ")", Err: s.err})
		}
		out.hosts = append(out.hosts, st)
	}
	for _, path := range cfg.Sets {
		s := n.read(path, now)
		st := SetStatus{Path: path, Entries: len(s.Prefixes), Err: s.err,
			SetInfo: SetInfo{Name: s.Name, Source: s.Source, UpdatedAt: s.UpdatedAt, MaxAge: s.MaxAge}}
		for _, p := range s.Prefixes {
			out.entries = append(out.entries, Entry{Prefix: p, Source: SourceSet, Label: s.Name, Set: st.SetInfo})
		}
		if st.Entries == 0 {
			out.warnings = append(out.warnings, Warning{Source: SourceSet, Subject: path, Err: s.err})
		}
		out.sets = append(out.sets, st)
	}
	return out
}

// resolved takes in the answer for the host h.
func (n *Named) resolved(h config.AllowHost, a *lookupAnswer, now time.Time) *hostState {
	s := n.hosts[h.Host]
	if s == nil {
		s = &hostState{Seen: map[netip.Addr]time.Time{}}
		n.hosts[h.Host] = s
	}
	addrs := slices.DeleteFunc(slices.Clone(a.addrs), placeholder)
	if s.err = a.err; s.err == nil && len(addrs) == 0 {
		s.err = errNoAddress
	}
	if s.err != nil {
		if !s.warned {
			s.warned = true
			next := "check the name: getent hosts " + h.Host + "; the node tries again by itself"
			if known := s.addrs(); len(known) > 0 {
				n.log.Warn("cannot resolve a host name of the allow-list; its last known addresses stay protected",
					"name", h.Name, "host", h.Host, "addresses", known, "error", s.err, "next", next)
			} else {
				n.log.Warn("cannot resolve a host name of the allow-list; it is not protected until it resolves",
					"name", h.Name, "host", h.Host, "error", s.err, "next", next)
			}
		}
		return s
	}
	if s.warned {
		s.warned = false
		n.log.Info("a host name of the allow-list resolves again", "name", h.Name, "host", h.Host)
	}
	before := s.addrs()
	s.ResolvedAt = now
	for _, addr := range addrs {
		s.Seen[addr.Unmap().WithZone("")] = now
	}
	for addr, seen := range s.Seen {
		if now.Sub(seen) > HostGrace {
			delete(s.Seen, addr)
		}
	}
	if len(s.Seen) > maxHostAddrs {
		latest := s.addrs()
		slices.SortStableFunc(latest, func(a, b netip.Addr) int { return s.Seen[b].Compare(s.Seen[a]) })
		for _, addr := range latest[maxHostAddrs:] {
			delete(s.Seen, addr)
		}
	}
	if after := s.addrs(); len(before) > 0 && !slices.Equal(before, after) {
		n.log.Info("a host name of the allow-list has other addresses", "name", h.Name, "host", h.Host, "before", before, "protected", after)
	}
	return s
}

// addrs returns the known addresses, ordered.
func (s *hostState) addrs() []netip.Addr {
	out := make([]netip.Addr, 0, len(s.Seen))
	for a := range s.Seen {
		out = append(out, a)
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out
}

// States of a provider set, as logged and counted.
const (
	setOK         = "ok"
	setStale      = "stale"
	setUnreadable = "unreadable"
)

// state says how the set stands at now.
func (s *SetStatus) state(now time.Time) string {
	switch {
	case s.Err != nil:
		return setUnreadable
	case s.Stale(now):
		return setStale
	}
	return setOK
}

// read reads the provider set at path.
func (n *Named) read(path string, now time.Time) *setState {
	s := n.sets[path]
	if s == nil {
		s = &setState{}
		n.sets[path] = s
	}
	set, err := config.ReadProviderSet(path)
	if s.err = err; err == nil {
		s.Name, s.Source, s.UpdatedAt, s.MaxAge = set.Name, set.Source, set.Updated.Time, set.MaxAge.Std()
		s.Prefixes = slices.Clone(set.Prefixes)
	}
	st := SetStatus{Err: s.err, SetInfo: SetInfo{UpdatedAt: s.UpdatedAt, MaxAge: s.MaxAge}}
	state := st.state(now)
	if state == s.warned {
		return s
	}
	before := s.warned
	s.warned = state
	switch state {
	case setUnreadable:
		const next = "put a complete file that the user obie may read in its place; the node reads it again by itself"
		if len(s.Prefixes) > 0 {
			n.log.Warn("cannot use a provider set of the allow-list; the networks last read from it stay protected",
				"path", path, "set", s.Name, "networks", len(s.Prefixes), "error", s.err, "next", next)
		} else {
			n.log.Warn("cannot use a provider set of the allow-list; it protects nothing until it can be read",
				"path", path, "error", s.err, "next", next)
		}
	case setStale:
		n.log.Warn("a provider set of the allow-list is older than it may be; its networks stay protected",
			"path", path, "set", s.Name, "source", s.Source, "updated", s.UpdatedAt.Format(time.RFC3339), "max_age", config.Duration(s.MaxAge),
			"next", "compare the file with its source and write the date of today as updated")
	case setOK:
		if before != "" {
			n.log.Info("a provider set of the allow-list is current again", "path", path, "set", s.Name, "networks", len(s.Prefixes))
		}
	}
	return s
}

// Pending reports whether a host name of cfg does not resolve or a set
// cannot be read, so that it is worth trying again soon.
func (n *Named) Pending(cfg config.Allowlist) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.ContainsFunc(cfg.Hosts, func(h config.AllowHost) bool { s := n.hosts[h.Host]; return s != nil && s.err != nil }) ||
		slices.ContainsFunc(cfg.Sets, func(path string) bool { s := n.sets[path]; return s != nil && s.err != nil })
}

// Save keeps what is known about the hosts and sets of cfg, the running
// configuration, and forgets the others. A failure is logged.
func (n *Named) Save(cfg config.Allowlist) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for host := range n.hosts {
		if !slices.ContainsFunc(cfg.Hosts, func(h config.AllowHost) bool { return h.Host == host }) {
			delete(n.hosts, host)
		}
	}
	for path := range n.sets {
		if !slices.Contains(cfg.Sets, path) {
			delete(n.sets, path)
		}
	}
	content := n.content()
	if n.path == "" || content == n.kept || (n.kept == "" && len(n.hosts)+len(n.sets) == 0) {
		return
	}
	data, err := json.MarshalIndent(namedState{Hosts: n.hosts, Sets: n.sets}, "", " ")
	if err == nil {
		err = replaceFile(n.path, data)
	}
	if err != nil {
		if !n.saveFailed {
			n.log.Warn("cannot save the last known addresses of the allow-list; a restart may not know them", "path", n.path, "error", err,
				"next", "free disk space and let the node write its state directory; it tries again by itself")
		}
		n.saveFailed = true
		return
	}
	n.kept, n.saveFailed = content, false
}

// Refresh returns a with the hosts and sets of cfg, its running
// configuration, resolved and read again, as well as the bootstrap peers
// whose names did not resolve, and the ranges whose entries changed.
// Everything else stays as Build made it.
func Refresh(ctx context.Context, a *Allowlist, cfg config.Allowlist, env Env) (*Allowlist, []netip.Prefix) {
	env = env.withDefaults()
	peers := env.Named.resolvePeersAgain(ctx, a.peers, env, peerStatus.unresolved)
	bootstrap, bootstrapWarnings := bootstrapEntries(peers)
	found := env.Named.load(ctx, cfg, env)
	refreshed := func(s Source) bool { return s == SourceHost || s == SourceSet || s == SourceBootstrap }
	entries := slices.DeleteFunc(a.Entries(), func(e Entry) bool { return refreshed(e.Source) })
	next := NewAllowlist(slices.Concat(entries, bootstrap, found.entries)...)
	next.files = a.Files()
	next.warnings = slices.Concat(slices.DeleteFunc(a.Warnings(), func(w Warning) bool { return refreshed(w.Source) }), bootstrapWarnings, found.warnings)
	next.hosts, next.sets, next.peers = found.hosts, found.sets, peers
	next.learned = Learned{Interfaces: a.learned.Interfaces, Names: peerNames(peers)}
	return next, changedRanges(a, next)
}

// CheckNamed returns an allow-list of the hosts and sets of cfg alone, as
// they resolve and read now, without anything known from earlier.
func CheckNamed(ctx context.Context, cfg config.Allowlist, env Env) *Allowlist {
	env.Named = nil
	a, _ := Refresh(ctx, NewAllowlist(), cfg, env)
	return a
}

// changedRanges returns the ranges of the entries only a or only b holds.
func changedRanges(a, b *Allowlist) []netip.Prefix {
	count := map[Entry]int{}
	for _, e := range a.Entries() {
		count[e]++
	}
	for _, e := range b.Entries() {
		count[e]--
	}
	seen := map[netip.Prefix]bool{}
	var out []netip.Prefix
	for e, n := range count {
		if n != 0 && !seen[e.Prefix] {
			seen[e.Prefix] = true
			out = append(out, e.Prefix)
		}
	}
	return out
}

// Hosts returns the state of each entry of allowlist.hosts.
func (a *Allowlist) Hosts() []HostStatus {
	if a == nil {
		return nil
	}
	return slices.Clone(a.hosts)
}

// Sets returns the state of each file of allowlist.sets.
func (a *Allowlist) Sets() []SetStatus {
	if a == nil {
		return nil
	}
	return slices.Clone(a.sets)
}

// describe says where a set's list comes from and how old it is.
func (s SetInfo) describe() string {
	return fmt.Sprintf("source %s, as of %s", strings.TrimSpace(s.Source), s.UpdatedAt.UTC().Format(time.DateOnly))
}
