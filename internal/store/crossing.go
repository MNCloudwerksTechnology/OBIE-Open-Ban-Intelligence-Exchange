package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// This file keeps what passes between the mesh and the external peers of a
// hub: which events wait, and which verdicts went across, so that their
// withdrawal follows even if nothing else would let it (ADR 0056).

// Way is a direction between the mesh and the external peers.
type Way string

// The ways an event can pass.
const (
	// WayOut leads from the mesh to the external peers.
	WayOut Way = "out"
	// WayIn leads from the external peers to the mesh.
	WayIn Way = "in"
)

// Crossing is an event that passes, or passed, one way.
type Crossing struct {
	ID string `json:"-"`
	// Publisher is the peer ID of who signed it.
	Publisher string `json:"publisher"`
	// Tried is set once it may have gone across.
	Tried bool `json:"tried,omitempty"`
	// Event is the event while it waits; nil once it went across: what is
	// kept from then on names no address.
	Event *obieproto.Event `json:"event,omitempty"`
}

// SaveCrossing records ev as passing the given way. While waiting is set the
// event itself is kept, until ev expires for this store (Options.MaxAge).
// Without it the record names no address and stays until ev expires for the
// peers, who know nothing of that limit: its withdrawal must still follow.
// tried says that it may be with
// the peers there from now on: that, and a revocation, is on disk when
// SaveCrossing returns. While the disk is full or read-only it records
// nothing and returns an error matching ErrDiskFull or ErrReadOnly.
func (s *DB) SaveCrossing(way Way, ev *obieproto.Event, waiting, tried bool) error {
	c := Crossing{Publisher: ev.Publisher.PeerID, Tried: tried}
	if waiting {
		c.Event = ev
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	e := badger.NewEntry(crossingKey(way, ev.ID), data)
	e.ExpiresAt = badgerExpiry(ev.ExpiresAt())
	if waiting {
		e.ExpiresAt = badgerExpiry(s.expiry(ev))
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err = s.writable()
	if err == nil {
		err = s.update(func(txn *badger.Txn) error { return txn.SetEntry(e) })
	}
	if err == nil && waiting && (tried || ev.Type == obieproto.TypeRevoke) {
		err = s.sync()
	}
	if err != nil {
		return fmt.Errorf("record that event %s passes %s: %w", ev.ID, way, err)
	}
	return nil
}

// Crossing returns the event id as recorded for the given way, or
// ErrNotFound.
func (s *DB) Crossing(way Way, id string) (Crossing, error) {
	c := Crossing{ID: id}
	err := s.view(func(txn *badger.Txn) error { return getJSON(txn, crossingKey(way, id), &c) })
	return c, err
}

// DropCrossing forgets the event id for the given way.
func (s *DB) DropCrossing(way Way, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.writable(); err != nil {
		return err
	}
	return s.update(func(txn *badger.Txn) error { return txn.Delete(crossingKey(way, id)) })
}

// WaitingCrossings returns the events that an earlier run left waiting to
// pass the given way, in the order they were issued.
func (s *DB) WaitingCrossings(way Way) ([]Crossing, error) {
	var out []Crossing
	err := s.view(func(txn *badger.Txn) error {
		prefix := crossingKey(way, "")
		it := txn.NewIterator(badger.IteratorOptions{Prefix: prefix, PrefetchValues: true, PrefetchSize: 100})
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			c := Crossing{ID: string(bytes.TrimPrefix(it.Item().Key(), prefix))}
			err := it.Item().Value(func(v []byte) error { return json.Unmarshal(v, &c) })
			if err != nil {
				s.log.Error("an event waiting to pass cannot be read; it is not sent", "event", c.ID, "way", string(way), "error", err)
				continue
			}
			if c.Event != nil {
				out = append(out, c)
			}
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b Crossing) int {
		return cmp.Or(a.Event.IssuedAt.Compare(b.Event.IssuedAt.Time), cmp.Compare(a.ID, b.ID))
	})
	return out, err
}
