package mesh

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	basicconnmgr "github.com/libp2p/go-libp2p/p2p/net/connmgr"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	"github.com/libp2p/go-libp2p/p2p/protocol/ping"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/mocknet"
)

// hubLimits are the documented settings of a hub for 1,000 servers.
var hubLimits = config.Connections{Low: 1200, High: 1500, MaxInbound: 2000, PerAddress: config.DefaultConnectionsPerAddress}

// smallServer are go-libp2p's own limits on a server with 2 GiB of memory
// that allows a process 1,024 open files: 80 inbound connections.
func smallServer() rcmgr.ConcreteLimitConfig { return libraryLimits().Scale(2<<30/8, 1024/2) }

// TestDefaultLimitsAreThoseOfTheLibrary: a configuration without
// mesh.connections keeps the resource limits of OBIE 0.1.0.
func TestDefaultLimitsAreThoseOfTheLibrary(t *testing.T) {
	for name, c := range map[string]config.Connections{
		"defaults":       config.Default().Mesh.Connections,
		"lower marks":    {Low: 10, High: 20},
		"nothing at all": {},
	} {
		if got := resourceLimits(limitsOrDefault(c), smallServer()); !reflect.DeepEqual(got, smallServer()) {
			t.Errorf("%s: limits differ from go-libp2p's own", name)
		}
	}
	if opts := addressLimits(config.DefaultConnectionsPerAddress); opts != nil {
		t.Error("the default per_address changes go-libp2p's limits")
	}
}

// endpoint returns the TCP endpoint of the n-th address.
func endpoint(t *testing.T, n int) ma.Multiaddr {
	t.Helper()
	b := netip.MustParseAddr("11.0.0.0").As4()
	binary.BigEndian.PutUint32(b[:], binary.BigEndian.Uint32(b[:])+uint32(n)) // #nosec G115 -- n is small.
	return ma.StringCast(fmt.Sprintf("/ip4/%s/tcp/4001", netip.AddrFrom4(b)))
}

func newLimited(t *testing.T, c config.Connections) network.ResourceManager {
	t.Helper()
	m, err := New(newIdentity(t), Options{Store: newStore(t)}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	rm, err := newResourceManager(limitsOrDefault(c), smallServer(), m.gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rm.Close() })
	return rm
}

func refused(why refusal) float64 {
	return testutil.ToFloat64(peersRefused.WithLabelValues(directionInbound, string(why)))
}

// TestLimitsFollowConnections opens as many connections as max_inbound
// allows, each with the streams a peer opens, all in their handshake first,
// as after a restart of the hub. No limit may be in the way before
// max_inbound is, whatever memory the server has.
func TestLimitsFollowConnections(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    config.Connections
		want int
	}{
		{"hub", hubLimits, 2000},
		{"large hub", config.Connections{High: 10_000, MaxInbound: 10_000}, 10_000},
		{"fewer than the library's least", config.Connections{Low: 10, High: 20, MaxInbound: 20}, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rm := newLimited(t, tc.c)
			before := refused(connectionLimit)
			conns := make([]network.ConnManagementScope, tc.want)
			for i := range conns {
				var err error
				if conns[i], err = rm.OpenConnection(network.DirInbound, true, endpoint(t, i)); err != nil {
					t.Fatalf("connection %d: %v", i+1, err)
				}
			}
			if _, err := rm.OpenConnection(network.DirInbound, true, endpoint(t, tc.want)); !errors.Is(err, network.ErrResourceLimitExceeded) {
				t.Errorf("connection %d: %v, want it refused", tc.want+1, err)
			}
			if got := refused(connectionLimit) - before; got != 1 {
				t.Errorf("counted %g refusals, want 1", got)
			}
			for i, c := range conns {
				id := peer.ID(fmt.Sprintf("peer-%d", i))
				if err := c.SetPeer(id); err != nil {
					t.Fatalf("peer %d: %v", i+1, err)
				}
				for _, s := range []struct {
					dir     network.Direction
					proto   protocol.ID
					service string
				}{
					{network.DirInbound, "/meshsub/1.3.0", ""},
					{network.DirOutbound, "/meshsub/1.3.0", ""},
					{network.DirInbound, identify.ID, identify.ServiceName},
					{network.DirInbound, identify.IDPush, identify.ServiceName},
					{network.DirOutbound, identify.ID, identify.ServiceName},
					{network.DirInbound, ping.ID, ping.ServiceName},
					{network.DirOutbound, ping.ID, ping.ServiceName},
				} {
					scope, err := rm.OpenStream(id, s.dir)
					if err == nil {
						err = scope.ReserveMemory(256<<10, network.ReservationPriorityAlways)
					}
					if err == nil {
						err = scope.SetProtocol(s.proto)
					}
					if err == nil && s.service != "" {
						err = scope.SetService(s.service)
					}
					if err != nil {
						t.Fatalf("stream %s (%v) of peer %d: %v", s.proto, s.dir, i+1, err)
					}
				}
			}
		})
	}
}

// TestHighRaisesInboundLimit: without max_inbound, a raised high mark is
// reached before connections are refused.
func TestHighRaisesInboundLimit(t *testing.T) {
	rm := newLimited(t, config.Connections{Low: 5000, High: 6000})
	for i := range 6000 {
		if _, err := rm.OpenConnection(network.DirInbound, true, endpoint(t, i)); err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
	}
}

// TestLimitsRefuse: every reason for refusing a connection has its label.
func TestLimitsRefuse(t *testing.T) {
	open := func(rm network.ResourceManager, addr ma.Multiaddr, n int) (scopes []network.ConnManagementScope) {
		for range n {
			if s, err := rm.OpenConnection(network.DirInbound, true, addr); err == nil {
				scopes = append(scopes, s)
			}
		}
		return scopes
	}
	v6 := func(n int) ma.Multiaddr { return ma.StringCast(fmt.Sprintf("/ip6/2a01:4f8:0:%x::1/tcp/4001", n)) }
	for _, tc := range []struct {
		name string
		c    config.Connections
		do   func(rm network.ResourceManager) (allowed int)
		want int
		why  refusal
	}{
		{"one address, default", config.Connections{}, func(rm network.ResourceManager) int {
			return len(open(rm, endpoint(t, 1), 9))
		}, 8, addressLimit},
		{"one address, raised", config.Connections{PerAddress: 500, High: 1000}, func(rm network.ResourceManager) int {
			return len(open(rm, endpoint(t, 1), 501))
		}, 500, addressLimit},
		{"one IPv6 /56, default", config.Connections{}, func(rm network.ResourceManager) int {
			return len(open(rm, v6(1), 4)) + len(open(rm, v6(2), 5))
		}, 8, addressLimit},
		{"one IPv6 /48, raised", config.Connections{PerAddress: 16, High: 1000}, func(rm network.ResourceManager) (n int) {
			for i := range 9 {
				n += len(open(rm, v6(i<<8), 16))
			}
			return n
		}, 128, addressLimit},
		{"reconnecting too fast", config.Connections{}, func(rm network.ResourceManager) (n int) {
			for range 17 {
				for _, s := range open(rm, endpoint(t, 1), 1) {
					n++
					s.Done()
				}
			}
			return n
		}, 16, addressRate},
		{"one peer", config.Connections{PerAddress: 100}, func(rm network.ResourceManager) (n int) {
			for _, s := range open(rm, endpoint(t, 1), 9) {
				if s.SetPeer("one peer") == nil {
					n++
				}
			}
			return n
		}, 8, peerLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rm := newLimited(t, tc.c)
			before := refused(tc.why)
			allowed := tc.do(rm)
			if allowed != tc.want {
				t.Errorf("%d connections allowed, want %d", allowed, tc.want)
			}
			if got := refused(tc.why) - before; got < 1 {
				t.Errorf("obie_peers_refused_total{reason=%q} did not count", tc.why)
			}
		})
	}
	if got := limitRefusal(errors.New("something else")); got != otherLimit {
		t.Errorf("an unknown error is %q", got)
	}
}

// fakeConn is a connection the connection manager can only close.
type fakeConn struct {
	network.Conn
	id     peer.ID
	closed atomic.Bool
	gone   func(network.Conn)
}

func (c *fakeConn) RemotePeer() peer.ID           { return c.id }
func (c *fakeConn) RemoteMultiaddr() ma.Multiaddr { return ma.StringCast("/ip4/10.0.0.2/tcp/4001") }
func (c *fakeConn) Stat() network.ConnStats       { return network.ConnStats{} }
func (c *fakeConn) GetStreams() []network.Stream  { return nil }
func (c *fakeConn) IsClosed() bool                { return c.closed.Load() }
func (c *fakeConn) CloseWithError(network.ConnErrorCode) error {
	if !c.closed.Swap(true) {
		c.gone(c)
	}
	return nil
}

// TestKnownPeersAreNeverTrimmed fills a node above its high mark: it closes
// connections of strangers until those of the low mark are left and counts
// them, and keeps every peer the configuration names, also one a reload
// added. A peer that a reload removed is a stranger.
func TestKnownPeersAreNeverTrimmed(t *testing.T) {
	mn := mocknet.New()
	t.Cleanup(func() { _ = mn.Close() })
	const known, strangers, low = 6, 6, 2
	var peers []peer.ID // the known ones first
	var publishers []config.Publisher
	for range known + strangers {
		id := newIdentity(t).PeerID()
		p, err := peer.Decode(id)
		if err != nil {
			t.Fatal(err)
		}
		peers = append(peers, p)
		publishers = append(publishers, config.Publisher{PeerID: id, Name: "peer"})
	}
	// The mesh's own connection manager spares every peer for a minute.
	basic, err := basicconnmgr.NewConnManager(low, known+low+1, basicconnmgr.WithGracePeriod(0))
	if err != nil {
		t.Fatal(err)
	}
	cm := trimCounter{decayingConnManager: basic}
	hub := startMesh(t, newIdentity(t), Options{
		// At first the list lacks the last known peer and has a stranger.
		Trust: config.Trust{Publishers: append(publishers[:known-1:known-1], publishers[known])},
		Testing: Testing{NewHost: func(key crypto.PrivKey, own connmgr.ConnManager) (host.Host, error) {
			_ = own.Close()
			return mocknetHost(mn, "/ip4/10.0.0.1/tcp/4001", &own)(key, cm)
		}},
	})
	if err := hub.SetPeers(Peering{Trust: config.Trust{Publishers: publishers[:known]}}); err != nil {
		t.Fatal(err)
	}

	before := testutil.ToFloat64(peersTrimmed.WithLabelValues(trimmedAboveHigh))
	var conns []*fakeConn
	for _, id := range peers {
		c := &fakeConn{id: id, gone: func(c network.Conn) { cm.Notifee().Disconnected(nil, c) }}
		conns = append(conns, c)
		cm.Notifee().Connected(nil, c)
	}
	connected := func(of []*fakeConn) (n int) {
		for _, c := range of {
			if !c.IsClosed() {
				n++
			}
		}
		return n
	}
	cm.TrimOpenConns(context.Background())
	if got := connected(conns[:known]); got != known {
		t.Errorf("%d of %d peers named in the configuration are left", got, known)
	}
	if got := connected(conns[known:]); got != low {
		t.Errorf("%d strangers are left, want %d", got, low)
	}
	if got := testutil.ToFloat64(peersTrimmed.WithLabelValues(trimmedAboveHigh)) - before; got != strangers-low {
		t.Errorf("obie_peers_trimmed_total grew by %g, want %d", got, strangers-low)
	}
}

// TestPingDoesNotDial: the latency of a peer that was just trimmed or left is
// no reason to connect to it again.
func TestPingDoesNotDial(t *testing.T) {
	listen := []string{"/ip4/127.0.0.1/tcp/0"}
	a, b := startMesh(t, newIdentity(t), Options{Listen: listen}), startMesh(t, newIdentity(t), Options{Listen: listen})
	from, to := a.currentHost(), b.currentHost()
	from.Peerstore().AddAddrs(to.ID(), to.Addrs(), peerstore.PermanentAddrTTL)
	a.ping(context.Background(), from, to.ID())
	if got := from.Network().Connectedness(to.ID()); got != network.NotConnected {
		t.Errorf("after the ping the peer is %v", got)
	}
}

// TestMeshProtection: GossipSub protects the peers of its mesh, except on a
// hub, whose mesh holds every peer.
func TestMeshProtection(t *testing.T) {
	mn := mocknet.New()
	t.Cleanup(func() { _ = mn.Close() })
	for i, tc := range []struct {
		relayPeers int
		want       bool
	}{{0, true}, {config.DefaultRelayPeers, true}, {config.DefaultRelayPeers + 1, false}} {
		var cm connmgr.ConnManager
		startMesh(t, newIdentity(t), Options{RelayPeers: tc.relayPeers,
			Testing: Testing{NewHost: mocknetHost(mn, fmt.Sprintf("/ip4/10.0.0.%d/tcp/4001", i+1), &cm)}})
		cm.Protect("a peer", "pubsub:topic")
		if got := cm.IsProtected("a peer", ""); got != tc.want {
			t.Errorf("relay_peers %d: a peer of the gossip mesh is protected: %v, want %v", tc.relayPeers, got, tc.want)
		}
	}
}

// TestDeliveriesCountWhenTrimming: GossipSub values the peers that deliver
// events with decaying tags, if the connection manager offers them; the least
// valued strangers are trimmed first.
func TestDeliveriesCountWhenTrimming(t *testing.T) {
	mn := mocknet.New()
	t.Cleanup(func() { _ = mn.Close() })
	for i, relayPeers := range []int{config.DefaultRelayPeers, 100} {
		var cm connmgr.ConnManager
		startMesh(t, newIdentity(t), Options{RelayPeers: relayPeers,
			Testing: Testing{NewHost: mocknetHost(mn, fmt.Sprintf("/ip4/10.0.0.%d/tcp/4001", i+1), &cm)}})
		if _, ok := connmgr.SupportsDecay(cm); !ok {
			t.Errorf("relay_peers %d: the connection manager hides its decaying tags", relayPeers)
		}
	}
}

// TestHubReachesEveryPeer lets one of 25 servers publish through a hub that
// is the only node each of them knows: twice as many as GossipSub's mesh
// takes in by default. It runs in real time, because the race detector of Go
// 1.26 often crashes on libp2p's timers in a synctest bubble.
func TestHubReachesEveryPeer(t *testing.T) {
	mn := mocknet.New()
	t.Cleanup(func() { _ = mn.Close() })
	const leaves, events = 25, 20
	var cm connmgr.ConnManager
	hubID := newIdentity(t)
	hub := startMesh(t, hubID, Options{RelayPeers: 100,
		Testing: Testing{NewHost: mocknetHost(mn, "/ip4/10.0.0.1/tcp/4001", &cm)}})
	var servers []*Mesh
	var stores []interface{ Seen(string) (bool, error) }
	publisher := newIdentity(t)
	for i := range leaves {
		id := publisher
		if i > 0 {
			id = newIdentity(t)
		}
		db := newStore(t)
		stores = append(stores, db)
		servers = append(servers, startMesh(t, id, Options{Store: db,
			InitialBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond,
			Bootstrap: []string{"/ip4/10.0.0.1/tcp/4001/p2p/" + hubID.PeerID()},
			Testing:   Testing{NewHost: mocknetHost(mn, fmt.Sprintf("/ip4/10.0.1.%d/tcp/4001", i+1), &cm)}}))
	}
	if err := mn.LinkAll(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "every server to connect", func() bool { return len(hub.Peers()) == leaves })
	time.Sleep(3 * time.Second) // heartbeats, in which the hub fills its mesh

	var ids []string
	for n := range events {
		ev := signedVerdict(t, publisher, n+1)
		if err := servers[0].Publish(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, ev.ID)
		// A verdict takes the place of one on the same address that waits.
		waitFor(t, 10*time.Second, "the event to be sent", func() bool { return !servers[0].Held(ev.ID) })
	}
	missing := func() (n int) {
		for _, s := range stores {
			for _, id := range ids {
				if ok, err := s.Seen(id); err != nil || !ok {
					n++
				}
			}
		}
		return n
	}
	// What GossipSub only announces is announced for three seconds.
	for deadline := time.Now().Add(10 * time.Second); missing() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d deliveries missing", missing(), leaves*events)
		}
	}
}

// TestRefusalNamesTheAddress: before the handshake only the address tells
// the operator who was refused.
func TestRefusalNamesTheAddress(t *testing.T) {
	var out strings.Builder
	m, err := New(newIdentity(t), Options{Store: newStore(t)}, slog.New(slog.NewJSONHandler(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	m.gate.refuse(network.DirInbound, "", endpoint(t, 1), addressLimit)
	if line := out.String(); !strings.Contains(line, `"address":"/ip4/11.0.0.1/tcp/4001"`) || strings.Contains(line, "peer_id") {
		t.Errorf("logged %s", line)
	}
}
