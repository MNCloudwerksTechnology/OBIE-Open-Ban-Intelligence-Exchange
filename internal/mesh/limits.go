package mesh

import (
	"errors"
	"strings"
	"sync"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	"github.com/libp2p/go-libp2p/p2p/protocol/ping"
	"github.com/libp2p/go-libp2p/x/rate"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// limitsOrDefault returns l with the defaults for its zero fields.
func limitsOrDefault(l config.Connections) config.Connections {
	d := config.Default().Mesh.Connections
	if l.High == 0 {
		l.High = d.High
	}
	if l.Low == 0 {
		l.Low = min(d.Low, l.High)
	}
	if l.PerAddress == 0 {
		l.PerAddress = d.PerAddress
	}
	return l
}

// streamWindow is the receive window that go-libp2p reserves for a stream,
// whether data waits in it or not; memoryPerConn is the least memory, by the
// same account, that the limits leave to every inbound connection. A peer at
// rest takes two streams, 0.5 MiB; the process needs far less for it.
const (
	streamWindow  = 256 << 10
	memoryPerConn = 8 * streamWindow
)

// resourceLimits returns go-libp2p's resource limits for the connections c
// allows. At the defaults they are go-libp2p's own, which grow with the
// memory of the server. go-libp2p allows 64 inbound connections plus 64 for
// each GiB it may use, and scales streams, protocols and services with the
// same GiB. So for a set number of inbound connections, the limits are
// those of the memory that belongs to it, whatever memory the server or its
// container has (ADR 0055). auto are go-libp2p's own limits for this server.
func resourceLimits(c config.Connections, auto rcmgr.ConcreteLimitConfig) rcmgr.ConcreteLimitConfig {
	system := auto.ToPartialLimitConfig().System

	inbound := c.MaxInbound
	if inbound == 0 {
		if c.High <= config.DefaultConnectionsHigh {
			return auto
		}
		inbound = max(c.High, int(system.ConnsInbound))
	}
	const base, perGiB = 64, 64
	gib := (max(inbound-base, 0) + perGiB - 1) / perGiB
	limits := libraryLimits().Scale(int64(gib)<<30, 0)

	// The memory go-libp2p may use stays what the server's memory allows,
	// but not less than the connections need. A reserve for the connections
	// this node opens comes on top of the inbound ones. After a restart of
	// the node all its peers come back at once, so every inbound connection
	// may be in its handshake.
	total := inbound + int(system.ConnsOutbound)
	fds := rcmgr.LimitVal(max(int(system.FD), total))
	// Each peer opens an identify and a ping stream now and then, and this
	// node opens as many to it; go-libp2p's limits for these services are for
	// a part of the peers at a time only. A refused identify stream leaves a
	// peer without gossip.
	perPeer := func(streams int) rcmgr.ResourceLimits {
		return rcmgr.ResourceLimits{
			StreamsInbound:  rcmgr.LimitVal(total * streams),
			StreamsOutbound: rcmgr.LimitVal(total * streams),
			Streams:         rcmgr.LimitVal(total * 2 * streams),
			Memory:          rcmgr.LimitVal64(int64(total) * 2 * int64(streams) * streamWindow),
		}
	}
	partial := rcmgr.PartialLimitConfig{
		Service:  map[string]rcmgr.ResourceLimits{identify.ServiceName: perPeer(2), ping.ServiceName: perPeer(1)},
		Protocol: map[protocol.ID]rcmgr.ResourceLimits{identify.ID: perPeer(1), identify.IDPush: perPeer(1), ping.ID: perPeer(1)},
		System: rcmgr.ResourceLimits{
			ConnsInbound:  rcmgr.LimitVal(inbound),
			ConnsOutbound: system.ConnsOutbound,
			Conns:         rcmgr.LimitVal(total),
			FD:            fds,
			Memory:        max(system.Memory, rcmgr.LimitVal64(int64(inbound)*memoryPerConn)),
		},
		Transient: rcmgr.ResourceLimits{
			ConnsInbound: rcmgr.LimitVal(inbound),
			Conns:        rcmgr.LimitVal(total),
			FD:           fds,
		},
	}
	return partial.Build(limits)
}

// libraryLimits are go-libp2p's own limits, to be scaled.
func libraryLimits() *rcmgr.ScalingLimitConfig {
	limits := rcmgr.DefaultLimits
	libp2p.SetDefaultServiceLimits(&limits)
	return &limits
}

// newResourceManager returns the resource manager for the limits c on a
// server with go-libp2p's own limits auto. It counts every connection it
// refuses at g.
func newResourceManager(c config.Connections, auto rcmgr.ConcreteLimitConfig, g *gate) (network.ResourceManager, error) {
	limits := resourceLimits(c, auto)
	rm, err := rcmgr.NewResourceManager(rcmgr.NewFixedLimiter(limits), addressLimits(c.PerAddress)...)
	if err != nil {
		return nil, err
	}
	limited, ok := rm.(limitedResourceManager)
	if !ok {
		_ = rm.Close()
		return nil, errors.New("go-libp2p's resource manager does not tell its connection limit")
	}
	set := limits.ToPartialLimitConfig()
	g.room.inbound, g.room.handshakes = int(set.System.ConnsInbound), int(set.Transient.ConnsInbound)
	return refusalCounter{limited, g}, nil
}

// addressLimits returns the options that allow perAddress connections from
// an IPv4 address or an IPv6 /56 network, eight times as many from an IPv6
// /48, and proportionally many new connections per second. For the default
// they are go-libp2p's own limits.
func addressLimits(perAddress int) []rcmgr.Option {
	if perAddress == config.DefaultConnectionsPerAddress {
		return nil
	}
	unlimited := func(prefixes []rcmgr.NetworkPrefixLimit) (out []rate.PrefixLimit) {
		for _, p := range prefixes {
			out = append(out, rate.PrefixLimit{Prefix: p.Network})
		}
		return out
	}
	// go-libp2p allows twice the connections at once and one more every
	// five seconds for each eight.
	perSecond := 0.2 * float64(perAddress) / config.DefaultConnectionsPerAddress
	return []rcmgr.Option{
		rcmgr.WithLimitPerSubnet(
			[]rcmgr.ConnLimitPerSubnet{{PrefixLength: 32, ConnCount: perAddress}},
			[]rcmgr.ConnLimitPerSubnet{{PrefixLength: 56, ConnCount: perAddress}, {PrefixLength: 48, ConnCount: 8 * perAddress}},
		),
		rcmgr.WithConnRateLimiters(&rate.Limiter{
			// Loopback, as in go-libp2p.
			NetworkPrefixLimits: append(unlimited(rcmgr.DefaultNetworkPrefixLimitV4), unlimited(rcmgr.DefaultNetworkPrefixLimitV6)...),
			SubnetRateLimiter: rate.SubnetLimiter{
				IPv4SubnetLimits: []rate.SubnetLimit{{PrefixLength: 32, Limit: rate.Limit{RPS: perSecond, Burst: 2 * perAddress}}},
				IPv6SubnetLimits: []rate.SubnetLimit{
					{PrefixLength: 56, Limit: rate.Limit{RPS: perSecond, Burst: 2 * perAddress}},
					{PrefixLength: 48, Limit: rate.Limit{RPS: 2.5 * perSecond, Burst: 10 * perAddress}},
				},
				GracePeriod: connGracePeriod,
			},
		}),
	}
}

// limitedResourceManager is a resource manager that tells its connection
// limit, which go-libp2p compares with the marks of the connection manager.
type limitedResourceManager interface {
	network.ResourceManager
	connmgr.GetConnLimiter
}

// refusalCounter is a resource manager that counts the connections it
// refuses, by reason.
type refusalCounter struct {
	limitedResourceManager
	gate *gate
}

// OpenConnection reserves the resources of a new connection.
func (r refusalCounter) OpenConnection(dir network.Direction, usefd bool, endpoint ma.Multiaddr) (network.ConnManagementScope, error) {
	// go-libp2p asks before the QUIC handshake, and offers no way to end it.
	quic := dir == network.DirInbound && isQUIC(endpoint) && r.gate.peers.Load().expects
	if quic && !r.gate.room.mayBeginQUIC() {
		r.gate.refuse(dir, "", endpoint, connectionLimit)
		return nil, network.ErrResourceLimitExceeded
	}
	scope, err := r.limitedResourceManager.OpenConnection(dir, usefd, endpoint)
	if err != nil {
		if quic {
			r.gate.room.endQUIC()
		}
		r.gate.refuse(dir, "", endpoint, limitRefusal(err))
	}
	if dir == network.DirInbound {
		r.gate.room.opened(endpoint, err == nil)
	}
	if err != nil {
		return nil, err
	}
	return &peerCounter{ConnManagementScope: scope, dir: dir, endpoint: endpoint, gate: r.gate, quic: quic}, nil
}

func isQUIC(addr ma.Multiaddr) bool {
	_, err := addr.ValueForProtocol(ma.P_QUIC_V1)
	return err == nil
}

// peerCounter is the scope of a connection. After the handshake, when its
// peer is known, it refuses the connection if there is no room for a
// stranger, and counts it as refused then or if the peer has too many
// already.
type peerCounter struct {
	network.ConnManagementScope
	dir      network.Direction
	endpoint ma.Multiaddr
	gate     *gate

	// mu guards what the room counts of the connection.
	mu           sync.Mutex
	proven, done bool
	// quic is set while the connection counts as a QUIC handshake.
	quic bool
}

// errStrangersFull refuses a stranger.
var errStrangersFull = errors.New("the remaining connections are kept for the peers this node lists")

// SetPeer assigns the connection to the peer id.
func (p *peerCounter) SetPeer(id peer.ID) error {
	if p.dir == network.DirInbound && !p.prove(id) {
		p.gate.refuse(p.dir, id, p.endpoint, strangersFull)
		return errStrangersFull
	}
	err := p.ConnManagementScope.SetPeer(id)
	if err != nil {
		p.gate.refuse(p.dir, id, p.endpoint, peerLimit)
	}
	return err
}

// prove takes the connection's place in the room.
func (p *peerCounter) prove(id peer.ID) bool {
	peers := p.gate.peers.Load()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done || p.proven {
		return true
	}
	p.endQUIC()
	p.proven = p.gate.room.prove(p.endpoint, peers.keepsRoom && !peers.lists(id))
	return p.proven
}

// Done releases the connection. It may be called more than once.
func (p *peerCounter) Done() {
	p.ConnManagementScope.Done()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endQUIC()
	if p.dir == network.DirInbound && !p.done {
		p.gate.room.closed(p.endpoint, p.proven)
	}
	p.done = true
}

// endQUIC ends the QUIC handshake, if there is one. The caller holds p.mu.
func (p *peerCounter) endQUIC() {
	if p.quic {
		p.gate.room.endQUIC()
		p.quic = false
	}
}

// limitRefusal says which limit made OpenConnection fail with err.
// go-libp2p has error values for its connection and memory limits only; the
// two others differ in their text, which TestLimitsRefuse pins.
func limitRefusal(err error) refusal {
	switch text := err.Error(); {
	case errors.Is(err, network.ErrResourceLimitExceeded):
		return connectionLimit
	case strings.Contains(text, "connections per ip limit"):
		return addressLimit
	case strings.Contains(text, "rate limit"):
		return addressRate
	default:
		return otherLimit
	}
}

// decayingConnManager is a connection manager with decaying tags. GossipSub
// asks for them with a type assertion, and with them values the peers that
// deliver events, so that others are trimmed first.
type decayingConnManager interface {
	connmgr.ConnManager
	connmgr.Decayer
}

// trimCounter is a connection manager that counts the connections it trims.
type trimCounter struct {
	decayingConnManager
	// knownOnly ignores GossipSub's wish to protect the peers in its mesh.
	// A hub takes every peer into it, so none would be left to trim, and
	// strangers could fill the hub until it refuses the peers it knows.
	knownOnly bool
}

// Protect keeps the connection manager from trimming peer id.
func (t trimCounter) Protect(id peer.ID, tag string) {
	if !t.knownOnly || tag == knownTag {
		t.decayingConnManager.Protect(id, tag)
	}
}

// Notifee returns the notifiee that tells the connection manager about the
// host's connections. It hands each one over as a trimmedConn: closing its
// connections is the only thing the manager does with them.
func (t trimCounter) Notifee() network.Notifiee {
	return trimNotifiee{t.decayingConnManager.Notifee()}
}

type trimNotifiee struct{ network.Notifiee }

func (n trimNotifiee) Connected(net network.Network, c network.Conn) {
	n.Notifiee.Connected(net, trimmedConn{c})
}

func (n trimNotifiee) Disconnected(net network.Network, c network.Conn) {
	n.Notifiee.Disconnected(net, trimmedConn{c})
}

// trimmedConn is a connection that counts being trimmed. Two of the same
// connection are equal, as the connection manager needs.
type trimmedConn struct{ network.Conn }

// CloseWithError closes the connection.
func (c trimmedConn) CloseWithError(code network.ConnErrorCode) error {
	if code == network.ConnGarbageCollected && !c.IsClosed() {
		peersTrimmed.WithLabelValues(trimmedAboveHigh).Inc()
	}
	return c.Conn.CloseWithError(code)
}
