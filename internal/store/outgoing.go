package store

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// This file keeps which of this node's events wait to be sent to the peers
// (ADR 0050). A peer ignores what exceeds its rate limit and never takes it
// later, so the node sends no faster than peers accept, and what waits
// meanwhile is on disk. The events themselves are stored like any other;
// an entry of the queue only names one.

// lane is a part of the queue; a lower one is sent first.
type lane byte

const (
	// laneWithdrawal holds the revocations, and the verdicts peers must have
	// before one of them.
	laneWithdrawal lane = iota
	laneReport
	numLanes
)

// queued is an event waiting to be sent, as stored under queueKey.
type queued struct {
	ID string `json:"id"`
	// Revoke is set for a revocation.
	Revoke bool `json:"revoke,omitempty"`
	// Fresh is set for a verdict that replaces none a peer may still count,
	// so if it is withdrawn before it was sent, no peer needs to know.
	Fresh bool `json:"fresh,omitempty"`
	// Erase is set if the event is to be erased once it was sent (ADR 0051).
	Erase bool `json:"erase,omitempty"`

	lane lane
	seq  uint64
	// tried is set if the event may have been sent: it was handed out, or
	// is left from an earlier run.
	tried bool
	// gone is set once the entry left the queue.
	gone bool
}

func (q *queued) key() []byte { return queueKey(q.lane, q.seq) }

// queueKey orders the entries as they are sent.
func queueKey(l lane, seq uint64) []byte {
	return binary.BigEndian.AppendUint64(join(prefixQueue, []byte{'0' + byte(l)}), seq)
}

// parseQueueKey returns the lane and the place in it of a queue key.
func parseQueueKey(key []byte) (l lane, seq uint64, ok bool) {
	rest := key[len(prefixQueue):]
	if len(rest) != 9 || rest[0] < '0' || rest[0] >= '0'+byte(numLanes) {
		return 0, 0, false
	}
	return lane(rest[0] - '0'), binary.BigEndian.Uint64(rest[1:]), true
}

// Outgoing counts this node's events that wait to be sent to its peers.
type Outgoing struct {
	// Withdrawals are revocations, sent first; Reports are verdicts.
	Withdrawals, Reports int
}

// Total is the number of all of them.
func (o Outgoing) Total() int { return o.Withdrawals + o.Reports }

// outgoing is the queue in memory. It changes only with DB.writeMu held, so
// that what a write decided about an entry still holds once it is committed;
// mu lets others read it meanwhile.
type outgoing struct {
	mu    sync.Mutex
	byID  map[string]*queued
	lanes [numLanes][]*queued
	count Outgoing
	seq   uint64
}

// reset replaces the queue with entries, in the order they are sent.
func (o *outgoing) reset(entries []*queued) {
	o.mu.Lock()
	o.byID, o.lanes, o.count, o.seq = map[string]*queued{}, [numLanes][]*queued{}, Outgoing{}, 0
	o.mu.Unlock()
	o.change(entries, nil)
}

// change takes the entries of remove out of the queue and appends those of
// add to their lanes.
func (o *outgoing) change(add, remove []*queued) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, q := range remove {
		if q.gone {
			continue
		}
		q.gone = true
		if o.byID[q.ID] == q {
			delete(o.byID, q.ID)
		}
		o.tell(q, -1)
	}
	if len(remove) > 0 {
		for i, l := range o.lanes {
			for len(l) > 0 && l[0].gone {
				l = l[1:]
			}
			if len(l) > 2*len(o.byID)+64 { // most left from the middle
				l = slices.DeleteFunc(l, func(q *queued) bool { return q.gone })
			}
			o.lanes[i] = l
		}
	}
	for _, q := range add {
		o.byID[q.ID] = q
		o.lanes[q.lane] = append(o.lanes[q.lane], q)
		o.seq = max(o.seq, q.seq)
		o.tell(q, 1)
	}
	waitingGauge.WithLabelValues("revoke").Set(float64(o.count.Withdrawals))
	waitingGauge.WithLabelValues("verdict").Set(float64(o.count.Reports))
}

// tell counts q. Callers hold mu.
func (o *outgoing) tell(q *queued, n int) {
	if q.Revoke {
		o.count.Withdrawals += n
	} else {
		o.count.Reports += n
	}
}

// supersede makes the place of q that of the event id.
func (o *outgoing) supersede(q *queued, id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.byID, q.ID)
	q.ID, q.Fresh, q.tried = id, q.Fresh && !q.tried, false
	o.byID[id] = q
}

// get returns the entry of the event id, or nil.
func (o *outgoing) get(id string) *queued {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.byID[id]
}

// first returns the entry to be sent next, or nil.
func (o *outgoing) first() *queued {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, l := range o.lanes {
		for _, q := range l {
			if !q.gone {
				return q
			}
		}
	}
	return nil
}

// ids returns the IDs of the first limit events in the order they are sent;
// only of revocations if withdrawals is set.
func (o *outgoing) ids(withdrawals bool, limit int) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, l := range o.lanes {
		for _, q := range l {
			if len(out) >= limit {
				return out
			}
			if !q.gone && (q.Revoke || !withdrawals) {
				out = append(out, q.ID)
			}
		}
	}
	return out
}

// PutOutgoing is Put for an event of this node, which then waits to be
// sent; see Store.
func (s *DB) PutOutgoing(ev *obieproto.Event) (bool, error) { return s.store(ev, putOutgoing) }

// enqueue makes ev, which was just stored, wait to be sent; cur is the
// verdict of this node it replaced or withdraws, nil if there was none. The
// queue in memory follows with out.queue once the transaction is committed.
// Callers hold writeMu.
func (s *DB) enqueue(txn *badger.Txn, ev *obieproto.Event, cur *record, now time.Time, out *outcome) error {
	var add, remove []*queued
	push := func(ev *obieproto.Event, q *queued) error {
		q.ID, q.seq = ev.ID, s.queue.seq+uint64(len(add))+1
		add = append(add, q)
		return setQueued(txn, q, s.expiry(ev))
	}
	drop := func(q *queued) error {
		remove = append(remove, q)
		return txn.Delete(q.key())
	}
	out.queue = func() { s.queue.change(add, remove) }

	if ev.Type == obieproto.TypeVerdict {
		counted := cur != nil && s.active(cur, now)
		if counted {
			// The peers need only the newer of the two.
			if q := s.queue.get(cur.Event.ID); q != nil {
				out.queue = func() { s.queue.supersede(q, ev.ID) }
				return setQueued(txn, &queued{ID: ev.ID, Fresh: q.Fresh && !q.tried, lane: q.lane, seq: q.seq}, s.expiry(ev))
			}
		}
		return push(ev, &queued{Fresh: !counted, lane: laneReport})
	}

	// No peer has a verdict that stayed here.
	switch _, err := txn.Get(localKey(ev.Revokes)); {
	case err == nil:
		out.queue = nil
		return nil
	case !errors.Is(err, badger.ErrKeyNotFound):
		return err
	}
	if err := setEvent(txn, ev, s.expiry(ev)); err != nil {
		return err
	}
	withdrawal := &queued{Revoke: true, lane: laneWithdrawal}
	q := s.queue.get(ev.Revokes)
	if q == nil {
		return push(ev, withdrawal)
	}
	if err := drop(q); err != nil {
		return err
	}
	switch {
	case q.Fresh && !q.tried:
		// No peer has the verdict, nor one it replaced: there is nothing to
		// withdraw.
		return nil
	case !q.Fresh:
		// Peers count an earlier verdict, which only this one replaces.
		verdict, err := getEvent(txn, ev.Revokes)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil {
			if err := push(verdict, &queued{lane: laneWithdrawal}); err != nil {
				return err
			}
		}
	}
	return push(ev, withdrawal)
}

// setQueued stores q until the event it names expires.
func setQueued(txn *badger.Txn, q *queued, expires time.Time) error {
	data, err := json.Marshal(q)
	if err != nil {
		return err
	}
	e := badger.NewEntry(q.key(), data)
	e.ExpiresAt = badgerExpiry(expires)
	return txn.SetEntry(e)
}

// NextOutgoing returns the event to be sent next; see Store.
func (s *DB) NextOutgoing() (*obieproto.Event, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for {
		q := s.queue.first()
		if q == nil {
			return nil, ErrNotFound
		}
		var ev *obieproto.Event
		err := s.view(func(txn *badger.Txn) error {
			var err error
			ev, err = getEvent(txn, q.ID)
			return err
		})
		switch {
		case err == nil:
			q.tried = true
			return ev, nil
		case errors.Is(err, errCorrupt):
			s.log.Error("an event waiting to be sent cannot be read; it is not sent", "event", q.ID, "error", err)
		case !errors.Is(err, ErrNotFound): // else it expired
			return nil, fmt.Errorf("read event %s: %w", q.ID, err)
		}
		if err := s.unqueue(q); err != nil {
			return nil, err
		}
	}
}

// Sent ends the wait of an event; see Store.
func (s *DB) Sent(id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	q := s.queue.get(id)
	if q == nil {
		return nil
	}
	return s.unqueue(q)
}

// unqueue takes q out of the queue. If that cannot be written, the event is
// sent once more after a restart, which peers ignore. Callers hold writeMu.
func (s *DB) unqueue(q *queued) error {
	s.queue.change(nil, []*queued{q})
	err := s.writable()
	if err == nil {
		err = s.update(func(txn *badger.Txn) error {
			if q.Erase {
				if err := s.eraseSent(txn, q.ID); err != nil {
					return err
				}
			}
			return txn.Delete(q.key())
		})
	}
	if err != nil && !isSpaceError(err) {
		return fmt.Errorf("take event %s off the queue: %w", q.ID, err)
	}
	return nil
}

// eraseSent erases the event with the given ID, which Erase left to be sent.
func (s *DB) eraseSent(txn *badger.Txn, id string) error {
	ev, err := getEvent(txn, id)
	if err != nil {
		return ignoreNotFound(err)
	}
	if err := s.markErased(txn, id, s.expiry(ev), s.opts.Now()); err != nil {
		return err
	}
	return txn.Delete(eventKey(id))
}

// Waiting reports whether the event waits to be sent; see Store.
func (s *DB) Waiting(id string) bool { return s.queue.get(id) != nil }

// Outgoing counts the events that wait to be sent; see Store.
func (s *DB) Outgoing() Outgoing {
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	return s.queue.count
}

// loadQueue reads the queue an earlier run left, in the order it is sent.
func (s *DB) loadQueue(txn *badger.Txn) ([]*queued, error) {
	it := txn.NewIterator(badger.IteratorOptions{Prefix: prefixQueue, PrefetchValues: true, PrefetchSize: 100})
	defer it.Close()
	var out []*queued
	for it.Rewind(); it.Valid(); it.Next() {
		q := &queued{tried: true}
		var known bool
		q.lane, q.seq, known = parseQueueKey(it.Item().Key())
		if !known {
			continue
		}
		err := it.Item().Value(func(data []byte) error {
			if err := json.Unmarshal(data, q); err != nil {
				s.log.Error("an entry of the events waiting to be sent cannot be read; its event is not sent", "error", err)
				q.ID = ""
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if q.ID != "" {
			out = append(out, q)
		}
	}
	return out, nil
}

// WaitingEvents returns up to limit of the events that wait to be sent, in
// the order they are sent; only revocations if withdrawals is set.
func (s *DB) WaitingEvents(withdrawals bool, limit int) ([]*obieproto.Event, error) {
	var out []*obieproto.Event
	err := s.view(func(txn *badger.Txn) error {
		for _, id := range s.queue.ids(withdrawals, limit) {
			ev, err := getEvent(txn, id)
			if errors.Is(err, ErrNotFound) || errors.Is(err, errCorrupt) {
				continue
			}
			if err != nil {
				return err
			}
			out = append(out, ev)
		}
		return nil
	})
	return out, err
}
