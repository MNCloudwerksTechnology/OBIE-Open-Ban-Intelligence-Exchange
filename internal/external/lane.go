package external

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

const (
	// maxWaiting bounds the verdicts that wait to pass one way, on disk and
	// here; withdrawals always wait.
	maxWaiting = 100_000
	// maxEarly bounds the withdrawals remembered until their verdict comes.
	maxEarly = 1024
	// sendMargin is how long a verdict must still live to be worth sending.
	sendMargin = time.Minute
)

// errNoPeer keeps an event waiting for a peer.
var errNoPeer = errors.New("no peer is on the topic")

// lane passes events one way.
type lane struct {
	way    store.Way
	ledger Ledger
	now    func() time.Time
	log    *slog.Logger
	to     Side
	// allowed reports whether the policy lets the verdicts of a publisher
	// pass; Exchange.policyMu is held for reading.
	allowed func(publisher string) bool
	// overall and perPublisher keep below what a peer accepts.
	overall      *rate.Limiter
	perPublisher config.TokenBucket
	// wake makes the sender look again.
	wake chan struct{}

	// takeMu serializes take, so that a withdrawal finds its verdict either
	// recorded and queued or not at all.
	takeMu sync.Mutex
	// early are the last withdrawals whose verdict was not recorded: the
	// events of a publisher are checked in parallel, so one may overtake its
	// verdict.
	early []*obieproto.Event

	// mu guards the queues.
	mu     sync.Mutex
	queues map[string]*queue
	// order lists the publishers with a queue, whose turn is at turn.
	order []string
	turn  int
	count int
}

// queue holds what waits of one publisher.
type queue struct {
	limiter *rate.Limiter
	// urgent are the withdrawals of what passed before; items everything
	// else, in order: a withdrawal comes behind its verdict.
	urgent, items []*item
}

// item is an event that waits. It is read from the ledger when its turn
// comes, which an erasure or its expiry may have removed it from.
type item struct {
	id, publisher string
	// event is set only if the ledger could not take it.
	event *obieproto.Event
}

func newLane(way store.Way, opts Options, overall, perPublisher config.TokenBucket, allowed func(string) bool, log *slog.Logger) *lane {
	return &lane{way: way, ledger: opts.Ledger, now: opts.Now, log: log, allowed: allowed,
		overall: rate.NewLimiter(rate.Limit(overall.EventsPerSecond), overall.Burst), perPublisher: perPublisher,
		wake: make(chan struct{}, 1), queues: map[string]*queue{}}
}

func (l *lane) wakeUp() {
	select {
	case l.wake <- struct{}{}:
	default: // a wake-up is pending
	}
}

// waiting counts the events that wait.
func (l *lane) waiting() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.count
}

// push makes it wait.
func (l *lane) push(it *item, urgent bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := l.queues[it.publisher]
	if q == nil {
		q = &queue{limiter: rate.NewLimiter(rate.Limit(l.perPublisher.EventsPerSecond), l.perPublisher.Burst)}
		l.queues[it.publisher] = q
		l.order = append(l.order, it.publisher)
	}
	if urgent {
		q.urgent = append(q.urgent, it)
	} else {
		q.items = append(q.items, it)
	}
	l.count++
	waitingGauge.WithLabelValues(string(l.way)).Set(float64(l.count))
	l.wakeUp()
}

// next returns the event whose turn it is, publisher by publisher; nil if
// none may be sent before wait has passed, or none waits (wait is 0).
func (l *lane) next() (it *item, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.count == 0 {
		return nil, 0
	}
	if w := missing(l.overall); w > 0 {
		return nil, w
	}
	for i := range l.order {
		at := (l.turn + i) % len(l.order)
		q := l.queues[l.order[at]]
		if len(q.urgent)+len(q.items) == 0 {
			continue
		}
		if w := missing(q.limiter); w > 0 {
			if wait == 0 || w < wait {
				wait = w
			}
			continue
		}
		l.turn = at + 1
		if len(q.urgent) > 0 {
			return q.urgent[0], 0
		}
		return q.items[0], 0
	}
	return nil, wait
}

// missing returns how long l has no token for another event.
func missing(l *rate.Limiter) time.Duration {
	n := 1 - l.Tokens()
	if n <= 0 {
		return 0
	}
	return time.Duration(n/float64(l.Limit())*float64(time.Second)) + time.Millisecond
}

// done takes it, which next returned, out of its queue.
func (l *lane) done(it *item) {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := l.queues[it.publisher]
	for _, list := range []*[]*item{&q.urgent, &q.items} {
		if i := slices.Index(*list, it); i >= 0 {
			*list = slices.Delete(*list, i, i+1)
			l.count--
			break
		}
	}
	waitingGauge.WithLabelValues(string(l.way)).Set(float64(l.count))
}

// load queues what an earlier run left waiting.
func (l *lane) load() error {
	left, err := l.ledger.WaitingCrossings(l.way)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.queues, l.order, l.turn, l.count = map[string]*queue{}, nil, 0, 0
	l.mu.Unlock()
	withdrawn := map[string]bool{}
	for _, c := range left {
		if c.Event.Type == obieproto.TypeRevoke {
			withdrawn[c.Event.Revokes] = true
		}
	}
	for _, c := range left {
		urgent := false
		if c.Event.Type == obieproto.TypeRevoke {
			target, err := l.ledger.Crossing(l.way, c.Event.Revokes)
			urgent = err == nil && target.Tried && target.Event == nil
		} else if active, err := l.active(c.Event); err != nil {
			return err
		} else if !active && !withdrawn[c.ID] {
			// It ended here and the reason is not known any more: what
			// follows it could not be passed on.
			l.forget(c.Event, c.Tried)
			continue
		}
		l.push(&item{id: c.ID, publisher: c.Publisher}, urgent)
	}
	return nil
}

// active reports whether ev is a verdict in effect on this node.
func (l *lane) active(ev *obieproto.Event) (bool, error) {
	verdicts, err := l.ledger.ActiveVerdicts(ev.Key(), l.now())
	return slices.ContainsFunc(verdicts, func(v *obieproto.Event) bool { return v.ID == ev.ID }), err
}

// take queues ev, which the node just stored, if it is to pass.
func (l *lane) take(ev *obieproto.Event) {
	l.takeMu.Lock()
	defer l.takeMu.Unlock()
	if ev.Type == obieproto.TypeRevoke {
		l.takeWithdrawal(ev)
		return
	}
	if !l.allowed(ev.Publisher.PeerID) {
		return
	}
	at := slices.IndexFunc(l.early, func(r *obieproto.Event) bool { return r.Withdraws(ev) })
	if at < 0 {
		// Withdrawn or replaced already: what did that passes by itself, or
		// is not known any more.
		if active, err := l.active(ev); err != nil || !active {
			return
		}
	}
	if l.waiting() >= maxWaiting {
		l.outcome(outcomeFull)
		return
	}
	if err := l.ledger.SaveCrossing(l.way, ev, true, false); err != nil {
		l.outcome(outcomeFailed)
		l.log.Warn("a verdict is not passed on: it could not be recorded, so its withdrawal might not follow", "way", string(l.way),
			"event", ev.ID, "error", err)
		return
	}
	l.push(&item{id: ev.ID, publisher: ev.Publisher.PeerID}, false)
	if at >= 0 {
		r := l.early[at]
		l.early = slices.Delete(l.early, at, at+1)
		l.takeWithdrawal(r)
	}
}

// takeWithdrawal queues the revocation ev if the verdict it withdraws passed
// or waits.
func (l *lane) takeWithdrawal(ev *obieproto.Event) {
	target, err := l.ledger.Crossing(l.way, ev.Revokes)
	if errors.Is(err, store.ErrNotFound) {
		if l.allowed(ev.Publisher.PeerID) {
			if len(l.early) >= maxEarly {
				l.early = slices.Delete(l.early, 0, 1)
			}
			l.early = append(l.early, ev)
		}
		return
	}
	if err != nil {
		l.outcome(outcomeFailed)
		l.log.Error("cannot tell whether a withdrawn verdict was passed on", "way", string(l.way), "event", ev.ID, "revokes", ev.Revokes, "error", err)
		return
	}
	if target.Publisher != ev.Publisher.PeerID {
		return // only the publisher of a verdict withdraws it
	}
	it := &item{id: ev.ID, publisher: ev.Publisher.PeerID}
	if err := l.ledger.SaveCrossing(l.way, ev, true, false); err != nil {
		l.log.Warn("a withdrawal that waits to be passed on is not on disk", "way", string(l.way), "event", ev.ID, "error", err)
		it.event = ev
	}
	l.push(it, target.Tried && target.Event == nil)
}

// withdraws reports whether ev withdraws a verdict that passed or waits to.
func (l *lane) withdraws(ev *obieproto.Event) bool {
	if ev.Type != obieproto.TypeRevoke {
		return false
	}
	target, err := l.ledger.Crossing(l.way, ev.Revokes)
	return err == nil && target.Publisher == ev.Publisher.PeerID
}

// send passes it on, or drops it if it is not to pass any more. After an
// error it is to be tried again. Exchange.policyMu is held for reading.
func (l *lane) send(ctx context.Context, it *item) error {
	c, err := l.ledger.Crossing(l.way, it.id)
	switch {
	case (errors.Is(err, store.ErrNotFound) || err == nil && c.Event == nil) && it.event == nil:
		l.outcome(outcomeExpired) // or erased
		return nil
	case it.event != nil:
		c.Event, c.Publisher = it.event, it.publisher
	case err != nil:
		return err
	}
	ev := c.Event
	if now := l.now(); ev.Expired(now.Add(sendMargin)) && now.Sub(ev.IssuedAt.Time) >= sendMargin {
		l.outcome(outcomeExpired)
		l.forget(ev, c.Tried)
		return nil
	}
	if ev.Type == obieproto.TypeRevoke {
		target, err := l.ledger.Crossing(l.way, ev.Revokes)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err != nil || !target.Tried || target.Publisher != ev.Publisher.PeerID {
			l.outcome(outcomeWithheld) // no peer there has the verdict
			l.forget(ev, false)
			return nil
		}
	} else if !l.allowed(ev.Publisher.PeerID) {
		l.outcome(outcomeWithheld)
		l.forget(ev, c.Tried)
		return nil
	}
	if l.to.TopicPeers() == 0 {
		return errNoPeer
	}
	if ev.Type == obieproto.TypeVerdict {
		// From here on it may be with the peers there. Without a record of
		// that its withdrawal would not follow, so it does not pass.
		if err := l.ledger.SaveCrossing(l.way, ev, true, true); err != nil {
			l.outcome(outcomeFailed)
			l.log.Warn("a verdict is not passed on: it could not be recorded, so its withdrawal might not follow", "way", string(l.way),
				"event", ev.ID, "error", err)
			return nil
		}
	}
	if err := l.to.Pass(ctx, ev); err != nil {
		return err
	}
	l.overall.Allow()
	l.mu.Lock()
	l.queues[it.publisher].limiter.Allow()
	l.mu.Unlock()
	l.outcome(outcomePassed)
	l.forget(ev, ev.Type == obieproto.TypeVerdict)
	return nil
}

// forget ends the wait of ev; passed keeps on record that it went across.
func (l *lane) forget(ev *obieproto.Event, passed bool) {
	var err error
	if passed {
		err = l.ledger.SaveCrossing(l.way, ev, false, true)
	} else {
		err = l.ledger.DropCrossing(l.way, ev.ID)
	}
	if err != nil {
		l.log.Warn("cannot record that an event no longer waits to be passed on; it is looked at again after a restart", "way", string(l.way),
			"event", ev.ID, "error", err)
	}
}

func (l *lane) outcome(o string) { eventsTotal.WithLabelValues(string(l.way), o).Inc() }
