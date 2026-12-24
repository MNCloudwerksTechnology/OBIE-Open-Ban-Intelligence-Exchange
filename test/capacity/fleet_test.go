//go:build capacity && linux

package capacity

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/gossip"
	"github.com/MNCloudwerksTechnology/obie/internal/mesh"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// key is a client's identity in memory.
type key struct {
	private ed25519.PrivateKey
	peerID  string
}

func newKey(i int) (*key, error) {
	seed := sha256.Sum256(fmt.Appendf(nil, "obie capacity client %d", i))
	private := ed25519.NewKeyFromSeed(seed[:])
	id, err := obieproto.PeerIDFromPublicKey(private.Public().(ed25519.PublicKey))
	return &key{private, id}, err
}

func (k *key) PeerID() string               { return k.peerID }
func (k *key) PublicKey() ed25519.PublicKey { return k.private.Public().(ed25519.PublicKey) }
func (k *key) Sign(msg []byte) []byte       { return ed25519.Sign(k.private, msg) }

// seenStore is a client's store. It remembers the IDs of the events it
// took and its own events that wait to be sent, which is all that the mesh
// asks of a store; the rest of the interface is not there.
type seenStore struct {
	store.Store
	mu    sync.Mutex
	seen  map[string]struct{}
	queue []*obieproto.Event
}

func (s *seenStore) PutOutgoing(ev *obieproto.Event) (bool, error) {
	accepted, err := s.Put(ev)
	s.mu.Lock()
	defer s.mu.Unlock()
	if accepted {
		s.queue = append(s.queue, ev)
	}
	return accepted, err
}

func (s *seenStore) NextOutgoing() (*obieproto.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return nil, store.ErrNotFound
	}
	return s.queue[0], nil
}

func (s *seenStore) Sent(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = slices.DeleteFunc(s.queue, func(ev *obieproto.Event) bool { return ev.ID == id })
	return nil
}

func (s *seenStore) Waiting(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.queue, func(ev *obieproto.Event) bool { return ev.ID == id })
}

func (s *seenStore) Outgoing() store.Outgoing {
	s.mu.Lock()
	defer s.mu.Unlock()
	return store.Outgoing{Reports: len(s.queue)}
}

func (s *seenStore) Put(ev *obieproto.Event) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[ev.ID]; ok {
		return false, nil
	}
	s.seen[ev.ID] = struct{}{}
	return true, nil
}

func (s *seenStore) Seen(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.seen[id]
	return ok, nil
}

// client is one server of the fleet: a libp2p host with obied's mesh and
// gossip, connected to every hub.
type client struct {
	key  *key
	mesh *mesh.Mesh
	// hubs counts the hubs it is connected to.
	hubs atomic.Int32
	// verdicts are its verdicts that it has not revoked; only the traffic
	// touches them.
	mu       sync.Mutex
	verdicts []*obieproto.Event
}

// clientSet is a set of clients by index, added to concurrently.
type clientSet []atomic.Uint64

func (s clientSet) add(i int)      { s[i/64].Or(1 << (i % 64)) }
func (s clientSet) has(i int) bool { return s[i/64].Load()&(1<<(i%64)) != 0 }

// sent is an event of the traffic and whom it reached.
type sent struct {
	at      time.Time
	phase   *phase
	revokes bool
	// expected are the clients connected to a hub when it was published,
	// without its publisher; got are those that accepted it.
	expected, got clientSet
}

// fleet is every client, and what it was sent.
type fleet struct {
	clients []*client
	events  sync.Map // event ID → *sent
	// disconnects counts the connections to a hub that a client lost.
	disconnects atomic.Int64
	// stall is the longest that this process, or the machine, kept a
	// goroutine waiting for its turn since watch last looked. libp2p gives a
	// connection up when a peer is silent for 10 seconds.
	stall      atomic.Int64
	outcomes   [2]atomic.Int64 // rate limited, invalid
	numbers    atomic.Uint32
	eventBytes atomic.Int64
	eventCount atomic.Int64
	failed     atomic.Int64
}

// newFleet creates n clients with their keys; start starts them.
func newFleet(t *testing.T, n int) *fleet {
	t.Helper()
	f := &fleet{}
	for i := range n {
		k, err := newKey(i)
		if err != nil {
			t.Fatal(err)
		}
		f.clients = append(f.clients, &client{key: k})
	}
	return f
}

// watchStalls measures f.stall until ctx ends.
func (f *fleet) watchStalls(ctx context.Context) {
	const every = 50 * time.Millisecond
	for ctx.Err() == nil {
		asleep := time.Now()
		time.Sleep(every)
		if late := int64(time.Since(asleep) - every); late > f.stall.Load() {
			f.stall.Store(late)
		}
	}
}

// start starts the clients, which connect to the hubs at bootstrap, evenly
// over the time in.
func (f *fleet) start(t *testing.T, bootstrap []string, in time.Duration) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for i, c := range f.clients {
		m, err := mesh.New(c.key, mesh.Options{
			Bootstrap: bootstrap, Store: &seenStore{seen: map[string]struct{}{}},
			Connections: func(ev mesh.Connection) {
				if ev.Connected {
					c.hubs.Add(1)
				} else {
					c.hubs.Add(-1)
					f.disconnects.Add(1)
				}
			},
			Testing: mesh.Testing{
				NewHost: func(key crypto.PrivKey, cm connmgr.ConnManager) (host.Host, error) {
					return newHost(key, cm, clientAddr(i))
				},
				Gossip: gossip.Testing{Observe: func(id string, _ peer.ID, o gossip.Outcome) { f.observe(i, id, o) }},
			},
		}, log)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Start(context.Background()); err != nil {
			t.Fatalf("client %d: %v", i, err)
		}
		c.mesh = m
		time.Sleep(in / time.Duration(len(f.clients)))
	}
	t.Cleanup(func() {
		var wg sync.WaitGroup
		for _, c := range f.clients {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = c.mesh.Stop(ctx)
			})
		}
		wg.Wait()
	})
}

// newHost returns a client's libp2p host as obied creates it, except that it
// opens its connections from addr, and only over TCP: every client is on
// the same machine, whose routes would choose one address for all.
func newHost(key crypto.PrivKey, cm connmgr.ConnManager, addr netip.Addr) (host.Host, error) {
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: addr.AsSlice()}}
	return libp2p.New(
		libp2p.Identity(key),
		libp2p.ListenAddrStrings(fmt.Sprintf("/ip4/%s/tcp/4001", addr)),
		libp2p.Transport(tcp.NewTCPTransport, tcp.WithDialerForAddr(func(ma.Multiaddr) (tcp.ContextDialer, error) { return dialer, nil })),
		libp2p.Security(noise.ID, noise.New),
		libp2p.Muxer(yamux.ID, yamux.DefaultTransport),
		libp2p.ConnectionManager(cm),
		libp2p.UserAgent("obie-capacity"),
		libp2p.DisableRelay(),
		libp2p.DisableMetrics(),
	)
}

// observe records that client i took the event id.
func (f *fleet) observe(i int, id string, o gossip.Outcome) {
	switch o {
	case gossip.Accepted:
	case gossip.Duplicate:
		return
	case gossip.RateLimited:
		f.outcomes[0].Add(1)
		return
	default:
		f.outcomes[1].Add(1)
		return
	}
	v, ok := f.events.Load(id)
	if !ok {
		return
	}
	s := v.(*sent)
	s.got.add(i)
	s.phase.latency.add(time.Since(s.at))
}

// connected counts the clients connected to at least hubs hubs.
func (f *fleet) connected(hubs int) (n int) {
	for _, c := range f.clients {
		if int(c.hubs.Load()) >= hubs {
			n++
		}
	}
	return n
}

// publish lets client i report an address, or withdraw an earlier report.
func (f *fleet) publish(p *phase, i int, revoke bool) error {
	c := f.clients[i]
	now := time.Now()
	c.mu.Lock()
	var ev *obieproto.Event
	if n := len(c.verdicts); revoke && n > 0 {
		ev = c.key.revocation(now, c.verdicts[n-1])
		c.verdicts = c.verdicts[:n-1]
	} else {
		ev = c.key.verdict(now, f.numbers.Add(1))
		c.verdicts = append(c.verdicts, ev)
	}
	c.mu.Unlock()
	if err := obieproto.Sign(ev, c.key.private); err != nil {
		return err
	}
	if data, err := json.Marshal(ev); err == nil {
		f.eventBytes.Add(int64(len(data)))
		f.eventCount.Add(1)
	}
	words := (len(f.clients) + 63) / 64
	s := &sent{at: now, phase: p, revokes: ev.Type == obieproto.TypeRevoke, expected: make(clientSet, words), got: make(clientSet, words)}
	for j, other := range f.clients {
		if j != i && other.hubs.Load() > 0 {
			s.expected.add(j)
		}
	}
	f.events.Store(ev.ID, s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.mesh.Publish(ctx, ev)
}

// traffic lets random clients publish rate events per second, at the times
// of a Poisson process, until ctx ends. One in ten withdraws an earlier
// report. Every interval, burst clients also publish at the same moment, as
// when a scan reaches much of the fleet.
func (f *fleet) traffic(ctx context.Context, p *phase, rate float64, burst int, interval time.Duration) {
	var wg sync.WaitGroup
	defer wg.Wait()
	publish := func(i int, revoke bool) {
		wg.Go(func() {
			if err := f.publish(p, i, revoke); err != nil {
				f.failed.Add(1)
			}
		})
	}
	bursts := time.NewTicker(interval)
	defer bursts.Stop()
	next := time.NewTimer(0)
	defer next.Stop()
	at := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-bursts.C:
			for _, i := range rand.Perm(len(f.clients))[:min(burst, len(f.clients))] { // #nosec G404 -- a workload, not a secret.
				publish(i, false)
			}
		case <-next.C:
			publish(rand.IntN(len(f.clients)), rand.IntN(10) == 0)                                // #nosec G404 -- a workload, not a secret.
			at = at.Add(time.Duration(-math.Log(1-rand.Float64()) / rate * float64(time.Second))) // #nosec G404 -- a workload, not a secret.
			next.Reset(time.Until(at))
		}
	}
}

// verdict returns the unsigned verdict on the n-th address that Fail2Ban's
// action would report.
func (k *key) verdict(now time.Time, n uint32) *obieproto.Event {
	base := netip.MustParseAddr("11.0.0.0").As4()
	binary.BigEndian.PutUint32(base[:], binary.BigEndian.Uint32(base[:])+n)
	hash := sha256.Sum256(base[:])
	return &obieproto.Event{
		ID: obieproto.NewID(now), Spec: obieproto.Spec, Type: obieproto.TypeVerdict, IssuedAt: obieproto.NewTimestamp(now),
		Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: netip.AddrFrom4(base).String(), Scope: "/32"},
		Protocol:  "ssh",
		Evidence:  &obieproto.Evidence{Events: 6, Reason: "password_bruteforce", LogHash: "sha256:" + hex.EncodeToString(hash[:])},
		Verdict:   &obieproto.Verdict{SuggestedAction: obieproto.ActionBan, Confidence: 0.8, TTLSeconds: 24 * 3600},
		Publisher: obieproto.Publisher{PeerID: k.peerID},
	}
}

func (k *key) revocation(now time.Time, v *obieproto.Event) *obieproto.Event {
	return &obieproto.Event{
		ID: obieproto.NewID(now), Spec: obieproto.Spec, Type: obieproto.TypeRevoke, IssuedAt: obieproto.NewTimestamp(now),
		Indicator: v.Indicator, Revokes: v.ID, Reason: "false_positive", Publisher: obieproto.Publisher{PeerID: k.peerID},
	}
}

// delivery is what became of the events of one kind in a phase.
type delivery struct {
	events, expected, missing int
	// worst is the most clients one event missed.
	worst int
}

func (d delivery) share() float64 {
	if d.expected == 0 {
		return math.NaN()
	}
	return 1 - float64(d.missing)/float64(d.expected)
}

// deliveries counts what became of the verdicts and revocations of p.
func (f *fleet) deliveries(p *phase) (verdicts, revocations delivery) {
	f.events.Range(func(_, v any) bool {
		s := v.(*sent)
		if s.phase != p {
			return true
		}
		d := &verdicts
		if s.revokes {
			d = &revocations
		}
		d.events++
		missing := 0
		for i := range f.clients {
			if s.expected.has(i) {
				d.expected++
				if !s.got.has(i) {
					missing++
				}
			}
		}
		d.missing += missing
		d.worst = max(d.worst, missing)
		return true
	})
	return verdicts, revocations
}

// histogram counts durations in steps of 2 %, up to an hour.
type histogram struct {
	buckets [1024]atomic.Int64
	max     atomic.Int64
}

const histogramStep = 1.02

func (h *histogram) add(d time.Duration) {
	i := 0
	if us := float64(d.Microseconds()); us > 1 {
		i = min(len(h.buckets)-1, int(math.Log(us)/math.Log(histogramStep)))
	}
	h.buckets[i].Add(1)
	for {
		old := h.max.Load()
		if int64(d) <= old || h.max.CompareAndSwap(old, int64(d)) {
			return
		}
	}
}

// quantile returns the upper end of the step that q of the durations are in
// or below.
func (h *histogram) quantile(q float64) time.Duration {
	counts := make([]int64, len(h.buckets))
	var total int64
	for i := range h.buckets {
		counts[i] = h.buckets[i].Load()
		total += counts[i]
	}
	rank := int64(math.Ceil(q * float64(total)))
	var below int64
	i := slices.IndexFunc(counts, func(n int64) bool { below += n; return below >= rank && rank > 0 })
	if i < 0 {
		return 0
	}
	return time.Duration(math.Pow(histogramStep, float64(i+1))) * time.Microsecond
}
