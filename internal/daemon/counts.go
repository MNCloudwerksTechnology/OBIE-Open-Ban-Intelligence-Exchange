package daemon

import (
	"context"
	"net/netip"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/console"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/tally"
)

// blockCounts shows what the blocks did, for the admin API and the console
// (ADR 0044). tally is nil if the backend drops nothing.
type blockCounts struct {
	tally      *tally.Tally
	reconciler *enforce.Reconciler
}

// newTally returns the Tally of what backend drops, kept in db; nil if
// backend does not count.
func newTally(backend enforce.Enforcer, db *store.DB, cfg *config.Config, logs *logging.Factory) *tally.Tally {
	if _, ok := backend.(enforce.Meter); !ok {
		return nil
	}
	opts := tally.Options{Retention: cfg.Store.EndedRetention.Std()}
	if limit := cfg.Node.Retention.Std(); limit > 0 {
		// A block is forgotten in time before the limit, not at the first
		// look after it.
		opts.PruneInterval = pruneInterval(limit)
		opts.Retention = min(opts.Retention, limit-2*opts.PruneInterval)
	}
	return tally.New(db, opts, logs.Logger(tally.Name))
}

// enforced lists the entries the backend applies, with what they did.
func (c *blockCounts) enforced(ctx context.Context) (admin.EnforcedResponse, error) {
	entries, err := c.reconciler.Entries(ctx)
	if err != nil {
		return admin.EnforcedResponse{}, err
	}
	resp := admin.EnforcedResponse{Entries: make([]admin.EnforcedEntry, len(entries))}
	for i, e := range entries {
		resp.Entries[i] = c.entry(e)
	}
	if c.tally != nil {
		t := c.tally.Totals()
		resp.Dropped = &admin.DroppedResponse{IPv4: countResponse(t.IPv4), IPv6: countResponse(t.IPv6), Since: t.Since,
			ReadAt: optionalTime(t.ReadAt)}
	}
	return resp, nil
}

// entry describes the entry e of the backend.
func (c *blockCounts) entry(e enforce.Entry) admin.EnforcedEntry {
	out := admin.EnforcedEntry{Prefix: e.Prefix.String(), ExpiresAt: e.Expires.UTC()}
	b, ok := c.lookup(e.Prefix)
	if !ok {
		return out
	}
	out.BlockedSince, out.FirstReport = optionalTime(b.Since), firstReportResponse(b.First)
	if b.Counted {
		n := countResponse(b.Dropped)
		out.Dropped, out.LastDroppedAt = &n, optionalTime(b.LastDropped)
	}
	return out
}

func (c *blockCounts) lookup(p netip.Prefix) (tally.Block, bool) {
	if c == nil || c.tally == nil {
		return tally.Block{}, false
	}
	return c.tally.Lookup(p)
}

// explain adds the entry that holds d's indicator to its explanation resp.
// If it is the indicator's own, the entry knows the first report since the
// block began, also when that verdict has ended.
func (c *blockCounts) explain(d *decision.Decision, resp *admin.DecisionResponse) {
	p, err := sovereignty.PrefixOf(d.Indicator)
	if err != nil || c.tally == nil {
		return
	}
	cover := c.reconciler.Snapshot().Lookup(p)
	if !cover.Applied {
		return
	}
	e := c.entry(cover.Entry)
	resp.Entry = &e
	if cover.Entry.Prefix == p && e.FirstReport != nil {
		resp.FirstReport = e.FirstReport
	}
}

// console describes the applied entry of the range p for the console; nil if
// there is none.
func (c *blockCounts) console(p netip.Prefix) (*console.BlockFacts, tally.Block) {
	b, ok := c.lookup(p)
	if !ok {
		return nil, b
	}
	return &console.BlockFacts{Since: b.Since, First: consoleFirst(b.First), Counted: b.Counted, Packets: b.Dropped.Packets,
		Bytes: b.Dropped.Bytes, LastDropped: b.LastDropped}, b
}

// summarize returns the summary for the admin API; nil if nothing is
// counted.
func (c *blockCounts) summarize() func(from, to time.Time) (admin.SummaryResponse, error) {
	if c.tally == nil {
		return nil
	}
	return func(from, to time.Time) (admin.SummaryResponse, error) {
		s, err := c.tally.Summarize(from, to)
		if err != nil {
			return admin.SummaryResponse{}, err
		}
		return summaryResponse(&s), nil
	}
}

func summaryResponse(s *tally.Summary) admin.SummaryResponse {
	resp := admin.SummaryResponse{
		From: s.From.Format(time.DateOnly), To: s.To.Add(-time.Second).Format(time.DateOnly),
		CompleteFrom: s.CompleteFrom, ReadAt: optionalTime(s.ReadAt), Blocked: s.Blocked,
		FirstReported: admin.FirstReportedResponse{ThisNode: s.ByReporter[decision.ReportedByNode],
			OtherNodes: s.ByReporter[decision.ReportedByPeer], Operator: s.ByReporter[decision.ReportedByOperator]},
		Dropped:           admin.PeriodDroppedResponse{IPv4: countResponse(s.IPv4), IPv6: countResponse(s.IPv6)},
		UnassignedPackets: s.Unassigned, Gaps: []admin.GapResponse{},
	}
	if s.TriedKnown {
		resp.TriedWhileBlocked = &s.Tried
	}
	if s.Blocked > 0 {
		share := float64(resp.FirstReported.OtherNodes) / float64(s.Blocked)
		resp.FirstReportedElsewhereShare = &share
	}
	for _, g := range s.Gaps {
		resp.Gaps = append(resp.Gaps, admin.GapResponse{From: g.From, To: g.To, Reason: g.Reason})
	}
	return resp
}

func countResponse(c enforce.Count) admin.CountResponse {
	return admin.CountResponse{Packets: c.Packets, Bytes: c.Bytes}
}

// reporters names the reporters for the admin API; the console uses the
// same names.
var reporters = map[decision.Reporter]string{
	decision.ReportedByNode:     admin.ReportedByNode,
	decision.ReportedByPeer:     admin.ReportedByPeer,
	decision.ReportedByOperator: admin.ReportedByOperator,
}

// firstReportResponse converts a first report; nil for none.
func firstReportResponse(r decision.Report) *admin.FirstReport {
	if r.By == decision.ReportedByNone {
		return nil
	}
	return &admin.FirstReport{By: reporters[r.By], At: optionalTime(r.At)}
}

func consoleFirst(r decision.Report) console.FirstReport {
	return console.FirstReport{By: reporters[r.By], At: r.At}
}

// optionalTime returns t in UTC, nil for the zero time.
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() || t.Unix() == 0 {
		return nil
	}
	t = t.UTC()
	return &t
}
