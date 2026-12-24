package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// maxEvictionsPerPut bounds the records one Put evicts. Above one, a store
// holding more than MaxIndicators records (e.g. after the cap was lowered)
// shrinks back to it.
const maxEvictionsPerPut = 2

// makeRoom reports whether the new record rec fits into the store. Below
// MaxIndicators records it does. At the cap, a record that is worth less
// makes room (room.victim, ADR 0054); if there is none, rec is refused.
// This node's own verdicts never make room, and are stored even if nothing
// can (ADR 0017).
func (s *DB) makeRoom(txn *badger.Txn, rec *record, now time.Time, out *outcome) (bool, error) {
	ev := rec.Event
	if s.verdicts.Load() < int64(s.opts.MaxIndicators)/10*9 {
		s.full.Store(false)
	}
	n := newcomer{key: ev.Key(), expires: indexTime(s.expiry(ev)),
		own: s.opts.Self != "" && ev.Publisher.PeerID == s.opts.Self}
	// One that was revoked before it came counts for nothing.
	n.known = !n.own && !rec.Revoked && !s.guests.stranger(ev.Publisher.PeerID)
	// forStranger is set once a verdict went that a stranger's may replace.
	forStranger, asked := false, false
	for {
		held := s.verdicts.Load() + int64(out.verdicts)
		if held < int64(s.opts.MaxIndicators) {
			return true, nil
		}
		s.warnFull()
		if out.evicted == maxEvictionsPerPut {
			return n.own || n.known || forStranger, nil
		}
		if n.known && !asked {
			n.completes, asked = s.room.completes(rec, now), true
		}
		n.over = held > int64(s.opts.MaxIndicators)
		h := s.room.victim(n, now)
		if h == nil {
			return n.own, nil // also if some went because the limit was lowered
		}
		index := expiryKey(time.Unix(int64(h.expires), 0), verdictKey(h.key, h.by.id))
		change, err := s.evict(txn, index, now, out)
		if err != nil {
			return false, err
		}
		if h.rank == rankIdle {
			forStranger = true
		} else {
			out.trustedEvicted++
		}
		s.room.remove(h, now)
		s.removed = append(s.removed, h)
		out.verdicts--
		out.evicted++
		if change.Key != "" {
			out.changes = append(out.changes, change)
		}
	}
}

// warnFull logs that the store reached MaxIndicators, once until it drops
// below 90% of it again.
func (s *DB) warnFull() {
	if !s.full.Swap(true) {
		s.log.Warn("event store full; new verdicts replace those that matter least", "max_indicators", s.opts.MaxIndicators)
	}
}

// trustedLossInterval is the least time between two warnings that the store
// has no room for the verdicts of trusted publishers.
const trustedLossInterval = 10 * time.Minute

// noteTrustedLoss counts the verdicts of trusted publishers that went or were
// refused because the store is full, and says so: at once, and then at most
// every trustedLossInterval. Callers hold writeMu.
func (s *DB) noteTrustedLoss(evicted int, refused bool, now time.Time) {
	if evicted == 0 && !refused {
		return
	}
	s.lossEvicted += evicted
	trustedLossTotal.WithLabelValues(lossEvicted).Add(float64(evicted))
	if refused {
		s.lossRefused++
		trustedLossTotal.WithLabelValues(lossRefused).Inc()
	}
	if since := now.Sub(s.lossWarned); !s.lossWarned.IsZero() && since >= 0 && since < trustedLossInterval {
		return
	}
	s.log.Warn("event store full; verdicts of trusted publishers are removed or refused, so some addresses may not be blocked",
		"max_indicators", s.opts.MaxIndicators, "removed", s.lossEvicted, "refused", s.lossRefused,
		"next", "raise store.max_indicators if the server has the memory, or ask why a publisher reports so much")
	s.lossWarned, s.lossEvicted, s.lossRefused = now, 0, 0
}

// evict removes an expiry index entry, the verdict record it points to and
// the record's event. The event's ID stays known until it expires (see
// setSeen), so a replay is a duplicate. It returns the change to notify, with an empty Key
// if nothing active changed.
func (s *DB) evict(txn *badger.Txn, index []byte, now time.Time, out *outcome) (Change, error) {
	if err := txn.Delete(index); err != nil {
		return Change{}, err
	}
	at, key := parseExpiryKey(index)
	rec, err := getRecord(txn, key)
	switch {
	case errors.Is(err, ErrNotFound):
		return Change{}, nil // already expired
	case errors.Is(err, errCorrupt):
		s.log.Error("evicting undecodable verdict", "key", string(key), "error", err)
		return Change{}, txn.Delete(key)
	case err != nil:
		return Change{}, err
	case s.expiry(rec.Event).Unix() != at.Unix():
		return Change{}, nil // stale index entry; the record has its own
	}
	if err := txn.Delete(key); err != nil {
		return Change{}, err
	}
	if err := txn.Delete(eventKey(rec.Event.ID)); err != nil {
		return Change{}, err
	}
	if err := s.setSeen(txn, rec.Event, out); err != nil {
		return Change{}, err
	}
	s.log.Debug("evicted verdict", "event", rec.Event.ID, "indicator", rec.Event.Key(),
		"publisher", rec.Event.Publisher.PeerID, "expires_at", s.expiry(rec.Event))
	if !s.active(rec, now) {
		// Revoked, or expired before the sweep came.
		return Change{}, s.archiveExpired(txn, rec, now, &out.ended)
	}
	return Change{Key: rec.Event.Key(), Reason: ReasonEvict}, nil
}

// worth is what the index needs of a record: decoding the rest of each
// would double the time that readRoom takes.
type worth struct {
	Event struct {
		IssuedAt time.Time         `json:"issued_at"`
		Verdict  obieproto.Verdict `json:"verdict"`
	} `json:"event"`
	Revoked bool `json:"revoked"`
}

// readRoom fills the index of the verdict records, which has one entry for
// each in the expiry index, and returns their number.
func (s *DB) readRoom(txn *badger.Txn, now time.Time) int64 {
	s.room.reset()
	var n int64
	index := txn.NewIterator(badger.IteratorOptions{Prefix: prefixExpiry})
	defer index.Close()
	for index.Rewind(); index.Valid(); index.Next() {
		if at, target := parseExpiryKey(index.Item().Key()); bytes.HasPrefix(target, prefixVerdict) {
			// Void until its record is found.
			s.room.insert(indicatorOfVerdictKey(target), publisherOfVerdictKey(target), indexTime(at), now).void = true
			n++
		}
	}
	records := txn.NewIterator(badger.IteratorOptions{Prefix: prefixVerdict, PrefetchValues: true, PrefetchSize: 1000})
	defer records.Close()
	for records.Rewind(); records.Valid(); records.Next() {
		item := records.Item()
		var rec worth
		err := item.Value(func(data []byte) error { return json.Unmarshal(data, &rec) })
		if err != nil {
			continue // it stays void, and goes first
		}
		expires := indexTime(s.capped(rec.Event.IssuedAt.Add(time.Duration(rec.Event.Verdict.TTLSeconds)*time.Second), rec.Event.IssuedAt))
		h := s.room.find(indicatorOfVerdictKey(item.Key()), publisherOfVerdictKey(item.Key()), expires)
		if h != nil && h.expires == expires {
			h.confidence, h.void = rec.Event.Verdict.Confidence, rec.Revoked
			h.ban = rec.Event.Verdict.SuggestedAction == obieproto.ActionBan
		}
	}
	s.room.rankAll(now)
	return n
}

// addVerdicts adds delta to the number of verdict records. Callers hold
// writeMu.
func (s *DB) addVerdicts(delta int) {
	verdictsGauge.Set(float64(s.verdicts.Add(int64(delta))))
}

// dropVerdicts takes the verdict records whose entries in the expiry index
// were removed out of the count and of what makes room. Callers hold writeMu.
func (s *DB) dropVerdicts(index [][]byte, now time.Time) {
	s.addVerdicts(-len(index))
	for _, key := range index {
		at, target := parseExpiryKey(key)
		h := s.room.find(indicatorOfVerdictKey(target), publisherOfVerdictKey(target), indexTime(at))
		if h != nil && h.expires == indexTime(at) {
			s.room.remove(h, now)
		}
	}
}

// Verdicts returns the number of verdict records held, active, revoked or
// expired but not yet swept; MaxIndicators bounds it.
func (s *DB) Verdicts() int64 {
	return s.verdicts.Load()
}
