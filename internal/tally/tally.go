// Package tally keeps what the blocks achieved: the packets each one
// dropped, who reported its address first, and when it held (ADR 0044). The
// kernel counts; the Tally adds up what the enforcement backend reads from
// it, so that the counts outlive a replaced entry, a restart and a new
// table, and reports a gap where they cannot.
package tally

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// Name is the subsystem name of the Tally.
const Name = "tally"

const (
	// SaveInterval is how often the counts are saved; after a crash, the
	// kernel still has what it counted since.
	SaveInterval = time.Minute
	// pruneInterval is how often what is past the retention is forgotten.
	pruneInterval = time.Hour
	// maxEnded is how many ended blocks are kept, at about 200 bytes each;
	// beyond it, those that ended first are forgotten early.
	maxEnded = 200_000
)

// Reasons of a Gap.
const (
	// GapRebuilt: the firewall table was created anew while the node ran.
	GapRebuilt = "table_rebuilt"
	// GapStopped: the firewall table was gone when the node started.
	GapStopped = "node_stopped"
	// GapReset: something else set the counters back.
	GapReset = "counters_reset"
	// GapUnread: the last counts could not be read when the node withdrew
	// its blocks.
	GapUnread = "withdrawn_unread"
)

// Records is the part of the store the Tally keeps its records in.
type Records interface {
	SaveTally([]store.TallyRecord) error
	Tally(prefix string, fn func(key string, value []byte) error) error
}

// Options configures a Tally.
type Options struct {
	// Retention is how long a block is kept after it ended. Required.
	Retention time.Duration
	// PruneInterval is how often what is past the retention is forgotten;
	// an hour when 0.
	PruneInterval time.Duration
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Block is an entry of the firewall, applied or ended.
type Block struct {
	Prefix netip.Prefix
	// Since is when the entry was first applied; Until when it ended or, of
	// an applied one, expires.
	Since, Until time.Time
	// First is the first report on the address or range that counted.
	First decision.Report
	// Dropped is what it dropped so far, LastDropped when that last grew,
	// zero if nothing was dropped.
	Dropped     enforce.Count
	LastDropped time.Time
	// Counted is false if the kernel does not count per entry; Dropped then
	// says nothing.
	Counted bool
}

// Totals is what every block dropped together since counting began.
type Totals struct {
	IPv4, IPv6 enforce.Count
	// Since is when counting began, ReadAt when the kernel's counters were
	// last read; zero if never.
	Since, ReadAt time.Time
}

// Gap is a time in which dropped packets may be missing from the counts.
type Gap struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason"`
}

// Keys of the records: the state, the days, the gaps, the applied blocks by
// prefix, and the ended ones by their end.
const (
	keyState  = "m"
	keyDay    = "d/"
	keyGap    = "g/"
	keyActive = "b/"
	keyEnded  = "e/"
)

// state is what the counts of the whole table stand at.
type state struct {
	// Started is when counting began; Forgotten the latest end of a block
	// that was forgotten before its retention was over.
	Started   time.Time `json:"started"`
	Forgotten time.Time `json:"forgotten,omitzero"`
	// Read is when the kernel's counters were last read, and IPv4 and IPv6
	// what they stood at. Total is what they counted since Started.
	Read   time.Time        `json:"read"`
	IPv4   enforce.Count    `json:"ipv4"`
	IPv6   enforce.Count    `json:"ipv6"`
	Totals [2]enforce.Count `json:"totals"`
	// Applied is set while the backend's table exists, as far as known.
	Applied bool `json:"applied"`
}

// day is what was dropped on one day (UTC).
type day struct {
	IPv4 enforce.Count `json:"ipv4"`
	IPv6 enforce.Count `json:"ipv6"`
	// Counted is the part of it that the entries counted themselves: what an
	// entry dropped between its last reading and its end is missing.
	Counted enforce.Count `json:"counted"`
	// Blind is set if the kernel did not count per entry on that day.
	Blind bool `json:"blind,omitempty"`

	// dirty is set until it is saved.
	dirty bool
}

// block is the record of an entry; times are Unix seconds, 0 for none.
type block struct {
	Since int64             `json:"since"`
	Until int64             `json:"until"`
	First int64             `json:"first,omitempty"`
	By    decision.Reporter `json:"by"`
	// Dropped is the sum so far; Base is the part of the kernel's present
	// counter that is in it.
	Dropped enforce.Count `json:"dropped"`
	Base    enforce.Count `json:"base"`
	Last    int64         `json:"last,omitempty"`
	// Days are the days on which it dropped something, in order.
	Days []uint16 `json:"days,omitempty"`

	// pass is the last reading that listed it, or pass that held it; dirty
	// is set until it is saved.
	pass  uint64
	dirty bool
}

// ended is a block that is over but not yet saved as such.
type ended struct {
	prefix netip.Prefix
	block  block
}

// Tally is the subsystem that keeps the counts. The enforcement reconciler
// feeds it.
type Tally struct {
	records Records
	opts    Options
	log     *slog.Logger

	// saveMu serializes what touches the disk, which may be slow or stuck.
	// It is taken before mu, which is never held meanwhile: a reading and an
	// emergency stop must not wait for the disk.
	saveMu sync.Mutex

	mu    sync.Mutex
	state state
	days  map[uint16]*day
	gaps  []Gap
	// blocks are the applied entries; over those ended but not yet saved.
	blocks map[netip.Prefix]*block
	over   []ended
	// kept counts the ended blocks in the store.
	kept int
	// pass counts the readings and the passes; fresh is set until the first
	// reading.
	pass  uint64
	fresh bool
	// due is set while the counts of the whole table should be saved,
	// changed while only the blocks should.
	due, changed bool
	// perEntry is set if the kernel counts per entry.
	perEntry bool
	// saved and pruned are when that was last done; failing is set while
	// saving fails.
	saved, pruned time.Time
	failing       bool
	running       bool
}

var _ enforce.Tally = (*Tally)(nil)

// New returns the Tally that keeps its records in records.
func New(records Records, opts Options, log *slog.Logger) *Tally {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PruneInterval <= 0 {
		opts.PruneInterval = pruneInterval
	}
	return &Tally{records: records, opts: opts, log: log}
}

// Name returns the subsystem name.
func (t *Tally) Name() string { return Name }

// Start reads the records of earlier runs.
func (t *Tally) Start(context.Context) error {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	now := t.opts.Now()
	if err := t.begin(now); err != nil {
		return err
	}
	t.prune(now)
	return nil
}

func (t *Tally) begin(now time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running {
		return errors.New("tally already started")
	}
	t.state, t.days, t.gaps, t.over = state{Started: now}, map[uint16]*day{}, nil, nil
	t.blocks, t.kept, t.fresh, t.due, t.changed, t.saved = map[netip.Prefix]*block{}, 0, true, false, false, now
	if err := t.load(); err != nil {
		return err
	}
	publishTotals(t.state.Totals)
	t.running = true
	return nil
}

// load reads every record but the ended blocks, which it only counts. A
// record it cannot read, e.g. of a later version, is left out: the counts
// must not keep the node from starting and blocking.
func (t *Tally) load() error {
	unread := 0
	var firstErr error
	err := t.records.Tally("", func(key string, value []byte) error {
		if err := t.loadRecord(key, value); err != nil {
			unread++
			if firstErr == nil {
				firstErr = fmt.Errorf("record %q: %w", key, err)
			}
		}
		return nil
	})
	if unread > 0 {
		t.log.Warn("some counts of blocks cannot be read; going on without them", "records", unread, "first", firstErr)
	}
	return err
}

func (t *Tally) loadRecord(key string, value []byte) error {
	kind, rest := key[:min(2, len(key))], key[min(2, len(key)):]
	switch kind {
	case keyState:
		s := t.state
		if err := json.Unmarshal(value, &s); err != nil {
			return err
		}
		t.state = s
	case keyDay:
		at, err := time.Parse(time.DateOnly, rest)
		if err != nil {
			return err
		}
		d := &day{}
		if err := json.Unmarshal(value, d); err != nil {
			return err
		}
		t.days[dayOf(at)] = d
	case keyGap:
		var g Gap
		if err := json.Unmarshal(value, &g); err != nil {
			return err
		}
		t.gaps = append(t.gaps, g)
	case keyActive:
		p, err := netip.ParsePrefix(rest)
		if err != nil {
			return err
		}
		b := &block{}
		if err := json.Unmarshal(value, b); err != nil {
			return err
		}
		t.blocks[p] = b
	case keyEnded:
		t.kept++
	}
	return nil
}

// Stop saves the counts.
func (t *Tally) Stop(context.Context) error {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	t.mu.Lock()
	wasRunning := t.running
	t.running = false
	t.mu.Unlock()
	if !wasRunning {
		return nil
	}
	return t.save(true)
}

// Read adds what the backend counted since the last reading; entries are
// those it listed at at.
func (t *Tally) Read(at time.Time, r enforce.Reading, entries []enforce.Entry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.running {
		return
	}
	t.pass++
	s := &t.state
	reason := ""
	if r.New {
		if s.Applied {
			reason = GapRebuilt
			if t.fresh {
				reason = GapStopped
			}
		}
		s.IPv4, s.IPv6 = enforce.Count{}, enforce.Count{}
		for _, b := range t.blocks {
			b.Base, b.dirty = enforce.Count{}, true
		}
	}
	d4, reset4 := grown(s.IPv4, r.IPv4)
	d6, reset6 := grown(s.IPv6, r.IPv6)
	if reset4 || reset6 {
		reason = GapReset
	}
	if reason != "" {
		t.addGap(s.Read, at, reason)
	}
	today := t.day(at)
	today.dirty = true
	today.IPv4, today.IPv6 = today.IPv4.Plus(d4), today.IPv6.Plus(d6)
	today.Blind = today.Blind || (!r.PerEntry && len(entries) > 0)
	s.Totals[0], s.Totals[1] = s.Totals[0].Plus(d4), s.Totals[1].Plus(d6)
	addDropped(d4, d6)
	t.perEntry = r.PerEntry
	s.IPv4, s.IPv6, s.Read, s.Applied = r.IPv4, r.IPv6, at, true
	n := dayOf(at)
	for i := range entries {
		e := &entries[i]
		b, ok := t.blocks[e.Prefix]
		if !ok {
			continue // Applied, which follows, adds it
		}
		b.pass = t.pass
		delta, _ := grown(b.Base, e.Dropped)
		if delta == (enforce.Count{}) {
			continue
		}
		b.Base, b.Dropped, b.Last, b.dirty = e.Dropped, b.Dropped.Plus(delta), at.Unix(), true
		if len(b.Days) == 0 || b.Days[len(b.Days)-1] < n {
			b.Days = append(b.Days, n)
		}
		today.Counted = today.Counted.Plus(delta)
	}
	t.due = t.due || t.fresh || reason != "" || at.Sub(t.saved) >= SaveInterval
	t.fresh = false
}

// Save saves the counts if that is due, and forgets what is past the
// retention. Nothing else but Start, Stop and Erase touches the disk, which may be
// slow or stuck: an emergency stop must not wait for it.
func (t *Tally) Save(at time.Time) {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	t.mu.Lock()
	running, all, some, prune := t.running, t.due, t.changed, at.Sub(t.pruned) >= t.opts.PruneInterval
	t.mu.Unlock()
	if !running {
		return
	}
	if all || some {
		t.trySave(all)
	}
	if prune {
		t.prune(at)
	}
}

// grown returns what a counter that stood at base and now at raw counted
// since, and whether it was set back in between: then what it stands at.
func grown(base, raw enforce.Count) (delta enforce.Count, reset bool) {
	if raw.Packets < base.Packets || raw.Bytes < base.Bytes {
		return raw, true
	}
	return enforce.Count{Packets: raw.Packets - base.Packets, Bytes: raw.Bytes - base.Bytes}, false
}

// addGap records a gap, as one with the last if nothing was read between.
func (t *Tally) addGap(from, to time.Time, reason string) {
	if to.Before(from) { // the clock was set back, e.g. early at boot
		from = to
	}
	gapsTotal.Inc()
	t.log.Warn("dropped packets may be missing from the counts", "from", from.UTC(), "to", to.UTC(), "reason", reason)
	if n := len(t.gaps); n > 0 && t.gaps[n-1].Reason == reason && !from.After(t.gaps[n-1].To) {
		t.gaps[n-1].To = to
		return
	}
	t.gaps = append(t.gaps, Gap{From: from.UTC(), To: to.UTC(), Reason: reason})
}

// Applied records what the backend holds once a pass that followed a Read
// is done: held, ordered by prefix, after remove and then add were applied.
// first are the first reports of the decided blocks in want; both are
// ordered by prefix.
func (t *Tally) Applied(at time.Time, held, add, remove, want []enforce.Entry, first []decision.Report) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.running {
		return
	}
	removed := make(map[netip.Prefix]bool, len(remove))
	for _, e := range remove {
		removed[e.Prefix] = true
	}
	changed := false
	for _, e := range add {
		// An entry that was removed, or was gone, counts from zero again;
		// one renewed while it is applied counts on.
		if b, ok := t.blocks[e.Prefix]; ok && (b.pass != t.pass || removed[e.Prefix]) {
			b.Base, b.dirty, changed = enforce.Count{}, true, true
		}
	}
	t.pass++
	next := 0
	for _, e := range held {
		b, ok := t.blocks[e.Prefix]
		if !ok {
			b = &block{Since: at.Unix(), dirty: true}
			t.blocks[e.Prefix] = b
			changed = true
		}
		b.pass = t.pass
		if until := e.Expires.Unix(); max(until-b.Until, b.Until-until) > int64(enforce.ExpiryTolerance/time.Second) {
			b.Until, b.dirty, changed = until, true, true
		}
		for next < len(want) && comparePrefix(want[next].Prefix, e.Prefix) < 0 {
			next++
		}
		if next < len(want) && want[next].Prefix == e.Prefix && b.reported(first[next]) {
			b.dirty, changed = true, true
		}
	}
	for p, b := range t.blocks {
		if b.pass != t.pass {
			t.end(p, b, at)
			changed = true
		}
	}
	t.changed = t.changed || changed
}

// reported takes r over if it is an earlier report than the one known, and
// reports whether it did. An operator's block that is reported later stays
// the operator's.
func (b *block) reported(r decision.Report) bool {
	at := int64(0)
	if !r.At.IsZero() {
		at = r.At.Unix()
	}
	switch {
	case r.By == decision.ReportedByNone:
		return false
	case b.By == decision.ReportedByNone:
	case b.By == decision.ReportedByOperator:
		if r.By == decision.ReportedByOperator || at >= b.Since {
			return false
		}
	case r.By == decision.ReportedByOperator || at >= b.First:
		return false
	}
	b.By, b.First = r.By, at
	return true
}

// end moves the block of p to the ended ones: it held until its expiry, or
// until at if that is earlier.
func (t *Tally) end(p netip.Prefix, b *block, at time.Time) {
	b.Until = max(min(b.Until, at.Unix()), b.Since)
	delete(t.blocks, p)
	t.over = append(t.over, ended{p, *b})
}

// Withdrawn records that the backend withdrew every entry; read says
// whether a Read came right before.
func (t *Tally) Withdrawn(at time.Time, read bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.running || (!t.state.Applied && len(t.blocks) == 0) {
		return
	}
	if !read {
		t.addGap(t.state.Read, at, GapUnread)
	}
	for p, b := range t.blocks {
		t.end(p, b, at)
	}
	t.state.Applied, t.state.Read = false, at
	t.due = true
}

// Lookup returns the applied entry of exactly the range p.
func (t *Tally) Lookup(p netip.Prefix) (Block, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, ok := t.blocks[p]
	if !ok {
		return Block{}, false
	}
	return Block{Prefix: p, Since: unix(b.Since), Until: unix(b.Until), First: decision.Report{By: b.By, At: unix(b.First)},
		Dropped: b.Dropped, LastDropped: unix(b.Last), Counted: t.perEntry}, true
}

// Totals returns what was dropped as of the last reading.
func (t *Tally) Totals() Totals {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := &t.state
	out := Totals{IPv4: s.Totals[0], IPv6: s.Totals[1], Since: s.Started.UTC()}
	if !s.Read.IsZero() {
		out.ReadAt = s.Read.UTC()
	}
	return out
}

func unix(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// day returns the counts of at's day.
func (t *Tally) day(at time.Time) *day {
	n := dayOf(at)
	d, ok := t.days[n]
	if !ok {
		d = &day{}
		t.days[n] = d
	}
	return d
}

// dayOf returns the days from the Unix epoch to at's (UTC).
func dayOf(at time.Time) uint16 {
	return uint16(min(max(at.Unix()/86400, 0), 1<<16-1)) // #nosec G115 -- clamped.
}

// startOf is the start of day n.
func startOf(n uint16) time.Time { return time.Unix(int64(n)*86400, 0).UTC() }

// trySave saves like save and logs when that begins to fail or works
// again; what is not saved stays for the next time. Callers hold saveMu.
func (t *Tally) trySave(all bool) {
	err := t.save(all)
	switch {
	case err != nil && !t.failing:
		t.log.Warn("the counts of blocks cannot be saved; the node tries again", "error", err)
	case err == nil && t.failing:
		t.log.Info("the counts of blocks are saved again")
	}
	t.failing = err != nil
}

// save writes the blocks that changed and, with all, the counts of the
// whole table, the days and the gaps. The state and today's counts are one
// transaction, so that they always agree. Callers hold saveMu, not mu.
func (t *Tally) save(all bool) error {
	t.mu.Lock()
	b, err := t.collect(all)
	t.mu.Unlock()
	if err == nil {
		err = t.records.SaveTally(b.recs)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.unsaved(b)
		return err
	}
	// Readers find the ended blocks here until they are in the store.
	t.kept += b.over
	t.over = slices.Clone(t.over[b.over:])
	return nil
}

// batch is what one save writes.
type batch struct {
	recs []store.TallyRecord
	all  bool
	// days and blocks are those in it, over the number of ended blocks.
	days   []*day
	blocks []*block
	over   int
}

// collect gathers what is to be saved and takes it for saved. Callers hold
// mu.
func (t *Tally) collect(all bool) (batch, error) {
	b := batch{all: all, over: len(t.over)}
	var errs []error
	put := func(key string, v any) {
		data, err := json.Marshal(v)
		b.recs = append(b.recs, store.TallyRecord{Key: key, Value: data})
		errs = append(errs, err)
	}
	if all {
		put(keyState, &t.state)
		for n, d := range t.days {
			if d.dirty {
				put(keyDay+startOf(n).Format(time.DateOnly), d)
				d.dirty = false
				b.days = append(b.days, d)
			}
		}
		for i := range t.gaps {
			put(keyGap+stampKey(t.gaps[i].From.Unix()), &t.gaps[i])
		}
		t.saved, t.due = t.state.Read, false
	}
	for _, o := range t.over {
		put(endedKey(o.prefix, &o.block), &o.block)
		b.recs = append(b.recs, store.TallyRecord{Key: keyActive + o.prefix.String()})
	}
	for p, bl := range t.blocks {
		if bl.dirty {
			put(keyActive+p.String(), bl)
			bl.dirty = false
			b.blocks = append(b.blocks, bl)
		}
	}
	t.changed = false
	return b, errors.Join(errs...)
}

// unsaved takes back that b is saved. Callers hold mu.
func (t *Tally) unsaved(b batch) {
	for _, d := range b.days {
		d.dirty = true
	}
	for _, bl := range b.blocks {
		bl.dirty = true
	}
	t.due, t.changed = t.due || b.all, true
	if len(t.over) > maxEnded {
		t.forget(len(t.over) - maxEnded)
	}
}

// forget drops the first n ended blocks that could not be saved.
func (t *Tally) forget(n int) {
	for _, o := range t.over[:n] {
		t.forgotten(o.block.Until)
	}
	t.over = slices.Clone(t.over[n:])
}

func (t *Tally) forgotten(until int64) {
	if at := unix(until); at.After(t.state.Forgotten) {
		t.state.Forgotten = at
	}
}

// endedKey is the key of an ended block: by its end, so that the first to
// forget come first.
func endedKey(p netip.Prefix, b *block) string {
	return keyEnded + stampKey(b.Until) + "/" + stampKey(b.Since) + "/" + p.String()
}

// parseEnded returns the end and the range of an ended block's key.
func parseEnded(key string) (until int64, p netip.Prefix, err error) {
	parts := strings.SplitN(strings.TrimPrefix(key, keyEnded), "/", 3)
	if len(parts) != 3 {
		return 0, p, fmt.Errorf("record %q: malformed key", key)
	}
	raw, err := hex.DecodeString(parts[0])
	if err != nil || len(raw) != 8 {
		return 0, p, fmt.Errorf("record %q: malformed time", key)
	}
	p, err = netip.ParsePrefix(parts[2])
	return int64(binary.BigEndian.Uint64(raw)), p, err // #nosec G115 -- written from a non-negative int64.
}

// parseBlock reads the record of a block.
func parseBlock(value []byte) (block, error) {
	var b block
	err := json.Unmarshal(value, &b)
	return b, err
}

// stampKey writes Unix seconds so that keys sort by time.
func stampKey(sec int64) string {
	return fmt.Sprintf("%016x", max(sec, 0))
}

// errStop ends a walk over the records early.
var errStop = errors.New("stop")

// prune forgets what is past the retention, and the ended blocks beyond
// maxEnded. Callers hold saveMu, not mu.
func (t *Tally) prune(now time.Time) {
	limit := now.Add(-t.opts.Retention)
	t.mu.Lock()
	t.pruned = now
	kept := t.kept // only a save changes it
	t.mu.Unlock()
	var recs []store.TallyRecord
	ended, early := 0, int64(0)
	err := t.records.Tally(keyEnded, func(key string, _ []byte) error {
		until, _, err := parseEnded(key)
		if err != nil {
			until = 0 // not one of ours: forget it
		}
		if until >= limit.Unix() {
			if kept-ended <= maxEnded {
				return errStop
			}
			early = max(early, until)
		}
		ended++
		recs = append(recs, store.TallyRecord{Key: key})
		return nil
	})
	if errors.Is(err, errStop) {
		err = nil
	}
	t.mu.Lock()
	if early > 0 {
		t.forgotten(early)
	}
	oldest := dayOf(limit)
	for n := range t.days {
		if n < oldest {
			recs = append(recs, store.TallyRecord{Key: keyDay + startOf(n).Format(time.DateOnly)})
			delete(t.days, n)
		}
	}
	t.gaps = slices.DeleteFunc(t.gaps, func(g Gap) bool {
		if !g.To.Before(startOf(oldest)) {
			return false
		}
		recs = append(recs, store.TallyRecord{Key: keyGap + stampKey(g.From.Unix())})
		return true
	})
	for _, b := range t.blocks {
		b.Days = slices.DeleteFunc(b.Days, func(n uint16) bool { return n < oldest })
	}
	t.mu.Unlock()
	if err == nil {
		err = t.records.SaveTally(recs)
	}
	if err != nil {
		t.log.Warn("old counts of blocks cannot be forgotten; the node tries again", "error", err)
		return
	}
	t.mu.Lock()
	t.kept -= ended
	t.mu.Unlock()
}

func comparePrefix(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}
