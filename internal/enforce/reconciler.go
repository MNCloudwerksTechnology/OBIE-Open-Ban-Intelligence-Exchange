package enforce

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
)

// Name is the subsystem name of the reconciler.
const Name = "enforce"

// Defaults of the Options a caller leaves zero.
const (
	// DefaultDebounce coalesces the block changes that arrive together
	// into one reconciliation.
	DefaultDebounce = 250 * time.Millisecond
	// DefaultMinBackoff is the first retry delay after a failure; it
	// doubles up to the reconcile interval.
	DefaultMinBackoff = time.Second
)

// ExpiryTolerance is how far an applied entry's expiry may drift from the
// decided one before the entry is replaced; it absorbs the rounding of
// backends that report remaining timeouts.
const ExpiryTolerance = 5 * time.Second

// MinTimeout is the shortest remaining timeout an entry is added with;
// blocks about to expire are left out rather than handed to a backend
// that may reject a zero timeout.
const MinTimeout = time.Second

// DeferDelay is the delay of the next pass after additions were deferred
// until the entries they overlap, with less than ExpiryTolerance left,
// expired.
const DeferDelay = ExpiryTolerance + time.Second

// PassTimeout bounds one reconciliation pass, so a hanging backend call
// fails, is retried and shows in the readiness.
const PassTimeout = 30 * time.Second

// lastReadTimeout bounds the reading of the counters before the blocks are
// withdrawn. It is short, because an operator who is locked out waits for it:
// with tens of thousands of entries on a small server it is not enough, and
// the counts since the last pass are given up.
const lastReadTimeout = 250 * time.Millisecond

// lockPoll is how often Withdraw tries to get hold of the backend.
const lockPoll = 20 * time.Millisecond

// Skip reasons of decided blocks that are not applied.
const (
	SkipAllowlist  = "allowlist"
	SkipMaxEntries = "max_entries"
)

// maxLoggedPrefixes bounds the prefixes named in one log line.
const maxLoggedPrefixes = 10

// Options configures a Reconciler.
type Options struct {
	// Backend names the enforcement backend in the status.
	Backend string
	// MaxEntries caps the applied entries; the lowest-score blocks beyond
	// it are skipped. Required.
	MaxEntries int
	// Interval is enforce.reconcile_interval. Required.
	Interval time.Duration
	// Debounce delays a reconciliation after a block change; DefaultDebounce
	// when zero.
	Debounce time.Duration
	// MinBackoff is the first retry delay; DefaultMinBackoff when zero.
	MinBackoff time.Duration
	// Allowlist returns the effective allow-list, checked again right
	// before every apply; nil checks nothing.
	Allowlist func() *sovereignty.Allowlist
	// Tally takes what the entries dropped, if the backend is a Meter; nil
	// for none.
	Tally Tally
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.Debounce <= 0 {
		o.Debounce = DefaultDebounce
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = DefaultMinBackoff
	}
	if o.Allowlist == nil {
		o.Allowlist = func() *sovereignty.Allowlist { return nil }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// skipLogInterval is the least time between two messages that MaxEntries is
// reached: while more blocks come than fit, every pass skips new ones.
const skipLogInterval = 10 * time.Minute

// errPreempted ends a pass that the operator's stop does not wait for.
var errPreempted = errors.New("blocking was switched off meanwhile")

// Tally keeps what the entries of a Meter achieved. The Reconciler never
// calls it concurrently, except Save.
type Tally interface {
	// Read takes what the backend counted, and entries, which it listed at
	// at. Only Save may wait for the disk.
	Read(at time.Time, r Reading, entries []Entry)
	// Save may write what the calls before gathered.
	Save(at time.Time)
	// Applied takes what the backend holds after a pass, which began with a
	// Read: held, once remove and then add were applied. first are the first
	// reports of the desired entries in want. All are ordered by prefix.
	Applied(at time.Time, held, add, remove, want []Entry, first []decision.Report)
	// Withdrawn says that every entry was withdrawn, after a Read if read is
	// set.
	Withdrawn(at time.Time, read bool)
}

// backendState is what the reconciler knows about the backend.
type backendState int

const (
	// backendUnknown: not touched yet; it may hold entries of an earlier run.
	backendUnknown backendState = iota
	backendSetUp
	backendTornDown
)

// Status is the reconciler's condition after its last pass.
type Status struct {
	// Mode is the mode of the last pass; empty before the first one.
	Mode config.Mode
	// Applied counts the entries applied after the last successful pass.
	Applied int
	// Skipped counts the ranges of decided blocks not applied, by skip
	// reason.
	Skipped map[string]int
	// Blocks counts the decided blocks the last successful pass
	// considered: those with an address range and at least MinTimeout
	// left.
	Blocks int
	// Covered counts the considered blocks without an entry of their own
	// whose range another block's applied entry holds: the same range, or
	// a wider one.
	Covered int
	// SkippedBlocks counts the considered blocks not applied, by skip
	// reason, a block inside a skipped wider range included. Blocks is
	// Applied plus Covered plus the SkippedBlocks counts.
	SkippedBlocks map[string]int
	// Failures counts the consecutive failed passes; 0 after a success.
	Failures int
	// Err is the error of the last failed pass.
	Err error
	// RetryIn is the delay before the next attempt after a failure.
	RetryIn time.Duration
}

// Reconciler is the enforcement subsystem. In enforce mode it makes the
// backend's entries match the Gate's blocks, on every notification
// (debounced) and every Interval: it computes the desired entries, diffs
// them against Enforcer.List and applies the minimal change. In observe
// mode it never sets up, lists or applies anything; it tears the backend
// down once, withdrawing what an earlier enforce run left behind.
type Reconciler struct {
	gate *Gate
	enf  Enforcer
	log  *slog.Logger
	opts Options
	kick chan struct{}

	// enfMu serializes the calls into the backend.
	enfMu   sync.Mutex
	backend backendState
	// skipped are the prefixes skipped in the last pass, by reason, so
	// only new ones are logged.
	skipped map[netip.Prefix]string
	// skipLogged is when the blocks over MaxEntries were last logged.
	skipLogged time.Time
	// deferred is set when the last pass deferred additions until the
	// entries they overlap expired.
	deferred bool

	// preemptMu guards preempt, which ends the backend call in progress
	// while the node enforces; nil if there is none.
	preemptMu sync.Mutex
	preempt   context.CancelCauseFunc

	statusMu sync.Mutex
	status   Status
	// snapshot is what the last successful pass left; nil before it.
	snapshot atomic.Pointer[Snapshot]

	runMu  sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewReconciler returns the reconciler of gate's blocks into enf. The gate
// must be created with the reconciler's Trigger as its notify function.
func NewReconciler(gate *Gate, enf Enforcer, opts Options, log *slog.Logger) *Reconciler {
	return &Reconciler{
		gate:    gate,
		enf:     enf,
		log:     log,
		opts:    opts.withDefaults(),
		kick:    make(chan struct{}, 1),
		skipped: map[netip.Prefix]string{},
	}
}

// Name returns the subsystem name.
func (r *Reconciler) Name() string { return Name }

// Trigger requests a reconciliation within the debounce delay. It never
// blocks.
func (r *Reconciler) Trigger() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Start starts the reconciliation loop; the first pass runs at once.
func (r *Reconciler) Start(context.Context) error {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if r.cancel != nil {
		return errors.New("reconciler already started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan struct{})
	go r.loop(ctx, r.done)
	return nil
}

// Stop ends the loop, canceling a backend call in progress. The applied
// entries stay: they expire on their own, and the next start reconciles
// them.
func (r *Reconciler) Stop(ctx context.Context) error {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if r.cancel == nil {
		return nil
	}
	r.cancel()
	done := r.done
	r.cancel, r.done = nil, nil
	select {
	case <-done:
		r.lastReading(ctx)
		return nil
	case <-ctx.Done():
		return fmt.Errorf("reconciler did not stop: %w", ctx.Err())
	}
}

// lastReading reads what the entries dropped until the node stops. If that
// fails, the next start reads it.
func (r *Reconciler) lastReading(ctx context.Context) {
	r.enfMu.Lock()
	defer r.enfMu.Unlock()
	if r.backend != backendSetUp || r.opts.Tally == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, PassTimeout)
	defer cancel()
	if _, err := r.list(ctx); err != nil { // the Tally saves when it stops
		r.log.Debug("the last counts were not read", "error", err)
	}
}

// list lists the applied entries and hands what they dropped to the Tally.
// Callers hold enfMu.
func (r *Reconciler) list(ctx context.Context) ([]Entry, error) {
	entries, err := r.enf.List(ctx)
	if err != nil {
		return nil, err
	}
	if m, ok := r.enf.(Meter); ok && r.opts.Tally != nil {
		r.opts.Tally.Read(r.opts.Now(), m.Reading(), entries)
	}
	return entries, nil
}

// saveCounts lets the Tally save. Callers do not hold enfMu: the disk may
// be slow or stuck, and a stop must not wait for it.
func (r *Reconciler) saveCounts() {
	if r.opts.Tally != nil {
		r.opts.Tally.Save(r.opts.Now())
	}
}

// preemptible returns a context that Withdraw cancels, for a backend call
// that is of no use once the node stops blocking, and the function to call
// after it.
func (r *Reconciler) preemptible(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	set := func(f context.CancelCauseFunc) {
		r.preemptMu.Lock()
		defer r.preemptMu.Unlock()
		r.preempt = f
	}
	set(cancel)
	return ctx, func() {
		set(nil)
		cancel(nil)
	}
}

// Status returns the condition after the last pass.
func (r *Reconciler) Status() Status {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	s := r.status
	s.Skipped = maps.Clone(s.Skipped)
	s.SkippedBlocks = maps.Clone(s.SkippedBlocks)
	return s
}

// Snapshot returns what the last successful pass left, nil before the
// first one. After a failed pass it is still the last successful one's.
func (r *Reconciler) Snapshot() *Snapshot {
	return r.snapshot.Load()
}

// Ready reports the last failure while the loop retries it; a failed
// direct call of Reconcile is not counted.
func (r *Reconciler) Ready() error {
	s := r.Status()
	if s.Failures == 0 {
		return nil
	}
	return fmt.Errorf("enforcement failed %d time(s), retrying in %s: %w", s.Failures, s.RetryIn, s.Err)
}

// Detail summarizes the enforcement for the node status.
func (r *Reconciler) Detail() string {
	s := r.Status()
	switch s.Mode {
	case "":
		return "starting"
	case config.ModeObserve:
		if s.Failures > 0 {
			return "observing (withdrawing the applied blocks failed)"
		}
		return "observing"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "enforcing via %s: %d entries", r.opts.Backend, s.Applied)
	if n := s.Skipped[SkipMaxEntries]; n > 0 {
		fmt.Fprintf(&b, ", %d skipped over enforce.max_entries", n)
	}
	if n := s.Skipped[SkipAllowlist]; n > 0 {
		fmt.Fprintf(&b, ", %d refused by the allow-list", n)
	}
	return b.String()
}

// Entries lists the entries the backend currently applies; none once
// observe mode tore it down. It waits for a pass in progress, at most
// PassTimeout.
func (r *Reconciler) Entries(ctx context.Context) ([]Entry, error) {
	r.enfMu.Lock()
	defer r.enfMu.Unlock()
	if r.backend == backendTornDown {
		return nil, nil
	}
	ctx, done := r.preemptible(ctx)
	defer done()
	entries, err := r.list(ctx)
	if err != nil && errors.Is(context.Cause(ctx), errPreempted) {
		err = errPreempted
	}
	return entries, err
}

// loop reconciles at once, then after every notification (debounced) and
// every Interval; after a failure it retries with exponential backoff and
// ignores notifications until then (a mode switch then takes effect with
// the retry, at most Interval later).
func (r *Reconciler) loop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	timer := time.NewTimer(0)
	defer timer.Stop()
	next := time.Now()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.kick:
			if failures == 0 && time.Until(next) > r.opts.Debounce {
				timer.Reset(r.opts.Debounce)
				next = time.Now().Add(r.opts.Debounce)
			}
		case <-timer.C:
			delay := r.opts.Interval
			if err := r.pass(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				failures++
				delay = r.backoff(failures)
				r.log.Error("enforcement failed; retrying", "error", err, "failures", failures, "retry_in", delay.String(),
					"next", "sudo obied self-check checks the firewall access; sudo obiectl enforced shows what is applied")
			} else {
				failures = 0
				if r.deferredAdditions() {
					delay = min(delay, DeferDelay)
				}
			}
			r.setFailure(failures, delay)
			timer.Reset(delay)
			next = time.Now().Add(delay)
		}
	}
}

// deferredAdditions reports whether the last pass deferred additions.
func (r *Reconciler) deferredAdditions() bool {
	r.enfMu.Lock()
	defer r.enfMu.Unlock()
	return r.deferred
}

// pass runs Reconcile within PassTimeout.
func (r *Reconciler) pass(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, PassTimeout)
	defer cancel()
	return r.Reconcile(ctx)
}

// backoff returns the delay before retry n (from 1): MinBackoff doubling
// per failure, capped at Interval.
func (r *Reconciler) backoff(n int) time.Duration {
	d := r.opts.MinBackoff
	for i := 1; i < n && d < r.opts.Interval; i++ {
		d *= 2
	}
	return min(d, r.opts.Interval)
}

// Reconcile runs one pass. In enforce mode it sets the backend up if
// needed (at the first pass and after a failed one) and applies the difference between the desired and the listed
// entries; in observe mode it only tears the backend down, once.
func (r *Reconciler) Reconcile(ctx context.Context) error {
	defer r.saveCounts() // after enfMu is free
	r.enfMu.Lock()
	defer r.enfMu.Unlock()
	return r.reconcile(ctx)
}

// Settle is Reconcile for a caller that needs the outcome, such as a reload
// call: it runs at once, also while the loop waits for a retry, and gives up
// waiting for a pass in progress when ctx ends.
func (r *Reconciler) Settle(ctx context.Context) error {
	if err := r.lock(ctx); err != nil {
		return err
	}
	defer r.saveCounts()
	defer r.enfMu.Unlock()
	return r.reconcile(ctx)
}

// reconcile is Reconcile for callers that hold enfMu.
func (r *Reconciler) reconcile(ctx context.Context) error {
	if r.gate.Mode() != config.ModeEnforce {
		return r.observe(ctx)
	}
	err := r.enforce(ctx)
	if r.gate.Mode() != config.ModeEnforce { // switched meanwhile
		return r.observe(ctx)
	}
	if err != nil {
		return r.fail(config.ModeEnforce, err)
	}
	return nil
}

// enforce applies the desired entries. Once the mode is switched, it stops
// early; the caller then withdraws them. Callers hold enfMu.
func (r *Reconciler) enforce(ctx context.Context) error {
	ctx, done := r.preemptible(ctx)
	defer done()
	if r.backend != backendSetUp {
		if err := r.enf.Setup(ctx); err != nil {
			return fmt.Errorf("set up the %s backend: %w", r.opts.Backend, err)
		}
		r.backend = backendSetUp
	}
	p := r.desired(r.opts.Now())
	have, err := r.list(ctx)
	if err != nil {
		r.backend = backendUnknown // e.g. the table was changed by hand
		return fmt.Errorf("list the applied entries: %w", err)
	}
	if r.gate.Mode() != config.ModeEnforce {
		return errPreempted
	}
	add, remove := Diff(p.entries, have)
	add, remove, deferred := settle(add, remove, have, r.opts.Now())
	r.deferred = len(deferred) > 0
	if len(deferred) > 0 {
		r.log.Debug("additions overlapping entries about to expire are deferred", "deferred", len(deferred))
	}
	if len(add) > 0 || len(remove) > 0 {
		start := time.Now()
		err := r.enf.Apply(ctx, add, remove)
		observeApply(start)
		if err != nil {
			r.backend = backendUnknown
			return fmt.Errorf("apply %d additions and %d removals: %w", len(add), len(remove), err)
		}
		r.log.Info("enforcement reconciled", "added", len(add), "removed", len(remove), "entries", len(p.entries))
	}
	held := afterApply(have, add, remove)
	if r.opts.Tally != nil {
		r.opts.Tally.Applied(r.opts.Now(), held, add, remove, p.entries, p.first)
	}
	r.succeed(config.ModeEnforce, p, &Snapshot{Entries: held, Skipped: p.skippedPrefixes, Deferred: deferred})
	return nil
}

// Withdraw removes every applied entry now, unless the gate enforces
// again, instead of with the next pass, which may be a retry later. It
// ends a pass in progress and waits until its backend call returns, at most
// until ctx ends. It does not wait for the disk: the loop saves the counts.
func (r *Reconciler) Withdraw(ctx context.Context) error {
	if r.gate.Mode() == config.ModeEnforce {
		return nil
	}
	if err := r.lock(ctx, r.preemptPass); err != nil {
		return err
	}
	defer r.Trigger()
	defer r.enfMu.Unlock()
	if r.gate.Mode() == config.ModeEnforce {
		return nil
	}
	return r.observe(ctx)
}

// preemptPass ends the backend call in progress, if any, unless the gate
// enforces again.
func (r *Reconciler) preemptPass() {
	r.preemptMu.Lock()
	defer r.preemptMu.Unlock()
	if r.preempt != nil && r.gate.Mode() != config.ModeEnforce {
		r.preempt(errPreempted)
	}
}

// lock takes enfMu, waiting at most until ctx ends. It calls each function
// of meanwhile whenever it finds enfMu taken.
func (r *Reconciler) lock(ctx context.Context, meanwhile ...func()) error {
	for !r.enfMu.TryLock() {
		for _, f := range meanwhile {
			f()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("a reconciliation is still in progress: %w", ctx.Err())
		case <-time.After(lockPoll):
		}
	}
	return nil
}

// observe withdraws the entries once after the switch to observe mode (or
// at the first pass, for entries an earlier run left behind). Callers hold
// enfMu.
func (r *Reconciler) observe(ctx context.Context) error {
	if r.backend != backendTornDown {
		read := false
		if r.opts.Tally != nil {
			rctx, cancel := context.WithTimeout(ctx, lastReadTimeout)
			_, err := r.list(rctx) // fails if there is no table
			cancel()
			read = err == nil
		}
		if err := r.enf.Teardown(ctx); err != nil {
			return r.fail(config.ModeObserve, fmt.Errorf("tear down the %s backend: %w", r.opts.Backend, err))
		}
		if r.backend == backendSetUp {
			r.log.Warn("observe mode: every applied block was withdrawn")
		}
		r.backend = backendTornDown
		if r.opts.Tally != nil {
			r.opts.Tally.Withdrawn(r.opts.Now(), read)
		}
	}
	r.skipped = map[netip.Prefix]string{} // the snapshot may hold the previous one
	r.deferred = false
	r.succeed(config.ModeObserve, plan{}, &Snapshot{})
	return nil
}

// candidate is a decided block that may become an entry.
type candidate struct {
	entry Entry
	// first is the first report on exactly the entry's range.
	first decision.Report
	score float64
	// forced is set for the operator's force-blocks, which the cap keeps
	// first whatever their score.
	forced bool
	// blocks counts the decided blocks the entry stands for.
	blocks int
}

// plan is what desired decided: the entries to apply and how the decided
// blocks came to them.
type plan struct {
	entries []Entry
	// first holds the first report of each entry.
	first []decision.Report
	// skippedPrefixes holds the ranges not applied, with the skip reason;
	// skipped counts them by reason, skippedBlocks their blocks.
	skippedPrefixes        map[netip.Prefix]string
	skipped, skippedBlocks map[string]int
	// blocks and covered are Status.Blocks and Status.Covered.
	blocks, covered int
}

// desired returns the entries to apply at now: the blocks of the gate
// with at least MinTimeout left that the allow-list does not refuse, the
// operator's force-blocks and then the highest scores first up to
// MaxEntries, without those inside a wider one, ordered by prefix. It logs
// and counts newly skipped blocks and counts the skipped ones by reason.
// Callers hold enfMu.
func (r *Reconciler) desired(now time.Time) plan {
	allow := r.opts.Allowlist()
	byPrefix := map[netip.Prefix]candidate{}
	skipped := map[netip.Prefix]string{}
	refused := map[netip.Prefix]int{} // blocks by refused range
	blocks := 0
	until := r.gate.Until()
	for _, d := range r.gate.Blocks() {
		if !until.IsZero() && until.Before(d.ExpiresAt) {
			d.ExpiresAt = until
		}
		if d.State != decision.StateBlock || d.ExpiresAt.Sub(now) < MinTimeout {
			continue
		}
		p, err := sovereignty.PrefixOf(d.Indicator)
		if err != nil {
			r.log.Warn("block decision without an address range, not applied", "indicator", d.Indicator.Key(), "error", err)
			continue
		}
		blocks++
		if entry, isRefused := refusedBy(allow, p, &d); isRefused {
			if _, known := r.skipped[p]; !known {
				r.log.Warn("block decision refused by the allow-list right before apply", "prefix", p.String(),
					"indicator", d.Indicator.Key(), "allowlist_entry", entry.Prefix.String(), "source", entry.Source)
			}
			skipped[p] = SkipAllowlist
			refused[p]++
			continue
		}
		c := candidate{entry: Entry{Prefix: p, Expires: d.ExpiresAt}, first: d.First, score: d.Score,
			forced: d.Sovereignty.Rule == sovereignty.RuleForceBlock, blocks: 1}
		if old, dup := byPrefix[p]; dup { // e.g. ipv4:192.0.2.1 and cidr:192.0.2.1/32
			c.entry.Expires = later(old.entry.Expires, c.entry.Expires)
			c.score = max(old.score, c.score)
			if c.first.At.IsZero() || (!old.first.At.IsZero() && old.first.At.Before(c.first.At)) {
				c.first = old.first
			}
			c.forced = c.forced || old.forced
			c.blocks += old.blocks
		}
		byPrefix[p] = c
	}
	for p, c := range byPrefix { // applied through another indicator
		delete(skipped, p)
		c.blocks += refused[p]
		byPrefix[p] = c
		delete(refused, p)
	}
	cands := make([]candidate, 0, len(byPrefix))
	for _, c := range byPrefix {
		cands = append(cands, c)
	}
	cands = mergeCovered(cands)
	slices.SortFunc(cands, func(a, b candidate) int {
		return cmp.Or(compareForced(a.forced, b.forced), cmp.Compare(b.score, a.score), comparePrefix(a.entry.Prefix, b.entry.Prefix))
	})
	skippedBlocks := map[string]int{}
	for _, n := range refused {
		skippedBlocks[SkipAllowlist] += n
	}
	if len(cands) > r.opts.MaxEntries {
		var fresh []string
		for _, c := range cands[r.opts.MaxEntries:] {
			if _, known := r.skipped[c.entry.Prefix]; !known && len(fresh) < maxLoggedPrefixes {
				fresh = append(fresh, c.entry.Prefix.String())
			}
			skipped[c.entry.Prefix] = SkipMaxEntries
			skippedBlocks[SkipMaxEntries] += c.blocks
		}
		since := now.Sub(r.skipLogged)
		if len(fresh) > 0 && (r.skipLogged.IsZero() || since < 0 || since >= skipLogInterval) {
			r.skipLogged = now
			r.log.Warn("enforce.max_entries reached; the lowest-score blocks are not applied",
				"max_entries", r.opts.MaxEntries, "skipped", len(cands)-r.opts.MaxEntries, "newly_skipped_sample", fresh)
		}
		cands = cands[:r.opts.MaxEntries]
	}
	for p, reason := range skipped {
		if r.skipped[p] != reason {
			skippedTotal.WithLabelValues(reason).Inc()
		}
	}
	r.skipped = skipped
	slices.SortFunc(cands, func(a, b candidate) int { return comparePrefix(a.entry.Prefix, b.entry.Prefix) })
	want, first := make([]Entry, len(cands)), make([]decision.Report, len(cands))
	covered := 0
	for i, c := range cands {
		want[i], first[i] = c.entry, c.first
		covered += c.blocks - 1
	}
	counts := map[string]int{}
	for _, reason := range skipped {
		counts[reason]++
	}
	return plan{entries: want, first: first, skippedPrefixes: skipped, skipped: counts, skippedBlocks: skippedBlocks, blocks: blocks,
		covered: covered}
}

// mergeCovered leaves out the candidates inside a wider one, since an
// nftables interval set cannot hold overlapping ranges; the wider one
// takes on their priority (the highest score, force-block if any), so the
// cap weighs it like the blocks it stands for. A covered block that
// outlives the wider one returns with the first pass after the wider one
// ended.
func mergeCovered(cands []candidate) []candidate {
	slices.SortFunc(cands, func(a, b candidate) int { return comparePrefix(a.entry.Prefix, b.entry.Prefix) })
	out := cands[:0]
	for _, c := range cands {
		// Sorted by prefix, the kept ones are disjoint and a covering one
		// comes right before what it covers.
		if n := len(out); n > 0 && out[n-1].entry.Prefix.Contains(c.entry.Prefix.Addr()) {
			out[n-1].score = max(out[n-1].score, c.score)
			out[n-1].forced = out[n-1].forced || c.forced
			out[n-1].blocks += c.blocks
			continue
		}
		out = append(out, c)
	}
	return out
}

// settle adjusts the difference to what the backend holds at now. An
// applied entry with less than ExpiryTolerance left is never removed: it
// may expire before the removal reaches the backend, which then fails the
// whole change. Renewing such an entry is a plain addition, which updates
// its expiry. An addition overlapping another entry that stays applied,
// e.g. a /25 under a /24 about to expire, is deferred: interval sets
// reject overlapping ranges. It returns the ranges of the deferred
// additions, ordered by prefix.
func settle(add, remove, have []Entry, now time.Time) (keptAdd, keptRemove []Entry, deferred []netip.Prefix) {
	removed := make(map[netip.Prefix]bool, len(remove))
	for _, e := range remove {
		if e.Expires.Sub(now) >= ExpiryTolerance {
			removed[e.Prefix] = true
			keptRemove = append(keptRemove, e)
		}
	}
	var stay []netip.Prefix
	staying := map[netip.Prefix]bool{}
	for _, e := range have {
		if !removed[e.Prefix] {
			stay = append(stay, e.Prefix)
			staying[e.Prefix] = true
		}
	}
	slices.SortFunc(stay, comparePrefix)
	for _, e := range add {
		// Applied prefixes are disjoint: one staying under e's own prefix
		// overlaps no other.
		if !staying[e.Prefix] && overlaps(e.Prefix, stay, staying) {
			deferred = append(deferred, e.Prefix)
			continue
		}
		keptAdd = append(keptAdd, e)
	}
	slices.SortFunc(deferred, comparePrefix)
	return keptAdd, keptRemove, deferred
}

// overlaps reports whether p shares an address with one of the disjoint,
// sorted prefixes in sorted, which set holds too.
func overlaps(p netip.Prefix, sorted []netip.Prefix, set map[netip.Prefix]bool) bool {
	for bits := p.Bits(); bits >= 0; bits-- { // p or a prefix containing it
		if set[netip.PrefixFrom(p.Addr(), bits).Masked()] {
			return true
		}
	}
	// A prefix inside p is the first one at or after p's address.
	i, _ := slices.BinarySearchFunc(sorted, p, comparePrefix)
	return i < len(sorted) && p.Contains(sorted[i].Addr())
}

// compareForced orders force-blocks first.
func compareForced(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

// refusedBy returns the allow-list entry that forbids blocking p: any
// protected entry (built-in, own and bootstrap addresses), and an operator
// entry unless the block is the operator's own force-block, which takes
// precedence over allowlist.cidrs and files (ADR 0013).
func refusedBy(allow *sovereignty.Allowlist, p netip.Prefix, d *decision.Decision) (sovereignty.Entry, bool) {
	if e, ok := allow.MatchProtected(p); ok {
		return e, true
	}
	if d.Sovereignty.Rule == sovereignty.RuleForceBlock {
		return sovereignty.Entry{}, false
	}
	return allow.MatchOperator(p)
}

// Diff returns the entries to add and to remove to turn have into want. An
// entry whose expiry is off by more than ExpiryTolerance is in both, so it
// is replaced with the decided expiry. Both results are ordered by prefix.
func Diff(want, have []Entry) (add, remove []Entry) {
	applied := make(map[netip.Prefix]Entry, len(have))
	for _, e := range have {
		applied[e.Prefix] = e
	}
	for _, w := range want {
		h, ok := applied[w.Prefix]
		delete(applied, w.Prefix)
		switch {
		case !ok:
			add = append(add, w)
		case w.Expires.Sub(h.Expires).Abs() > ExpiryTolerance:
			add = append(add, w)
			remove = append(remove, h)
		}
	}
	for _, h := range applied {
		remove = append(remove, h)
	}
	sortEntries(add)
	sortEntries(remove)
	return add, remove
}

// fail records a failed pass in mode and returns err.
func (r *Reconciler) fail(mode config.Mode, err error) error {
	applyTotal.WithLabelValues(resultError).Inc()
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	r.status.Mode, r.status.Err = mode, err
	return err
}

// succeed records a successful pass in mode that left the entries of p
// applied and the backend as in snap, whose Mode, At and Seq it sets.
// Callers hold enfMu.
func (r *Reconciler) succeed(mode config.Mode, p plan, snap *Snapshot) {
	applyTotal.WithLabelValues(resultSuccess).Inc()
	setEntriesMetric(p.entries)
	snap.Mode, snap.At = mode, r.opts.Now()
	snap.index()
	switch prev := r.snapshot.Load(); {
	case prev == nil:
		snap.Seq = 1
	case prev.same(snap):
		snap.Seq = prev.Seq
	default:
		snap.Seq = prev.Seq + 1
	}
	r.snapshot.Store(snap)
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	r.status = Status{Mode: mode, Applied: len(p.entries), Skipped: p.skipped, Blocks: p.blocks, Covered: p.covered,
		SkippedBlocks: p.skippedBlocks}
}

// setFailure records the consecutive failures and the retry delay.
func (r *Reconciler) setFailure(failures int, retryIn time.Duration) {
	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	r.status.Failures = failures
	if failures == 0 {
		r.status.Err, r.status.RetryIn = nil, 0
		return
	}
	r.status.RetryIn = retryIn
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
