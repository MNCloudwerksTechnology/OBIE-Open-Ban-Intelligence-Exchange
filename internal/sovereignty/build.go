package sovereignty

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// ResolveTimeout bounds resolving a DNS name for the allow-list.
const ResolveTimeout = 5 * time.Second

// maxFileLine bounds a line of an allow-list file.
const maxFileLine = 4096

// Env is how Build learns about the host. Nil fields use the real host.
type Env struct {
	// InterfaceAddrs lists the addresses of the host's network interfaces.
	InterfaceAddrs func() ([]netip.Addr, error)
	// LookupIP resolves host to addresses of network "ip", "ip4" or "ip6".
	LookupIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	// OmitDocumentationRanges leaves the documentation ranges out of the
	// built-in entries, so that multi-node tests can block documentation
	// addresses. Production nodes never set it.
	OmitDocumentationRanges bool
	// Named remembers the last known addresses of allowlist.hosts and
	// allowlist.sets from one Build or Refresh to the next; nil remembers
	// nothing.
	Named *Named
}

func (e Env) withDefaults() Env {
	if e.InterfaceAddrs == nil {
		e.InterfaceAddrs = interfaceAddrs
	}
	if e.LookupIP == nil {
		e.LookupIP = net.DefaultResolver.LookupNetIP
	}
	if e.Named == nil {
		e.Named = NewNamed("", slog.New(slog.DiscardHandler))
	}
	return e
}

func interfaceAddrs() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if addr, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, addr.Unmap())
			}
		}
	}
	return out, nil
}

// Build returns the effective allow-list of cfg: the built-in ranges,
// allowlist.cidrs, the node's own addresses (every interface address and
// those in mesh.listen), the IPs of the mesh.bootstrap peers — which include
// those with an address in a roster file — the entries of allowlist.files,
// and those of allowlist.hosts and allowlist.sets. An allow-list file that
// cannot be read or holds an invalid line is an error; a host name that does
// not resolve and a provider set that cannot be used keep what env.Named
// knows of them. Interface addresses
// and bootstrap names that cannot be determined are logged, skipped and
// kept as the allow-list's Warnings.
func Build(ctx context.Context, cfg *config.Config, env Env, log *slog.Logger) (*Allowlist, error) {
	var learned Learned
	host := env.withDefaults() // Named keeps its own record
	env = learned.recording(host)
	entries := Builtin()
	if env.OmitDocumentationRanges {
		entries = slices.Clone(builtin)
	}
	for _, s := range cfg.Allowlist.CIDRs {
		p, err := ParseEntry(s)
		if err != nil {
			return nil, fmt.Errorf("allowlist.cidrs: %w", err)
		}
		entries = append(entries, Entry{Prefix: p, Source: SourceConfig})
	}
	var files []FileLoad
	for _, path := range cfg.Allowlist.Files {
		fileEntries, load, err := readFile(path)
		if err != nil {
			return nil, err
		}
		entries = append(entries, fileEntries...)
		files = append(files, load)
	}
	self, selfWarnings := selfEntries(cfg.Mesh.Listen, env, log)
	bootstrap, bootstrapWarnings := bootstrapEntries(ctx, cfg.Mesh.Bootstrap, env, log)
	found := env.Named.load(ctx, cfg.Allowlist, host)
	a := NewAllowlist(slices.Concat(entries, self, bootstrap, found.entries)...)
	a.files, a.warnings, a.learned = files, slices.Concat(selfWarnings, bootstrapWarnings, found.warnings), learned
	a.hosts, a.sets = found.hosts, found.sets
	return a, nil
}

// ReadFiles reads the allow-list files at paths: one IP address or CIDR
// range per line, blank lines and "#" comments ignored.
func ReadFiles(paths []string) ([]Entry, error) {
	var out []Entry
	for _, path := range paths {
		entries, _, err := readFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	return out, nil
}

// readFile reads the allow-list file at path; a line it rejects is an
// error.
func readFile(path string) ([]Entry, FileLoad, error) {
	entries, check := scanFile(path)
	if err := check.LoadErr(path); err != nil {
		return nil, FileLoad{}, err
	}
	return entries, FileLoad{Path: path, Entries: len(entries), Digest: check.Digest}, nil
}

// MaxRejected bounds the rejected lines a FileCheck lists.
const MaxRejected = 20

// FileCheck is what an allow-list file holds now (ADR 0024).
type FileCheck struct {
	// Entries counts the entries it would load; Digest is the SHA-256 of
	// its content.
	Entries int
	Digest  [sha256.Size]byte
	// Rejected are the first MaxRejected lines the allow-list rejects;
	// RejectedLines counts them all. A file with any cannot be loaded.
	Rejected      []RejectedLine
	RejectedLines int
	// Err says why the file could not be read; the other fields are then
	// unset.
	Err error
}

// RejectedLine is a line of an allow-list file that holds no valid entry.
type RejectedLine struct {
	// Line is its number, from 1; Text its entry, without the comment.
	Line int
	Text string
	Err  error
}

// LoadErr is the error loading the checked file at path fails with: why it
// cannot be read, or its first rejected line. Nil if it loads.
func (c *FileCheck) LoadErr(path string) error {
	switch {
	case c.Err != nil:
		return c.Err
	case len(c.Rejected) > 0:
		r := c.Rejected[0]
		return fmt.Errorf("allow-list file %s:%d: %w", path, r.Line, r.Err)
	}
	return nil
}

// CheckFile reads the allow-list file at path without loading it, and
// reports every line it rejects rather than only the first.
func CheckFile(path string) FileCheck {
	_, check := scanFile(path)
	return check
}

// FileProblems returns why the allow-list files at paths cannot be loaded:
// of each file the first MaxRejected lines it rejects and how many more
// there are, or why it cannot be read.
func FileProblems(paths []string) []config.Problem {
	var out []config.Problem
	for _, path := range paths {
		check := CheckFile(path)
		if check.Err != nil {
			out = append(out, config.Problem{File: path, Message: check.Err.Error()})
			continue
		}
		for _, l := range check.Rejected {
			out = append(out, config.Problem{File: path, Line: l.Line, Message: l.Err.Error()})
		}
		if more := check.RejectedLines - len(check.Rejected); more > 0 {
			out = append(out, config.Problem{File: path, Message: fmt.Sprintf("%d more lines with a problem", more)})
		}
	}
	return out
}

// AddFileProblems returns err, which reading the configuration file failed
// with, together with the problems of the allow-list files it names. file is
// what could be decoded of it, nil if nothing. A path that is not absolute
// is not looked at: err names it already.
func AddFileProblems(err error, file *config.File) error {
	if file == nil {
		return err
	}
	paths := slices.DeleteFunc(slices.Clone(file.Config.Allowlist.Files), func(p string) bool { return !filepath.IsAbs(p) })
	more := FileProblems(paths)
	if len(more) == 0 {
		return err
	}
	return &config.Error{Problems: append(config.ProblemsOf(err), more...)}
}

// scanFile reads the allow-list file at path: one IP address or CIDR range
// per line, blank lines and "#" comments ignored.
func scanFile(path string) ([]Entry, FileCheck) {
	f, err := os.Open(path) // #nosec G304 -- the operator configures the allow-list files.
	if err != nil {
		return nil, FileCheck{Err: fmt.Errorf("allow-list file: %w", err)}
	}
	defer func() { _ = f.Close() }()
	digest := sha256.New()
	entries, check := parseFile(io.TeeReader(f, digest), path)
	if check.Err == nil {
		copy(check.Digest[:], digest.Sum(nil))
	}
	return entries, check
}

// parseFile parses the allow-list file at path from r.
func parseFile(r io.Reader, path string) ([]Entry, FileCheck) {
	var out []Entry
	var check FileCheck
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256), maxFileLine)
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		p, err := ParseEntry(line)
		if err != nil {
			if check.RejectedLines++; len(check.Rejected) < MaxRejected {
				check.Rejected = append(check.Rejected, RejectedLine{Line: n, Text: line, Err: err})
			}
			continue
		}
		out = append(out, Entry{Prefix: p, Source: SourceFile, Label: fmt.Sprintf("%s:%d", path, n)})
	}
	if err := sc.Err(); err != nil {
		return nil, FileCheck{Err: fmt.Errorf("allow-list file %s: %w", path, err)}
	}
	check.Entries = len(out)
	return out, check
}

// selfEntries returns the node's own addresses: those of its listen
// multiaddrs and every interface address, whatever the node listens on, and
// a warning if the interface addresses could not be listed.
func selfEntries(listen []string, env Env, log *slog.Logger) ([]Entry, []Warning) {
	var out []Entry
	for _, s := range listen {
		for _, addr := range multiaddrIPs(s) {
			if !addr.IsUnspecified() {
				out = append(out, hostEntry(addr, SourceSelf, s))
			}
		}
	}
	ifaces, err := env.InterfaceAddrs()
	if err != nil {
		log.Warn("cannot list the interface addresses for the allow-list; list public addresses in allowlist.cidrs", "error", err)
		return out, []Warning{{Source: SourceSelf, Err: err}}
	}
	for _, a := range ifaces {
		if !slices.ContainsFunc(out, func(e Entry) bool { return e.Prefix.Addr() == a }) {
			out = append(out, hostEntry(a, SourceSelf, "interface address"))
		}
	}
	return out, nil
}

// maxLookups bounds the DNS names resolved at once.
const maxLookups = 64

// lookupAnswer is what a name resolved to, or why it did not.
type lookupAnswer struct {
	addrs []netip.Addr
	err   error
}

// lookupAll resolves names, each a lookup network and a host name, at the
// same time, so that many of them do not hold up a reload.
func lookupAll(ctx context.Context, env Env, names [][2]string) map[[2]string]*lookupAnswer {
	answers := make(map[[2]string]*lookupAnswer, len(names))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxLookups)
	for _, name := range names {
		if answers[name] != nil {
			continue
		}
		l := &lookupAnswer{}
		answers[name] = l
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			rctx, cancel := context.WithTimeout(ctx, ResolveTimeout)
			defer cancel()
			l.addrs, l.err = env.LookupIP(rctx, name[0], name[1])
		})
	}
	wg.Wait()
	return answers
}

// bootstrapEntries returns the IPs of the bootstrap peers, resolving DNS
// names, and a warning for every name that did not resolve.
func bootstrapEntries(ctx context.Context, bootstrap []string, env Env, log *slog.Logger) ([]Entry, []Warning) {
	var names [][2]string
	for _, s := range bootstrap {
		if network, host, ok := multiaddrDNS(s); ok {
			names = append(names, [2]string{network, host})
		}
	}
	lookups := lookupAll(ctx, env, names)

	var out []Entry
	var warnings []Warning
	for _, s := range bootstrap {
		for _, addr := range multiaddrIPs(s) {
			out = append(out, hostEntry(addr, SourceBootstrap, s))
		}
		network, host, ok := multiaddrDNS(s)
		if !ok {
			continue
		}
		l := lookups[[2]string{network, host}]
		if l.err != nil {
			log.Warn("cannot resolve a bootstrap peer for the allow-list; it stays unprotected until the next reload", "address", s, "error", l.err)
			warnings = append(warnings, Warning{Source: SourceBootstrap, Subject: s, Err: l.err})
			continue
		}
		for _, a := range l.addrs {
			out = append(out, hostEntry(a.Unmap(), SourceBootstrap, s))
		}
	}
	return out, warnings
}

func hostEntry(addr netip.Addr, src Source, label string) Entry {
	return Entry{Prefix: netip.PrefixFrom(addr, addr.BitLen()), Source: src, Label: label}
}

// multiaddrIPs returns the /ip4 and /ip6 addresses of the multiaddr s;
// none if it does not parse (config validation reports that).
func multiaddrIPs(s string) []netip.Addr {
	m, err := ma.NewMultiaddr(s)
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, c := range m {
		if c.Code() != ma.P_IP4 && c.Code() != ma.P_IP6 {
			continue
		}
		if addr, ok := netip.AddrFromSlice(c.RawValue()); ok {
			out = append(out, addr.Unmap())
		}
	}
	return out
}

// multiaddrDNS returns the lookup network and host name of a /dns, /dns4 or
// /dns6 multiaddr.
func multiaddrDNS(s string) (network, host string, ok bool) {
	m, err := ma.NewMultiaddr(s)
	if err != nil {
		return "", "", false
	}
	for _, c := range m {
		switch c.Code() {
		case ma.P_DNS:
			return "ip", c.Value(), true
		case ma.P_DNS4:
			return "ip4", c.Value(), true
		case ma.P_DNS6:
			return "ip6", c.Value(), true
		}
	}
	return "", "", false
}
