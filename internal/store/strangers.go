package store

import (
	"bytes"
	"sync"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Keys cost nothing, so whatever the store keeps for a publisher it does
// not know must be bounded for all of them together (ADR 0042). Verdicts
// are, by Options.MaxIndicators, and ended ones by Options.MaxEnded. This
// file bounds the rest: early revocations — those of verdicts the store has
// not seen — and the markers that make replays duplicates. The events of
// strangers that no verdict record needs are not stored at all.

// guests bounds what the store keeps for publishers besides their verdicts.
// Badger's TTL forgets entries silently, so the counts may stay too high
// until a sweep that finds a limit reached recounts.
type guests struct {
	self string
	// maxEarly caps the early revocations of all strangers together and of
	// each trusted publisher; maxSeen the seen markers above which
	// strangers' events leave none.
	maxEarly, maxSeen int

	mu      sync.Mutex
	trusted map[string]bool
	// early counts the early revocations by publisher; total is their sum
	// and strangers that of publishers that are neither trusted nor this
	// node. Every Put needs them, and a flood may use a key per event, so
	// they are not summed up each time.
	early     map[string]int
	total     int
	strangers int
	seen      int
	// warned is set once a limit was logged, until a recount finds the
	// strangers below 90% of it again.
	warned bool
}

// known reports whether publisher is this node or trusted. Callers hold mu.
func (g *guests) known(publisher string) bool {
	return g.trusted[publisher] || (g.self != "" && publisher == g.self)
}

// stranger reports whether publisher is neither trusted nor this node.
func (g *guests) stranger(publisher string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.known(publisher)
}

// setTrusted replaces the trusted publishers.
func (g *guests) setTrusted(peerIDs []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trusted = make(map[string]bool, len(peerIDs))
	for _, id := range peerIDs {
		g.trusted[id] = true
	}
	g.sum()
}

// sum adds up the early revocations. Callers hold mu.
func (g *guests) sum() {
	g.total, g.strangers = 0, 0
	for publisher, n := range g.early {
		g.total += n
		if !g.known(publisher) {
			g.strangers += n
		}
	}
}

// reset replaces the counts with those of a recount.
func (g *guests) reset(early map[string]int, seen int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.early, g.seen = early, seen
	g.sum()
	if g.strangers < g.maxEarly/10*9 {
		g.warned = false
	}
	earlyGauge.Set(float64(g.total))
}

// add counts an early revocation by the publisher early, if any, and seen
// more markers.
func (g *guests) add(early string, seen int) {
	if early == "" && seen == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seen += seen
	if early != "" {
		g.early[early]++
		g.total++
		if !g.known(early) {
			g.strangers++
		}
	}
	earlyGauge.Set(float64(g.total))
}

// room reports whether another early revocation by publisher may be kept:
// this node's own always, one of a trusted publisher within its own limit,
// and one of a stranger within the limit all strangers share. So whatever
// strangers send, a trusted publisher has room. warn is set if this is the
// first one refused.
func (g *guests) room(publisher string) (ok, warn bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := g.strangers
	if g.known(publisher) {
		n = g.early[publisher]
	}
	if n < g.maxEarly || (g.self != "" && publisher == g.self) {
		return true, false
	}
	warn, g.warned = !g.warned, true
	return false, warn
}

// roomForMarker reports whether an event of publisher may leave a seen
// marker.
func (g *guests) roomForMarker(publisher string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen < g.maxSeen || g.known(publisher)
}

// full reports whether a limit is reached as far as counted.
func (g *guests) full() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.strangers >= g.maxEarly || g.seen >= g.maxSeen {
		return true
	}
	for _, n := range g.early {
		if n >= g.maxEarly {
			return true
		}
	}
	return false
}

// SetTrusted replaces the publishers the operator trusts (Options.Trusted)
// and what they must agree on (Options.Agreement), e.g. after a reload.
func (s *DB) SetTrusted(peerIDs []string, agree Agreement) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.guests.setTrusted(peerIDs)
	trusted := make(map[string]bool, len(peerIDs))
	for _, id := range peerIDs {
		trusted[id] = true
	}
	s.room.setPolicy(trusted, agree, s.opts.Now())
}

// countGuests counts the early revocations by publisher and the seen
// markers, by their keys alone.
func countGuests(txn *badger.Txn) (early map[string]int, seen int) {
	early = map[string]int{}
	walk := func(prefix []byte, fn func(key []byte)) {
		it := txn.NewIterator(badger.IteratorOptions{Prefix: prefix})
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			fn(it.Item().Key())
		}
	}
	walk(prefixRevoke, func(key []byte) {
		_, publisher, _ := bytes.Cut(key[len(prefixRevoke):], keySeparator)
		early[string(publisher)]++
	})
	walk(prefixSeen, func([]byte) { seen++ })
	return early, seen
}

// recountGuests counts again once a limit is reached, for the entries that
// expired since to make room.
func (s *DB) recountGuests() error {
	if !s.guests.full() {
		return nil
	}
	return s.view(func(txn *badger.Txn) error {
		s.guests.reset(countGuests(txn))
		return nil
	})
}

// roomForEarly reports whether the early revocation ev may be kept.
func (s *DB) roomForEarly(ev *obieproto.Event) bool {
	ok, warn := s.guests.room(ev.Publisher.PeerID)
	if warn {
		s.log.Warn("the store keeps the most withdrawals of verdicts it has not seen; more are not kept until older ones expire",
			"publisher", ev.Publisher.PeerID, "max", s.guests.maxEarly)
	}
	return ok
}

// setSeen marks the ID of ev as seen until it expires, so that a replay is
// a duplicate. Once the store holds the most markers, strangers' events
// leave none: their replays are judged again, like the first time.
func (s *DB) setSeen(txn *badger.Txn, ev *obieproto.Event, out *outcome) error {
	if !s.guests.roomForMarker(ev.Publisher.PeerID) {
		return nil
	}
	seen := badger.NewEntry(seenKey(ev.ID), nil)
	seen.ExpiresAt = badgerExpiry(s.expiry(ev))
	out.seen++
	return txn.SetEntry(seen)
}

// setEffect stores ev, which no verdict record needs: a revocation. Of a
// stranger's only the ID is kept.
func (s *DB) setEffect(txn *badger.Txn, ev *obieproto.Event, out *outcome) error {
	if s.guests.stranger(ev.Publisher.PeerID) {
		return s.setSeen(txn, ev, out)
	}
	return setEvent(txn, ev, s.expiry(ev))
}
