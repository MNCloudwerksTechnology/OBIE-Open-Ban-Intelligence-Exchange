package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Erased counts what Erase removed.
type Erased struct {
	// Verdicts counts the latest verdicts of publishers, active or not, and
	// Ended those kept once they ended.
	Verdicts, Ended int
	// Events counts the signed events: the verdicts and revocations as they
	// were received or issued.
	Events int
	// Revocations counts those of a verdict the store had not seen.
	Revocations int
	// Overrides counts the operator overrides, in effect or expired.
	Overrides int
	// Waiting counts the events that still have to reach peers, such as the
	// withdrawal of this node's verdict: each is erased once it was sent.
	Waiting int
}

// eraseBatch is how many entries Erase removes per transaction.
const eraseBatch = 250

// Erase removes everything the store holds about the indicators whose keys
// match (ADR 0051). It remembers the IDs of the erased events, which name no
// address, until they expire: a replay is a duplicate, so an erased verdict
// does not return. Withdraw this node's own verdicts first. Blocks are not
// covered: they belong to package tally.
func (s *DB) Erase(match func(indicatorKey string) bool) (Erased, error) {
	s.writeMu.Lock()
	var out Erased
	var changes []Change
	err := s.writable() // also stores what the journal holds
	if err == nil {
		out, changes, err = s.erase(match)
	}
	if err == nil {
		err = s.sync()
	}
	s.writeMu.Unlock()
	s.notify(changes)
	if err != nil {
		return out, fmt.Errorf("erase from the store: %w", err)
	}
	return out, nil
}

// erase is Erase with writeMu held.
func (s *DB) erase(match func(string) bool) (out Erased, changes []Change, err error) {
	keys, err := s.findErasable(match)
	if err != nil {
		return out, nil, err
	}
	now := s.opts.Now()
	for batch := range slices.Chunk(keys, eraseBatch) {
		var part Erased
		var changed []Change
		var requeued []*queued
		var verdicts [][]byte
		err := s.update(func(txn *badger.Txn) error {
			part, changed, requeued, verdicts = Erased{}, nil, nil, nil
			for _, key := range batch {
				if err := s.eraseEntry(txn, key, now, &part, &changed, &requeued, &verdicts); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return out, changes, err
		}
		s.dropVerdicts(verdicts, now)
		for _, q := range requeued {
			q.Erase = true
		}
		changes = append(changes, changed...)
		out.Verdicts += part.Verdicts
		out.Ended += part.Ended
		out.Events += part.Events
		out.Revocations += part.Revocations
		out.Overrides += part.Overrides
		out.Waiting += part.Waiting
	}
	return out, changes, s.view(func(txn *badger.Txn) error {
		s.guests.reset(countGuests(txn))
		ended, err := s.countEnded(txn)
		if err == nil {
			s.endedCounts.reset(ended)
		}
		return err
	})
}

// findErasable returns the keys of the entries about the indicators that
// match.
func (s *DB) findErasable(match func(string) bool) ([][]byte, error) {
	var keys [][]byte
	err := s.view(func(txn *badger.Txn) error {
		walk := func(prefix []byte, values bool, about func(key, value []byte) string) error {
			it := txn.NewIterator(badger.IteratorOptions{Prefix: prefix, PrefetchValues: values, PrefetchSize: 100})
			defer it.Close()
			for it.Rewind(); it.Valid(); it.Next() {
				item := it.Item()
				check := func(value []byte) error {
					if match(about(item.Key(), value)) {
						keys = append(keys, item.KeyCopy(nil))
					}
					return nil
				}
				var err error
				if values {
					err = item.Value(check)
				} else {
					err = check(nil)
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
		// The indicator is the part of the key after the prefix, up to a NUL.
		inKey := func(prefix []byte) func(key, _ []byte) string {
			return func(key, _ []byte) string {
				indicator, _, _ := bytes.Cut(key[len(prefix):], keySeparator)
				return string(indicator)
			}
		}
		for _, prefix := range [][]byte{prefixVerdict, endedPrefix(EndedRevoked), endedPrefix(EndedExpired),
			prefixOverride, prefixExpiredOverride} {
			if err := walk(prefix, false, inKey(prefix)); err != nil {
				return err
			}
		}
		if err := walk(prefixRevoke, true, func(_, value []byte) string { return string(value) }); err != nil {
			return err
		}
		err := walk(prefixCrossing, true, func(_, value []byte) string {
			var c Crossing
			if json.Unmarshal(value, &c) != nil || c.Event == nil {
				return "" // it names no address
			}
			return c.Event.Key()
		})
		if err != nil {
			return err
		}
		return walk(prefixEvent, true, func(_, value []byte) string {
			var ev struct {
				Indicator obieproto.Indicator `json:"indicator"`
			}
			if json.Unmarshal(value, &ev) != nil {
				return ""
			}
			return ev.Indicator.Key()
		})
	})
	return keys, err
}

// eraseEntry removes the entry at key and counts it.
func (s *DB) eraseEntry(txn *badger.Txn, key []byte, now time.Time, out *Erased, changed *[]Change,
	requeued *[]*queued, verdicts *[][]byte) error {
	switch {
	case hasPrefix(key, prefixVerdict):
		rec, err := getRecord(txn, key)
		if err != nil {
			return ignoreNotFound(err)
		}
		index := expiryKey(s.expiry(rec.Event), key)
		removed, err := deleteIndex(txn, index)
		if err != nil {
			return err
		}
		if removed > 0 {
			*verdicts = append(*verdicts, index)
		}
		out.Verdicts++
		if s.active(rec, now) {
			*changed = append(*changed, Change{Key: rec.Event.Key(), Reason: ReasonRevoke})
		}
		if err := s.markErased(txn, rec.Event.ID, s.expiry(rec.Event), now); err != nil {
			return err
		}
	case hasPrefix(key, prefixOverride):
		o, err := deleteOverride(txn, key)
		if err != nil {
			return ignoreNotFound(err)
		}
		out.Overrides++
		*changed = append(*changed, Change{Key: o.Indicator.Key(), Reason: ReasonOverride})
		return nil
	case hasPrefix(key, prefixExpiredOverride):
		out.Overrides++
	case hasPrefix(key, prefixEnded):
		rec, err := getRecord(txn, key)
		if err != nil {
			return ignoreNotFound(err)
		}
		out.Ended++
		if err := s.markErased(txn, rec.Event.ID, s.expiry(rec.Event), now); err != nil {
			return err
		}
	case hasPrefix(key, prefixRevoke):
		item, err := txn.Get(key)
		if err != nil {
			if errors.Is(err, badger.ErrKeyNotFound) {
				return nil
			}
			return err
		}
		ends := time.Unix(int64(item.ExpiresAt()), 0) // #nosec G115 -- Unix seconds written from an int64.
		id, publisher, _ := bytes.Cut(key[len(prefixRevoke):], keySeparator)
		out.Revocations++
		if err := s.markErased(txn, string(id), ends, now); err != nil {
			return err
		}
		if err := txn.Delete(pendingRevocationKey(string(id), string(publisher))); err != nil {
			return err
		}
	case hasPrefix(key, prefixCrossing):
		var c Crossing
		if err := getJSON(txn, key, &c); err != nil {
			return ignoreNotFound(err)
		}
		// A verdict that may be with the other peers already has to be
		// withdrawn there, and so has what withdraws it.
		if c.Event == nil || c.Tried || c.Event.Type == obieproto.TypeRevoke {
			out.Waiting++
			return nil
		}
		out.Events++
	case hasPrefix(key, prefixEvent):
		ev, err := getEvent(txn, string(key[len(prefixEvent):]))
		if err != nil {
			return ignoreNotFound(err)
		}
		if q := s.queue.get(ev.ID); q != nil {
			out.Waiting++
			*requeued = append(*requeued, q)
			return setQueued(txn, &queued{ID: q.ID, Revoke: q.Revoke, Fresh: q.Fresh, Erase: true, lane: q.lane, seq: q.seq}, s.expiry(ev))
		}
		out.Events++
		if err := s.markErased(txn, ev.ID, s.expiry(ev), now); err != nil {
			return err
		}
	}
	return txn.Delete(key)
}

// markErased remembers the ID of an erased event until it expires, whatever
// the number of markers.
func (s *DB) markErased(txn *badger.Txn, id string, expires, now time.Time) error {
	if !now.Before(expires) {
		return nil
	}
	seen := badger.NewEntry(seenKey(id), nil)
	seen.ExpiresAt = badgerExpiry(expires)
	return txn.SetEntry(seen)
}

func ignoreNotFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}
