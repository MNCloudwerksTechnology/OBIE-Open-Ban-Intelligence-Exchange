package config

import (
	"fmt"
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/logging"
)

// Validate checks every value of c and reports all problems as *Error.
func (c *Config) Validate() error {
	return c.validate(nil, nil)
}

// validator records problems, locating them through the decoded lines. It
// adds nothing for a path that already has a decoding problem.
type validator struct {
	problems problems
	lines    lineMap
	reported map[string]bool
}

func (v *validator) addf(path, format string, args ...any) {
	if !v.reported[path] {
		v.problems.addf(path, v.lines[path], format, args...)
	}
}

// validate checks c after decoding produced lines and decodeProblems, and
// reports those problems together with its own.
func (c *Config) validate(lines lineMap, decodeProblems problems) error {
	v := &validator{lines: lines, problems: decodeProblems, reported: make(map[string]bool, len(decodeProblems))}
	for _, p := range decodeProblems {
		v.reported[p.Path] = true
	}

	v.absPath("node.state_dir", c.Node.StateDir, false)
	v.oneOf("node.mode", string(c.Node.Mode), string(ModeObserve), string(ModeEnforce))
	v.positive("node.shutdown_timeout", c.Node.ShutdownTimeout)
	if l := c.Node.MemoryLimit; l != 0 && l < MinMemoryLimit {
		v.addf("node.memory_limit", "must be none or at least %s, got %s", MinMemoryLimit, l)
	}
	if r := c.Node.Retention; r != 0 && (r < MinRetention || r > MaxRetention) {
		v.addf("node.retention", "must be none or lie between 1h and %s, got %s", MaxRetention, r)
	}

	v.absPath("admin.socket", c.Admin.Socket, false)
	v.nonEmpty("admin.socket_group", c.Admin.SocketGroup)
	if c.Admin.ReadOnlyGroup != "" && c.Admin.ReadOnlyGroup == c.Admin.SocketGroup {
		v.addf("admin.read_only_group", "must differ from admin.socket_group (%s), whose members may change everything", c.Admin.SocketGroup)
	}

	for i, addr := range c.Mesh.Listen {
		v.listenAddr(fmt.Sprintf("mesh.listen[%d]", i), addr)
	}
	for i, addr := range c.Mesh.Bootstrap {
		v.bootstrapAddr(fmt.Sprintf("mesh.bootstrap[%d]", i), addr)
	}
	v.oneOf("mesh.membership", string(c.Mesh.Membership), string(MembershipOpen), string(MembershipClosed))
	v.external(c)
	v.tokenBucket("mesh.rate_limit.publisher", c.Mesh.RateLimit.Publisher)
	v.tokenBucket("mesh.rate_limit.peer", c.Mesh.RateLimit.Peer)
	v.connections(c.Mesh.Connections)
	v.between("mesh.relay_peers", c.Mesh.RelayPeers, DefaultRelayPeers, MaxConnections)
	v.tokenBucket("mesh.send_limit", c.Mesh.SendLimit)
	v.absPath("mesh.trace_path", c.Mesh.TracePath, true)

	if c.Store.MaxIndicators < 1 {
		v.addf("store.max_indicators", "must be at least 1, got %d", c.Store.MaxIndicators)
	}
	if r := c.Store.EndedRetention; r < MinEndedRetention || r > MaxEndedRetention {
		v.addf("store.ended_retention", "must lie between 1h and 365d, got %s", r)
	}

	for i, file := range c.Roster.Files {
		path := fmt.Sprintf("roster.files[%d]", i)
		v.absPath(path, file, false)
		if j := slices.Index(c.Roster.Files, file); j < i {
			v.addf(path, "duplicate roster file %s (already listed as roster.files[%d])", file, j)
		}
	}

	v.publishers(c)
	v.weight("trust.default_weight", c.Trust.DefaultWeight)
	v.weight("trust.local_weight", c.Trust.LocalWeight)

	if !(c.Decision.Threshold > 0) || math.IsInf(c.Decision.Threshold, 0) {
		v.addf("decision.threshold", "must be a number greater than 0, got %v", c.Decision.Threshold)
	}
	if c.Decision.Quorum < 1 {
		v.addf("decision.quorum", "must be at least 1, got %d", c.Decision.Quorum)
	}
	maxOK := v.positive("decision.max_ttl", c.Decision.MaxTTL)
	defaultOK := v.positive("decision.default_ttl", c.Decision.DefaultTTL)
	if maxOK && defaultOK && c.Decision.DefaultTTL > c.Decision.MaxTTL {
		v.addf("decision.default_ttl", "must not exceed decision.max_ttl (%s), got %s", c.Decision.MaxTTL, c.Decision.DefaultTTL)
	}

	for i, cidr := range c.Allowlist.CIDRs {
		v.cidr(fmt.Sprintf("allowlist.cidrs[%d]", i), cidr)
	}
	for i, file := range c.Allowlist.Files {
		v.absPath(fmt.Sprintf("allowlist.files[%d]", i), file, false)
	}
	for i, h := range c.Allowlist.Hosts {
		path := fmt.Sprintf("allowlist.hosts[%d]", i)
		v.label(path+".name", h.Name)
		v.hostName(path+".host", h.Host)
	}
	for i, file := range c.Allowlist.Sets {
		path := fmt.Sprintf("allowlist.sets[%d]", i)
		v.absPath(path, file, false)
		if j := slices.Index(c.Allowlist.Sets, file); j < i {
			v.addf(path, "duplicate provider set %s (already listed as allowlist.sets[%d])", file, j)
		}
	}
	if r := c.Allowlist.RefreshInterval; r < MinRefreshInterval {
		v.addf("allowlist.refresh_interval", "must be at least 30s, got %s", r)
	}

	v.oneOf("enforce.backend", string(c.Enforce.Backend), string(BackendDryRun), string(BackendNFTables))
	if c.Enforce.MaxEntries < 1 {
		v.addf("enforce.max_entries", "must be at least 1, got %d", c.Enforce.MaxEntries)
	}
	v.positive("enforce.reconcile_interval", c.Enforce.ReconcileInterval)

	v.hostPort("metrics.listen", c.Metrics.Listen)
	v.loopbackHostPort("console.listen", c.Console.Listen)
	v.absPath("audit.path", c.Audit.Path, true)

	if _, err := logging.ParseLevel(c.Log.Level); err != nil {
		v.addf("log.level", "%v", err)
	}
	return v.problems.err()
}

func (v *validator) nonEmpty(path, value string) bool {
	if value == "" {
		v.addf(path, "must not be empty")
		return false
	}
	return true
}

// absPath requires an absolute path; optional paths may also be empty.
func (v *validator) absPath(path, value string, optional bool) {
	if optional && value == "" {
		return
	}
	if v.nonEmpty(path, value) && !filepath.IsAbs(value) {
		v.addf(path, "must be an absolute path, got %q", value)
	}
}

func (v *validator) oneOf(path, value string, allowed ...string) {
	for _, a := range allowed {
		if value == a {
			return
		}
	}
	v.addf(path, "must be one of %q, got %q", allowed, value)
}

func (v *validator) weight(path string, w float64) {
	if !(w >= 0 && w <= 1) {
		v.addf(path, "must be between 0 and 1, got %v", w)
	}
}

func (v *validator) positive(path string, d Duration) bool {
	if d <= 0 {
		v.addf(path, "must be greater than 0, got %s", d)
		return false
	}
	return true
}

func (v *validator) tokenBucket(path string, b TokenBucket) {
	if !(b.EventsPerSecond > 0) || math.IsInf(b.EventsPerSecond, 0) {
		v.addf(path+".events_per_second", "must be a number greater than 0, got %v", b.EventsPerSecond)
	}
	if b.Burst < 1 {
		v.addf(path+".burst", "must be at least 1, got %d", b.Burst)
	}
}

func (v *validator) between(path string, n, least, most int) bool {
	if n < least || n > most {
		v.addf(path, "must be between %d and %d, got %d", least, most, n)
		return false
	}
	return true
}

// connections checks the marks and limits of the mesh against each other:
// peers are disconnected to make room before others are refused.
func (v *validator) connections(c Connections) {
	const prefix = "mesh.connections."
	lowOK := v.between(prefix+"low", c.Low, 1, MaxConnections)
	highOK := v.between(prefix+"high", c.High, 1, MaxConnections)
	if lowOK && highOK && c.Low >= c.High {
		v.addf(prefix+"low", "must be less than mesh.connections.high (%d), got %d", c.High, c.Low)
	}
	if v.between(prefix+"max_inbound", c.MaxInbound, 0, MaxConnections) && highOK && c.MaxInbound > 0 && c.MaxInbound < c.High {
		v.addf(prefix+"max_inbound", "must be 0 or at least mesh.connections.high (%d), got %d", c.High, c.MaxInbound)
	}
	v.between(prefix+"per_address", c.PerAddress, 1, MaxConnections)
}

func (v *validator) publishers(c *Config) {
	pubs := c.Trust.Publishers
	firstIndex := make(map[string]int, len(pubs))
	for i, p := range pubs {
		prefix := fmt.Sprintf("trust.publishers[%d]", i)
		if v.peerID(prefix+".peer_id", p.PeerID) {
			if first, dup := firstIndex[p.PeerID]; dup {
				v.addf(prefix+".peer_id", "duplicate publisher %s (already listed as trust.publishers[%d])", p.PeerID, first)
			} else {
				firstIndex[p.PeerID] = i
			}
		}
		v.nonEmpty(prefix+".name", p.Name)
		v.weight(prefix+".weight", p.Weight)
		v.group(prefix+".group", p.Group)
		if p.External {
			v.externalPublisher(prefix, c, p.PeerID, p.Export)
		}
	}
}

// maxGroup bounds a group label, which decisions, logs and the console
// repeat.
const maxGroup = 64

// group checks the group label g; empty is none. Labels that only look
// alike would count as two groups, so a label has no blanks around it and
// no character that does not show.
func (v *validator) group(path, g string) {
	switch {
	case len(g) > maxGroup:
		v.addf(path, "must be at most %d bytes, got %d", maxGroup, len(g))
	case g != strings.TrimSpace(g):
		v.addf(path, "must not start or end with a blank, got %q", g)
	case !utf8.ValidString(g) || strings.ContainsFunc(g, func(r rune) bool { return !unicode.IsPrint(r) }):
		v.addf(path, "must hold printable characters only, got %q", g)
	}
}

func (v *validator) peerID(path, id string) bool {
	if !v.nonEmpty(path, id) {
		return false
	}
	if _, err := ma.NewComponent("p2p", id); err != nil {
		v.addf(path, "invalid peer ID %q: %v", id, err)
		return false
	}
	return true
}

// listenAddr requires a multiaddr without a /p2p component: a node listens
// under its own identity.
func (v *validator) listenAddr(path, addr string) {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		v.addf(path, "invalid multiaddr: %v", err)
		return
	}
	if _, err := m.ValueForProtocol(ma.P_P2P); err == nil {
		v.addf(path, "listen address %q must not contain /p2p", addr)
	}
}

// bootstrapAddr requires a multiaddr ending in /p2p/<peer-id> so the peer
// can be authenticated when dialed.
func (v *validator) bootstrapAddr(path, addr string) {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		v.addf(path, "invalid multiaddr: %v", err)
		return
	}
	transport, last := ma.SplitLast(m)
	if last == nil || last.Code() != ma.P_P2P || len(transport) == 0 {
		v.addf(path, "bootstrap address %q must be a transport address ending in /p2p/<peer-id>", addr)
	}
}

func (v *validator) cidr(path, value string) {
	prefix, err := netip.ParsePrefix(value)
	if err != nil {
		v.addf(path, "invalid CIDR %q: want e.g. 192.0.2.0/24 or 2001:db8::/32", value)
		return
	}
	if masked := prefix.Masked(); masked != prefix {
		v.addf(path, "CIDR %q has host bits set; did you mean %s?", value, masked)
	}
}

func (v *validator) hostPort(path, value string) {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		v.addf(path, "must be host:port, got %q", value)
		return
	}
	if host != "" {
		if _, err := netip.ParseAddr(host); err != nil {
			v.addf(path, "host %q must be an IP address", host)
		}
	}
	v.port(path, port)
}

// loopbackHostPort requires ip:port with a loopback IP, so that a listener
// is reachable from this host only. The message names the SSH port forward
// that reaches it from another machine (ADR 0019).
func (v *validator) loopbackHostPort(path, value string) {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		v.addf(path, "must be a loopback ip:port such as 127.0.0.1:9465, got %q", value)
		return
	}
	if !v.port(path, port) {
		return
	}
	forward := fmt.Sprintf("reach it from another machine through an SSH port forward instead: ssh -L %s:127.0.0.1:%s <this host>", port, port)
	addr, err := netip.ParseAddr(host)
	switch {
	case host == "":
		v.addf(path, "%q listens on every interface and would expose the console to the network; "+
			"use a loopback address such as 127.0.0.1:%s and %s", value, port, forward)
	case err != nil:
		v.addf(path, "host %q must be a loopback IP address (127.0.0.1 or ::1), not a name", host)
	case !addr.IsLoopback():
		v.addf(path, "%s is not a loopback address and would expose the console to the network; "+
			"the console is only reachable from this host: use 127.0.0.1 or ::1 and %s", addr, forward)
	}
}

// port requires a port number between 1 and 65535.
func (v *validator) port(path, port string) bool {
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		v.addf(path, "port %q must be a number between 1 and 65535", port)
		return false
	}
	return true
}
