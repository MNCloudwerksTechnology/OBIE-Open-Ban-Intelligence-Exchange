package store

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// This file limits how long the store keeps what it holds of an address
// (Options.MaxAge, ADR 0051). An event counts from when it was issued, not
// from when it ended: the limit answers how old what is stored can be.

// expiry returns when the event ev ends for the store: when it expires, or
// once it is as old as Options.MaxAge.
func (s *DB) expiry(ev *obieproto.Event) time.Time { return s.capped(ev.ExpiresAt(), ev.IssuedAt.Time) }

// expired reports whether ev ended for the store at now.
func (s *DB) expired(ev *obieproto.Event, now time.Time) bool { return !now.Before(s.expiry(ev)) }

// endedExpiry returns when the store forgets a verdict that ended:
// Options.EndedRetention after it expired, or once it is as old as
// Options.MaxAge.
func (s *DB) endedExpiry(ev *obieproto.Event) time.Time {
	return s.capped(ev.ExpiresAt().Add(s.opts.EndedRetention), ev.IssuedAt.Time)
}

// overrideExpiry returns when the store forgets the override o, which has an
// expiry.
func (s *DB) overrideExpiry(o *Override) time.Time {
	return s.capped(o.ExpiresAt.Add(OverrideRetention), o.ExpiresAt)
}

// capped returns at, but at most Options.MaxAge after from.
func (s *DB) capped(at, from time.Time) time.Time {
	if s.opts.MaxAge > 0 {
		if limit := from.Add(s.opts.MaxAge); at.After(limit) {
			return limit
		}
	}
	return at
}

// realignBatch is how many entries applyMaxAge handles per transaction; each
// may write an event of up to 4 KiB, twice.
const realignBatch = 250

// applyMaxAge brings what earlier runs stored in line with Options.MaxAge,
// if that changed since: when an entry ends is part of the entry and of the
// expiry index. While the disk takes no writes, the store goes on with the
// limit it had. Start calls it before anything else uses the database.
func (s *DB) applyMaxAge(db *badger.DB) error {
	var was time.Duration
	err := db.View(func(txn *badger.Txn) error {
		item, err := txn.Get(maxAgeKey)
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return item.Value(func(v []byte) error {
			if len(v) != 8 {
				return fmt.Errorf("%w: %d bytes at %q", errCorrupt, len(v), maxAgeKey)
			}
			was = time.Duration(binary.BigEndian.Uint64(v)) // #nosec G115 -- written from a time.Duration below.
			return nil
		})
	})
	if err != nil && !errors.Is(err, errCorrupt) {
		return err
	}
	if err == nil && was == s.opts.MaxAge {
		return nil
	}
	if s.dir != "" {
		if space := checkOpen(s.dir, s.statfs); space != nil {
			s.log.Warn("the retention limit cannot be applied to what is stored while the disk takes no writes; the node "+
				"goes on with the one before until it restarts", "limit", s.opts.MaxAge, "before", was, "error", space)
			s.opts.MaxAge = was
			return nil
		}
	}
	s.log.Info("applying the changed retention limit to what is stored", "limit", s.opts.MaxAge, "before", was)
	now := s.opts.Now()
	// Interrupted from here on, the pass runs again, whatever the limit is
	// then.
	if err := db.Update(func(txn *badger.Txn) error { return txn.Set(maxAgeKey, nil) }); err != nil {
		return err
	}
	// The entries of the verdicts in the expiry index are built anew: an
	// interrupted pass may have left some of either limit.
	err = eachBatch(db, prefixExpiry, func(txn *badger.Txn, key []byte, _ *badger.Item) error {
		if _, target := parseExpiryKey(key); slices.Equal(target[:min(len(target), len(prefixVerdict))], prefixVerdict) {
			return txn.Delete(key)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, prefix := range [][]byte{prefixVerdict, prefixEvent, prefixRevoke, prefixEnded, prefixOverride, prefixSeen, prefixQueue, prefixLocal, prefixCrossing} {
		err := eachBatch(db, prefix, func(txn *badger.Txn, key []byte, item *badger.Item) error {
			err := s.realign(txn, prefix, key, item, now)
			if errors.Is(err, errCorrupt) {
				s.log.Error("dropping an undecodable entry", "key", string(key), "error", err)
				return txn.Delete(key)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return db.Update(func(txn *badger.Txn) error {
		return txn.Set(maxAgeKey, binary.BigEndian.AppendUint64(nil, uint64(s.opts.MaxAge))) // #nosec G115 -- never negative.
	})
}

// realign gives the entry at key, one of the keyspace prefix, the end it has
// now, or deletes it.
func (s *DB) realign(txn *badger.Txn, prefix, key []byte, item *badger.Item, now time.Time) error {
	set := func(ends time.Time, value []byte) error {
		if !now.Before(ends) {
			return txn.Delete(key)
		}
		e := badger.NewEntry(key, value)
		e.ExpiresAt = badgerExpiry(ends)
		return txn.SetEntry(e)
	}
	had := now.Add(obieproto.MaxTTLSeconds*time.Second + s.opts.EndedRetention)
	if at := item.ExpiresAt(); at > 0 {
		had = time.Unix(int64(at), 0) // #nosec G115 -- Unix seconds written from an int64.
	}
	value, err := item.ValueCopy(nil)
	if err != nil {
		return err
	}
	if hasPrefix(prefix, prefixSeen) || hasPrefix(prefix, prefixQueue) || hasPrefix(prefix, prefixLocal) { // they hold only the ID of an event
		return set(s.capped(had, now), value)
	}
	decode := func(v any) error {
		if err := json.Unmarshal(value, v); err != nil {
			return fmt.Errorf("%w: %w", errCorrupt, err)
		}
		return nil
	}
	switch {
	case hasPrefix(prefix, prefixVerdict):
		var rec record
		if err := decode(&rec); err != nil {
			return err
		}
		ends := s.endedExpiry(rec.Event)
		if err := set(ends, value); err != nil || !now.Before(ends) {
			return err
		}
		return txn.Set(expiryKey(s.expiry(rec.Event), key), nil)
	case hasPrefix(prefix, prefixCrossing):
		var c Crossing
		if err := decode(&c); err != nil {
			return err
		}
		if c.Event == nil { // it names no address; see SaveCrossing
			return set(had, value)
		}
		if ends := s.expiry(c.Event); now.Before(ends) || !c.Tried {
			return set(ends, value)
		}
		// The peers may have it: only the event goes.
		ends := c.Event.ExpiresAt()
		c.Event = nil
		if value, err = json.Marshal(c); err != nil {
			return err
		}
		return set(ends, value)
	case hasPrefix(prefix, prefixEvent):
		var ev obieproto.Event
		if err := decode(&ev); err != nil {
			return err
		}
		return set(s.expiry(&ev), value)
	case hasPrefix(key, prefixPendingRevocation):
		var r Revocation
		if err := decode(&r); err != nil {
			return err
		}
		return set(s.revocationExpiry(r.At), value)
	case hasPrefix(key, prefixExpiredOverride):
		var o Override
		if err := decode(&o); err != nil {
			return err
		}
		return set(earlier(had, s.overrideExpiry(&o)), value)
	case hasPrefix(prefix, prefixEnded):
		var rec record
		if err := decode(&rec); err != nil {
			return err
		}
		// Kept for the retention it was stored with, as ever.
		return set(earlier(had, s.endedExpiry(rec.Event)), value)
	case hasPrefix(prefix, prefixRevoke):
		// Its revocation is next to it, except of versions before ADR 0023.
		var r Revocation
		switch err := getJSON(txn, join(prefixPendingRevocation, key[len(prefixRevoke):]), &r); {
		case err == nil:
			return set(s.revocationExpiry(r.At), value)
		case errors.Is(err, ErrNotFound):
			return set(s.capped(had, now), value)
		default:
			return err
		}
	case hasPrefix(prefix, prefixOverride):
		var o Override
		if err := decode(&o); err != nil {
			return err
		}
		if o.ExpiresAt.IsZero() {
			return nil
		}
		return set(s.overrideExpiry(&o), value)
	}
	return nil
}

// revocationExpiry is the expiry of a revocation issued at at.
func (s *DB) revocationExpiry(at time.Time) time.Time {
	return s.capped(at.Add(obieproto.MaxTTLSeconds*time.Second), at)
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func hasPrefix(key, prefix []byte) bool {
	return len(key) >= len(prefix) && slices.Equal(key[:len(prefix)], prefix)
}

// eachBatch calls fn for every entry with prefix, in transactions of
// realignBatch entries; fn may write.
func eachBatch(db *badger.DB, prefix []byte, fn func(txn *badger.Txn, key []byte, item *badger.Item) error) error {
	from := slices.Clone(prefix)
	for from != nil {
		err := db.Update(func(txn *badger.Txn) error {
			var keys [][]byte
			it := txn.NewIterator(badger.IteratorOptions{Prefix: prefix})
			for it.Seek(from); it.Valid() && len(keys) <= realignBatch; it.Next() {
				keys = append(keys, it.Item().KeyCopy(nil))
			}
			it.Close()
			from = nil
			if len(keys) > realignBatch {
				from, keys = keys[realignBatch], keys[:realignBatch]
			}
			for _, key := range keys {
				item, err := txn.Get(key)
				if errors.Is(err, badger.ErrKeyNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if err := fn(txn, key, item); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
