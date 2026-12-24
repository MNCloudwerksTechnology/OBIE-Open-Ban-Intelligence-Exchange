package store

import (
	"cmp"
	"container/heap"
	"math"
	"strings"
	"time"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// This file decides which verdict makes room in a full store (ADR 0052).
// Which one that is depends on what the verdicts of an indicator amount to
// together, so the store keeps an index of all of them in memory: a scan of
// the database for every Put would take too long.

// matchWindow is how long a trusted publisher's verdict that no other one
// supports yet is safe from new ones like it: a slower publisher may be
// about to report the same address.
const matchWindow = time.Hour

// Vote is the active ban verdict of a trusted publisher, or of this node,
// on an indicator.
type Vote struct {
	Publisher  string
	Confidence float64
	// Spare is set by an Agreement: the votes are enough without this one.
	Spare bool
}

// Agreement reports whether votes on an indicator are enough to block it,
// and if they are, sets Vote.Spare of each. It must not keep votes.
type Agreement func(votes []Vote) bool

// rank is what a verdict is worth keeping for. When the store is full,
// verdicts of a lower rank go first.
type rank uint8

const (
	// rankIdle: a verdict that counts for nothing the operator trusts. It is
	// of a publisher without trust, or was revoked, or expired.
	rankIdle rank = iota
	// rankSingle: a trusted publisher's, on an indicator on which too few
	// agree to block it.
	rankSingle
	// rankSpare: a trusted publisher's, on an indicator that is blocked
	// without it, too.
	rankSpare
	// rankNeeded: a trusted publisher's that a block needs.
	rankNeeded
	// rankOwn: this node's own, which never make room.
	rankOwn
)

// The queues hold the verdicts of a rank in the order in which they go;
// singles are in two of them.
const (
	queueIdle = iota
	queueOldestSingle
	queueNewestSingle
	queueSpare
	queueNeeded
	numQueues
)

var queuesOf = [...][]int{
	rankIdle:   {queueIdle},
	rankSingle: {queueOldestSingle, queueNewestSingle},
	rankSpare:  {queueSpare},
	rankNeeded: {queueNeeded},
	rankOwn:    {},
}

// held is a verdict record as the index knows it. A node may hold a million:
// it is laid out to take 64 bytes.
type held struct {
	// key is the indicator, and next another verdict on it.
	key  string
	next *held
	by   *holder
	// confidence is that of the verdict.
	confidence float64
	// order is the place among all in which the store came to hold a verdict
	// of the publisher on the indicator, at the earliest at its start; see
	// room.nextOrder.
	order uint64
	// expires is the expiry in the record's key in the expiry index.
	expires uint32
	// at are the places in the queues of its rank.
	at [2]int32
	// ban is whether the verdict suggests a ban, and void whether it counts
	// for nothing: revoked, or a stale index entry.
	ban, void bool
	rank      rank
}

// holder is a publisher with the number of its verdicts.
type holder struct {
	id      string
	trusted bool
	n       int
}

// room is the index. It holds one entry for each of a verdict in the expiry
// index, so whatever adds or removes one there must do so here. Its methods
// are called with DB.writeMu held.
type room struct {
	self    string
	trusted map[string]bool
	agree   Agreement
	// first is one verdict on each indicator.
	first   map[string]*held
	holders map[string]*holder
	queues  [numQueues]queue
	last    uint64 // of held.order
	votes   []Vote
	voters  []*held
}

func newRoom(self string) *room {
	r := &room{self: self}
	r.reset()
	return r
}

// reset empties the index.
func (r *room) reset() {
	r.first, r.holders = map[string]*held{}, map[string]*holder{}
	expiring := func(a, b *held) int {
		return cmp.Or(cmp.Compare(a.expires, b.expires), strings.Compare(a.key, b.key), strings.Compare(a.by.id, b.by.id))
	}
	r.queues = [numQueues]queue{
		queueIdle:         {order: expiring},
		queueOldestSingle: {order: func(a, b *held) int { return cmp.Compare(a.order, b.order) }},
		queueNewestSingle: {order: func(a, b *held) int { return cmp.Compare(b.order, a.order) }, slot: 1},
		queueSpare:        {order: expiring},
		queueNeeded:       {order: expiring},
	}
}

// setPolicy replaces whom the operator trusts and what is enough to block.
func (r *room) setPolicy(trusted map[string]bool, agree Agreement, now time.Time) {
	r.trusted, r.agree = trusted, agree
	for id, by := range r.holders {
		by.trusted = trusted[id]
	}
	r.rankAll(now)
}

// rankAll ranks every verdict anew.
func (r *room) rankAll(now time.Time) {
	for i := range r.queues {
		clear(r.queues[i].items)
		r.queues[i].items = r.queues[i].items[:0]
	}
	for _, first := range r.first {
		r.setRanks(first, now)
		for h := first; h != nil; h = h.next {
			for _, q := range queuesOf[h.rank] {
				r.queues[q].Push(h)
			}
		}
	}
	for i := range r.queues {
		heap.Init(&r.queues[i])
	}
}

// find returns the verdict of publisher on the indicator key that expires at
// expires, else the one that is not stale, or nil.
func (r *room) find(key, publisher string, expires uint32) *held {
	var found *held
	for h := r.first[key]; h != nil; h = h.next {
		if h.by.id != publisher {
			continue
		}
		if h.expires == expires {
			return h
		}
		if found == nil || found.void {
			found = h
		}
	}
	return found
}

// orderBits is how many bits of held.order count within a second.
const orderBits = 28

// nextOrder returns the order of a verdict that comes at now: the second,
// and a count within it. It grows even if the clock is set back.
func (r *room) nextOrder(now time.Time) uint64 {
	r.last = max(r.last+1, uint64(max(now.Unix(), 0))<<orderBits) // #nosec G115 -- clamped to >= 0.
	return r.last
}

// waited is how long h has been held at now, to the second.
func (h *held) waited(now time.Time) time.Duration {
	return time.Duration(now.Unix()-int64(h.order>>orderBits)) * time.Second // #nosec G115 -- 36 bits.
}

// insert adds a verdict without ranking it.
func (r *room) insert(key, publisher string, expires uint32, now time.Time) *held {
	by := r.holders[publisher]
	if by == nil {
		by = &holder{id: publisher, trusted: r.trusted[publisher]}
		r.holders[publisher] = by
	}
	h := &held{key: key, by: by, expires: expires, order: r.nextOrder(now)}
	r.link(h)
	return h
}

// link enters h under its indicator and its publisher.
func (r *room) link(h *held) {
	h.by.n++
	if first := r.first[h.key]; first != nil {
		h.key = first.key // one string for all
		h.next, first.next = first.next, h
		return
	}
	h.next = nil
	r.first[h.key] = h
}

// set takes the record rec as it is stored now, until ends. fresh says that there was
// none before: whatever the index still has is a stale entry.
func (r *room) set(rec *record, ends time.Time, fresh bool, now time.Time) {
	key, publisher, expires := rec.Event.Key(), rec.Event.Publisher.PeerID, indexTime(ends)
	h := r.find(key, publisher, expires)
	switch {
	case h == nil:
		h = r.insert(key, publisher, expires, now)
	case fresh && h.expires != expires:
		h.void = true
		h = r.insert(key, publisher, expires, now)
	default:
		r.dequeue(h)
		h.expires = expires
	}
	h.take(rec)
	r.update(h.key, now)
}

// take copies what the index needs of rec.
func (h *held) take(rec *record) {
	h.ban = rec.Event.Verdict != nil && rec.Event.Verdict.SuggestedAction == obieproto.ActionBan
	if rec.Event.Verdict != nil {
		h.confidence = rec.Event.Verdict.Confidence
	}
	h.void = rec.Revoked
}

// remove takes h out of the index.
func (r *room) remove(h *held, now time.Time) {
	r.dequeue(h)
	switch first := r.first[h.key]; {
	case first != h:
		for first.next != h {
			first = first.next
		}
		first.next = h.next
	case h.next != nil:
		r.first[h.key] = h.next
	default:
		delete(r.first, h.key)
	}
	h.next = nil
	if h.by.n--; h.by.n == 0 {
		delete(r.holders, h.by.id)
	}
	r.update(h.key, now)
}

// restore puts back h, which was removed.
func (r *room) restore(h *held, now time.Time) {
	if by := r.holders[h.by.id]; by != nil {
		h.by = by
	} else {
		r.holders[h.by.id] = h.by
	}
	r.link(h)
	r.update(h.key, now)
}

// update ranks the verdicts on an indicator, one of which changed, and moves
// them to the queues of their ranks.
func (r *room) update(key string, now time.Time) {
	first := r.first[key]
	for h := first; h != nil; h = h.next {
		r.dequeue(h)
	}
	r.setRanks(first, now)
	for h := first; h != nil; h = h.next {
		for _, q := range queuesOf[h.rank] {
			heap.Push(&r.queues[q], h)
		}
	}
}

// dequeue takes h out of its queues, if it is in them.
func (r *room) dequeue(h *held) {
	for _, q := range queuesOf[h.rank] {
		if queue := &r.queues[q]; queue.has(h) {
			heap.Remove(queue, int(h.at[queue.slot]))
		}
	}
}

// setRanks sets the ranks of the verdicts on an indicator, first and those
// that follow it.
func (r *room) setRanks(first *held, now time.Time) {
	r.collect(first, now)
	enough := r.enough()
	voter := 0
	for h := first; h != nil; h = h.next {
		votes := voter < len(r.voters) && r.voters[voter] == h
		switch {
		case r.self != "" && h.by.id == r.self:
			h.rank = rankOwn
		case !h.by.trusted || h.void || int64(h.expires) <= now.Unix():
			h.rank = rankIdle
		case !votes || !enough:
			h.rank = rankSingle
		case r.votes[voter].Spare:
			h.rank = rankSpare
		default:
			h.rank = rankNeeded
		}
		if votes {
			voter++
		}
	}
}

// collect sets votes to those on an indicator, whose verdicts are first,
// which may be nil, and what follows it, and voters to the verdicts they are
// from.
func (r *room) collect(first *held, now time.Time) {
	r.votes, r.voters = r.votes[:0], r.voters[:0]
	for h := first; h != nil; h = h.next {
		known := h.by.trusted || (r.self != "" && h.by.id == r.self)
		if known && h.ban && !h.void && int64(h.expires) > now.Unix() {
			r.votes = append(r.votes, Vote{Publisher: h.by.id, Confidence: h.confidence})
			r.voters = append(r.voters, h)
		}
	}
}

func (r *room) enough() bool {
	return len(r.votes) > 0 && r.agree != nil && r.agree(r.votes)
}

// completes reports whether the new record rec makes the votes on its
// indicator enough to block it.
func (r *room) completes(rec *record, now time.Time) bool {
	var h held
	if h.take(rec); !h.ban || h.void {
		return false
	}
	r.collect(r.first[rec.Event.Key()], now)
	if r.enough() {
		return false
	}
	r.votes = append(r.votes, Vote{Publisher: rec.Event.Publisher.PeerID, Confidence: h.confidence})
	return r.enough()
}

// newcomer is a verdict that needs room.
type newcomer struct {
	key     string
	expires uint32
	// own is set for this node's, known for a trusted publisher's, and
	// completes for one that makes the votes on key enough to block it.
	own, known, completes bool
	// over is set while the store holds more than its limit, which must then
	// shrink whoever's verdict comes.
	over bool
}

// victim returns the verdict that makes room for n, or nil if n is worth
// less than all of them.
func (r *room) victim(n newcomer, now time.Time) *held {
	idle := r.queues[queueIdle].first("")
	if idle != nil && (n.own || n.known || n.over || idle.expires < n.expires) {
		return idle
	}
	if !n.own && !n.known && !n.over {
		return nil // never at the expense of whom the operator trusts
	}
	// One that waited in vain for another publisher to agree.
	if h := r.queues[queueOldestSingle].first(n.key); h != nil && h.waited(now) >= matchWindow {
		return h
	}
	if !n.own && !n.completes && !n.over {
		return nil
	}
	if h := r.queues[queueSpare].first(n.key); h != nil {
		return h
	}
	// Of publishers of different speed, the slower one is at the oldest of
	// what only the faster one reported, and gets to the newest last.
	if h := r.queues[queueNewestSingle].first(n.key); h != nil {
		return h
	}
	if !n.own && !n.over {
		return nil // a block for a block
	}
	if h := r.queues[queueNeeded].first(n.key); h != nil {
		return h
	}
	// Only the verdicts on the same indicator are left.
	for _, q := range []int{queueSpare, queueNewestSingle, queueNeeded} {
		if h := r.queues[q].first(""); h != nil {
			return h
		}
	}
	return nil
}

// queue is a heap of verdicts in the order in which they go.
type queue struct {
	items []*held
	order func(a, b *held) int
	// slot is the index into held.at for this queue.
	slot int
}

func (q *queue) Len() int           { return len(q.items) }
func (q *queue) Less(i, j int) bool { return q.order(q.items[i], q.items[j]) < 0 }

func (q *queue) Swap(i, j int) {
	q.items[i], q.items[j] = q.items[j], q.items[i]
	q.place(i)
	q.place(j)
}

func (q *queue) place(i int) {
	q.items[i].at[q.slot] = int32(i) // #nosec G115 -- far fewer verdicts than that fit into memory.
}

func (q *queue) Push(x any) {
	q.items = append(q.items, x.(*held))
	q.place(len(q.items) - 1)
}

func (q *queue) Pop() any {
	last := len(q.items) - 1
	h := q.items[last]
	q.items[last] = nil
	q.items = q.items[:last]
	return h
}

// has reports whether h is in q.
func (q *queue) has(h *held) bool {
	at := int(h.at[q.slot])
	return at < len(q.items) && q.items[at] == h
}

// first returns the first verdict in q that is not on the indicator except,
// or nil.
func (q *queue) first(except string) *held {
	if len(q.items) == 0 {
		return nil
	}
	// Below an entry to skip, either child may be the first.
	for next := []int{0}; len(next) > 0; {
		best := 0
		for i := range next {
			if q.Less(next[i], next[best]) {
				best = i
			}
		}
		at := next[best]
		if h := q.items[at]; except == "" || h.key != except {
			return h
		}
		next = append(next[:best], next[best+1:]...)
		for child := 2*at + 1; child <= 2*at+2 && child < len(q.items); child++ {
			next = append(next, child)
		}
	}
	return nil
}

// indexTime is t as the expiry index holds it, which is exact until 2106.
func indexTime(t time.Time) uint32 {
	return uint32(min(max(t.Unix(), 0), math.MaxUint32)) // #nosec G115 -- clamped.
}
