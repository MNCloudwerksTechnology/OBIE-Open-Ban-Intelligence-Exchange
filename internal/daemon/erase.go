package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/lifecycle"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/tally"
	"github.com/MNCloudwerksTechnology/obie/internal/verdicts"
)

// eraserComponent is the logger name of the eraser.
const eraserComponent = "erasure"

// eraser erases an address from every place that keeps it (ADR 0051).
type eraser struct {
	verdicts *verdicts.Service
	store    *store.DB
	engine   *decision.Engine
	// settle makes the firewall match the decisions.
	settle func(context.Context) error
	// tally is nil if nothing counts the blocks now; records of an earlier
	// run may be left.
	tally *tally.Tally
	audit *audit.Log
	log   *slog.Logger

	mu sync.Mutex // one erasure at a time
}

// Erase implements admin.Eraser. The order matters: a block that ends leaves
// a count and an audit record, so those are erased after it. What failed can
// be erased by another call.
func (e *eraser) Erase(ctx context.Context, p netip.Prefix) (admin.ErasureResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	resp := admin.ErasureResponse{NotSearched: []string{}, Allowlisted: e.allowlisted(p)}
	match := func(key string) bool { return coversKey(p, key) }
	var stored store.Erased
	var err error
	resp.Withdrawn, err = e.verdicts.Erase(ctx, match, func() error {
		var err error
		stored, err = e.store.Erase(match)
		return err
	})
	resp.Verdicts, resp.EndedVerdicts, resp.Events, resp.EarlyRevocations, resp.Overrides, resp.Waiting =
		stored.Verdicts, stored.Ended, stored.Events, stored.Revocations, stored.Overrides, stored.Waiting
	if err != nil {
		e.record(ctx, &resp, true)
		return resp, err
	}

	e.engine.Flush()
	if err := e.settle(ctx); err != nil {
		resp.Warning = "the firewall could not be brought in line; the node tries again: " + err.Error()
	}
	errs := make([]error, 2)
	within := func(q netip.Prefix) bool { return p.Bits() <= q.Bits() && p.Contains(q.Addr()) }
	if e.tally != nil {
		resp.Blocks, errs[0] = e.tally.Erase(within)
	} else {
		resp.Blocks, errs[0] = tally.Erase(e.store, within)
	}
	var records audit.Erased
	records, errs[1] = e.audit.Erase(p)
	resp.AuditRecords = records.Records
	resp.NotSearched = append(resp.NotSearched, records.Unread...)
	err = errors.Join(errs...)
	e.record(ctx, &resp, err != nil)
	return resp, err
}

// record records what the erasure removed, without the address; after a
// failure only if it removed something.
func (e *eraser) record(ctx context.Context, r *admin.ErasureResponse, failed bool) {
	removed := map[string]int{"withdrawn": r.Withdrawn, "verdicts": r.Verdicts, "ended_verdicts": r.EndedVerdicts, "events": r.Events,
		"early_revocations": r.EarlyRevocations, "overrides": r.Overrides, "blocks": r.Blocks, "audit_records": r.AuditRecords}
	total := 0
	for _, n := range removed {
		total += n
	}
	if failed && total == 0 {
		return
	}
	e.audit.Write(audit.AddressErased(removed, audit.OriginOf(ctx)))
	e.log.Info("an address was erased", "entries", total, "waiting", r.Waiting, "complete", !failed)
}

// allowlisted names the entries of the allow-list that cover p, but for the
// built-in ranges, which nobody chose.
func (e *eraser) allowlisted(p netip.Prefix) []string {
	out := []string{}
	for _, entry := range e.engine.Allowlist().Overlapping(p) {
		if entry.Source == sovereignty.SourceBuiltin {
			continue
		}
		text := entry.Prefix.String()
		if entry.Label != "" {
			text += " (" + entry.Label + ")"
		}
		out = append(out, text)
	}
	return out
}

// coversKey reports whether p contains the address or range of an indicator
// key.
func coversKey(p netip.Prefix, key string) bool {
	_, value, _ := strings.Cut(key, ":")
	if q, err := netip.ParsePrefix(value); err == nil {
		return p.Bits() <= q.Bits() && p.Contains(q.Addr())
	}
	addr, err := netip.ParseAddr(value)
	return err == nil && p.Contains(addr)
}

// pruneInterval is how often what is past limit is looked for.
func pruneInterval(limit time.Duration) time.Duration {
	return min(max(limit/60, time.Minute), time.Hour)
}

// leftoverCounts forgets the counts of blocks that an earlier run kept, in
// time for node.retention, on a node that counts none now.
type leftoverCounts struct {
	db    *store.DB
	limit time.Duration
	log   *slog.Logger
	stop  func()
}

var _ lifecycle.Subsystem = (*leftoverCounts)(nil)

func newLeftoverCounts(db *store.DB, limit time.Duration, log *slog.Logger) *leftoverCounts {
	return &leftoverCounts{db: db, limit: limit, log: log, stop: func() {}}
}

// Name returns the subsystem name.
func (l *leftoverCounts) Name() string { return tally.Name }

// Start forgets what is past the limit now, and from then on.
func (l *leftoverCounts) Start(context.Context) error {
	interval := pruneInterval(l.limit)
	prune := func() {
		if err := tally.Prune(l.db, time.Now().Add(2*interval-l.limit)); err != nil {
			l.log.Warn("old counts of blocks cannot be forgotten; the node tries again", "error", err)
		}
	}
	prune()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	l.stop = func() { cancel(); <-done }
	go func() {
		defer close(done)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				prune()
			}
		}
	}()
	return nil
}

// Stop ends it.
func (l *leftoverCounts) Stop(context.Context) error {
	l.stop()
	return nil
}

var _ admin.Eraser = (*eraser)(nil)
