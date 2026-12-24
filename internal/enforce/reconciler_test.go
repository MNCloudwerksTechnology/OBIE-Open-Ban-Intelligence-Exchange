package enforce

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
)

// fakeEnforcer is an in-memory backend that records its calls and fails
// on demand. Like the kernel it lists no expired entries, by the clock
// now if set.
type fakeEnforcer struct {
	now       func() time.Time
	mu        sync.Mutex
	entries   map[netip.Prefix]time.Time
	calls     []string
	applies   [][2][]Entry
	failApply int // the next failApply applies fail
	// failTeardown makes the next teardowns fail.
	failTeardown int
	// hang names a call that waits until its context ends, after it said so
	// on hanging.
	hang    string
	hanging chan struct{}
}

func (f *fakeEnforcer) mayHang(ctx context.Context, call string) error {
	f.mu.Lock()
	hang := f.hang == call
	f.mu.Unlock()
	if !hang {
		return nil
	}
	f.hanging <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func newFake(entries ...Entry) *fakeEnforcer {
	f := &fakeEnforcer{entries: map[netip.Prefix]time.Time{}}
	for _, e := range entries {
		f.entries[e.Prefix] = e.Expires
	}
	return f
}

func (f *fakeEnforcer) record(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakeEnforcer) Setup(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("setup")
	return nil
}

func (f *fakeEnforcer) List(ctx context.Context) ([]Entry, error) {
	if err := f.mayHang(ctx, "list"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("list")
	return f.list(), nil
}

func (f *fakeEnforcer) list() []Entry {
	out := make([]Entry, 0, len(f.entries))
	for p, exp := range f.entries {
		if f.now == nil || f.now().Before(exp) {
			out = append(out, Entry{Prefix: p, Expires: exp})
		}
	}
	sortEntries(out)
	return out
}

func (f *fakeEnforcer) Apply(ctx context.Context, add, remove []Entry) error {
	if err := f.mayHang(ctx, "apply"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("apply")
	if f.failApply > 0 {
		f.failApply--
		return errors.New("netlink: operation not permitted")
	}
	f.applies = append(f.applies, [2][]Entry{add, remove})
	for _, e := range remove {
		delete(f.entries, e.Prefix)
	}
	for _, e := range add {
		f.entries[e.Prefix] = e.Expires
	}
	return nil
}

func (f *fakeEnforcer) Teardown(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("teardown")
	if f.failTeardown > 0 {
		f.failTeardown--
		return errors.New("netlink: operation not permitted")
	}
	clear(f.entries)
	return nil
}

// state returns the applied entries as "prefix@expiry-offset" strings.
func (f *fakeEnforcer) state() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return entriesString(f.list())
}

func (f *fakeEnforcer) callsString() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, " ")
}

func (f *fakeEnforcer) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func entriesString(entries []Entry) string {
	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = e.Prefix.String() + "@" + e.Expires.Sub(t0).String()
	}
	return strings.Join(parts, " ")
}

type fixture struct {
	gate *Gate
	enf  *fakeEnforcer
	rec  *Reconciler
	logs *syncBuffer
	now  time.Time
}

// syncBuffer is a bytes.Buffer safe for the reconciler goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newFixture(t *testing.T, mode config.Mode, enf *fakeEnforcer, opts Options) *fixture {
	t.Helper()
	f := &fixture{enf: enf, logs: &syncBuffer{}, now: t0}
	enf.now = func() time.Time { return f.now }
	log := slog.New(slog.NewJSONHandler(f.logs, nil))
	var rec *Reconciler
	f.gate = NewGate(mode, func() { rec.Trigger() }, log)
	if opts.MaxEntries == 0 {
		opts.MaxEntries = 100
	}
	if opts.Interval == 0 {
		opts.Interval = time.Hour
	}
	opts.Backend = "fake"
	opts.Now = func() time.Time { return f.now }
	rec = NewReconciler(f.gate, enf, opts, log)
	f.rec = rec
	return f
}

func (f *fixture) reconcile(t *testing.T) {
	t.Helper()
	if err := f.rec.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) add(value string, expires time.Duration, score float64) {
	c := block(value, decision.ChangeAdded, t0.Add(expires))
	c.Decision.Score = score
	f.gate.Handle(c)
}

func wantState(t *testing.T, enf *fakeEnforcer, want string) {
	t.Helper()
	if got := enf.state(); got != want {
		t.Errorf("applied = %q\nwant      %q", got, want)
	}
}

// TestCoveredPrefixesAreLeftOut: an interval set cannot hold overlapping
// ranges, so a prefix inside a wider applied one is left out until the
// wider one ends.
func TestCoveredPrefixesAreLeftOut(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	f.add("198.51.100.7", 3*time.Hour, 1)
	f.add("198.51.100.0/24", time.Hour, 1)
	f.add("198.51.100.0/25", 2*time.Hour, 1)
	f.add("198.51.101.1", time.Hour, 1)
	f.add("2001:db8::1", time.Hour, 1)
	f.add("2001:db8::/32", time.Hour, 1)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.0/24@1h0m0s 198.51.101.1/32@1h0m0s 2001:db8::/32@1h0m0s")
	if got := f.rec.Detail(); got != "enforcing via fake: 3 entries" {
		t.Errorf("Detail = %q", got)
	}
	wantCounts(t, f.rec, 6, 3, 3, 0, 0)

	// When the /24 ends, the /25 and the address outside it come back.
	f.gate.Handle(block("198.51.100.0/24", decision.ChangeRemoved, time.Time{}))
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.0/25@2h0m0s 198.51.101.1/32@1h0m0s 2001:db8::/32@1h0m0s")
}

// TestCoveredPrefixesAndTheCap: covered blocks take no slot of
// enforce.max_entries, and the wider block weighs as much as the blocks
// it covers.
func TestCoveredPrefixesAndTheCap(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{MaxEntries: 2})
	f.add("198.51.100.0/24", time.Hour, 9)
	f.add("198.51.100.7", time.Hour, 8)
	f.add("192.0.2.1", time.Hour, 1)
	f.reconcile(t)
	wantState(t, f.enf, "192.0.2.1/32@1h0m0s 198.51.100.0/24@1h0m0s")
	if got := f.rec.Detail(); got != "enforcing via fake: 2 entries" {
		t.Errorf("Detail = %q", got)
	}
	wantCounts(t, f.rec, 3, 2, 1, 0, 0)

	g := newFixture(t, config.ModeEnforce, newFake(), Options{MaxEntries: 1})
	g.add("198.51.100.0/24", time.Hour, 1)
	g.add("198.51.100.7", time.Hour, 9)
	g.add("192.0.2.1", time.Hour, 5)
	g.reconcile(t)
	wantState(t, g.enf, "198.51.100.0/24@1h0m0s")
	wantCounts(t, g.rec, 3, 1, 1, 0, 1)

	// A block inside a wider range left out over the cap is left out with
	// it, not counted as sharing an applied entry.
	h := newFixture(t, config.ModeEnforce, newFake(), Options{MaxEntries: 1})
	h.add("198.51.100.0/24", time.Hour, 1)
	h.add("198.51.100.7", time.Hour, 1)
	h.add("192.0.2.1", time.Hour, 5)
	h.reconcile(t)
	wantState(t, h.enf, "192.0.2.1/32@1h0m0s")
	wantCounts(t, h.rec, 3, 1, 0, 0, 2)
	if s := h.rec.Status(); s.Skipped[SkipMaxEntries] != 1 {
		t.Errorf("Skipped = %v, want the one range", s.Skipped)
	}
}

// wantCounts checks how the last pass accounted for the decided blocks.
func wantCounts(t *testing.T, rec *Reconciler, blocks, applied, covered, refused, capped int) {
	t.Helper()
	s := rec.Status()
	if s.Blocks != blocks || s.Applied != applied || s.Covered != covered ||
		s.SkippedBlocks[SkipAllowlist] != refused || s.SkippedBlocks[SkipMaxEntries] != capped {
		t.Errorf("Status = %+v, want blocks=%d applied=%d covered=%d refused=%d capped=%d",
			s, blocks, applied, covered, refused, capped)
	}
	if s.Blocks != s.Applied+s.Covered+s.SkippedBlocks[SkipAllowlist]+s.SkippedBlocks[SkipMaxEntries] {
		t.Errorf("Status = %+v: the blocks do not add up", s)
	}
}

// TestNearExpiry: an entry about to expire is left to expire, not removed,
// unless it is renewed or an addition needs its range; then it is replaced at
// once, so that no address in both is free in between.
func TestNearExpiry(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	last := func() (add, remove string) {
		a := f.enf.applies[len(f.enf.applies)-1]
		return entriesString(a[0]), entriesString(a[1])
	}
	f.add("198.51.100.0/24", time.Hour, 1)
	f.add("198.51.100.0/25", 2*time.Hour, 1)
	f.add("192.0.2.1", time.Hour, 1)
	f.add("203.0.113.7", time.Hour, 1)
	f.reconcile(t)
	wantState(t, f.enf, "192.0.2.1/32@1h0m0s 198.51.100.0/24@1h0m0s 203.0.113.7/32@1h0m0s")

	// A wider range takes the place of the dying 203.0.113.7.
	f.now = t0.Add(time.Hour - 3*time.Second)
	f.gate.Handle(block("192.0.2.1", decision.ChangeRemoved, time.Time{}))
	f.add("203.0.113.0/24", 2*time.Hour, 1)
	f.reconcile(t)
	if add, remove := last(); add != "203.0.113.0/24@2h0m0s" || remove != "203.0.113.7/32@1h0m0s" {
		t.Errorf("replaced by adding %s and removing %s", add, remove)
	}
	wantState(t, f.enf, "192.0.2.1/32@1h0m0s 198.51.100.0/24@1h0m0s 203.0.113.0/24@2h0m0s") // 192.0.2.1 is not removed

	// The dying 192.0.2.1 is renewed by replacing it: an addition alone
	// would keep its old end on kernels before Linux 6.12.
	f.add("192.0.2.1", 3*time.Hour, 1)
	f.reconcile(t)
	if add, remove := last(); add != "192.0.2.1/32@3h0m0s" || remove != "192.0.2.1/32@1h0m0s" {
		t.Errorf("renewed by adding %s and removing %s", add, remove)
	}

	// The /24 is too short to be applied anew: the /25 it covered, which
	// outlives it, takes its place.
	f.now = t0.Add(time.Hour - 800*time.Millisecond)
	f.reconcile(t)
	wantState(t, f.enf, "192.0.2.1/32@3h0m0s 198.51.100.0/25@2h0m0s 203.0.113.0/24@2h0m0s")
}

func TestSettle(t *testing.T) {
	e := func(p string, left time.Duration) Entry {
		return Entry{Prefix: netip.MustParsePrefix(p), Expires: t0.Add(left)}
	}
	remove := []Entry{
		e("192.0.2.1/32", time.Second),      // renewed: replaced
		e("192.0.2.2/32", time.Second),      // dying: left to expire
		e("192.0.2.3/32", ExpiryTolerance),  // removed
		e("198.51.100.0/24", 3*time.Second), // around an addition: replaced
		e("203.0.113.0/24", time.Hour),      // around an addition: replaced
		e("2001:db8::1/128", time.Second),   // inside an addition: replaced
		e("2001:db8:1::/48", time.Second),   // adjacent to it: left to expire
	}
	add := []Entry{e("192.0.2.1/32", time.Hour), e("198.51.100.128/25", time.Hour), e("203.0.113.0/25", time.Hour), e("2001:db8::/48", time.Hour)}
	want := "192.0.2.1/32@1s 192.0.2.3/32@5s 198.51.100.0/24@3s 203.0.113.0/24@1h0m0s 2001:db8::1/128@1s"
	if got := entriesString(settle(add, remove, t0)); got != want {
		t.Errorf("remove = %s\nwant     %s", got, want)
	}
}

func TestConvergeFromEmpty(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	f.add("192.0.2.7", time.Hour, 1)
	f.add("198.51.100.0/24", 2*time.Hour, 1)
	f.reconcile(t)
	wantState(t, f.enf, "192.0.2.7/32@1h0m0s 198.51.100.0/24@2h0m0s")
	if got := f.enf.callsString(); got != "setup list apply" {
		t.Errorf("calls = %q", got)
	}
	// Idempotent: a second pass changes nothing.
	f.reconcile(t)
	if got := f.enf.callsString(); got != "setup list apply list" {
		t.Errorf("calls = %q", got)
	}
	if got := f.rec.Detail(); got != "enforcing via fake: 2 entries" {
		t.Errorf("Detail = %q", got)
	}
	if f.rec.Ready() != nil {
		t.Errorf("Ready = %v", f.rec.Ready())
	}
}

// TestConvergeFromDrift: entries that are not decided are removed, missing
// ones added, and one with a drifted expiry replaced; one within the
// tolerance is kept.
func TestConvergeFromDrift(t *testing.T) {
	enf := newFake(
		entry("192.0.2.99/32", t0.Add(time.Hour)),                   // extra
		entry("198.51.100.1/32", t0.Add(time.Hour)),                 // drifted
		entry("198.51.100.2/32", t0.Add(time.Hour+ExpiryTolerance)), // within tolerance
	)
	f := newFixture(t, config.ModeEnforce, enf, Options{})
	f.add("198.51.100.1", 3*time.Hour, 1)
	f.add("198.51.100.2", time.Hour, 1)
	f.add("198.51.100.3", time.Hour, 1) // missing
	f.reconcile(t)
	wantState(t, enf, "198.51.100.1/32@3h0m0s 198.51.100.2/32@1h0m5s 198.51.100.3/32@1h0m0s")
	if len(enf.applies) != 1 {
		t.Fatalf("applies = %+v", enf.applies)
	}
	add, remove := enf.applies[0][0], enf.applies[0][1]
	if got := entriesString(add); got != "198.51.100.1/32@3h0m0s 198.51.100.3/32@1h0m0s" {
		t.Errorf("added %q", got)
	}
	if got := entriesString(remove); got != "192.0.2.99/32@1h0m0s 198.51.100.1/32@1h0m0s" {
		t.Errorf("removed %q", got)
	}
}

// TestExpiryAndRemoval: a block that reached its expiry and a removed block
// are withdrawn.
func TestExpiryAndRemoval(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	f.add("198.51.100.1", time.Minute, 1)
	f.add("198.51.100.2", time.Hour, 1)
	f.add("198.51.100.3", time.Hour, 1)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.1/32@1m0s 198.51.100.2/32@1h0m0s 198.51.100.3/32@1h0m0s")

	f.now = t0.Add(time.Minute) // 198.51.100.1 expires; the engine has not refreshed yet
	f.gate.Handle(block("198.51.100.3", decision.ChangeRemoved, time.Time{}))
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.2/32@1h0m0s")

	// A block with less than MinTimeout left is not added.
	f.add("198.51.100.4", time.Minute+MinTimeout/2, 1)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.2/32@1h0m0s")
}

// TestAllowlistDefence: right before apply, blocks overlapping the
// allow-list are refused — a protected entry always, an operator entry
// unless the operator force-blocked the indicator — and withdrawn if they
// were applied before the allow-list changed.
func TestAllowlistDefence(t *testing.T) {
	allow := sovereignty.NewAllowlist()
	f := newFixture(t, config.ModeEnforce, newFake(), Options{Allowlist: func() *sovereignty.Allowlist { return allow }})
	f.add("198.51.100.7", time.Hour, 1)
	f.add("192.0.2.0/23", time.Hour, 1)
	f.add("203.0.113.5", time.Hour, 1)
	forced := block("203.0.113.9", decision.ChangeAdded, t0.Add(time.Hour))
	forced.Decision.Sovereignty = sovereignty.Ruling{Effect: sovereignty.EffectBlock, Rule: sovereignty.RuleForceBlock}
	f.gate.Handle(forced)
	f.reconcile(t)
	wantState(t, f.enf, "192.0.2.0/23@1h0m0s 198.51.100.7/32@1h0m0s 203.0.113.5/32@1h0m0s 203.0.113.9/32@1h0m0s")

	// The allow-list changes, e.g. on reload, before the engine re-decides.
	allow = sovereignty.NewAllowlist(
		sovereignty.Entry{Prefix: netip.MustParsePrefix("192.0.2.1/32"), Source: sovereignty.SourceSelf},
		sovereignty.Entry{Prefix: netip.MustParsePrefix("203.0.113.0/24"), Source: sovereignty.SourceConfig},
	)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.7/32@1h0m0s 203.0.113.9/32@1h0m0s")
	if got := f.rec.Detail(); got != "enforcing via fake: 2 entries, 2 refused by the allow-list" {
		t.Errorf("Detail = %q", got)
	}
	wantCounts(t, f.rec, 4, 2, 0, 2, 0)
	if n := strings.Count(f.logs.String(), "refused by the allow-list right before apply"); n != 2 {
		t.Errorf("logged %d refusals:\n%s", n, f.logs)
	}
	f.reconcile(t) // known refusals are not logged again
	if n := strings.Count(f.logs.String(), "refused by the allow-list right before apply"); n != 2 {
		t.Errorf("logged %d refusals after the second pass", n)
	}

	// The same prefix through another indicator that is force-blocked is
	// applied, and not counted as refused.
	same := block("203.0.113.5/32", decision.ChangeAdded, t0.Add(time.Hour))
	same.Decision.Sovereignty = sovereignty.Ruling{Effect: sovereignty.EffectBlock, Rule: sovereignty.RuleForceBlock}
	f.gate.Handle(same)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.7/32@1h0m0s 203.0.113.5/32@1h0m0s 203.0.113.9/32@1h0m0s")
	if got := f.rec.Detail(); got != "enforcing via fake: 3 entries, 1 refused by the allow-list" {
		t.Errorf("Detail = %q", got)
	}
	// The refused 203.0.113.5 shares the entry of the force-blocked /32.
	wantCounts(t, f.rec, 5, 3, 1, 1, 0)
	f.gate.Handle(block("203.0.113.5/32", decision.ChangeRemoved, time.Time{}))

	// A protected entry wins over a force-block.
	allow = sovereignty.NewAllowlist(sovereignty.Entry{Prefix: netip.MustParsePrefix("203.0.113.9/32"), Source: sovereignty.SourceBootstrap})
	f.reconcile(t)
	wantState(t, f.enf, "192.0.2.0/23@1h0m0s 198.51.100.7/32@1h0m0s 203.0.113.5/32@1h0m0s")
}

// TestMaxEntries: beyond enforce.max_entries the lowest-score blocks are
// skipped, logged and counted.
func TestMaxEntries(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{MaxEntries: 2})
	f.add("198.51.100.1", time.Hour, 0.5)
	f.add("198.51.100.2", time.Hour, 2)
	f.add("198.51.100.3", time.Hour, 1)
	f.add("198.51.100.4", time.Hour, 0.5)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.2/32@1h0m0s 198.51.100.3/32@1h0m0s")
	wantCounts(t, f.rec, 4, 2, 0, 0, 2)
	if got := f.rec.Detail(); got != "enforcing via fake: 2 entries, 2 skipped over enforce.max_entries" {
		t.Errorf("Detail = %q", got)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, "enforce.max_entries reached") || !strings.Contains(logs, `"skipped":2`) ||
		!strings.Contains(logs, `"newly_skipped_sample":["198.51.100.1/32","198.51.100.4/32"]`) {
		t.Errorf("logs lack the skip:\n%s", logs)
	}

	// A higher score displaces the lowest applied one.
	f.add("198.51.100.1", time.Hour, 3)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.1/32@1h0m0s 198.51.100.2/32@1h0m0s")

	// The operator's force-block is kept first, whatever its score.
	forced := block("198.51.100.5", decision.ChangeAdded, t0.Add(time.Hour))
	forced.Decision.Score = 0
	forced.Decision.Sovereignty = sovereignty.Ruling{Effect: sovereignty.EffectBlock, Rule: sovereignty.RuleForceBlock}
	f.gate.Handle(forced)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.1/32@1h0m0s 198.51.100.5/32@1h0m0s")
}

// TestMaxEntriesIsLoggedNowAndThen: while more blocks come than fit, each
// pass skips new ones, which must not fill the log.
func TestMaxEntriesIsLoggedNowAndThen(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{MaxEntries: 1})
	const message = "enforce.max_entries reached"
	next := 0
	pass := func(want int, when string) {
		t.Helper()
		next++
		f.add(fmt.Sprintf("198.51.100.%d", next), 2*time.Hour, 1)
		f.reconcile(t)
		if got := strings.Count(f.logs.String(), message); got != want {
			t.Fatalf("%s: logged %d times, want %d:\n%s", when, got, want, f.logs.String())
		}
	}
	pass(0, "while there is room")
	pass(1, "at once")
	for range 5 {
		pass(1, "within ten minutes")
	}
	f.now = f.now.Add(skipLogInterval)
	pass(2, "after ten minutes")
}

// TestObserveNeverApplies: in observe mode the reconciler neither sets up
// nor lists nor applies; it withdraws what an earlier run left behind
// once, and reports "observing".
func TestObserveNeverApplies(t *testing.T) {
	enf := newFake(entry("198.51.100.9/32", t0.Add(time.Hour))) // left behind by an earlier enforce run
	f := newFixture(t, config.ModeObserve, enf, Options{Debounce: time.Millisecond, Interval: 5 * time.Millisecond})
	f.add("198.51.100.1", time.Hour, 1)
	if err := f.rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.rec.Stop(context.Background()) })
	f.add("198.51.100.2", time.Hour, 1)
	f.rec.Trigger()
	waitFor(t, "observing", func() bool { return f.rec.Detail() == "observing" })
	time.Sleep(30 * time.Millisecond) // several intervals
	if got := enf.callsString(); got != "teardown" {
		t.Errorf("calls = %q, want only one teardown", got)
	}
	wantState(t, enf, "")
	if f.rec.Ready() != nil {
		t.Errorf("Ready = %v", f.rec.Ready())
	}
	wantCounts(t, f.rec, 0, 0, 0, 0, 0) // observe mode considers no block
}

// TestModeSwitch: switching to enforce applies the blocks, switching back
// withdraws them.
func TestModeSwitch(t *testing.T) {
	f := newFixture(t, config.ModeObserve, newFake(), Options{Debounce: time.Millisecond})
	f.add("198.51.100.1", time.Hour, 1)
	if err := f.rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.rec.Stop(context.Background()) })
	waitFor(t, "observing", func() bool { return f.rec.Detail() == "observing" })

	f.gate.SetMode(config.ModeEnforce)
	waitFor(t, "the block applied", func() bool { return f.enf.state() == "198.51.100.1/32@1h0m0s" })
	f.gate.SetMode(config.ModeObserve)
	waitFor(t, "the block withdrawn", func() bool { return f.rec.Detail() == "observing" && f.enf.state() == "" })
	if got := f.enf.callsString(); got != "teardown setup list apply teardown" {
		t.Errorf("calls = %q", got)
	}
	if !strings.Contains(f.logs.String(), "observe mode: every applied block was withdrawn") {
		t.Errorf("logs lack the withdrawal:\n%s", f.logs)
	}
}

// TestModeWithTimeLimit: no applied block outlasts the mode's time limit,
// also not one applied before; without the limit they get their own expiry
// back.
func TestModeWithTimeLimit(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	f.add("198.51.100.1", time.Hour, 1)
	f.add("198.51.100.2", time.Minute, 1)
	f.reconcile(t)
	f.gate.SetModeUntil(config.ModeEnforce, t0.Add(10*time.Minute))
	f.add("198.51.100.3", 2*time.Hour, 1)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.1/32@10m0s 198.51.100.2/32@1m0s 198.51.100.3/32@10m0s")
	if n := len(f.gate.Blocks()); n != 3 || !f.gate.Blocks()[0].ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("the decisions changed: %+v", f.gate.Blocks())
	}
	f.now = t0.Add(10*time.Minute - time.Millisecond)
	f.add("198.51.100.4", 2*time.Hour, 1)
	f.reconcile(t)
	if got := f.enf.state(); strings.Contains(got, "198.51.100.4") {
		t.Errorf("applied right before the limit: %s", got)
	}
	f.now = t0
	f.gate.SetMode(config.ModeEnforce)
	f.reconcile(t)
	wantState(t, f.enf, "198.51.100.1/32@1h0m0s 198.51.100.2/32@1m0s 198.51.100.3/32@2h0m0s 198.51.100.4/32@2h0m0s")
}

// TestWithdraw: the blocks are removed at once, without the loop and its
// retries, unless the node enforces again.
func TestWithdraw(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	f.add("198.51.100.1", time.Hour, 1)
	f.reconcile(t)
	if err := f.rec.Withdraw(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantState(t, f.enf, "198.51.100.1/32@1h0m0s")
	f.gate.SetMode(config.ModeObserve)
	if err := f.rec.Withdraw(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantState(t, f.enf, "")

	f.rec.enfMu.Lock() // a pass hangs
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := f.rec.Withdraw(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("while a pass hangs: %v", err)
	}
	f.rec.enfMu.Unlock()
}

// TestWithdrawEndsAPass: a stop does not wait for a pass or a listing that
// takes long, such as one that loads tens of thousands of blocks, and the
// pass it ends is no failure (WP-4192).
func TestWithdrawEndsAPass(t *testing.T) {
	for _, call := range []string{"list", "apply", "entries"} {
		t.Run(call, func(t *testing.T) {
			f := newFixture(t, config.ModeEnforce, newFake(), Options{Debounce: time.Millisecond})
			f.add("198.51.100.1", time.Hour, 1)
			f.reconcile(t)
			f.add("198.51.100.2", time.Hour, 1)
			f.enf.hang, f.enf.hanging = call, make(chan struct{}, 10)
			var listed chan error
			if call == "entries" {
				f.enf.hang, listed = "list", make(chan error, 1)
				go func() {
					_, err := f.rec.Entries(context.Background())
					listed <- err
				}()
			} else {
				if err := f.rec.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.rec.Stop(context.Background()) })
			}
			<-f.enf.hanging
			f.gate.SetMode(config.ModeObserve)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := f.rec.Withdraw(ctx); err != nil {
				t.Fatal(err)
			}
			wantState(t, f.enf, "")
			if listed != nil {
				if err := <-listed; !errors.Is(err, errPreempted) {
					t.Errorf("Entries = %v", err)
				}
				return
			}
			waitFor(t, "observing", func() bool { return f.rec.Detail() == "observing" })
			if err := f.rec.Ready(); err != nil || strings.Contains(f.logs.String(), "enforcement failed") {
				t.Errorf("Ready = %v, logs:\n%s", err, f.logs)
			}
		})
	}
}

// TestSettleReportsTheOutcome: a caller that needs the outcome gets it at once, whatever the
// loop waits for, and does not wait for a pass that hangs.
func TestSettleReportsTheOutcome(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	f.add("198.51.100.1", time.Hour, 1)
	if err := f.rec.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantState(t, f.enf, "198.51.100.1/32@1h0m0s")
	f.gate.SetMode(config.ModeObserve)
	f.enf.failTeardown = 1
	if err := f.rec.Settle(context.Background()); err == nil {
		t.Error("a failed withdrawal is not reported")
	}
	if err := f.rec.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantState(t, f.enf, "")

	f.rec.enfMu.Lock() // a pass hangs
	defer f.rec.enfMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := f.rec.Settle(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("while a pass hangs: %v", err)
	}
}

// TestDebounce: changes that arrive together are applied in one pass,
// without waiting for the reconcile interval.
func TestDebounce(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{Debounce: 200 * time.Millisecond})
	if err := f.rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.rec.Stop(context.Background()) })
	waitFor(t, "the first pass", func() bool { return f.rec.Status().Mode == config.ModeEnforce })
	for _, v := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		f.add(v, time.Hour, 1)
	}
	waitFor(t, "the blocks applied", func() bool { return f.enf.count("apply") > 0 })
	time.Sleep(100 * time.Millisecond)
	if n := f.enf.count("apply"); n != 1 {
		t.Errorf("applied %d times, want 1", n)
	}
	wantState(t, f.enf, "198.51.100.1/32@1h0m0s 198.51.100.2/32@1h0m0s 198.51.100.3/32@1h0m0s")
}

// TestFailureRetry: a failed apply is retried with backoff, surfaced
// through Ready meanwhile, and recovers. Every retry sets the backend up
// again, restoring e.g. a table deleted by hand.
func TestFailureRetry(t *testing.T) {
	enf := newFake()
	enf.failApply = 3
	f := newFixture(t, config.ModeEnforce, enf, Options{MinBackoff: 10 * time.Millisecond, Interval: time.Hour})
	f.add("198.51.100.1", time.Hour, 1)
	if err := f.rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.rec.Stop(context.Background()) })
	waitFor(t, "a failure", func() bool { return f.rec.Ready() != nil })
	if err := f.rec.Ready(); !strings.Contains(err.Error(), "operation not permitted") || !strings.Contains(err.Error(), "retrying in") {
		t.Errorf("Ready = %v", err)
	}
	waitFor(t, "recovery", func() bool { return f.rec.Ready() == nil && enf.state() == "198.51.100.1/32@1h0m0s" })
	if n := enf.count("apply"); n != 4 {
		t.Errorf("applied %d times, want 4", n)
	}
	if n := enf.count("setup"); n != 4 {
		t.Errorf("set up %d times, want 4", n)
	}
	if n := strings.Count(f.logs.String(), "enforcement failed; retrying"); n != 3 {
		t.Errorf("logged %d failures", n)
	}
	if !strings.Contains(f.logs.String(), "sudo obied self-check") {
		t.Errorf("the failures do not name the next step:\n%s", f.logs)
	}
}

func TestBackoff(t *testing.T) {
	r := NewReconciler(nil, nil, Options{Interval: 10 * time.Second}, slog.New(slog.DiscardHandler))
	var got []string
	for n := 1; n <= 6; n++ {
		got = append(got, r.backoff(n).String())
	}
	if s := strings.Join(got, " "); s != "1s 2s 4s 8s 10s 10s" {
		t.Errorf("backoff = %s", s)
	}
}

func TestStartStop(t *testing.T) {
	f := newFixture(t, config.ModeEnforce, newFake(), Options{})
	if got := f.rec.Detail(); got != "starting" {
		t.Errorf("Detail before the first pass = %q", got)
	}
	if err := f.rec.Stop(context.Background()); err != nil {
		t.Errorf("Stop before Start = %v", err)
	}
	if err := f.rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.rec.Start(context.Background()); err == nil {
		t.Error("second Start succeeded")
	}
	if err := f.rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.rec.Name() != Name {
		t.Errorf("Name = %q", f.rec.Name())
	}
	f.add("198.51.100.1", time.Hour, 1)
	f.reconcile(t)
	entries, err := f.rec.Entries(context.Background())
	if err != nil || entriesString(entries) != "198.51.100.1/32@1h0m0s" {
		t.Errorf("Entries = %v, %v", entries, err)
	}
}

// TestEntriesAfterTeardown: once observe mode tore the backend down,
// nothing is applied and the backend (e.g. a deleted nftables table) is
// not asked.
func TestEntriesAfterTeardown(t *testing.T) {
	f := newFixture(t, config.ModeObserve, newFake(), Options{})
	f.reconcile(t)
	entries, err := f.rec.Entries(context.Background())
	if err != nil || len(entries) != 0 {
		t.Errorf("Entries = %v, %v", entries, err)
	}
	if got := f.enf.callsString(); got != "teardown" {
		t.Errorf("calls = %q", got)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestObserveWithdrawalFailure: a failed teardown in observe mode is
// retried and reported.
func TestObserveWithdrawalFailure(t *testing.T) {
	enf := newFake(entry("198.51.100.9/32", t0.Add(time.Hour)))
	enf.failTeardown = 1
	f := newFixture(t, config.ModeObserve, enf, Options{MinBackoff: time.Hour, Interval: time.Hour})
	if err := f.rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.rec.Stop(context.Background()) })
	waitFor(t, "the failure", func() bool { return f.rec.Ready() != nil })
	if got := f.rec.Detail(); got != "observing (withdrawing the applied blocks failed)" {
		t.Errorf("Detail = %q", got)
	}
	if got := enf.callsString(); got != "teardown" {
		t.Errorf("calls = %q", got)
	}
}
