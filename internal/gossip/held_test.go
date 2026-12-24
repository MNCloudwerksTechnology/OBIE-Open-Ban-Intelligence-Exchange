package gossip

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// newClockedNode is newNode with a clock ahead of time.Now by *ahead.
func newClockedNode(t *testing.T, ahead *atomic.Int64) *node {
	t.Helper()
	return newNodeWith(t, ahead, defaultLimit.Publisher)
}

// newNodeWith is newNode with a clock ahead of time.Now by *ahead and the
// publisher rate limit publishers.
func newNodeWith(t *testing.T, ahead *atomic.Int64, publishers config.TokenBucket) *node {
	t.Helper()
	p := newPublisher(t)
	key, err := crypto.UnmarshalEd25519PrivateKey(p.key)
	if err != nil {
		t.Fatal(err)
	}
	n := &node{publisher: p, host: newHost(t, key), store: newStore(t, p.peerID), metrics: &countingMetrics{}}
	n.gossip, err = New(n.host, Options{
		Store:          n.store,
		PublisherLimit: publishers,
		PeerLimit:      config.TokenBucket{EventsPerSecond: 1000, Burst: 1000},
		Metrics:        n.metrics,
		Now:            func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
	}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.gossip.Close)
	return n
}

// publish publishes ev on n.
func (n *node) publish(t *testing.T, ev *obieproto.Event) {
	t.Helper()
	if err := n.gossip.Publish(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
}

// revocation returns n's signed revocation of v.
func (n *node) revocation(t *testing.T, v *obieproto.Event) *obieproto.Event {
	t.Helper()
	r := &obieproto.Event{
		ID: newID(), Spec: obieproto.Spec, Type: obieproto.TypeRevoke, IssuedAt: obieproto.NewTimestamp(time.Now()),
		Indicator: v.Indicator, Revokes: v.ID, Reason: "false_positive",
		Publisher: obieproto.Publisher{PeerID: n.peerID},
	}
	n.sign(t, r)
	return r
}

// settle waits until from holds nothing any more and a fresh event sent
// after that reached to: whatever from sent before has arrived by then.
func settle(t *testing.T, from, to *node, held ...*obieproto.Event) {
	t.Helper()
	waitFor(t, propagationDeadline, "the held events to be sent", func() bool {
		for _, ev := range held {
			if from.gossip.Held(ev.ID) {
				return false
			}
		}
		return true
	})
	marker := from.verdict(t, time.Now(), 3600)
	from.publish(t, marker)
	waitFor(t, propagationDeadline, "a fresh event on the peer", func() bool { return to.has(marker.ID) })
}

// TestHeldUntilAPeerJoins: events published while no peer is on the topic
// count on the node at once, wait, and reach the first peer that joins,
// in order (ADR 0026).
func TestHeldUntilAPeerJoins(t *testing.T) {
	a := newNode(t)
	v := a.verdict(t, time.Now(), 3600)
	a.publish(t, v)
	r := a.revocation(t, v)
	a.publish(t, r)
	if !a.has(v.ID) || !a.has(r.ID) {
		t.Fatal("the held events are not in the local store")
	}
	if !a.gossip.Held(v.ID) || !a.gossip.Held(r.ID) || a.gossip.TopicPeers() != 0 {
		t.Fatalf("Held = %v, %v, TopicPeers = %d; want both held, no peer", a.gossip.Held(v.ID), a.gossip.Held(r.ID),
			a.gossip.TopicPeers())
	}

	b := newNode(t)
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	waitFor(t, propagationDeadline, "the held verdict and its revocation on the peer", func() bool {
		active, err := b.store.ActiveVerdicts(v.Key(), time.Now())
		return b.has(v.ID) && err == nil && len(active) == 0
	})
	if a.gossip.Held(v.ID) || a.gossip.Held(r.ID) || a.gossip.TopicPeers() != 1 {
		t.Errorf("after the peer joined: Held = %v, %v, TopicPeers = %d", a.gossip.Held(v.ID), a.gossip.Held(r.ID),
			a.gossip.TopicPeers())
	}

	// With a peer on the topic, an event is sent at once.
	now := a.verdict(t, time.Now(), 3600)
	a.publish(t, now)
	if a.gossip.Held(now.ID) {
		t.Error("an event published with a peer on the topic is held")
	}
	waitFor(t, propagationDeadline, "the next event on the peer", func() bool { return b.has(now.ID) })
}

// TestHeldEventsExpireAndOverflow: a held event that expires before a
// peer joins, or the oldest over the limit, is not sent; the others are.
func TestHeldEventsExpireAndOverflow(t *testing.T) {
	var ahead atomic.Int64
	a := newClockedNode(t, &ahead)
	a.gossip.heldLimit = 2
	short := a.verdict(t, time.Now(), 120)
	oldest := a.verdict(t, time.Now(), 3600)
	kept := a.verdict(t, time.Now(), 3600)
	for _, ev := range []*obieproto.Event{oldest, short, kept} {
		a.publish(t, ev)
	}
	if a.gossip.Held(oldest.ID) || !a.gossip.Held(short.ID) || !a.gossip.Held(kept.ID) {
		t.Fatalf("Held = %v, %v, %v; want the oldest dropped over the limit", a.gossip.Held(oldest.ID),
			a.gossip.Held(short.ID), a.gossip.Held(kept.ID))
	}
	// 90 s later the short verdict has 30 s left: too little to send.
	ahead.Store(int64(90 * time.Second))

	b := newNode(t)
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	settle(t, a, b, short, kept)
	if !b.has(kept.ID) {
		t.Error("the held event did not reach the peer")
	}
	if b.has(short.ID) || b.has(oldest.ID) {
		t.Errorf("the peer received the expiring (%v) or dropped (%v) event", b.has(short.ID), b.has(oldest.ID))
	}
	for _, ev := range []*obieproto.Event{oldest, short, kept} {
		if !a.has(ev.ID) {
			t.Errorf("event %s is not in the local store", ev.ID)
		}
	}
}

// setInterval sets how often n sends a batch of held events.
func (n *node) setInterval(d time.Duration) {
	n.gossip.pubMu.Lock()
	n.gossip.heldInterval = d
	n.gossip.pubMu.Unlock()
	n.gossip.wakeUp()
}

// TestHeldEventsGoOutInBatches: many held events go out in paced batches,
// all of them, and events published while some are held wait behind them
// instead of overtaking them (review findings F2, F3).
func TestHeldEventsGoOutInBatches(t *testing.T) {
	var ahead atomic.Int64
	a := newClockedNode(t, &ahead)
	a.setInterval(time.Hour) // one batch, then nothing until the test says
	var held []*obieproto.Event
	for range 70 {
		ev := a.verdict(t, time.Now(), 3600)
		a.publish(t, ev)
		held = append(held, ev)
	}
	// The peer accepts far more than a batch at once, so every event lost
	// would be lost by the sender.
	b := newNodeWith(t, &ahead, config.TokenBucket{EventsPerSecond: 1000, Burst: 1000})
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	// GossipSub may announce that B joined before it can send to B; that
	// wake-up finds no peer, and the tick that tries again is an hour away
	// here. B is on the topic now, and a second batch is not due yet.
	a.gossip.wakeUp()
	waitFor(t, propagationDeadline, "the first batch on the peer", func() bool { return b.has(held[heldBatch-1].ID) })
	if a.gossip.Held(held[heldBatch-1].ID) || !a.gossip.Held(held[heldBatch].ID) || b.has(held[heldBatch].ID) {
		t.Fatalf("after one batch: event %d held %v, event %d held %v", heldBatch-1, a.gossip.Held(held[heldBatch-1].ID),
			heldBatch, a.gossip.Held(held[heldBatch].ID))
	}
	// With a peer on the topic, a new event waits behind the held ones.
	late := a.verdict(t, time.Now(), 3600)
	a.publish(t, late)
	if !a.gossip.Held(late.ID) {
		t.Error("a new event overtook the held ones")
	}
	// 55 events wait: 4 batches, the first at once, the others an hour apart.
	if events, wait := a.gossip.Backlog(); events != 70-heldBatch+1 || wait != 3*time.Hour {
		t.Errorf("Backlog = %d, %s; want %d, 3h", events, wait, 70-heldBatch+1)
	}

	a.setInterval(50 * time.Millisecond)
	waitFor(t, propagationDeadline, "every held event on the peer", func() bool {
		for _, ev := range append(held, late) {
			if !b.has(ev.ID) {
				return false
			}
		}
		return true
	})
	if a.gossip.Held(late.ID) || len(a.gossip.held) != 0 {
		t.Errorf("%d events still held", len(a.gossip.held))
	}
}

// TestHeldEventsReachAPeerWithDefaultLimits: more held events than a
// peer's default publisher burst (mesh.rate_limit.publisher, 10 a second,
// burst 50) all reach it at the node's pace, none ignored by its rate
// limit (review finding N2).
func TestHeldEventsReachAPeerWithDefaultLimits(t *testing.T) {
	a := newNode(t)
	var held []*obieproto.Event
	for range 60 {
		ev := a.verdict(t, time.Now(), 3600)
		a.publish(t, ev)
		held = append(held, ev)
	}
	b := newNode(t) // the default limits of mesh.rate_limit
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	waitFor(t, 4*heldInterval+propagationDeadline, "every held event on the peer", func() bool {
		for _, ev := range held {
			if !b.has(ev.ID) {
				return false
			}
		}
		return true
	})
	if n := b.metrics.count(RateLimited); n != 0 {
		t.Errorf("the peer ignored %d events over its rate limit", n)
	}
}
