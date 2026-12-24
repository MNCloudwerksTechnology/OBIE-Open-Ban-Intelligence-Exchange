package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// record is the value of a verdict key: a publisher's latest verdict on an
// indicator.
type record struct {
	Event   *obieproto.Event `json:"event"`
	Revoked bool             `json:"revoked,omitempty"`
	// Revocation is the revocation that ended a revoked verdict; kept only
	// with the ended verdict (ADR 0023).
	Revocation *Revocation `json:"revocation,omitempty"`
	// First is when the publisher first issued a verdict on the indicator of
	// those that followed each other while active, if Event is not that one
	// (ADR 0044).
	First *time.Time `json:"first,omitempty"`
}

// first returns when the publisher first reported the indicator.
func (r *record) first() time.Time {
	if r.First != nil {
		return *r.First
	}
	return r.Event.IssuedAt.Time
}

// active reports whether the verdict of r counts at now.
func (s *DB) active(r *record, now time.Time) bool {
	return !r.Revoked && !s.expired(r.Event, now)
}

// outcome is what a Put changed.
type outcome struct {
	result result
	// changes are the notifications to send.
	changes []Change
	// verdicts is the change in the number of verdict records; evicted
	// counts the records evicted to make room.
	verdicts, evicted int
	// trustedEvicted counts those of them that were trusted publishers' and
	// counted.
	trustedEvicted int
	// trustedRefused is set if the verdict refused is one of those.
	trustedRefused bool
	// stored is the verdict record written, if any, and fresh whether there
	// was none before.
	stored *record
	fresh  bool
	// foreignRevokes and invalidRevokes count revocations of a verdict that
	// arrived before it and are now known to be ignored.
	foreignRevokes, invalidRevokes int
	// ended are the verdicts kept once they ended (ADR 0023).
	ended []keptEnded
	// early is the publisher of an early revocation that is now kept, and
	// seen the number of seen markers written (ADR 0042).
	early string
	seen  int
	// queue brings the outgoing queue in line with what was written; nil
	// if nothing waits to be sent.
	queue func()
}

// Put stores ev; see Store.
func (s *DB) Put(ev *obieproto.Event) (bool, error) { return s.store(ev, putOnly) }

// destination is what a stored event is for.
type destination int

const (
	// putOnly: nothing else happens with it.
	putOnly destination = iota
	// putOutgoing: an event of this node, to be sent to the peers.
	putOutgoing
	// putLocal: a verdict of this node that no peer is to learn of.
	putLocal
)

// store is Put, PutOutgoing or PutLocal, depending on to.
func (s *DB) store(ev *obieproto.Event, to destination) (bool, error) {
	if err := checkEvent(ev); err != nil {
		return false, err
	}
	now := s.opts.Now()
	if s.expired(ev, now) {
		s.counters.add(resultExpired)
		return false, nil
	}

	s.writeMu.Lock()
	if err := s.writable(); err != nil {
		s.writeMu.Unlock()
		s.counters.add(resultRefused)
		return false, fmt.Errorf("put event %s: %w", ev.ID, err)
	}
	var out outcome
	var syncErr error
	err := s.update(func(txn *badger.Txn) error {
		var err error
		out, err = s.put(txn, ev, now, to)
		return err
	})
	if err == nil {
		s.addVerdicts(out.verdicts)
		s.endedCounts.add(out.ended)
		s.guests.add(out.early, out.seen)
		if out.stored != nil {
			s.room.set(out.stored, s.expiry(out.stored.Event), out.fresh, now)
		}
		s.noteTrustedLoss(out.trustedEvicted, out.trustedRefused, now)
		if out.queue != nil {
			out.queue()
		}
		// The operator, or Fail2Ban, is told that it took effect: a power
		// loss must not undo that. Peers send their verdicts again.
		if out.result == resultAccepted && ev.Publisher.PeerID == s.opts.Self {
			syncErr = s.sync()
		}
	} else {
		for _, h := range s.removed {
			s.room.restore(h, now)
		}
	}
	clear(s.removed)
	s.removed = s.removed[:0]
	s.writeMu.Unlock()
	if err != nil {
		return false, fmt.Errorf("put event %s: %w", ev.ID, err)
	}

	s.counters.add(out.result)
	for range out.foreignRevokes {
		s.counters.add(resultForeignRevoke)
	}
	for range out.invalidRevokes {
		s.counters.add(resultInvalidRevoke)
	}
	s.counters.evict(out.evicted)
	s.notify(out.changes)
	if syncErr != nil {
		return true, fmt.Errorf("put event %s: %w", ev.ID, syncErr)
	}
	return out.result == resultAccepted, nil
}

// checkEvent rejects events the store cannot key. Full protocol validation
// is the caller's job.
func checkEvent(ev *obieproto.Event) error {
	switch {
	case ev == nil:
		return fmt.Errorf("%w event: nil", ErrInvalid)
	case ev.ID == "" || ev.Publisher.PeerID == "" || ev.Indicator.Kind == "" || ev.Indicator.Value == "":
		return fmt.Errorf("%w event: missing id, publisher or indicator", ErrInvalid)
	case strings.ContainsRune(ev.ID+ev.Publisher.PeerID+ev.Indicator.Kind+ev.Indicator.Value+ev.Revokes, 0):
		return fmt.Errorf("%w event: NUL byte in a key field", ErrInvalid)
	case ev.Type == obieproto.TypeVerdict && ev.Verdict == nil:
		return fmt.Errorf("%w event %s: verdict without verdict body", ErrInvalid, ev.ID)
	case ev.Type == obieproto.TypeRevoke && ev.Revokes == "":
		return fmt.Errorf("%w event %s: revocation without revokes", ErrInvalid, ev.ID)
	case ev.Type != obieproto.TypeVerdict && ev.Type != obieproto.TypeRevoke:
		return fmt.Errorf("%w event %s: type %q", ErrInvalid, ev.ID, ev.Type)
	}
	return nil
}

func (s *DB) put(txn *badger.Txn, ev *obieproto.Event, now time.Time, to destination) (outcome, error) {
	for _, key := range [][]byte{eventKey(ev.ID), seenKey(ev.ID)} {
		_, err := txn.Get(key)
		switch {
		case err == nil:
			return outcome{result: resultDuplicate}, nil
		case !errors.Is(err, badger.ErrKeyNotFound):
			return outcome{}, err
		}
	}
	apply := s.putVerdict
	if ev.Type == obieproto.TypeRevoke {
		apply = s.putRevoke
	}
	var own *record
	if to != putOnly {
		var err error
		if own, err = getRecord(txn, verdictKey(ev.Key(), ev.Publisher.PeerID)); err != nil && !errors.Is(err, ErrNotFound) {
			return outcome{}, err
		}
	}
	out, err := apply(txn, ev, now)
	if err != nil {
		return out, err
	}
	if out.result == resultAccepted {
		switch to {
		case putOutgoing:
			err = s.enqueue(txn, ev, own, now, &out)
		case putLocal:
			err = s.keepLocal(txn, ev, own, now, &out)
		}
		return out, err
	}
	// Remember the ignored event's ID until it expires, so replays are
	// duplicates.
	err = s.setSeen(txn, ev, &out)
	return out, err
}

// putVerdict stores ev if it is newer than the publisher's current verdict
// on the indicator. A revocation that arrived before the verdict is applied.
func (s *DB) putVerdict(txn *badger.Txn, ev *obieproto.Event, now time.Time) (outcome, error) {
	key := verdictKey(ev.Key(), ev.Publisher.PeerID)
	cur, err := getRecord(txn, key)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return outcome{}, err
	}
	// A record past its expiry is kept for Options.EndedRetention, but no
	// verdict supersedes an ended one (ADR 0023).
	if cur != nil && !s.expired(cur.Event, now) && !newer(ev, cur.Event) {
		return outcome{result: resultStale}, nil
	}
	var out outcome
	rec := record{Event: ev}
	if cur != nil && s.active(cur, now) {
		if first := cur.first(); first.Before(ev.IssuedAt.Time) {
			rec.First = &first
		}
	}
	var rev *Revocation
	rec.Revoked, rev, out.foreignRevokes, out.invalidRevokes, err = earlyRevocations(txn, ev)
	if err != nil {
		return outcome{}, err
	}
	if cur == nil {
		room, err := s.makeRoom(txn, &rec, now, &out)
		if err != nil || !room {
			out.result = resultFull
			out.trustedRefused = !rec.Revoked && !s.guests.stranger(ev.Publisher.PeerID)
			out.foreignRevokes, out.invalidRevokes = 0, 0
			return out, err
		}
	}
	if err := setEvent(txn, ev, s.expiry(ev)); err != nil {
		return outcome{}, err
	}
	if cur != nil {
		if err := s.archiveExpired(txn, cur, now, &out.ended); err != nil {
			return outcome{}, err
		}
		removed, err := deleteIndex(txn, expiryKey(s.expiry(cur.Event), key))
		if err != nil {
			return outcome{}, err
		}
		out.verdicts -= removed
		if err := s.forgetSuperseded(txn, cur.Event, now, &out); err != nil {
			return outcome{}, err
		}
	}
	added, err := s.setRecord(txn, key, &rec)
	if err != nil {
		return outcome{}, err
	}
	out.verdicts += added
	out.stored, out.fresh = &rec, cur == nil
	if rec.Revoked {
		if err := s.archive(txn, &rec, EndedRevoked, rev, &out.ended); err != nil {
			return outcome{}, err
		}
	}

	out.result = resultAccepted
	if !rec.Revoked || (cur != nil && s.active(cur, now)) {
		out.changes = append(out.changes, Change{Key: ev.Key(), Reason: ReasonVerdict})
	}
	return out, nil
}

// earlyRevocations looks up revocations of verdict ev that arrived before
// it. It reports whether its own publisher revoked it for the same
// indicator and with which revocation (nil if the store did not keep it),
// how many other publishers tried to, and whether its publisher named
// another indicator (invalid).
func earlyRevocations(txn *badger.Txn, ev *obieproto.Event) (revoked bool, rev *Revocation, foreign, invalid int, err error) {
	own := revokeKey(ev.ID, ev.Publisher.PeerID)
	it := txn.NewIterator(badger.IteratorOptions{Prefix: revokeKey(ev.ID, "")})
	defer it.Close()
	for it.Rewind(); it.Valid(); it.Next() {
		item := it.Item()
		if !bytes.Equal(item.Key(), own) {
			foreign++
			continue
		}
		err := item.Value(func(indicator []byte) error {
			revoked = string(indicator) == ev.Key()
			return nil
		})
		if err != nil {
			return false, nil, 0, 0, err
		}
		if !revoked {
			invalid++
		}
	}
	if revoked {
		var r Revocation
		switch err := getJSON(txn, pendingRevocationKey(ev.ID, ev.Publisher.PeerID), &r); {
		case err == nil:
			rev = &r
		case !errors.Is(err, ErrNotFound):
			return false, nil, 0, 0, err
		}
	}
	return revoked, rev, foreign, invalid, nil
}

// forgetSuperseded removes the event of a stranger's verdict that a newer
// one replaced, keeping its ID: a stranger who renews a verdict over and
// over must not leave an event each time. The events of trusted publishers
// stay until they expire.
func (s *DB) forgetSuperseded(txn *badger.Txn, ev *obieproto.Event, now time.Time, out *outcome) error {
	if !s.guests.stranger(ev.Publisher.PeerID) || s.expired(ev, now) {
		return nil
	}
	if err := txn.Delete(eventKey(ev.ID)); err != nil {
		return err
	}
	return s.setSeen(txn, ev, out)
}

// newer reports whether verdict a supersedes verdict b of the same publisher:
// it was issued later, or at the same second with a greater (UUIDv7) ID.
func newer(a, b *obieproto.Event) bool {
	if !a.IssuedAt.Equal(b.IssuedAt.Time) {
		return a.IssuedAt.After(b.IssuedAt.Time)
	}
	return a.ID > b.ID
}

// putRevoke applies a revocation. Only the verdict's own publisher may revoke
// it, and only for the verdict's indicator. A revocation of a verdict the
// store has not seen is remembered, so the verdict is stored as revoked if it
// arrives later, as long as there is room (ADR 0042).
func (s *DB) putRevoke(txn *badger.Txn, ev *obieproto.Event, now time.Time) (outcome, error) {
	target, err := getEvent(txn, ev.Revokes)
	if errors.Is(err, ErrNotFound) {
		var out outcome
		// Seen but not stored: the verdict was ignored, replaced or erased,
		// and will not be stored any more. What it was about is not either.
		switch _, err := txn.Get(seenKey(ev.Revokes)); {
		case err == nil:
			out.result = resultAccepted
			return out, s.setSeen(txn, ev, &out)
		case !errors.Is(err, badger.ErrKeyNotFound):
			return outcome{}, err
		}
		switch _, err := txn.Get(revokeKey(ev.Revokes, ev.Publisher.PeerID)); {
		case err == nil: // it replaces an earlier one
		case !errors.Is(err, badger.ErrKeyNotFound):
			return outcome{}, err
		case !s.roomForEarly(ev):
			return outcome{result: resultRevokeFull}, nil
		default:
			out.early = ev.Publisher.PeerID
		}
		mark := badger.NewEntry(revokeKey(ev.Revokes, ev.Publisher.PeerID), []byte(ev.Key()))
		mark.ExpiresAt = badgerExpiry(s.expiry(ev))
		if err := txn.SetEntry(mark); err != nil {
			return outcome{}, err
		}
		// Kept apart from the marker, whose value older versions read, so
		// the verdict shows why it was revoked when it arrives (ADR 0023).
		info, err := json.Marshal(revocationOf(ev))
		if err != nil {
			return outcome{}, err
		}
		pending := badger.NewEntry(pendingRevocationKey(ev.Revokes, ev.Publisher.PeerID), info)
		pending.ExpiresAt = mark.ExpiresAt
		if err := txn.SetEntry(pending); err != nil {
			return outcome{}, err
		}
		out.result = resultAccepted
		err = s.setEffect(txn, ev, &out)
		return out, err
	}
	if err != nil {
		return outcome{}, err
	}
	switch {
	case target.Publisher.PeerID != ev.Publisher.PeerID:
		s.log.Debug("ignoring revocation by another publisher", "event", ev.ID, "revokes", ev.Revokes,
			"publisher", ev.Publisher.PeerID, "verdict_publisher", target.Publisher.PeerID)
		return outcome{result: resultForeignRevoke}, nil
	case target.Type != obieproto.TypeVerdict || target.Key() != ev.Key():
		s.log.Debug("ignoring revocation that does not match its verdict", "event", ev.ID, "revokes", ev.Revokes)
		return outcome{result: resultInvalidRevoke}, nil
	}
	out := outcome{result: resultAccepted}
	if err := s.setEffect(txn, ev, &out); err != nil {
		return outcome{}, err
	}

	key := verdictKey(target.Key(), target.Publisher.PeerID)
	cur, err := getRecord(txn, key)
	switch {
	case errors.Is(err, ErrNotFound):
		return out, nil
	case err != nil:
		return outcome{}, err
	case cur.Event.ID != target.ID || cur.Revoked:
		// Superseded by a newer verdict or already revoked: nothing active changes.
		return out, nil
	}
	wasActive := s.active(cur, now)
	cur.Revoked = true
	if out.verdicts, err = s.setRecord(txn, key, cur); err != nil {
		return outcome{}, err
	}
	out.stored = cur
	if err := s.archive(txn, cur, EndedRevoked, revocationOf(ev), &out.ended); err != nil {
		return outcome{}, err
	}
	if wasActive {
		out.changes = append(out.changes, Change{Key: target.Key(), Reason: ReasonRevoke})
	}
	return out, nil
}

// setEvent stores ev under its ID until expires.
func setEvent(txn *badger.Txn, ev *obieproto.Event, expires time.Time) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	e := badger.NewEntry(eventKey(ev.ID), data)
	e.ExpiresAt = badgerExpiry(expires)
	return txn.SetEntry(e)
}

// setRecord stores rec under key until endedExpiry, so the sweep can still
// archive it after a downtime (ADR 0023), and enters it into the expiry index, revoked or not: the
// index holds exactly one entry per verdict record, which the sweep and
// the eviction rely on. It returns 1 if the index entry is new, else 0.
// Callers hold writeMu.
func (s *DB) setRecord(txn *badger.Txn, key []byte, rec *record) (int, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}
	expires := s.expiry(rec.Event)
	e := badger.NewEntry(key, data)
	e.ExpiresAt = badgerExpiry(s.endedExpiry(rec.Event))
	if err := txn.SetEntry(e); err != nil {
		return 0, err
	}
	index := expiryKey(expires, key)
	switch _, err := txn.Get(index); {
	case err == nil:
		return 0, nil
	case !errors.Is(err, badger.ErrKeyNotFound):
		return 0, err
	}
	return 1, txn.Set(index, nil)
}

// deleteIndex removes an expiry index entry and returns 1 if it existed,
// else 0.
func deleteIndex(txn *badger.Txn, index []byte) (int, error) {
	switch _, err := txn.Get(index); {
	case errors.Is(err, badger.ErrKeyNotFound):
		return 0, nil
	case err != nil:
		return 0, err
	}
	return 1, txn.Delete(index)
}

func getEvent(txn *badger.Txn, id string) (*obieproto.Event, error) {
	var ev obieproto.Event
	if err := getJSON(txn, eventKey(id), &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

func getRecord(txn *badger.Txn, key []byte) (*record, error) {
	var rec record
	if err := getJSON(txn, key, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// getJSON decodes the value of key into v; ErrNotFound if it does not exist.
func getJSON(txn *badger.Txn, key []byte, v any) error {
	item, err := txn.Get(key)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return item.Value(func(data []byte) error {
		if err := json.Unmarshal(data, v); err != nil {
			return fmt.Errorf("%w: decode %q: %w", errCorrupt, key, err)
		}
		return nil
	})
}
