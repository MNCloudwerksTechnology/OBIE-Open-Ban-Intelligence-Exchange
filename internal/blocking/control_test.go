package blocking

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

var t0 = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// node is what a Control acts on: the mode it set, whether blocks are in
// the firewall, and the audit records.
type node struct {
	t   *testing.T
	dir string
	now time.Time

	mode       config.Mode
	until      time.Time
	blocks     bool
	failure    error // of Withdraw
	withdrawn  int
	records    []audit.Record
	configured config.Mode
}

func newNode(t *testing.T, configured config.Mode) *node {
	t.Helper()
	return &node{t: t, dir: t.TempDir(), now: t0, configured: configured, blocks: configured == config.ModeEnforce}
}

// start returns the Control of a fresh start of the node.
func (n *node) start() *Control {
	c := New(Options{Dir: n.dir, Configured: n.configured, Now: func() time.Time { return n.now },
		Apply: func(mode config.Mode, until time.Time) {
			n.mode, n.until, n.blocks = mode, until, n.blocks || mode == config.ModeEnforce
		},
		Withdraw: func(context.Context) error {
			n.withdrawn++
			if n.failure == nil {
				n.blocks = false
			}
			return n.failure
		},
		Audit: func(r audit.Record) { n.records = append(n.records, r) },
	}, slog.New(slog.DiscardHandler))
	n.mode = c.Mode()
	c.AuditReady()
	return c
}

// after lets d pass and runs the check that follows.
func (n *node) after(c *Control, d time.Duration) {
	n.now = n.now.Add(d)
	c.check(context.Background())
}

func (n *node) writeStopFile(content string) {
	n.t.Helper()
	if err := os.WriteFile(filepath.Join(n.dir, StopFileName), []byte(content), 0o600); err != nil {
		n.t.Fatal(err)
	}
}

func (n *node) hasStopFile() bool {
	_, err := os.Lstat(filepath.Join(n.dir, StopFileName))
	return err == nil
}

// expect checks the state, the mode in effect and whether blocks are in
// the firewall.
func (n *node) expect(c *Control, state State, mode config.Mode, blocks bool) {
	n.t.Helper()
	if got := c.Status().State; got != state || n.mode != mode || c.Mode() != mode || n.blocks != blocks {
		n.t.Fatalf("state %s, mode %s (%s), blocks %v; want %s, %s, %v", got, n.mode, c.Mode(), n.blocks, state, mode, blocks)
	}
	if got := testutil.ToFloat64(stateGauge.WithLabelValues(string(state))); got != 1 {
		n.t.Errorf("obie_blocking_state{state=%q} = %v, want 1", state, got)
	}
}

// actions are the audit actions and origins so far, as "action origin".
func (n *node) actions() []string {
	out := make([]string, len(n.records))
	for i, r := range n.records {
		out[i] = string(r.Action) + " " + r.Origin.Via
	}
	return out
}

func (n *node) expectActions(want ...string) {
	n.t.Helper()
	if got := n.actions(); !slices.Equal(got, want) {
		n.t.Errorf("audit records = %q, want %q", got, want)
	}
}

func alice() context.Context {
	return audit.WithOrigin(context.Background(), audit.Origin{Via: audit.OriginAdminAPI, UserID: "1000", UserName: "alice"})
}

func must(t *testing.T) func(Status, error) Status {
	t.Helper()
	return func(s Status, err error) Status {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

// TestStopSurvivesRestartUntilReleased: a stop removes the blocks at once,
// stays through restarts and a reload, and its release blocks again.
func TestStopSurvivesRestartUntilReleased(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	c := n.start()
	n.expect(c, StateNormal, config.ModeEnforce, true)
	s := must(t)(c.StopBlocking(alice(), 0, "customer locked out"))
	n.expect(c, StateStopped, config.ModeObserve, false)
	if s.Stop.Note != "customer locked out" || s.Stop.UserName != "alice" || s.Stop.Origin != audit.OriginAdminAPI ||
		!s.Stop.At.Equal(t0) || s.Stop.Until != nil || s.WithdrawError != "" || s.SaveError != "" {
		t.Errorf("status = %+v, stop %+v", s, s.Stop)
	}

	n.blocks = true // e.g. left by a crash
	c = n.start()
	n.after(c, 0)
	n.expect(c, StateStopped, config.ModeObserve, false)
	c.SetConfigured(config.ModeObserve)
	c.SetConfigured(config.ModeEnforce)
	n.after(c, 365*24*time.Hour)
	n.expect(c, StateStopped, config.ModeObserve, false)

	s = must(t)(c.Release(alice(), "fixed"))
	n.expect(c, StateNormal, config.ModeEnforce, true)
	if s.Last.Action != audit.ActionBlockingReleased || s.Last.Note != "fixed" || s.Stop != nil {
		t.Errorf("status = %+v", s)
	}
	must(t)(c.Release(alice(), "again")) // changes nothing
	c = n.start()
	n.expect(c, StateNormal, config.ModeEnforce, true)
	n.expectActions("blocking-stopped admin-api", "blocking-released admin-api")
}

// TestStopWithTimeLimit: a stop with a time limit ends on its own, also if
// the node restarted in between or was off at that moment.
func TestStopWithTimeLimit(t *testing.T) {
	for name, restart := range map[string]bool{"running": false, "restarted": true} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, config.ModeEnforce)
			c := n.start()
			must(t)(c.StopBlocking(alice(), time.Hour, ""))
			n.after(c, 59*time.Minute)
			n.expect(c, StateStopped, config.ModeObserve, false)
			if restart {
				n.now = n.now.Add(time.Minute)
				c = n.start()
				n.after(c, 0)
				if c.Mode() != config.ModeEnforce {
					t.Error("still stopped after the time limit")
				}
			} else {
				n.after(c, time.Minute)
				n.expect(c, StateNormal, config.ModeEnforce, true)
			}
			n.expectActions("blocking-stopped admin-api", "blocking-released time-limit")
		})
	}
}

// TestStopFile: creating the stop file stops blocking and removing it, or
// its time limit, releases it.
func TestStopFile(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	c := n.start()
	n.writeStopFile("")
	n.after(c, time.Second)
	n.expect(c, StateStopped, config.ModeObserve, false)
	c = n.start()
	n.expect(c, StateStopped, config.ModeObserve, false)
	n.writeStopFile("note: ticket 4711\nuntil: 2026-12-24T13:00:00Z\n")
	n.after(c, time.Second)
	if s := c.Status().Stop; s.Note != "ticket 4711" || s.Until == nil || !s.Until.Equal(t0.Add(time.Hour)) {
		t.Errorf("stop = %+v", s)
	}
	if err := os.Remove(filepath.Join(n.dir, StopFileName)); err != nil {
		t.Fatal(err)
	}
	n.after(c, time.Second)
	n.expect(c, StateNormal, config.ModeEnforce, true)

	n.writeStopFile("until: 2026-12-24T13:00:00Z\n")
	n.after(c, time.Second)
	n.expect(c, StateStopped, config.ModeObserve, false)
	n.after(c, time.Hour)
	n.expect(c, StateNormal, config.ModeEnforce, true)
	n.after(c, time.Second)
	n.expect(c, StateNormal, config.ModeEnforce, true)
	n.expectActions("blocking-stopped stop-file", "blocking-released stop-file", "blocking-stopped stop-file", "blocking-released time-limit")

	// The command releases a stop of the file too, for good.
	n.writeStopFile("until: tomorrow\n") // not a time: no limit
	n.after(c, time.Second)
	n.expect(c, StateStopped, config.ModeObserve, false)
	must(t)(c.Release(alice(), ""))
	n.after(c, time.Second)
	n.expect(c, StateNormal, config.ModeEnforce, true)
	if n.hasStopFile() {
		t.Error("the stop file is still there")
	}
}

// TestStopFileBesideStop: a stop file that exists keeps blocking stopped
// after the time limit of a stop by command.
func TestStopFileBesideStop(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	c := n.start()
	must(t)(c.StopBlocking(alice(), time.Minute, ""))
	n.writeStopFile("")
	n.after(c, time.Second)
	if c.Status().Stop.Origin != audit.OriginAdminAPI {
		t.Errorf("stop = %+v", c.Status().Stop)
	}
	n.after(c, time.Minute)
	n.expect(c, StateStopped, config.ModeObserve, false)
	n.expectActions("blocking-stopped admin-api", "blocking-stopped stop-file") // never released in between
}

// TestStopFileUnknown: a state directory that cannot be read is no reason
// to block again.
func TestStopFileUnknown(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, present := readStopFile(file, t0); !present { // ENOTDIR
		t.Error("an unknown stop file counts as absent")
	}
}

// TestTrialAfterStopWithTimeLimit: the time limit of a stop from before an
// unconfirmed trial does not let a node in enforce mode block again.
func TestTrialAfterStopWithTimeLimit(t *testing.T) {
	for name, configured := range map[string]config.Mode{"enforcing": config.ModeEnforce, "observing": config.ModeObserve} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, configured)
			c := n.start()
			must(t)(c.StopBlocking(alice(), time.Hour, ""))
			must(t)(c.StartTrial(alice(), 10*time.Minute, "again"))
			n.after(c, 10*time.Minute)
			n.expect(c, StateStopped, config.ModeObserve, false)
			n.after(c, 2*time.Hour)
			state := StateStopped
			if configured == config.ModeObserve {
				state = StateNormal
			}
			n.expect(c, state, config.ModeObserve, false)
		})
	}
}

// TestWrittenStopFile: the file obiectl writes for a node that does not
// answer has the effect of the command.
func TestWrittenStopFile(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	path, err := WriteStopFile(n.dir, t0.Add(time.Hour), "node hangs\nuntil: 2000-01-01T00:00:00Z")
	if err != nil || path != filepath.Join(n.dir, "stop-blocking") {
		t.Fatal(path, err)
	}
	s := n.start().Status()
	if s.State != StateStopped || s.Stop.Note != "node hangs until: 2000-01-01T00:00:00Z" || !s.Stop.Until.Equal(t0.Add(time.Hour)) {
		t.Errorf("status = %+v, stop %+v", s, s.Stop)
	}
	if _, err := WriteStopFile(n.dir, time.Time{}, strings.Repeat("x", MaxNoteLength+1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("long note: %v", err)
	}
}

// TestTrial: a trial blocks until its end, whatever node.mode is; then the
// node observes, and stays stopped if node.mode would let it block.
func TestTrial(t *testing.T) {
	tests := []struct {
		name       string
		configured config.Mode
		restart    bool // instead of the time limit
		state      State
		last       string
	}{
		{"observing", config.ModeObserve, false, StateNormal, "time-limit"},
		{"enforcing", config.ModeEnforce, false, StateStopped, "time-limit"},
		{"observing, restarted", config.ModeObserve, true, StateNormal, "restart"},
		{"enforcing, restarted", config.ModeEnforce, true, StateStopped, "restart"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(t, tt.configured)
			c := n.start()
			s := must(t)(c.StartTrial(alice(), 10*time.Minute, "first time"))
			n.expect(c, StateTrial, config.ModeEnforce, true)
			if !n.until.Equal(t0.Add(10*time.Minute)) || !s.Trial.Until.Equal(n.until) || s.Trial.Note != "first time" {
				t.Errorf("until %s, trial %+v", n.until, s.Trial)
			}
			n.after(c, 10*time.Minute-time.Second)
			n.expect(c, StateTrial, config.ModeEnforce, true)
			if tt.restart {
				c = n.start()
			}
			n.after(c, time.Second)
			n.expect(c, tt.state, config.ModeObserve, false)
			n.expectActions("blocking-trial-started admin-api", "blocking-trial-ended "+tt.last)
			if l := c.Status().Last; l.Action != audit.ActionBlockingTrialEnded || l.Note != "first time" {
				t.Errorf("last change = %+v", l)
			}
			c = n.start()
			n.expect(c, tt.state, config.ModeObserve, false)
		})
	}
}

// TestConfirmTrial: only node.mode enforce keeps the node blocking after a
// confirmed trial; the confirmation clears an earlier stop.
func TestConfirmTrial(t *testing.T) {
	n := newNode(t, config.ModeObserve)
	c := n.start()
	if _, err := c.Confirm(alice(), ""); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no trial") {
		t.Errorf("confirm without a trial: %v", err)
	}
	must(t)(c.StopBlocking(alice(), 0, ""))
	must(t)(c.StartTrial(alice(), time.Hour, ""))
	if _, err := c.Confirm(alice(), ""); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "node.mode is still observe") {
		t.Errorf("confirm in observe mode: %v", err)
	}
	c.SetConfigured(config.ModeEnforce)
	n.expect(c, StateTrial, config.ModeEnforce, true)
	must(t)(c.Confirm(alice(), "works"))
	n.after(c, 2*time.Hour)
	n.expect(c, StateNormal, config.ModeEnforce, true)
	if !n.until.IsZero() {
		t.Errorf("the blocks still end at %s", n.until)
	}
	n.expectActions("blocking-stopped admin-api", "blocking-trial-started admin-api", "blocking-trial-confirmed admin-api")
}

// TestTrialEndsEarly: a stop, the stop file and a reload to observe mode
// end a trial; a stop from before the trial is in effect again after it.
func TestTrialEndsEarly(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	c := n.start()
	must(t)(c.StartTrial(alice(), time.Hour, ""))
	must(t)(c.StopBlocking(alice(), 0, ""))
	n.expect(c, StateStopped, config.ModeObserve, false)

	must(t)(c.StartTrial(alice(), time.Hour, ""))
	n.writeStopFile("")
	n.after(c, time.Second)
	n.expect(c, StateStopped, config.ModeObserve, false)

	must(t)(c.StartTrial(alice(), time.Minute, ""))
	if n.hasStopFile() {
		t.Error("the stop file is still there")
	}
	n.after(c, time.Second)
	n.expect(c, StateTrial, config.ModeEnforce, true)
	n.after(c, time.Minute)
	n.after(c, time.Second)
	n.expect(c, StateStopped, config.ModeObserve, false)

	must(t)(c.Release(alice(), ""))
	must(t)(c.StartTrial(alice(), time.Hour, ""))
	c.SetConfigured(config.ModeObserve)
	n.after(c, 0)
	n.expect(c, StateNormal, config.ModeObserve, false)
	if l := c.Status().Last; l.Origin != OriginReload {
		t.Errorf("last change = %+v", l)
	}
}

// TestTrialAndTheClock: setting the clock back or forward never extends a
// trial.
func TestTrialAndTheClock(t *testing.T) {
	start := time.Now()
	until := start.Add(time.Minute)
	for name, now := range map[string]time.Time{
		"by the time elapsed, the clock set back": start.Add(time.Minute),
		"by the clock set forward":                start.Round(0).Add(time.Minute),
	} {
		if !over(until, now) {
			t.Errorf("not over %s", name)
		}
	}
	if over(until, start.Add(59*time.Second)) {
		t.Error("over too early")
	}
}

// TestUnreadableState: a state that cannot be read stops blocking, until
// it is released.
func TestUnreadableState(t *testing.T) {
	for name, write := range map[string]func(path string) error{
		"damaged":   func(path string) error { return os.WriteFile(path, []byte(`{"stop":`), 0o600) },
		"no file":   func(path string) error { return os.Mkdir(path, 0o700) },
		"too large": func(path string) error { return os.WriteFile(path, make([]byte, maxStateFile+1), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, config.ModeEnforce)
			if err := write(filepath.Join(n.dir, FileName)); err != nil {
				t.Fatal(err)
			}
			c := n.start()
			n.after(c, 0)
			n.expect(c, StateStopped, config.ModeObserve, false)
			n.expectActions("blocking-stopped state-file")
			if name == "no file" { // a directory cannot be replaced
				return
			}
			must(t)(c.Release(alice(), ""))
			n.expect(n.start(), StateNormal, config.ModeEnforce, true)
		})
	}
}

// TestFailures: a stop takes effect even if it cannot be saved, and what
// failed is tried again; the other changes need the disk first.
func TestFailures(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	c := n.start()
	n.failure = errors.New("netlink: busy")
	dir := n.dir + ".away"
	if err := os.Rename(n.dir, dir); err != nil {
		t.Fatal(err)
	}
	s := must(t)(c.StopBlocking(alice(), 0, ""))
	n.expect(c, StateStopped, config.ModeObserve, true)
	if s.WithdrawError != "netlink: busy" || s.SaveError == "" {
		t.Errorf("status = %+v", s)
	}
	if _, err := c.Release(alice(), ""); err == nil {
		t.Error("released without saving it")
	}
	if _, err := c.StartTrial(alice(), time.Hour, ""); err == nil {
		t.Error("trial started without saving it")
	}
	n.expect(c, StateStopped, config.ModeObserve, true)
	n.failure = nil
	if err := os.Rename(dir, n.dir); err != nil {
		t.Fatal(err)
	}
	n.after(c, time.Second)
	n.expect(c, StateStopped, config.ModeObserve, false)
	if s := c.Status(); s.WithdrawError != "" || s.SaveError != "" {
		t.Errorf("status = %+v", s)
	}
	withdrawn := n.withdrawn
	n.after(c, time.Second)
	if n.withdrawn != withdrawn {
		t.Error("the blocks are removed again and again")
	}
	n.expect(n.start(), StateStopped, config.ModeObserve, false)
}

// TestStopWithStuckDisk: a stop, the end of a trial and a stop that comes
// while another change waits for the disk remove the blocks without the disk,
// and are saved once it answers (WP-4192).
func TestStopWithStuckDisk(t *testing.T) {
	stop := func(n *node, c *Control) { must(n.t)(c.StopBlocking(alice(), 0, "locked out")) }
	for name, tt := range map[string]struct {
		before func(c *Control)
		stop   func(n *node, c *Control)
		during bool // another change waits for the disk
		action string
	}{
		"stop":                 {stop: stop, action: "blocking-stopped admin-api"},
		"stop during a change": {stop: stop, during: true, action: "blocking-stopped admin-api"},
		"end of a trial": {before: func(c *Control) { must(t)(c.StartTrial(alice(), time.Minute, "")) },
			stop: func(n *node, c *Control) { n.after(c, time.Minute) }, action: "blocking-trial-ended time-limit"},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, config.ModeEnforce)
			c := n.start()
			if tt.before != nil {
				tt.before(c)
			}
			c.diskMu.Lock() // like a write that does not return
			trial := make(chan error, 1)
			if tt.during {
				go func() {
					_, err := c.StartTrial(alice(), time.Hour, "")
					trial <- err
				}()
				time.Sleep(50 * time.Millisecond) // it waits for the disk
			}
			begin := time.Now()
			tt.stop(n, c)
			if d := time.Since(begin); d > 3*time.Second {
				t.Errorf("the stop took %s", d)
			}
			n.expect(c, StateStopped, config.ModeObserve, false)
			if s := c.Status(); s.SaveError != errSlowDisk.Error() || s.WithdrawError != "" {
				t.Errorf("status = %+v", s)
			}
			c.diskMu.Unlock()
			if tt.during {
				if err := <-trial; !errors.Is(err, ErrConflict) {
					t.Errorf("the trial asked for before the stop = %v", err)
				}
			}
			n.after(c, time.Second)
			n.expect(c, StateStopped, config.ModeObserve, false)
			if s := c.Status(); s.SaveError != "" {
				t.Errorf("still unsaved: %+v", s)
			}
			if a := n.actions(); a[len(a)-1] != tt.action {
				t.Errorf("audit records = %q, want %q last", a, tt.action)
			}
			n.expect(n.start(), StateStopped, config.ModeObserve, false)
		})
	}
}

// TestStopWithStuckAuditLog: nor does a stop wait for the audit log.
func TestStopWithStuckAuditLog(t *testing.T) {
	blocks, release, written := true, make(chan struct{}), make(chan struct{})
	c := New(Options{Dir: t.TempDir(), Configured: config.ModeEnforce, Apply: func(config.Mode, time.Time) {},
		Withdraw: func(context.Context) error { blocks = false; return nil },
		Audit:    func(audit.Record) { <-release; close(written) }}, slog.New(slog.DiscardHandler))
	c.AuditReady()
	begin := time.Now()
	s := must(t)(c.StopBlocking(alice(), 0, ""))
	if d := time.Since(begin); blocks || d > 3*time.Second || s.State != StateStopped || s.SaveError != "" {
		t.Errorf("after %s: blocks %v, status %+v", d, blocks, s)
	}
	close(release)
	<-written
}

// TestChangePreparedBeforeAStop: a change that was prepared while the disk
// was slow does not undo a stop that came in between.
func TestChangePreparedBeforeAStop(t *testing.T) {
	n := newNode(t, config.ModeObserve)
	c := n.start()
	next, version := c.current()
	next.Trial = &Trial{Until: t0.Add(time.Hour)}
	must(t)(c.StopBlocking(alice(), 0, ""))
	c.diskMu.Lock()
	_, err := c.commit(next, version, Actor{}, next.Trial.Until)
	c.diskMu.Unlock()
	if !errors.Is(err, ErrConflict) {
		t.Errorf("commit = %v", err)
	}
	n.after(c, 0)
	n.expect(c, StateStopped, config.ModeObserve, false)
	n.expect(n.start(), StateStopped, config.ModeObserve, false)
}

// TestInvalidRequests: limits and notes are checked before anything
// changes.
func TestInvalidRequests(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	c := n.start()
	long := strings.Repeat("x", MaxNoteLength+1)
	for name, call := range map[string]func() (Status, error){
		"negative stop":    func() (Status, error) { return c.StopBlocking(alice(), -time.Second, "") },
		"stop, long note":  func() (Status, error) { return c.StopBlocking(alice(), 0, long) },
		"no trial limit":   func() (Status, error) { return c.StartTrial(alice(), 0, "") },
		"short trial":      func() (Status, error) { return c.StartTrial(alice(), MinTrial-1, "") },
		"long trial":       func() (Status, error) { return c.StartTrial(alice(), MaxTrial+1, "") },
		"trial, long note": func() (Status, error) { return c.StartTrial(alice(), time.Hour, long) },
		"release, note":    func() (Status, error) { return c.Release(alice(), "\xff") },
		"confirm, note":    func() (Status, error) { return c.Confirm(alice(), long) },
	} {
		if _, err := call(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	n.expect(c, StateNormal, config.ModeEnforce, true)
	n.expectActions()
}

// TestStartWatches: a started Control follows the stop file on its own,
// and holds the audit records back until the log is open.
func TestStartWatches(t *testing.T) {
	n := newNode(t, config.ModeEnforce)
	var records []audit.Record
	withdrawn := make(chan struct{}, 10)
	c := New(Options{Dir: n.dir, Configured: config.ModeEnforce, Apply: func(config.Mode, time.Time) {},
		Withdraw: func(context.Context) error { withdrawn <- struct{}{}; return nil },
		Audit:    func(r audit.Record) { records = append(records, r) }}, slog.New(slog.DiscardHandler))
	c.Start()
	n.writeStopFile("")
	select {
	case <-withdrawn:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop file has no effect within 5 s")
	}
	c.Close()
	if len(records) != 0 {
		t.Errorf("%d records before the audit log was open", len(records))
	}
	c.AuditReady()
	if len(records) != 1 {
		t.Errorf("%d records, want the stop", len(records))
	}
}
