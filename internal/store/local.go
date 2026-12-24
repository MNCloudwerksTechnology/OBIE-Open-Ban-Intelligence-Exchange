package store

import (
	"errors"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// This file keeps the verdicts of this node that stay on it: a node that
// does not publish (mesh.publish) blocks by its own reports, but no peer
// learns of them (ADR 0056).

// PutLocal is Put for a verdict of this node that stays here; see Store.
func (s *DB) PutLocal(ev *obieproto.Event) (bool, error) { return s.store(ev, putLocal) }

// keepLocal marks ev, a verdict of this node that was just stored, as one no
// peer was told; cur is the verdict of this node it replaced, nil if there
// was none. The mark names the last verdict the peers have in its place, so
// that it can still be withdrawn. Callers hold writeMu.
func (s *DB) keepLocal(txn *badger.Txn, ev *obieproto.Event, cur *record, now time.Time, out *outcome) error {
	if ev.Type != obieproto.TypeVerdict {
		return nil
	}
	var peersHave string
	if cur != nil && s.active(cur, now) {
		before, local, err := getLocal(txn, cur.Event.ID)
		if err != nil {
			return err
		}
		q := s.queue.get(cur.Event.ID)
		switch {
		case local:
			peersHave = before
		case q != nil && q.Fresh && !q.tried:
			// It still waits and no peer needs it any more.
			out.queue = func() { s.queue.change(nil, []*queued{q}) }
			if err := txn.Delete(q.key()); err != nil {
				return err
			}
		default:
			peersHave = cur.Event.ID
		}
	}
	mark := badger.NewEntry(localKey(ev.ID), []byte(peersHave))
	mark.ExpiresAt = badgerExpiry(s.expiry(ev))
	return txn.SetEntry(mark)
}

// PeersHave tells what peers have in the place of a local verdict; see Store.
func (s *DB) PeersHave(id string) (instead string, local bool, err error) {
	err = s.view(func(txn *badger.Txn) error {
		var err error
		instead, local, err = getLocal(txn, id)
		return err
	})
	return instead, local, err
}

// getLocal reads the mark of the verdict id; local is false if it has none.
func getLocal(txn *badger.Txn, id string) (peersHave string, local bool, err error) {
	item, err := txn.Get(localKey(id))
	if errors.Is(err, badger.ErrKeyNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return peersHave, true, item.Value(func(v []byte) error {
		peersHave = string(v)
		return nil
	})
}
