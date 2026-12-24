package tally

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
)

// Summary sums up the blocks of a period of whole days (UTC). It names no
// address and no publisher.
type Summary struct {
	// From is the start of the first day, To the end of the last.
	From, To time.Time
	// CompleteFrom is when the counts begin: later than From if counting
	// began or blocks were forgotten in between.
	CompleteFrom time.Time
	// ReadAt is when the kernel's counters were last read.
	ReadAt time.Time
	// Blocked counts the addresses and ranges that were blocked at some time
	// of the period, each once.
	Blocked int
	// Tried counts those of them from which packets were dropped in the
	// period; TriedKnown is false if the kernel did not count per entry.
	Tried      int
	TriedKnown bool
	// ByReporter counts the blocked ones by who reported them first.
	ByReporter map[decision.Reporter]int
	// IPv4 and IPv6 are what was dropped; Unassigned the packets of it that
	// no address could be found for.
	IPv4, IPv6 enforce.Count
	Unassigned uint64
	// Gaps are the times in the period in which counts may be missing.
	Gaps []Gap
}

// Summarize sums up the days from from's to to's, both included.
func (t *Tally) Summarize(from, to time.Time) (Summary, error) {
	first, last := dayOf(from), dayOf(to)
	s := Summary{From: startOf(first), To: startOf(last).Add(24 * time.Hour), TriedKnown: true, ByReporter: map[decision.Reporter]int{}}
	if last < first {
		return s, fmt.Errorf("the period ends on %s, before it begins on %s", to.UTC().Format(time.DateOnly), from.UTC().Format(time.DateOnly))
	}
	type seen struct {
		since int64
		by    decision.Reporter
		tried bool
	}
	blocks := map[netip.Prefix]seen{}
	add := func(p netip.Prefix, b *block) {
		if b.Since >= s.To.Unix() || b.Until < s.From.Unix() {
			return
		}
		is, known := blocks[p]
		if !known || b.Since < is.since {
			is.since, is.by = b.Since, b.By
		}
		is.tried = is.tried || slices.ContainsFunc(b.Days, func(n uint16) bool { return n >= first && n <= last })
		blocks[p] = is
	}

	t.mu.Lock()
	if !t.running {
		t.mu.Unlock()
		return s, fmt.Errorf("the counts of blocks are not available")
	}
	now := t.opts.Now()
	for p, b := range t.blocks {
		add(p, b)
	}
	for i := range t.over {
		add(t.over[i].prefix, &t.over[i].block)
	}
	var total, counted uint64
	for n, d := range t.days {
		if n < first || n > last {
			continue
		}
		s.IPv4, s.IPv6 = s.IPv4.Plus(d.IPv4), s.IPv6.Plus(d.IPv6)
		total += d.IPv4.Packets + d.IPv6.Packets
		counted += d.Counted.Packets
		s.TriedKnown = s.TriedKnown && !d.Blind
	}
	for _, g := range t.gaps {
		if g.From.Before(s.To) && !g.To.Before(s.From) {
			s.Gaps = append(s.Gaps, g)
		}
	}
	s.CompleteFrom = latest(s.From, t.state.Started.UTC(), t.state.Forgotten, now.Add(-t.opts.Retention).UTC())
	s.ReadAt = t.state.Read.UTC()
	t.mu.Unlock()

	// A block that ends now is in both, and still counted once.
	err := t.records.Tally(keyEnded, func(key string, value []byte) error {
		until, p, err := parseEnded(key)
		if err != nil || until < s.From.Unix() {
			return err
		}
		var b block
		if err := json.Unmarshal(value, &b); err != nil {
			return fmt.Errorf("record %q: %w", key, err)
		}
		add(p, &b)
		return nil
	})
	if err != nil {
		return s, err
	}
	s.Blocked = len(blocks)
	for _, b := range blocks {
		s.ByReporter[b.by]++
		if b.tried {
			s.Tried++
		}
	}
	// The rules and the entries are not read at the same instant.
	s.Unassigned = total - min(total, counted)
	slices.SortFunc(s.Gaps, func(a, b Gap) int { return cmp.Or(a.From.Compare(b.From), a.To.Compare(b.To)) })
	return s, nil
}

func latest(times ...time.Time) time.Time {
	return slices.MaxFunc(times, time.Time.Compare)
}
