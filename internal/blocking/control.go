package blocking

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// Limits of a trial: long enough to check the own access, and never open
// for good.
const (
	MinTrial = 10 * time.Second
	MaxTrial = 7 * 24 * time.Hour
)

const (
	// checkInterval is how often the stop file and the time limits are
	// checked.
	checkInterval = time.Second
	// withdrawTimeout bounds one attempt to remove the blocks. The kernel
	// completes a change it has begun first, which with tens of thousands of
	// blocks takes seconds on a small server.
	withdrawTimeout = 3 * time.Second
	// diskWait is how long a change waits for the disk. A stop has taken
	// effect before.
	diskWait = 500 * time.Millisecond

	// StopTimeout is how long a stop takes at most to answer.
	StopTimeout = withdrawTimeout + 2*diskWait
)

// errSlowDisk is why the state is not saved yet.
var errSlowDisk = errors.New("the disk does not answer")

// Errors of the operator's requests.
var (
	// ErrInvalid marks a request that can never succeed, e.g. a trial
	// without a time limit; the admin API answers 400.
	ErrInvalid = errors.New("invalid request")
	// ErrConflict marks a request that does not fit the state, e.g. the
	// confirmation of no trial; the admin API answers 409.
	ErrConflict = errors.New("not possible now")
)

// Options configures a Control. All but Now are required.
type Options struct {
	// Dir is node.state_dir.
	Dir string
	// Configured is node.mode at start.
	Configured config.Mode
	// Apply makes mode the mode in effect; with a non-zero until, no block
	// may outlast it.
	Apply func(mode config.Mode, until time.Time)
	// Withdraw removes every block now.
	Withdraw func(ctx context.Context) error
	// Audit records a change once AuditReady was called.
	Audit func(audit.Record)
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Status is the switch at one moment; the admin API's JSON.
type Status struct {
	State State `json:"state"`
	// ConfiguredMode is node.mode of the running configuration.
	ConfiguredMode config.Mode `json:"configured_mode"`
	// Stop is the stop in effect; during a trial, the one in effect again
	// after it.
	Stop  *Stop  `json:"stop,omitempty"`
	Trial *Trial `json:"trial,omitempty"`
	// Last is the last change; nil if there was none.
	Last *Change `json:"last_change,omitempty"`
	// WithdrawError says why blocks may still be in the firewall although
	// the node must not block; it keeps trying.
	WithdrawError string `json:"withdraw_error,omitempty"`
	// SaveError says why the state would be lost in a restart; the node
	// keeps trying.
	SaveError string `json:"save_error,omitempty"`
}

// Control is the switch. It decides the mode in effect from the stop, the
// trial and node.mode, in this order.
type Control struct {
	opts Options
	log  *slog.Logger

	// diskMu serializes what touches the state directory. The disk may be
	// stuck, so a stop never waits for it.
	diskMu sync.Mutex
	// opMu serializes putting changes into effect, which touches the
	// firewall; mu guards the fields, so that Status waits for nothing. Of
	// those a caller needs, it takes diskMu first, then opMu, then mu.
	opMu sync.Mutex
	mu   sync.Mutex
	saved
	// version counts the changes of saved: one prepared while the disk was
	// slow must not undo a stop.
	version    uint64
	configured config.Mode
	// withdraw is set from a stop or the end of a trial until the blocks
	// are out of the firewall. Other changes of the mode are the
	// reconciler's.
	withdraw    bool
	withdrawErr error
	// unsaved is set while the disk does not hold saved.
	unsaved bool
	saveErr error
	// queue holds the audit records to be written once the log is open.
	queue      []audit.Record
	auditReady bool
	// writing is closed once the goroutine that saves the state and writes
	// the audit records is done; nil if there is none.
	writing chan struct{}
	// reading receives the content of the stop file; nil if nobody reads it.
	reading chan stopFileRead

	cancel context.CancelFunc
	done   chan struct{}
}

// New returns the switch as the state directory has it. A trial does not
// survive a restart: the node may be starting again because it locked its
// operator out. A state that cannot be read stops blocking. New calls none
// of the functions in opts.
func New(opts Options, log *slog.Logger) *Control {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	c := &Control{opts: opts, log: log, configured: opts.Configured}
	s, err := load(opts.Dir)
	c.saved = s
	now := opts.Now()
	switch {
	case err != nil:
		log.Error("the saved blocking state cannot be read; blocking is stopped", "error", err,
			"next", "sudo obiectl release-blocking lets the node block again")
		c.Stop = &Stop{Actor: Actor{At: now, Origin: OriginStateFile, Note: "the saved state cannot be read"}}
		c.changed(audit.ActionBlockingStopped, c.Stop.Actor, time.Time{})
	case s.Trial != nil:
		c.endTrial(OriginRestart)
	}
	c.checkLimits(c.stopFileAt(now))
	c.withdraw = c.withdraw || c.Stop != nil
	setMetrics(c.state(), c.Last)
	return c
}

// Mode returns the mode in effect.
func (c *Control) Mode() config.Mode {
	c.mu.Lock()
	defer c.mu.Unlock()
	mode, _ := c.effective()
	return mode
}

// effective returns the mode in effect and the end of the trial. The
// caller holds mu.
func (c *Control) effective() (config.Mode, time.Time) {
	switch c.state() {
	case StateTrial:
		return config.ModeEnforce, c.Trial.Until
	case StateStopped:
		return config.ModeObserve, time.Time{}
	default:
		return c.configured, time.Time{}
	}
}

// Status returns the switch as it is now.
func (c *Control) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	// The values pointed to never change once set.
	s := Status{State: c.state(), ConfiguredMode: c.configured, Stop: c.Stop, Trial: c.Trial, Last: c.Last}
	if c.withdraw && c.withdrawErr != nil {
		s.WithdrawError = c.withdrawErr.Error()
	}
	if c.unsaved && c.saveErr != nil {
		s.SaveError = c.saveErr.Error()
	}
	return s
}

// Start watches the stop file and the time limits until Close, and first
// removes the blocks an earlier run left if the node must not block. It
// runs before the node's subsystems, so that a stop works while they start.
func (c *Control) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.done = cancel, make(chan struct{})
	go func() {
		defer close(c.done)
		t := time.NewTicker(checkInterval)
		defer t.Stop()
		for {
			c.check(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Close stops watching.
func (c *Control) Close() {
	c.cancel()
	<-c.done
	c.awaitDisk()
}

// AuditReady writes the records of the changes so far to the audit log,
// which is open now, and every later one at once.
func (c *Control) AuditReady() {
	c.mu.Lock()
	c.auditReady = true
	c.mu.Unlock()
	c.awaitDisk()
}

// StopBlocking removes every block and keeps the node from blocking until
// Release, or for the duration given if it is not zero. It works at once
// even if the state cannot be saved or the disk does not answer, which the
// status then says.
func (c *Control) StopBlocking(ctx context.Context, limit time.Duration, note string) (Status, error) {
	if limit < 0 {
		return Status{}, fmt.Errorf("%w: the time limit is negative", ErrInvalid)
	}
	if err := checkNote(note); err != nil {
		return Status{}, err
	}
	c.opMu.Lock()
	stop := &Stop{Actor: c.actor(ctx, note)}
	if limit > 0 {
		until := stop.At.Add(limit)
		stop.Until = &until
	}
	c.stop(stop)
	c.apply()
	c.settle(ctx)
	c.opMu.Unlock()
	c.awaitDisk()
	return c.Status(), nil
}

// Release ends the stop and removes the stop file: the node does what
// node.mode says again and applies the blocks valid now. Without a stop it
// changes nothing.
func (c *Control) Release(ctx context.Context, note string) (Status, error) {
	if err := checkNote(note); err != nil {
		return Status{}, err
	}
	defer c.awaitDisk() // the audit record
	next, version, err := c.begin()
	if err != nil {
		return Status{}, err
	}
	defer c.diskMu.Unlock()
	if err := removeStopFile(c.opts.Dir); err != nil {
		return Status{}, fmt.Errorf("remove the stop file: %w", err)
	}
	if next.state() != StateStopped {
		return c.Status(), nil
	}
	actor := c.actor(ctx, note)
	next.Stop, next.Last = nil, &Change{Actor: actor, Action: audit.ActionBlockingReleased}
	return c.commit(next, version, actor, time.Time{})
}

// StartTrial blocks for the duration given. Unless Confirm ends the trial
// first, the node then removes its blocks and observes: until Release if
// node.mode is enforce or it was stopped before. No block outlasts the
// trial, not even if the node crashes.
func (c *Control) StartTrial(ctx context.Context, limit time.Duration, note string) (Status, error) {
	if limit < MinTrial || limit > MaxTrial {
		return Status{}, fmt.Errorf("%w: a trial lasts between %s and %s", ErrInvalid, config.Duration(MinTrial), config.Duration(MaxTrial))
	}
	if err := checkNote(note); err != nil {
		return Status{}, err
	}
	defer c.awaitDisk() // the audit record
	next, version, err := c.begin()
	if err != nil {
		return Status{}, err
	}
	defer c.diskMu.Unlock()
	if err := removeStopFile(c.opts.Dir); err != nil {
		return Status{}, fmt.Errorf("remove the stop file: %w", err)
	}
	actor := c.actor(ctx, note)
	if next.Stop != nil && next.Stop.File {
		stop := *next.Stop
		stop.File = false // the file is gone, the stop returns after the trial
		next.Stop = &stop
	}
	next.Trial = &Trial{Actor: actor, Until: actor.At.Add(limit)}
	next.Last = &Change{Actor: actor, Action: audit.ActionBlockingTrialStarted}
	return c.commit(next, version, actor, next.Trial.Until)
}

// Confirm ends the trial and lets the node go on blocking. It needs
// node.mode enforce, which alone keeps the node blocking from then on.
func (c *Control) Confirm(ctx context.Context, note string) (Status, error) {
	if err := checkNote(note); err != nil {
		return Status{}, err
	}
	defer c.awaitDisk() // the audit record
	next, version, err := c.begin()
	if err != nil {
		return Status{}, err
	}
	defer c.diskMu.Unlock()
	configured := c.Configured()
	switch {
	case next.Trial == nil:
		return Status{}, fmt.Errorf("%w: there is no trial to confirm", ErrConflict)
	case configured != config.ModeEnforce:
		return Status{}, fmt.Errorf("%w: node.mode is still %s, so the node would stop blocking; set it to enforce and reload first",
			ErrConflict, configured)
	}
	actor := c.actor(ctx, note)
	next.Stop, next.Trial = nil, nil
	next.Last = &Change{Actor: actor, Action: audit.ActionBlockingTrialConfirmed}
	return c.commit(next, version, actor, time.Time{})
}

// SetConfigured applies node.mode of a reloaded configuration. Switching
// it to observe ends a trial.
func (c *Control) SetConfigured(mode config.Mode) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	ends := c.Trial != nil && c.configured == config.ModeEnforce && mode != config.ModeEnforce
	c.configured = mode
	c.mu.Unlock()
	if ends {
		c.endTrial(OriginReload)
	}
	c.apply()
}

// Configured returns node.mode of the running configuration.
func (c *Control) Configured() config.Mode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.configured
}

// check does what is due: it ends what is over, follows the stop file, and
// tries again what failed.
func (c *Control) check(ctx context.Context) {
	read := c.readStopFile()
	c.opMu.Lock()
	if c.checkLimits(read) {
		c.apply()
	}
	c.settle(ctx)
	c.opMu.Unlock()
	c.awaitDisk()
}

// stopFileRead is what reading the stop file found while the switch was at
// version. Without known, nothing is known of the file.
type stopFileRead struct {
	file           stopFile
	present, known bool
	version        uint64
}

func (c *Control) stopFileAt(now time.Time) stopFileRead {
	_, version := c.current()
	file, present := readStopFile(c.opts.Dir, now)
	return stopFileRead{file: file, present: present, known: true, version: version}
}

// readStopFile reads the stop file, but waits for the disk only for
// diskWait. A later call takes over a reading in progress.
func (c *Control) readStopFile() stopFileRead {
	if c.reading == nil {
		c.reading = make(chan stopFileRead, 1)
		go func(out chan<- stopFileRead, now time.Time) {
			// Release removes the file before it takes effect.
			c.diskMu.Lock()
			defer c.diskMu.Unlock()
			out <- c.stopFileAt(now)
		}(c.reading, c.opts.Now())
	}
	select {
	case r := <-c.reading:
		c.reading = nil
		return r
	case <-time.After(diskWait):
		return stopFileRead{}
	}
}

// checkLimits ends a trial or a stop that is over and follows the stop
// file, as read. It reports whether the switch changed. The caller holds
// opMu.
func (c *Control) checkLimits(read stopFileRead) bool {
	now := c.opts.Now()
	c.mu.Lock()
	stop, trial := c.Stop, c.Trial
	known := read.known && read.version == c.version
	c.mu.Unlock()
	file, present := read.file, read.present
	if !known { // it stays as it was
		if present = stop != nil && stop.File; present {
			file = stopFile{until: stop.Until, note: stop.Note}
		}
	}
	expired := stop != nil && stop.Until != nil && !now.Before(*stop.Until)
	switch {
	case known && present && (stop == nil || trial != nil || expired && !stop.File):
		c.stop(&Stop{Actor: Actor{At: now, Origin: OriginStopFile, Note: file.note}, Until: file.until, File: true})
		return true
	case trial != nil && over(trial.Until, now):
		c.endTrial(OriginTimeLimit)
		return true
	case trial != nil || stop == nil:
		return false
	case stop.File && present:
		if stop.Note != file.note || !sameTime(stop.Until, file.until) {
			next := *stop
			next.Note, next.Until = file.note, file.until
			c.mu.Lock()
			c.Stop, c.unsaved = &next, true
			c.version++
			c.mu.Unlock()
		}
		return false
	case expired:
		c.release(OriginTimeLimit, now)
		return true
	case stop.File:
		c.release(OriginStopFile, now)
		return true
	}
	return false
}

// over reports whether a trial until then has ended at now: by the time
// elapsed or by the clock, whichever comes first, so that changing the
// clock never extends it.
func over(until, now time.Time) bool {
	return !now.Before(until) || !now.Round(0).Before(until.Round(0))
}

func sameTime(a, b *time.Time) bool {
	return a == b || a != nil && b != nil && a.Equal(*b)
}

// stop puts s into effect, ending a trial. The caller holds opMu.
func (c *Control) stop(s *Stop) {
	c.mu.Lock()
	c.Stop, c.Trial, c.withdraw = s, nil, true
	c.mu.Unlock()
	var until time.Time
	if s.Until != nil {
		until = *s.Until
	}
	c.changed(audit.ActionBlockingStopped, s.Actor, until)
}

// release ends the stop for a reason other than the operator's request.
// The caller holds opMu.
func (c *Control) release(origin string, now time.Time) {
	c.mu.Lock()
	c.Stop = nil
	c.mu.Unlock()
	c.changed(audit.ActionBlockingReleased, Actor{At: now, Origin: origin}, time.Time{})
}

// endTrial ends the trial without a confirmation. If node.mode is enforce,
// blocking stays stopped until it is released, even if the stop before the
// trial had a time limit: its end would apply the blocks that nobody
// confirmed. The caller holds opMu, or is New.
func (c *Control) endTrial(origin string) {
	now := c.opts.Now()
	c.mu.Lock()
	trial := c.Trial
	c.Trial, c.withdraw = nil, true
	if (c.Stop == nil || c.Stop.Until != nil) && c.configured == config.ModeEnforce {
		c.Stop = &Stop{Actor: Actor{At: now, Origin: OriginTrial, UserID: trial.UserID, UserName: trial.UserName,
			Note: trial.Note}}
	}
	c.mu.Unlock()
	c.changed(audit.ActionBlockingTrialEnded, Actor{At: now, Origin: origin, Note: trial.Note}, time.Time{})
}

// changed records a change that took effect, to be saved by write.
func (c *Control) changed(action audit.Action, a Actor, until time.Time) {
	c.mu.Lock()
	c.Last, c.unsaved = &Change{Actor: a, Action: action}, true
	c.version++
	c.mu.Unlock()
	c.report(action, a, until)
}

// current returns the state and its version.
func (c *Control) current() (saved, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saved, c.version
}

// errSwitched refuses a change that a stop or another change overtook.
var errSwitched = fmt.Errorf("%w: blocking was switched meanwhile", ErrConflict)

// begin returns the state to change and its version, and takes diskMu,
// unless the switch changed while it waited for the disk: a change asked for
// before a stop must not undo it.
func (c *Control) begin() (saved, uint64, error) {
	_, before := c.current()
	c.diskMu.Lock()
	next, version := c.current()
	if version != before {
		c.diskMu.Unlock()
		return saved{}, 0, errSwitched
	}
	return next, version, nil
}

// commit saves next, which was made from the state at version, and then
// puts it into effect; if it cannot be saved, or the state changed
// meanwhile, nothing changes. The caller holds diskMu.
func (c *Control) commit(next saved, version uint64, a Actor, until time.Time) (Status, error) {
	if err := save(c.opts.Dir, next); err != nil {
		return Status{}, fmt.Errorf("save the blocking state: %w", err)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	if c.version != version { // e.g. stopped while the disk was slow
		c.unsaved = true
		c.mu.Unlock()
		return Status{}, errSwitched
	}
	c.saved, c.unsaved = next, false
	c.version++
	c.mu.Unlock()
	c.apply()
	c.report(next.Last.Action, a, until)
	return c.Status(), nil
}

// apply hands the mode in effect to the gate.
func (c *Control) apply() {
	c.mu.Lock()
	mode, until := c.effective()
	c.withdraw = c.withdraw && mode != config.ModeEnforce
	c.mu.Unlock()
	c.opts.Apply(mode, until)
}

// settle removes the blocks if that is still to be done. The caller holds
// opMu.
func (c *Control) settle(ctx context.Context) {
	c.mu.Lock()
	withdraw := c.withdraw
	c.mu.Unlock()
	if withdraw {
		// The request may be gone before the blocks are.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), withdrawTimeout)
		err := c.opts.Withdraw(wctx)
		cancel()
		c.mu.Lock()
		first := err != nil && c.withdrawErr == nil
		c.withdraw, c.withdrawErr = err != nil, err
		c.mu.Unlock()
		if first {
			c.log.Error("removing the blocks failed; retrying", "error", err,
				"next", "sudo obied teardown-firewall removes them without the node")
		}
	}
}

// awaitDisk saves the state and writes the audit records, if there is
// something to write, and waits for it, but at most for diskWait. The
// caller holds none of the locks that write takes.
func (c *Control) awaitDisk() {
	select {
	case <-c.write():
	case <-time.After(diskWait):
		c.mu.Lock()
		slow := c.unsaved && c.saveErr == nil
		if slow {
			c.saveErr = errSlowDisk
		}
		c.mu.Unlock()
		if slow {
			c.logUnsaved(errSlowDisk)
		}
	}
}

// write lets a goroutine save the state and write the audit records until
// there is nothing left or saving fails, and returns a channel that is
// closed then.
func (c *Control) write() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writing != nil {
		return c.writing
	}
	done := make(chan struct{})
	c.writing = done
	go func() {
		defer close(done)
		var failed error
		for {
			c.mu.Lock()
			unsaved := c.unsaved && failed == nil
			var records []audit.Record
			if c.auditReady {
				records, c.queue = c.queue, nil
			}
			if !unsaved && len(records) == 0 {
				c.writing = nil
				c.mu.Unlock()
				return
			}
			c.mu.Unlock()
			if unsaved {
				failed = c.saveNow()
			}
			for _, r := range records {
				c.opts.Audit(r)
			}
		}
	}()
	return done
}

// saveNow saves the state, however long it takes.
func (c *Control) saveNow() error {
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	next, version := c.current()
	err := save(c.opts.Dir, next)
	c.mu.Lock()
	first := err != nil && c.saveErr == nil
	c.saveErr = err
	if err == nil && c.version == version {
		c.unsaved = false
	}
	c.mu.Unlock()
	if first {
		c.logUnsaved(err)
	}
	return err
}

func (c *Control) logUnsaved(err error) {
	c.log.Error("saving the blocking state failed; a restart would lose it; retrying", "error", err,
		"next", "check that the state directory is writable and the disk is not full")
}

// report logs a change that took effect and records it in the metrics and,
// by way of write, the audit log.
func (c *Control) report(action audit.Action, a Actor, until time.Time) {
	c.mu.Lock()
	state, configured := c.state(), c.configured
	c.mu.Unlock()
	attrs := []any{"action", action, "state", state, "node_mode", configured, "origin", a.Origin, "user", a.UserName, "note", a.Note}
	if !until.IsZero() {
		attrs = append(attrs, "until", until.UTC())
	}
	c.log.Warn("blocking switched", attrs...)
	setMetrics(state, &Change{Actor: a, Action: action})
	r := audit.Blocking(action, audit.Origin{Via: a.Origin, UserID: a.UserID, UserName: a.UserName}, a.Note, until,
		state == StateStopped)
	c.mu.Lock()
	c.queue = append(c.queue, r)
	c.mu.Unlock()
}

// actor returns who asks for a change through ctx.
func (c *Control) actor(ctx context.Context, note string) Actor {
	o := audit.OriginOf(ctx)
	return Actor{At: c.opts.Now(), Origin: o.Via, UserID: o.UserID, UserName: o.UserName, Note: note}
}
