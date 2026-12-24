package gossip

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// newNodeOn returns a node with the given options on the store of first, or
// one of its own.
func newNodeOn(t *testing.T, first *node, opts Options) *node {
	t.Helper()
	p := newPublisher(t)
	key, err := crypto.UnmarshalEd25519PrivateKey(p.key)
	if err != nil {
		t.Fatal(err)
	}
	n := &node{publisher: p, host: newHost(t, key), metrics: &countingMetrics{}}
	if first != nil {
		n.store = first.store
	} else {
		n.store = newStore(t, p.peerID)
	}
	opts.Store, opts.Metrics = n.store, n.metrics
	if n.gossip, err = New(n.host, opts, discardLogger()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.gossip.Close)
	return n
}

// TestOnlyPassLeavesTheQueue: a second Gossip on the node's store sends
// neither what waits there nor what is published, only what it is handed.
func TestOnlyPassLeavesTheQueue(t *testing.T) {
	n := newNodeOn(t, nil, Options{})
	waits := n.verdict(t, time.Now(), 3600)
	n.publish(t, waits) // no peer: it waits
	second, other := newNodeOn(t, n, Options{OnlyPass: true}), newNodeOn(t, nil, Options{})
	connect(t, second.host, other.host, second.gossip.topic, other.gossip.topic)
	if err := second.gossip.Publish(context.Background(), second.verdict(t, time.Now(), 3600)); err == nil {
		t.Error("Publish works")
	}
	passed := newPublisher(t).verdict(t, time.Now(), 3600)
	if err := second.gossip.Pass(context.Background(), passed); err != nil {
		t.Fatal(err)
	}
	waitFor(t, propagationDeadline, "the event handed over", func() bool { return other.has(passed.ID) })
	time.Sleep(2 * retryInterval)
	if other.saw(waits.ID) || !n.store.Waiting(waits.ID) {
		t.Error("the event waiting for the peers of the first was sent to those of the second")
	}
}

// TestSilentNodeKeepsItsReports: a silent node stores its verdicts and sends
// nothing about them, but withdraws one the peers have.
func TestSilentNodeKeepsItsReports(t *testing.T) {
	var mu sync.Mutex
	stored := map[string]bool{}
	n := newNodeOn(t, nil, Options{Silent: true, Stored: func(ev *obieproto.Event) {
		mu.Lock()
		defer mu.Unlock()
		stored[ev.ID] = true
	}})
	other := newNodeOn(t, nil, Options{})
	// From before it was silent: one the peers have, and one that waits.
	before, waits := n.verdict(t, time.Now(), 3600), n.verdict(t, time.Now(), 3600)
	for _, ev := range []*obieproto.Event{before, waits} {
		if _, err := n.store.PutOutgoing(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.store.Sent(before.ID); err != nil {
		t.Fatal(err)
	}
	connect(t, n.host, other.host, n.gossip.topic, other.gossip.topic)

	own := n.verdict(t, time.Now(), 3600)
	n.publish(t, own)
	if !n.has(own.ID) {
		t.Fatal("its verdict is not stored")
	}
	ownWithdrawn, beforeWithdrawn := n.revocation(t, own), n.revocation(t, before)
	n.publish(t, ownWithdrawn)
	n.publish(t, beforeWithdrawn)
	waitFor(t, propagationDeadline, "the withdrawal of what the peers have", func() bool { return other.saw(beforeWithdrawn.ID) })
	time.Sleep(retryInterval + time.Second)
	for what, ev := range map[string]*obieproto.Event{"its verdict": own, "the withdrawal of it": ownWithdrawn, "the one that waits": waits} {
		if other.saw(ev.ID) {
			t.Errorf("%s was sent", what)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if stored[own.ID] {
		t.Error("Stored was called for a verdict that stays here")
	}
}
