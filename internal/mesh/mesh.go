// Package mesh runs the node's libp2p host: an encrypted, authenticated
// connection to every configured bootstrap peer, kept alive with
// exponential backoff (ADR 0007), over which events are gossiped
// (internal/gossip, ADR 0009).
//
// The host uses the node identity, listens on TCP and QUIC, secures
// connections with Noise (QUIC with its libp2p TLS handshake) and has no
// peer discovery: no DHT, no mDNS, no relay and no hole punching.
package mesh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/event"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	basicconnmgr "github.com/libp2p/go-libp2p/p2p/net/connmgr"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/eventtrace"
	"github.com/MNCloudwerksTechnology/obie/internal/gossip"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Name is the subsystem name of the mesh, ExternalName that of the group of
// external peers (ADR 0056).
const (
	Name         = "mesh"
	ExternalName = "external"
)

// connGracePeriod is how long a new connection is safe from being trimmed.
const connGracePeriod = time.Minute

// Defaults used when Options leaves a value zero.
const (
	DefaultInitialBackoff = time.Second
	DefaultMaxBackoff     = 5 * time.Minute
	DefaultDialTimeout    = 30 * time.Second
	DefaultPingInterval   = 15 * time.Second
)

// knownTag protects the peers the configuration names in the connection
// manager.
const knownTag = "obie-known"

// Options configures a Mesh.
type Options struct {
	// Listen are the multiaddrs to listen on (mesh.listen).
	Listen []string
	// Bootstrap, Trust and Membership are the node's Peering at start;
	// SetPeers replaces it.
	Bootstrap  []string
	Trust      config.Trust
	Membership config.Membership
	Excluded   []string
	// External makes it the host of the external peers instead: a second
	// mesh next to the node's own, with a name and gauges of its own.
	External bool
	// Takes, if set, reports whether the mesh takes in events of its peers at
	// all; AdmitsEvent decides on those it does not.
	Takes func() bool
	// AdmitsEvent, Stored and Silent are gossip.Options.
	AdmitsEvent func(ev *obieproto.Event) bool
	Stored      func(ev *obieproto.Event)
	Silent      bool
	// UserAgent is announced to peers.
	UserAgent string
	// Store holds the events received from and published to the mesh; it
	// must be started before the mesh.
	Store store.Store
	// RateLimit bounds the events accepted per publisher and per peer
	// (mesh.rate_limit); zero buckets take the defaults.
	RateLimit config.RateLimit
	// Limits bounds the connections (mesh.connections); zero fields take
	// the defaults of config.Default.
	Limits config.Connections
	// RelayPeers is the most peers every event is passed on to at once
	// (mesh.relay_peers); 0 for the default.
	RelayPeers int
	// SendLimit paces the node's own events (mesh.send_limit); zero for the
	// default.
	SendLimit config.TokenBucket
	// GossipMetrics observes the outcome of every received event; nil for
	// none.
	GossipMetrics gossip.Metrics
	// Connections, if set, is called for every peer that connects or
	// loses its last connection, one call at a time; it must be fast
	// (ADR 0025).
	Connections func(Connection)
	// AllowDocumentationRanges accepts events on documentation addresses
	// (gossip.Options.AllowDocumentationRanges); only for tests.
	AllowDocumentationRanges bool

	// InitialBackoff and MaxBackoff bound the delay between dials of a
	// disconnected bootstrap peer.
	InitialBackoff, MaxBackoff time.Duration
	// DialTimeout bounds one dial.
	DialTimeout time.Duration
	// PingInterval is how often connected peers are pinged for latency.
	PingInterval time.Duration
	// ScoreInspectInterval is how often the GossipSub peer scores are
	// read; zero for gossip.ScoreInspectInterval.
	ScoreInspectInterval time.Duration
	// TracePath is the file of the per-event trace (mesh.trace_path),
	// opened by Start and closed by Stop; empty for none (ADR 0032).
	TracePath string

	// Testing holds the hooks of the routing simulation (ADR 0035);
	// production leaves it zero.
	Testing Testing
}

// Testing holds the hooks of the routing simulation (test/sim, ADR 0035).
// None of them is reachable from the configuration file.
type Testing struct {
	// NewHost, if set, creates the libp2p host instead of listening on
	// Listen with TCP and QUIC, e.g. on an in-memory mocknet. It gets the
	// node's key and the connection manager of v0.1, which the host may
	// use or replace; the host does not need to listen. A closed mesh
	// closes its unlisted connections only after they are open.
	NewHost func(key crypto.PrivKey, cm connmgr.ConnManager) (host.Host, error)
	// Gossip holds the hooks of the node's gossip.
	Gossip gossip.Testing
	// Memory, if set, replaces the memory of the server, from which
	// go-libp2p derives its limits.
	Memory int64
}

// Mesh is the libp2p host as a lifecycle subsystem. It implements
// lifecycle.Subsystem, lifecycle.ReadinessChecker and
// lifecycle.DetailReporter.
type Mesh struct {
	id     identity.Identity
	opts   Options
	log    *slog.Logger
	listen []ma.Multiaddr

	// peers are the configured peers, which SetPeers replaces; gate admits
	// peers and publishers by them.
	peers atomic.Pointer[peerSet]
	gate  *gate

	// tally counts the events each peer sent (ADR 0021).
	tally *gossip.Tally
	// historyMu guards lastSeen and dialFailures, which are kept for
	// configured peers only.
	historyMu    sync.Mutex
	lastSeen     map[peer.ID]time.Time
	dialFailures map[peer.ID]dialFailure

	// mu guards the fields below, and SetPeers against Start and Stop.
	mu     sync.Mutex
	host   host.Host
	gossip *gossip.Gossip
	trace  *eventtrace.Writer
	// running is done once the mesh stops, which cancel does; dialers are
	// those of the bootstrap peers.
	running context.Context
	cancel  context.CancelFunc
	dialers map[peer.ID]*dialer
	// protected are the peers the connection manager never trims.
	protected map[peer.ID]struct{}
	wg        sync.WaitGroup
}

// New returns the mesh of the node with identity id. It fails when an
// address or peer ID in opts is invalid; config validation already rules
// that out for a loaded configuration.
func New(id identity.Identity, opts Options, log *slog.Logger) (*Mesh, error) {
	if opts.Store == nil {
		return nil, errors.New("no store")
	}
	opts = withDefaults(opts)
	m := &Mesh{id: id, opts: opts, log: log, lastSeen: map[peer.ID]time.Time{}, dialFailures: map[peer.ID]dialFailure{}}
	self, err := peer.Decode(id.PeerID())
	if err != nil {
		return nil, fmt.Errorf("node identity: %w", err)
	}
	m.gate = &gate{self: self, peers: &m.peers, log: log}
	m.tally = gossip.NewTally(nil, m.isConfigured)

	for _, s := range opts.Listen {
		addr, err := ma.NewMultiaddr(s)
		if err != nil {
			return nil, fmt.Errorf("listen address %q: %w", s, err)
		}
		m.listen = append(m.listen, addr)
	}

	if err := m.SetPeers(Peering{Bootstrap: opts.Bootstrap, Trust: opts.Trust, Membership: opts.Membership, Excluded: opts.Excluded}); err != nil {
		return nil, err
	}
	return m, nil
}

// trustOf returns the name and trust weight of peer id.
func (m *Mesh) trustOf(id peer.ID) (name string, weight float64) {
	peers := m.peers.Load()
	if pub, ok := peers.publishers[id]; ok {
		return pub.Name, pub.Weight
	}
	return "", peers.defaultWeight
}

// isPublisher reports whether peer id is listed in trust.publishers or a
// roster file.
func (m *Mesh) isPublisher(id peer.ID) bool {
	_, ok := m.peers.Load().publishers[id]
	return ok
}

// DefaultWeight returns trust.default_weight: the trust weight of
// publishers not listed in trust.publishers.
func (m *Mesh) DefaultWeight() float64 {
	return m.peers.Load().defaultWeight
}

func withDefaults(opts Options) Options {
	if opts.InitialBackoff <= 0 {
		opts.InitialBackoff = DefaultInitialBackoff
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = DefaultMaxBackoff
	}
	opts.MaxBackoff = max(opts.MaxBackoff, opts.InitialBackoff)
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = DefaultDialTimeout
	}
	if opts.PingInterval <= 0 {
		opts.PingInterval = DefaultPingInterval
	}
	opts.Limits = limitsOrDefault(opts.Limits)
	return opts
}

// Name returns the subsystem name.
func (m *Mesh) Name() string {
	if m.opts.External {
		return ExternalName
	}
	return Name
}

// Start creates the host, which listens once Start returns, joins the
// gossip topic and starts dialing the bootstrap peers in the background.
func (m *Mesh) Start(context.Context) error {
	h, err := m.newHost()
	if err != nil {
		return err
	}
	var metrics gossip.Metrics = m.tally
	if m.opts.GossipMetrics != nil {
		metrics = observers{m.tally, m.opts.GossipMetrics}
	}
	var trace *eventtrace.Writer
	if m.opts.TracePath != "" {
		if trace, err = eventtrace.Open(m.opts.TracePath, h.ID().String(), m.log); err != nil {
			_ = h.Close()
			return fmt.Errorf("mesh.trace_path: %w", err)
		}
		m.log.Info("tracing every event received and published", "path", m.opts.TracePath)
	}
	g, err := gossip.New(h, gossip.Options{
		Store:          m.opts.Store,
		PublisherLimit: m.opts.RateLimit.Publisher,
		PeerLimit:      m.opts.RateLimit.Peer,
		RelayPeers:     m.opts.RelayPeers,
		PerAddress:     m.opts.Limits.PerAddress,
		SendLimit:      m.opts.SendLimit,
		Metrics:        metrics,
		Trace:          trace,
		Admits:         func(id string) bool { return (m.opts.Takes == nil || m.opts.Takes()) && m.gate.admitsPublisher(id) },
		AdmitsEvent:    m.opts.AdmitsEvent,
		Stored:         m.opts.Stored,
		Silent:         m.opts.Silent,
		OnlyPass:       m.opts.External,

		ScoreInspectInterval:     m.opts.ScoreInspectInterval,
		AllowDocumentationRanges: m.opts.AllowDocumentationRanges,
		Testing:                  m.opts.Testing.Gossip,
	}, m.log)
	if err != nil {
		_ = trace.Close()
		_ = h.Close()
		return fmt.Errorf("gossip: %w", err)
	}
	sub, err := h.EventBus().Subscribe(new(event.EvtPeerConnectednessChanged))
	if err != nil {
		g.Close()
		_ = trace.Close()
		_ = h.Close()
		return fmt.Errorf("subscribe to connection events: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.host, m.gossip, m.trace, m.running, m.cancel = h, g, trace, ctx, cancel
	m.dialers, m.protected = map[peer.ID]*dialer{}, map[peer.ID]struct{}{}
	h.Network().Notify(m.gate.notifiee())
	m.wg.Go(func() { m.watchConnections(ctx, h, sub) })
	m.wg.Go(func() { m.pingLoop(ctx, h) })
	peers := m.peers.Load()
	m.applyPeers(h, peers)

	m.connectedGauge().Set(float64(len(h.Network().Peers())))
	m.log.Info("mesh listening", "peer_id", h.ID().String(), "addrs", addrStrings(h.Network().ListenAddresses()),
		"bootstrap_peers", len(peers.bootstrap), "closed", peers.closed)
	return nil
}

// libraryLimits returns go-libp2p's own limits for this server.
func (m *Mesh) libraryLimits() rcmgr.ConcreteLimitConfig {
	if memory := m.opts.Testing.Memory; memory > 0 {
		return libraryLimits().Scale(memory/8, 512)
	}
	return libraryLimits().AutoScale()
}

// newHost creates the libp2p host listening on m.listen.
func (m *Mesh) newHost() (host.Host, error) {
	key, err := newHostKey(m.id)
	if err != nil {
		return nil, err
	}
	basic, err := basicconnmgr.NewConnManager(m.opts.Limits.Low, m.opts.Limits.High, basicconnmgr.WithGracePeriod(connGracePeriod))
	if err != nil {
		return nil, fmt.Errorf("connection manager: %w", err)
	}
	cm := trimCounter{basic, m.opts.RelayPeers > config.DefaultRelayPeers}
	if m.opts.Testing.NewHost != nil {
		h, err := m.opts.Testing.NewHost(key, cm)
		if err != nil {
			_ = cm.Close()
			return nil, fmt.Errorf("start libp2p host: %w", err)
		}
		return h, nil
	}
	rm, err := newResourceManager(m.opts.Limits, m.libraryLimits(), m.gate)
	if err != nil {
		_ = cm.Close()
		return nil, fmt.Errorf("resource manager: %w", err)
	}

	// The configured addresses are bound below: libp2p.New leaks the
	// goroutines of the swarm it built when none of its listen addresses
	// can be bound. Without any, libp2p's defaults (all interfaces, ports
	// chosen by the OS) apply as before.
	listen := libp2p.NoListenAddrs
	if len(m.listen) == 0 {
		listen = libp2p.DefaultListenAddrs
	}
	h, err := libp2p.New(
		libp2p.Identity(key),
		listen,
		libp2p.Transport(tcp.NewTCPTransport),
		libp2p.Transport(quic.NewTransport),
		libp2p.Security(noise.ID, noise.New),
		libp2p.Muxer(yamux.ID, yamux.DefaultTransport),
		libp2p.ConnectionManager(cm),
		libp2p.ResourceManager(rm),
		libp2p.ConnectionGater(m.gate),
		libp2p.UserAgent(m.opts.UserAgent),
		// No relay, and no discovery: AutoRelay, hole punching, NAT port
		// mapping, the AutoNAT service and routing (DHT) stay off by not
		// enabling them; the always-present AutoNAT v1 client finds no server.
		libp2p.DisableRelay(),
		// The operator's addresses are always dialed, even if dials of
		// other UDP or IPv6 addresses failed before.
		libp2p.UDPBlackHoleSuccessCounter(nil),
		libp2p.IPv6BlackHoleSuccessCounter(nil),
	)
	if err != nil {
		_ = rm.Close()
		_ = cm.Close()
		return nil, fmt.Errorf("start libp2p host: %w", err)
	}
	if err := h.Network().Listen(m.listen...); err != nil {
		_ = h.Close()
		return nil, fmt.Errorf("start libp2p host: no listen address could be bound: %w", err)
	}
	return h, nil
}

// Stop leaves the gossip topic, stops dialing and closes the host with all
// its connections.
func (m *Mesh) Stop(ctx context.Context) error {
	m.mu.Lock()
	h, g, trace, cancel := m.host, m.gossip, m.trace, m.cancel
	m.host, m.gossip, m.trace, m.cancel, m.dialers = nil, nil, nil, nil, nil
	m.mu.Unlock()
	if h == nil {
		return nil
	}
	cancel()
	// The watcher no longer sees the disconnects closing the host causes.
	for _, id := range h.Network().Peers() {
		m.disconnectedFrom(id)
	}
	g.Close()
	err := h.Close()
	m.connectedGauge().Set(0)
	// Validations still running may write a last line or drop it.
	if terr := trace.Close(); terr != nil {
		m.log.Warn("closing the event trace failed", "error", terr)
	}

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("waiting for mesh goroutines: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("close libp2p host: %w", err)
	}
	return nil
}

// Ready reports whether the host listens. Having no peers does not make
// the mesh unready; Detail reports it.
func (m *Mesh) Ready() error {
	h := m.currentHost()
	if h == nil {
		return errors.New("host not started")
	}
	if len(h.Network().ListenAddresses()) == 0 {
		return errors.New("not listening")
	}
	return nil
}

// Detail summarizes the connected peers; zero peers is a degraded state.
func (m *Mesh) Detail() string {
	if m.currentHost() == nil {
		return ""
	}
	c := m.PeerCounts()
	summary := fmt.Sprintf("%d peers connected (%d/%d bootstrap peers)", c.Connected, c.Bootstrap, c.Configured)
	if c.Connected == 0 {
		return "degraded: " + summary
	}
	return summary
}

// PeerCounts counts the mesh's peers.
type PeerCounts struct {
	// Connected counts the connected peers.
	Connected int
	// Bootstrap counts the connected peers among the configured ones.
	Bootstrap int
	// Configured counts the peers the node dials, without this node.
	Configured int
}

// PeerCounts counts the connected and the configured peers; none are
// connected before Start.
func (m *Mesh) PeerCounts() PeerCounts {
	bootstrap := m.peers.Load().bootstrap
	c := PeerCounts{Configured: len(bootstrap)}
	h := m.currentHost()
	if h == nil {
		return c
	}
	c.Connected = len(h.Network().Peers())
	for _, pi := range bootstrap {
		if h.Network().Connectedness(pi.ID) == network.Connected {
			c.Bootstrap++
		}
	}
	return c
}

// Publish stores ev, an event signed by this node, and sends it to the
// mesh; see gossip.Gossip.Publish. It fails while the mesh is not started.
func (m *Mesh) Publish(ctx context.Context, ev *obieproto.Event) error {
	m.mu.Lock()
	g := m.gossip
	m.mu.Unlock()
	if g == nil {
		return errors.New("mesh not started")
	}
	return g.Publish(ctx, ev)
}

// Pass sends ev, which another part of the node stored, to the peers as it
// is; see gossip.Gossip.Pass. It fails while the mesh is not started.
func (m *Mesh) Pass(ctx context.Context, ev *obieproto.Event) error {
	m.mu.Lock()
	g := m.gossip
	m.mu.Unlock()
	if g == nil {
		return errors.New("mesh not started")
	}
	return g.Pass(ctx, ev)
}

// Publishes reports whether the node sends its own reports to its peers
// (mesh.publish).
func (m *Mesh) Publishes() bool { return !m.opts.Silent }

// Held reports whether this node's event with the ID id waits to be sent:
// for a peer to join the topic, or for its turn (ADR 0050).
func (m *Mesh) Held(id string) bool {
	m.mu.Lock()
	g := m.gossip
	m.mu.Unlock()
	return g != nil && g.Held(id)
}

// Backlog counts this node's events waiting to be sent, or only the
// withdrawals, and estimates how long sending them takes once a peer is on
// the topic; none while the mesh is not running.
func (m *Mesh) Backlog(withdrawals bool) (events int, wait time.Duration) {
	m.mu.Lock()
	g := m.gossip
	m.mu.Unlock()
	if g == nil {
		return 0, 0
	}
	return g.Backlog(withdrawals)
}

// TopicPeers counts the peers on the GossipSub topic, those this node's
// events are sent to; 0 while the mesh is not running.
func (m *Mesh) TopicPeers() int {
	m.mu.Lock()
	g := m.gossip
	m.mu.Unlock()
	if g == nil {
		return 0
	}
	return g.TopicPeers()
}

// ListenAddrs returns the addresses the host listens on, with the ports
// actually bound; nil before Start.
func (m *Mesh) ListenAddrs() []ma.Multiaddr {
	h := m.currentHost()
	if h == nil {
		return nil
	}
	return h.Network().ListenAddresses()
}

func (m *Mesh) currentHost() host.Host {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.host
}

func addrStrings(addrs []ma.Multiaddr) []string {
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out
}
