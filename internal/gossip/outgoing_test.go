package gossip

import (
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// activeOf counts the verdicts of evs that count on n.
func (n *node) activeOf(t *testing.T, evs []*obieproto.Event) int {
	t.Helper()
	active := 0
	for _, ev := range evs {
		got, err := n.store.ActiveVerdicts(ev.Key(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		active += len(got)
	}
	return active
}

// TestBurstOfReportsAndWithdrawals: 500 reports and 500 withdrawals at once
// leave no verdict on a peer, whose rate limit ignores for good what comes
// too fast (WP #4189).
func TestBurstOfReportsAndWithdrawals(t *testing.T) {
	const n = 500
	for _, tt := range []struct {
		name string
		// limit is the publisher rate limit of both nodes.
		limit config.TokenBucket
		// known withdraws only once the peer has every verdict.
		known bool
	}{
		{"with the default limits", defaultLimit.Publisher, false},
		{"after the peer has every verdict", config.TokenBucket{EventsPerSecond: 200, Burst: 50}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			limit := func(_ *node, o *Options) {
				o.PublisherLimit, o.SendLimit = tt.limit, tt.limit
				o.PeerLimit = config.TokenBucket{EventsPerSecond: 1000, Burst: 1000}
			}
			a, b := newNode(t, limit), newNode(t, limit)
			connect(t, a.host, b.host, a.gossip.topic, b.gossip.topic)
			verdicts := make([]*obieproto.Event, n)
			for i := range verdicts {
				verdicts[i] = a.verdict(t, time.Now(), 3600)
			}
			for _, v := range verdicts {
				a.publish(t, v)
			}
			if tt.known {
				waitFor(t, 30*time.Second, "every verdict on the peer", func() bool { return b.activeOf(t, verdicts) == n })
			}
			for _, v := range verdicts {
				a.publish(t, a.revocation(t, v))
			}
			waitFor(t, 30*time.Second, "everything to be sent", func() bool {
				events, _ := a.gossip.Backlog(false)
				return events == 0
			})
			last := a.verdict(t, time.Now(), 3600)
			a.publish(t, last)
			waitFor(t, propagationDeadline, "the last event on the peer", func() bool { return b.has(last.ID) })
			if got := b.activeOf(t, verdicts); got != 0 {
				t.Errorf("%d of %d withdrawn verdicts still count on the peer", got, n)
			}
			if got := b.metrics.count(RateLimited); got != 0 {
				t.Errorf("the peer ignored %d events over its rate limit", got)
			}
		})
	}
}
