package gossip

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// newClockedNode is newNode with a clock ahead of time.Now by *ahead.
func newClockedNode(t *testing.T, ahead *atomic.Int64) *node {
	t.Helper()
	return newNodeWith(t, ahead, defaultLimit.Publisher)
}

// newNodeWith is newNode with a clock ahead of time.Now by *ahead and the
// publisher rate limit publishers, sending at the pace send if given.
func newNodeWith(t *testing.T, ahead *atomic.Int64, publishers config.TokenBucket, send ...config.TokenBucket) *node {
	t.Helper()
	p := newPublisher(t)
	key, err := crypto.UnmarshalEd25519PrivateKey(p.key)
	if err != nil {
		t.Fatal(err)
	}
	n := &node{publisher: p, host: newHost(t, key), store: newStore(t, p.peerID), metrics: &countingMetrics{}}
	n.gossip, err = New(n.host, Options{
		SendLimit:      append(send, config.TokenBucket{})[0],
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

// saw reports whether the event reached n; has is false for a revocation of
// a publisher n does not trust, of which only the ID is kept.
func (n *node) saw(id string) bool {
	seen, err := n.store.Seen(id)
	return err == nil && seen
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
// count on the node at once, wait, and reach the first peer that joins; a
// verdict withdrawn meanwhile never leaves the node (ADR 0049).
func TestHeldUntilAPeerJoins(t *testing.T) {
	a := newNode(t)
	v, withdrawn := a.verdict(t, time.Now(), 3600), a.verdict(t, time.Now(), 3600)
	a.publish(t, v)
	a.publish(t, withdrawn)
	r := a.revocation(t, withdrawn)
	if !a.gossip.Held(v.ID) || !a.gossip.Held(withdrawn.ID) || a.gossip.TopicPeers() != 0 {
		t.Fatalf("Held = %v, %v, TopicPeers = %d; want both held, no peer", a.gossip.Held(v.ID), a.gossip.Held(withdrawn.ID),
			a.gossip.TopicPeers())
	}
	a.publish(t, r)
	if !a.has(v.ID) || !a.has(r.ID) || a.activeOf(t, []*obieproto.Event{withdrawn}) != 0 {
		t.Fatal("the events did not take effect on the node")
	}
	if a.gossip.Held(withdrawn.ID) || a.gossip.Held(r.ID) {
		t.Error("a verdict no peer knows waits although it was withdrawn")
	}

	b := newNode(t)
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	settle(t, a, b, v)
	if !b.saw(v.ID) || b.saw(withdrawn.ID) || b.saw(r.ID) {
		t.Errorf("the peer has the held verdict: %v, the withdrawn one: %v, its revocation: %v; want only the first",
			b.saw(v.ID), b.saw(withdrawn.ID), b.saw(r.ID))
	}

	// With a peer on the topic, an event is sent at once.
	now := a.verdict(t, time.Now(), 3600)
	a.publish(t, now)
	if a.gossip.Held(now.ID) {
		t.Error("an event published with a peer on the topic is held")
	}
	waitFor(t, propagationDeadline, "the next event on the peer", func() bool { return b.has(now.ID) })
}

// TestHeldEventsExpire: a held event that is about to expire when a peer
// joins is not sent; the others are, however many wait.
func TestHeldEventsExpire(t *testing.T) {
	var ahead atomic.Int64
	a := newClockedNode(t, &ahead)
	short := a.verdict(t, time.Now(), 120)
	kept := a.verdict(t, time.Now(), 3600)
	a.publish(t, short)
	a.publish(t, kept)
	// 90 s later the short verdict has 30 s left: too little to send.
	ahead.Store(int64(90 * time.Second))

	b := newNode(t)
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	settle(t, a, b, short, kept)
	if !b.has(kept.ID) {
		t.Error("the held event did not reach the peer")
	}
	if b.has(short.ID) {
		t.Error("the peer received the expiring event")
	}
	// A verdict that lives no longer than the margin is sent all the same.
	brief := a.verdict(t, a.gossip.now(), obieproto.MinTTLSeconds)
	a.publish(t, brief)
	if a.gossip.Held(brief.ID) {
		t.Error("a short-lived verdict is held with a peer on the topic")
	}
	waitFor(t, propagationDeadline, "the short-lived verdict on the peer", func() bool { return b.has(brief.ID) })
}

// TestEventsWaitForThePace: events beyond the pace wait, a withdrawal goes
// out before the reports that wait, and Backlog tells how long it takes.
func TestEventsWaitForThePace(t *testing.T) {
	const burst = 16
	var ahead atomic.Int64
	fast := config.TokenBucket{EventsPerSecond: 1000, Burst: 1000}
	// One burst, then nothing until the test says.
	a := newNodeWith(t, &ahead, fast, config.TokenBucket{EventsPerSecond: 1.0 / 3600, Burst: burst})
	var events []*obieproto.Event
	for range 70 {
		ev := a.verdict(t, time.Now(), 3600)
		a.publish(t, ev)
		events = append(events, ev)
	}
	b := newNodeWith(t, &ahead, fast)
	connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
	// GossipSub may announce that B joined before it can send to B, and that
	// wake-up finds no peer. B is on the topic now.
	a.gossip.wakeUp()
	waitFor(t, propagationDeadline, "the first burst on the peer", func() bool { return b.activeOf(t, events) == burst })
	if a.gossip.Held(events[burst-1].ID) || !a.gossip.Held(events[burst].ID) {
		t.Fatalf("after one burst: event %d held %v, event %d held %v", burst-1, a.gossip.Held(events[burst-1].ID),
			burst, a.gossip.Held(events[burst].ID))
	}
	revocation := a.revocation(t, events[0])
	a.publish(t, revocation)
	if n, wait := a.gossip.Backlog(false); n != 70-burst+1 || wait < 53*time.Hour || wait > 55*time.Hour {
		t.Errorf("Backlog = %d, %s; want %d, about 54h", n, wait, 70-burst+1)
	}

	a.gossip.limiter.SetLimit(100)
	a.gossip.limiter.SetBurst(1)
	a.gossip.wakeUp()
	waitFor(t, propagationDeadline, "the withdrawal on the peer", func() bool { return b.saw(revocation.ID) })
	if got := b.activeOf(t, events); got > burst+20 {
		t.Errorf("the peer had %d verdicts before the withdrawal", got)
	}
	waitFor(t, propagationDeadline, "the other events on the peer", func() bool { return b.activeOf(t, events) == 69 })
	if n, wait := a.gossip.Backlog(false); n != 0 || wait != 0 {
		t.Errorf("Backlog = %d, %s after everything was sent", n, wait)
	}
}

// TestWaitingEventsSurviveARestart: what waited when a node stopped is sent
// after it started again.
func TestWaitingEventsSurviveARestart(t *testing.T) {
	db := store.New(t.TempDir(), discardLogger(), store.Options{})
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	onDisk := func(n *node, o *Options) { n.store, o.Store = db, db }
	a := newNode(t, onDisk)
	v := a.verdict(t, time.Now(), 3600)
	a.publish(t, v)
	a.gossip.Close()
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(context.Background()) })

	b := newNode(t)
	again := newNode(t, onDisk) // the store decides what is sent, whatever the host's key
	if !again.gossip.Held(v.ID) {
		t.Fatal("the event does not wait any more after the restart")
	}
	connect(t, again.host, b.host, again.gossip.topic, b.gossip.topic)
	waitFor(t, propagationDeadline, "the event on the peer", func() bool { return b.has(v.ID) })
	waitFor(t, propagationDeadline, "the end of its wait", func() bool { return !again.gossip.Held(v.ID) })
}

// TestSendLimit: a node sends no faster than peers with its own limits
// accept.
func TestSendLimit(t *testing.T) {
	bucket := func(rate float64, burst int) config.TokenBucket {
		return config.TokenBucket{EventsPerSecond: rate, Burst: burst}
	}
	for _, tt := range []struct {
		name                string
		limit, accept, want config.TokenBucket
	}{
		{"the defaults", config.Default().Mesh.SendLimit, defaultLimit.Publisher, bucket(8, 16)},
		{"a lowered publisher limit", bucket(8, 16), bucket(5, 10), bucket(4, 5)},
		{"a raised publisher limit alone", bucket(8, 16), bucket(100, 500), bucket(8, 16)},
		{"both raised", bucket(50, 100), bucket(100, 500), bucket(50, 100)},
		{"a publisher burst of one", bucket(8, 16), bucket(10, 1), bucket(8, 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := SendLimit(tt.limit, tt.accept); got != tt.want {
				t.Errorf("SendLimit = %v, want %v", got, tt.want)
			}
		})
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
	waitFor(t, 8*time.Second+propagationDeadline, "every held event on the peer", func() bool {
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
