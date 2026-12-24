package mesh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
)

// smallMemory is the memory of a server on which go-libp2p allows 76 inbound
// connections, 35 of them in their handshake.
const smallMemory = 1536 << 20

// crowd lets strangers from ten addresses hold as many connections to addr
// as they can: 80 with new identities, dialed again when they are lost, and
// 80 that never begin their handshake. A node lets each address open 16
// connections at once and one more every five seconds; loopback, where the
// test runs, is exempt from that, so the crowd keeps to it by itself.
func crowd(t *testing.T, addr string) {
	t.Helper()
	const n, burst, every = 80, 160, 500 * time.Millisecond
	pi, err := peer.AddrInfoFromString(addr)
	if err != nil {
		t.Fatal(err)
	}
	_, tcp, err := manet.DialArgs(pi.Addrs[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	tokens := make(chan struct{}, burst)
	for range burst {
		tokens <- struct{}{}
	}
	wg.Go(func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				select {
				case tokens <- struct{}{}:
				default:
				}
			}
		}
	})
	// again calls hold, which keeps a connection while it can, until the end.
	again := func(hold func()) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-tokens:
					hold()
				}
			}
		})
	}
	for range n {
		h, err := libp2p.New(libp2p.NoListenAddrs, libp2p.DisableRelay(), libp2p.ResourceManager(&network.NullResourceManager{}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		h.Peerstore().AddAddrs(pi.ID, pi.Addrs, time.Hour)
		again(func() {
			dial, done := context.WithTimeout(network.WithForceDirectDial(ctx, "test"), 5*time.Second)
			defer done()
			if _, err := h.Network().DialPeer(dial, pi.ID); err != nil {
				return
			}
			for ctx.Err() == nil && h.Network().Connectedness(pi.ID) == network.Connected {
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
	for range n {
		again(func() {
			conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", tcp)
			if err != nil {
				return
			}
			unhook := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer unhook()
			_, _ = io.Copy(io.Discard, conn)
			_ = conn.Close()
		})
	}
}

func inboundConns(m *Mesh) (n int) {
	for _, c := range m.currentHost().Network().Conns() {
		if c.Stat().Direction == network.DirInbound {
			n++
		}
	}
	return n
}

// openRoom returns the resource manager of a node on a small server, which
// allows 80 inbound connections, and the node, whose configuration lists the
// peers ids.
func openRoom(t *testing.T, membership config.Membership, ids ...*identity.Key) (*Mesh, network.ResourceManager) {
	t.Helper()
	m, err := New(newIdentity(t), Options{Store: newStore(t), Membership: membership, Trust: trusting(ids...)}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	rm, err := newResourceManager(limitsOrDefault(config.Connections{}), smallServer(), m.gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rm.Close() })
	return m, rm
}

func connectAs(t *testing.T, rm network.ResourceManager, n int, id peer.ID) (network.ConnManagementScope, error) {
	t.Helper()
	c, err := rm.OpenConnection(network.DirInbound, true, endpoint(t, n))
	if err != nil {
		t.Fatalf("connection %d: %v", n, err)
	}
	if err := c.SetPeer(id); err != nil {
		c.Done()
		return nil, err
	}
	return c, nil
}

// TestRoomForListedPeers: strangers get three quarters of the inbound
// connections if the mesh is open and somebody is listed, else all of them.
func TestRoomForListedPeers(t *testing.T) {
	listed := newIdentity(t)
	for _, tc := range []struct {
		name       string
		membership config.Membership
		ids        []*identity.Key
		strangers  int
	}{
		{"a peer is listed", config.MembershipOpen, []*identity.Key{listed}, 60},
		{"nobody is listed", config.MembershipOpen, nil, 80},
		// The gate refuses strangers in a closed mesh, all others are listed.
		{"closed mesh", config.MembershipClosed, []*identity.Key{listed}, 80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, rm := openRoom(t, tc.membership, tc.ids...)
			before := refused(strangersFull)
			var conns []network.ConnManagementScope
			for n := range tc.strangers {
				c, err := connectAs(t, rm, n, peer.ID(fmt.Sprintf("stranger-%d", n)))
				if err != nil {
					t.Fatalf("stranger %d: %v", n+1, err)
				}
				conns = append(conns, c)
			}
			if tc.strangers == 80 {
				return
			}
			if _, err := connectAs(t, rm, 100, "one more"); !errors.Is(err, errStrangersFull) {
				t.Errorf("one more stranger: %v, want it refused", err)
			}
			if got := refused(strangersFull) - before; got != 1 {
				t.Errorf("counted %g refusals, want 1", got)
			}
			id, err := peer.Decode(listed.PeerID())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := connectAs(t, rm, 101, id); err != nil {
				t.Errorf("the listed peer: %v", err)
			}
			if got := m.gate.room.excess(); got != 1 {
				t.Errorf("%d strangers have to go, want 1", got)
			}
			// A scope may be released more than once.
			for range 3 {
				conns[0].Done()
				conns[1].Done()
			}
			if _, err := connectAs(t, rm, 102, "one more"); err != nil {
				t.Errorf("a stranger after two left: %v", err)
			}
			if _, err := connectAs(t, rm, 103, "yet another"); err == nil {
				t.Error("released connections count twice")
			}
			if got := m.Refused(); got.Count != 0 {
				t.Errorf("Refused = %+v; strangers with a known ID are no trusted peer", got)
			}
		})
	}
}

// rawConn is an accepted TCP connection.
type rawConn struct {
	manet.Conn
	from   ma.Multiaddr
	closed *int
}

func (c rawConn) RemoteMultiaddr() ma.Multiaddr { return c.from }
func (c rawConn) Close() error                  { *c.closed++; return nil }

// TestHangingHandshakesMakeWay: of the connections a small server allows
// in their handshake, the oldest are closed for new ones, once they had
// their time.
func TestHangingHandshakesMakeWay(t *testing.T) {
	for _, membership := range []config.Membership{config.MembershipOpen, config.MembershipClosed} {
		t.Run(string(membership), func(t *testing.T) { testHangingHandshakes(t, membership) })
	}
}

func testHangingHandshakes(t *testing.T, membership config.Membership) {
	m, rm := openRoom(t, membership, newIdentity(t))
	var closed int
	accept := func(n int) error {
		c := rawConn{from: endpoint(t, n), closed: &closed}
		if !m.gate.InterceptAccept(c) {
			t.Fatal("not accepted")
		}
		_, err := rm.OpenConnection(network.DirInbound, true, c.from)
		return err
	}
	most := m.gate.room.handshakes
	for n := range most {
		if err := accept(n); err != nil {
			t.Fatalf("connection %d: %v", n+1, err)
		}
	}
	if closed != 0 {
		t.Errorf("%d young handshakes were closed", closed)
	}
	if err := accept(most); err == nil {
		t.Error("no limit on handshakes")
	}
	if len(m.gate.room.pending) != most {
		t.Errorf("%d handshakes noted, want %d: the refused one is none", len(m.gate.room.pending), most)
	}
	before := refused(handshakeSlow)
	for i := range 5 {
		m.gate.room.pending[i].at = time.Now().Add(-handshakeTime)
	}
	_ = accept(most + 1)
	if got := refused(handshakeSlow) - before; closed != 5 || got != 5 {
		t.Errorf("closed %d hanging handshakes and counted %g, want 5", closed, got)
	}
	if got := m.Refused(); got.Count != 7 || got.LastReason != string(connectionLimit) {
		t.Errorf("Refused = %+v, want 7, the last at the connection limit", got)
	}
	m.gate.room.refusals[0].minute -= int64(refusedWindow / time.Minute)
	if got := m.Refused(); got != (Refused{}) {
		t.Errorf("Refused after ten minutes = %+v", got)
	}
}

// TestQUICHandshakesLeaveRoom: the node cannot end a QUIC handshake that
// hangs, so those get a quarter of the room and TCP connections the rest.
func TestQUICHandshakesLeaveRoom(t *testing.T) {
	listed := newIdentity(t)
	id, err := peer.Decode(listed.PeerID())
	if err != nil {
		t.Fatal(err)
	}
	overQUIC := func(n int) ma.Multiaddr {
		ip, _ := ma.SplitFirst(endpoint(t, n))
		return ip.Encapsulate(ma.StringCast("/udp/4001/quic-v1"))
	}
	for _, membership := range []config.Membership{config.MembershipOpen, config.MembershipClosed} {
		t.Run(string(membership), func(t *testing.T) {
			m, rm := openRoom(t, membership, listed)
			for n := range 60 { // the strangers of an open mesh
				if _, err := connectAs(t, rm, n, peer.ID(fmt.Sprintf("stranger-%d", n))); err != nil {
					t.Fatal(err)
				}
			}
			var conns []network.ConnManagementScope
			for n := range 40 {
				if c, err := rm.OpenConnection(network.DirInbound, false, overQUIC(100+n)); err == nil {
					conns = append(conns, c)
				} else if !errors.Is(err, network.ErrResourceLimitExceeded) {
					t.Fatal(err)
				}
			}
			if len(conns) != 5 {
				t.Fatalf("%d QUIC handshakes at once, want a quarter of 20", len(conns))
			}
			if _, err := connectAs(t, rm, 200, id); err != nil {
				t.Errorf("the listed peer over TCP: %v", err)
			}
			// One proves its peer, one gives up, each more than once.
			if err := conns[0].SetPeer(id); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				conns[0].Done()
				conns[1].Done()
			}
			if got := m.gate.room.quic; got != 3 {
				t.Errorf("%d QUIC handshakes counted, want 3", got)
			}
		})
	}
}

// TestReloadMakesRoom: strangers may take every connection of a node that
// lists nobody; once a reload lists a peer, some have to go.
func TestReloadMakesRoom(t *testing.T) {
	idNode, idPeer := newIdentity(t), newIdentity(t)
	node := startMesh(t, idNode, quick(Options{Limits: config.Connections{Low: 4, High: 8, MaxInbound: 8}}))
	addr := addrOf(t, node, idNode, codeTCP)
	for range 8 {
		startMesh(t, newIdentity(t), quick(Options{Bootstrap: []string{addr}}))
	}
	waitFor(t, 10*time.Second, "eight strangers", func() bool { return inboundConns(node) == 8 })
	before := testutil.ToFloat64(peersTrimmed.WithLabelValues(trimmedForListed))
	if err := node.SetPeers(Peering{Trust: trusting(idPeer)}); err != nil {
		t.Fatal(err)
	}
	startMesh(t, idPeer, quick(Options{Bootstrap: []string{addr}}))
	waitFor(t, 10*time.Second, "the listed peer to connect", func() bool { return connectedTo(node, idPeer) })
	if got := testutil.ToFloat64(peersTrimmed.WithLabelValues(trimmedForListed)) - before; got < 2 {
		t.Errorf("counted %g closed connections, want at least 2", got)
	}
}

// TestTrustedPeerGetsInAmongStrangers: strangers hold every connection a
// small server gives them, and keep trying. A trusted peer, whose address
// the server does not know, gets in, and the limit on connections holds.
func TestTrustedPeerGetsInAmongStrangers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits config.Connections
		most   int
	}{
		{"default settings, 1.5 GB", config.Connections{}, 76},
		{"set by the operator", config.Connections{Low: 10, High: 20, MaxInbound: 24}, 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idNode, idPeer := newIdentity(t), newIdentity(t)
			node := startMesh(t, idNode, quick(Options{Limits: tc.limits, Trust: trusting(idPeer), Testing: Testing{Memory: smallMemory}}))
			addr := addrOf(t, node, idNode, codeTCP)
			crowd(t, addr)
			waitFor(t, 20*time.Second, "the strangers to fill the node", func() bool { return inboundConns(node) >= tc.most*3/4 })
			time.Sleep(time.Second)

			startMesh(t, idPeer, Options{Listen: []string{"/ip4/127.0.0.1/tcp/0"}, Bootstrap: []string{addr}})
			waitFor(t, 45*time.Second, "the trusted peer to connect", func() bool {
				if n := inboundConns(node); n > tc.most {
					t.Fatalf("%d inbound connections, more than %d", n, tc.most)
				}
				return connectedTo(node, idPeer)
			})
			stays(t, "the trusted peer's connection", func() bool { return connectedTo(node, idPeer) })
		})
	}
}
