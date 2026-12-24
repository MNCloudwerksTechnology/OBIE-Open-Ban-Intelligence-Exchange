// Package config defines, loads and validates the obied node configuration.
//
// The configuration is one YAML file. Every key is optional and falls back to
// the default in Default; unknown keys, wrong types and invalid values are
// reported as Problems naming the offending key path.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DefaultPath is the configuration file read when --config is not given.
const DefaultPath = "/etc/obie/obie.yaml"

// PathFlag returns the flag that selects the configuration file at path,
// for a command shown to the operator: nothing for DefaultPath, else
// " --config" and the path as one shell word.
func PathFlag(path string) string {
	if path == DefaultPath {
		return ""
	}
	return " --config " + QuotePath(path)
}

// QuotePath returns path as one POSIX shell word: as it is when the shell
// leaves each of its characters alone, else in single quotes.
func QuotePath(path string) string {
	const plain = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./_-"
	if path != "" && !strings.ContainsFunc(path, func(r rune) bool { return !strings.ContainsRune(plain, r) }) {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// Mode selects whether decisions are only recorded or also enforced.
type Mode string

// Node modes.
const (
	ModeObserve Mode = "observe"
	ModeEnforce Mode = "enforce"
)

// Membership selects who may connect to the node and whose events it
// stores and relays (ADR 0038).
type Membership string

// Memberships of the mesh.
const (
	// MembershipOpen admits every peer that reaches the node.
	MembershipOpen Membership = "open"
	// MembershipClosed admits only the peers listed in mesh.bootstrap,
	// trust.publishers or a roster file.
	MembershipClosed Membership = "closed"
)

// Backend selects the enforcement backend.
type Backend string

// Enforcement backends.
const (
	BackendDryRun   Backend = "dryrun"
	BackendNFTables Backend = "nftables"
)

// Config is the complete node configuration.
type Config struct {
	Node      Node      `yaml:"node"`
	Admin     Admin     `yaml:"admin"`
	Mesh      Mesh      `yaml:"mesh"`
	External  External  `yaml:"external"`
	Store     Store     `yaml:"store"`
	Roster    Roster    `yaml:"roster"`
	Trust     Trust     `yaml:"trust"`
	Decision  Decision  `yaml:"decision"`
	Allowlist Allowlist `yaml:"allowlist"`
	Enforce   Enforce   `yaml:"enforce"`
	Metrics   Metrics   `yaml:"metrics"`
	Console   Console   `yaml:"console"`
	Audit     Audit     `yaml:"audit"`
	Log       Log       `yaml:"log"`
}

// Node holds process-wide node settings.
type Node struct {
	StateDir string `yaml:"state_dir"`
	Mode     Mode   `yaml:"mode"`
	// ShutdownTimeout bounds the graceful shutdown on SIGTERM/SIGINT.
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
	// MemoryLimit is the memory the node should stay within; 0 for no
	// limit (ADR 0047).
	MemoryLimit Size `yaml:"memory_limit"`
	// Retention is the most time the node keeps an address; 0 for no limit
	// (ADR 0051).
	Retention Retention `yaml:"retention"`
}

// Admin configures the local admin API used by obiectl.
type Admin struct {
	Socket      string `yaml:"socket"`
	SocketGroup string `yaml:"socket_group"`
	// ReadOnlyGroup is the group whose members may read through the admin
	// API but change nothing; empty for none (ADR 0048).
	ReadOnlyGroup string `yaml:"read_only_group"`
}

// Mesh configures the libp2p mesh.
type Mesh struct {
	// Listen are the multiaddrs the node listens on (without /p2p).
	Listen []string `yaml:"listen"`
	// Bootstrap are static peers to dial; each ends in /p2p/<peer-id>.
	Bootstrap []string `yaml:"bootstrap"`
	// Membership says who may take part: every peer, or only the listed
	// ones (ADR 0038).
	Membership Membership `yaml:"membership"`
	// RateLimit bounds the events the node accepts from the mesh.
	RateLimit RateLimit `yaml:"rate_limit"`
	// Connections bounds the peers the node is connected to (ADR 0055).
	Connections Connections `yaml:"connections"`
	// RelayPeers is the most peers the node passes every event on to at
	// once. Peers beyond it learn of an event from the periodic gossip, and
	// some never do; a hub sets it to the peers it serves (ADR 0055).
	RelayPeers int `yaml:"relay_peers"`
	// Publish sends the node's own reports to its peers. Without it they
	// count on this node only (ADR 0056).
	Publish bool `yaml:"publish"`
	// SendLimit paces the node's own events; see gossip.SendLimit.
	SendLimit TokenBucket `yaml:"send_limit"`
	// TracePath is the file the node appends a line to for every copy of
	// an event it receives and every event it publishes; empty for none
	// (ADR 0032).
	TracePath string `yaml:"trace_path"`
}

// Connections bounds the connections of the mesh (ADR 0055).
type Connections struct {
	// Low and High are the marks of the connection manager: at High
	// connected peers the node disconnects peers that the configuration does
	// not name, until Low of those are left.
	Low  int `yaml:"low"`
	High int `yaml:"high"`
	// MaxInbound is the most connections peers may have opened to the node;
	// further ones are refused. 0 derives it from the memory of the server,
	// but never below a High that was raised above its default.
	MaxInbound int `yaml:"max_inbound"`
	// PerAddress is the most connections from one IPv4 address or one IPv6
	// /56 network.
	PerAddress int `yaml:"per_address"`
}

// Defaults and bounds of mesh.connections and mesh.relay_peers. The
// defaults are the limits of OBIE 0.1.0.
const (
	DefaultConnectionsLow        = 32
	DefaultConnectionsHigh       = 128
	DefaultConnectionsPerAddress = 8
	DefaultRelayPeers            = 12
	// MaxConnections bounds every number of connections, to catch a slip of
	// the pen: one process does not serve more.
	MaxConnections = 100_000
)

// RateLimit configures the token buckets that bound the events accepted
// from the mesh. Events beyond a limit are dropped without penalizing the
// forwarding peer.
type RateLimit struct {
	// Publisher bounds the events of each publisher.
	Publisher TokenBucket `yaml:"publisher"`
	// Peer bounds the events each directly connected peer forwards. It must
	// exceed Publisher: a peer relays the events of every publisher, up to
	// Publisher each.
	Peer TokenBucket `yaml:"peer"`
}

// TokenBucket is a rate limit: EventsPerSecond on average, at most Burst at
// once.
type TokenBucket struct {
	EventsPerSecond float64 `yaml:"events_per_second"`
	Burst           int     `yaml:"burst"`
}

// Store bounds the local event store.
type Store struct {
	// MaxIndicators caps the verdicts held: one per publisher and
	// indicator. Beyond it a new one replaces one that matters less, or
	// is refused; this node's own never are, so only they can exceed it
	// (ADR 0054).
	MaxIndicators int `yaml:"max_indicators"`
	// EndedRetention is how long a revoked or expired verdict is kept
	// after its expiry, so that the blocks it caused can be traced back
	// to it (ADR 0032).
	EndedRetention Duration `yaml:"ended_retention"`
}

// Bounds of store.ended_retention.
const (
	MinEndedRetention = Duration(time.Hour)
	MaxEndedRetention = Duration(365 * day)
)

// Trust assigns trust weights to verdict publishers.
type Trust struct {
	Publishers    []Publisher `yaml:"publishers"`
	DefaultWeight float64     `yaml:"default_weight"`
	LocalWeight   float64     `yaml:"local_weight"`
}

// Trusted returns the peer IDs of the publishers whose verdicts count
// because the operator listed them: those with a weight above 0.
func (t Trust) Trusted() []string {
	var out []string
	for _, p := range t.Publishers {
		if p.Weight > 0 {
			out = append(out, p.PeerID)
		}
	}
	return out
}

// Publisher is a remote node whose verdicts are trusted with Weight.
type Publisher struct {
	PeerID string  `yaml:"peer_id,required"`
	Name   string  `yaml:"name,required"`
	Weight float64 `yaml:"weight,required"`
	// Group names whom the node belongs to, e.g. a customer. Any number of
	// publishers with the same group count once towards decision.quorum, with
	// the strongest of their scores (ADR 0043). Empty: it counts on its own.
	Group string `yaml:"group,omitempty"`
	// Export says that the publisher agreed that its events go to the
	// external peers (External.Export, ADR 0056).
	Export bool `yaml:"export,omitempty"`
	// External says that the publisher is a node of somebody else whose
	// events arrive over other nodes, such as a hub that imports them: they
	// count, but it may not connect to the mesh (ADR 0057).
	External bool `yaml:"external,omitempty"`
}

// Decision configures the weighted-consensus decision.
type Decision struct {
	Threshold  float64  `yaml:"threshold"`
	Quorum     int      `yaml:"quorum"`
	MaxTTL     Duration `yaml:"max_ttl"`
	DefaultTTL Duration `yaml:"default_ttl"`
	// LocalAutoblock lets this node's own ban verdicts block on their own,
	// without threshold and quorum.
	LocalAutoblock bool `yaml:"local_autoblock"`
}

// Allowlist lists networks that are never blocked, in addition to the
// built-in ranges, the node's own addresses and its bootstrap peers.
type Allowlist struct {
	CIDRs []string `yaml:"cidrs"`
	// Files are absolute paths of files with one IP address or CIDR range
	// per line; they are read at start and on every reload (SIGHUP).
	Files []string `yaml:"files"`
	// Hosts are names whose current addresses are never blocked.
	Hosts []AllowHost `yaml:"hosts"`
	// Sets are absolute paths of provider sets (ProviderSet).
	Sets []string `yaml:"sets"`
	// RefreshInterval is how often Hosts are resolved and Sets read again.
	RefreshInterval Duration `yaml:"refresh_interval"`
}

// AllowHost is a host whose current addresses are never blocked.
type AllowHost struct {
	// Name is what the operator calls it, e.g. "main office"; Host is its
	// DNS name.
	Name string `yaml:"name,required"`
	Host string `yaml:"host,required"`
}

// MinRefreshInterval is the least allowlist.refresh_interval.
const MinRefreshInterval = Duration(30 * time.Second)

// Enforce configures the enforcement backend.
type Enforce struct {
	Backend           Backend  `yaml:"backend"`
	MaxEntries        int      `yaml:"max_entries"`
	ReconcileInterval Duration `yaml:"reconcile_interval"`
	NFTables          NFTables `yaml:"nftables"`
}

// NFTables configures the nftables backend (enforce.backend nftables).
type NFTables struct {
	// Forward also drops blocked sources in a forward chain, for routers
	// and container hosts.
	Forward bool `yaml:"forward"`
	// TeardownOnStop makes `obied teardown-firewall --on-stop` (the
	// systemd unit's ExecStopPost) remove the table; by default the
	// blocks stay until their timeout.
	TeardownOnStop bool `yaml:"teardown_on_stop"`
}

// Metrics configures the Prometheus and health endpoint listener.
type Metrics struct {
	Listen string `yaml:"listen"`
}

// Console configures the local web console (ADR 0019).
type Console struct {
	// Enabled serves the console; it is off unless the operator switches
	// it on.
	Enabled bool `yaml:"enabled"`
	// Listen is the loopback ip:port the console listens on; it is never
	// reachable from another host.
	Listen string `yaml:"listen"`
	// Actions lets the console carry out the operator actions of obiectl —
	// allow, block, unoverride, report, revoke — after a confirmation; off,
	// the console is read-only (ADR 0026).
	Actions bool `yaml:"actions"`
}

// Audit configures the JSON decision audit log.
type Audit struct {
	// Path is the audit log file; empty disables the audit log.
	Path string `yaml:"path"`
}

// Log configures process logging.
type Log struct {
	Level string `yaml:"level"`
}

// Default returns the configuration used for every key the file omits.
func Default() Config {
	return Config{
		Node:  Node{StateDir: "/var/lib/obie", Mode: ModeObserve, ShutdownTimeout: Duration(10 * time.Second)},
		Admin: Admin{Socket: "/run/obie/obie.sock", SocketGroup: "obie"},
		Mesh: Mesh{
			Listen: []string{
				"/ip4/0.0.0.0/tcp/4001",
				"/ip4/0.0.0.0/udp/4001/quic-v1",
				"/ip6/::/tcp/4001",
				"/ip6/::/udp/4001/quic-v1",
			},
			Bootstrap:  []string{},
			Membership: MembershipOpen,
			Publish:    true,
			SendLimit:  TokenBucket{EventsPerSecond: 8, Burst: 16},
			RateLimit: RateLimit{
				Publisher: TokenBucket{EventsPerSecond: 10, Burst: 50},
				// A peer relays the events of many publishers.
				Peer: TokenBucket{EventsPerSecond: 50, Burst: 250},
			},
			Connections: Connections{Low: DefaultConnectionsLow, High: DefaultConnectionsHigh, PerAddress: DefaultConnectionsPerAddress},
			RelayPeers:  DefaultRelayPeers,
		},
		External:  External{Listen: []string{}, Peers: []ExternalPeer{}, Export: ExportNone},
		Store:     Store{MaxIndicators: 1_000_000, EndedRetention: Duration(30 * day)},
		Roster:    Roster{Files: []string{}},
		Trust:     Trust{Publishers: []Publisher{}, DefaultWeight: 0, LocalWeight: 1.0},
		Decision:  Decision{Threshold: 1.8, Quorum: 2, MaxTTL: Duration(30 * day), DefaultTTL: Duration(7 * day), LocalAutoblock: true},
		Allowlist: Allowlist{CIDRs: []string{}, Files: []string{}, Hosts: []AllowHost{}, Sets: []string{}, RefreshInterval: Duration(5 * time.Minute)},
		Enforce:   Enforce{Backend: BackendDryRun, MaxEntries: 100000, ReconcileInterval: Duration(10 * time.Second)},
		Metrics:   Metrics{Listen: "127.0.0.1:9464"},
		Console:   Console{Enabled: false, Listen: "127.0.0.1:9465", Actions: true},
		Audit:     Audit{Path: ""},
		Log:       Log{Level: "info"},
	}
}

// Load reads the file at path, decodes it over Default and validates it.
// Configuration mistakes are returned as *Error listing every problem. It
// does not read the roster files, so a command that needs only the file's
// own settings works whatever state they are in.
func Load(path string) (*Config, error) {
	f, err := loadMain(path)
	if err != nil {
		return nil, err
	}
	return f.Config, nil
}

// File is a configuration file as obied read it.
type File struct {
	// Path is where the file was read.
	Path string
	// Config is the configuration the file sets over Default.
	Config *Config
	// set records the key paths the file sets.
	set lineMap
	// rosters are the roster files as they were read (ADR 0038).
	rosters []rosterFile
}

// Sets reports whether the file sets key rather than leaving it to its
// default. A nil File sets nothing.
func (f *File) Sets(key string) bool {
	if f == nil {
		return false
	}
	_, ok := f.set[key]
	return ok
}

// LoadFile reads, decodes and validates the file at path like Load, and
// also returns which keys it sets, with the roster files it names. A
// roster file that cannot be read is a *RosterError; its mistakes are
// returned as *Error, like those of the file itself. If several files have
// problems, one *Error lists them all.
func LoadFile(path string) (*File, error) {
	f, err := CheckFile(path)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// CheckFile is LoadFile for a caller that also checks the other files the
// configuration names: with an error it still returns what could be decoded,
// nil if nothing could. Such a File must not be run.
func CheckFile(path string) (*File, error) {
	f, err := loadMain(path)
	if f == nil {
		return nil, err
	}
	paths := f.Config.Roster.Files
	if err != nil { // a path that is no absolute one is already among the problems
		paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !filepath.IsAbs(p) })
	}
	rosters, rosterErr := readRosters(f.Config, paths)
	f.rosters = rosters
	switch {
	case err == nil:
		return f, rosterErr
	case rosterErr == nil:
		return f, err
	}
	return f, &Error{Problems: append(ProblemsOf(err), ProblemsOf(rosterErr)...)}
}

// NewFile returns cfg, which was not read from a file, with the roster
// files it names.
func NewFile(cfg *Config) (*File, error) {
	rosters, err := readRosters(cfg, cfg.Roster.Files)
	if err != nil {
		return nil, err
	}
	return &File{Config: cfg, rosters: rosters}, nil
}

// loadMain reads the file at path without its roster files. If it is only
// invalid, the File holds what was decoded.
func loadMain(path string) (*File, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the operator chooses the config path.
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, lines, err := parse(data)
	if cfg == nil {
		return nil, err
	}
	return &File{Path: path, Config: cfg, set: lines}, err
}

// Parse decodes YAML data over Default and validates the result.
func Parse(data []byte) (*Config, error) {
	cfg, _, err := parse(data)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// parse is Parse, also returning the file line of every key path the data
// sets. With an *Error of the values it returns what was decoded.
func parse(data []byte) (*Config, lineMap, error) {
	cfg := Default()
	lines, decodeProblems, err := decode(data, &cfg)
	if err != nil {
		return nil, nil, err
	}
	// Values that failed to decode keep their defaults, so validation still
	// runs and every problem is reported in one pass.
	return &cfg, lines, cfg.validate(lines, decodeProblems)
}
