package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
)

const (
	// stopTimeout is how long stop-blocking waits for the node before it
	// removes the blocks without it.
	stopTimeout = blocking.StopTimeout
	// fileTimeout is how long it then waits for the disk to take the stop
	// file, before and again after it removes the blocks.
	fileTimeout = 500 * time.Millisecond
	// directTimeout bounds removing the table without the node.
	directTimeout = 2 * time.Second
)

// runningAsRoot reports whether the program may change the firewall and
// the state directory by itself; tests replace it.
var runningAsRoot = func() bool { return os.Geteuid() == 0 }

// writeStopFile creates the stop file; tests replace it.
var writeStopFile = blocking.WriteStopFile

// configFile is the configuration stop-blocking takes the state directory
// from; tests replace it.
var configFile = config.DefaultPath

// parseLimit parses the time limit s of the flag --for.
func parseLimit(s string) (time.Duration, error) {
	d, err := config.ParseDuration(s)
	if err != nil || d.Std() < time.Second {
		return 0, fmt.Errorf("invalid --for %q: want a duration such as 10m, 2h or 1d", s)
	}
	return d.Std().Round(time.Second), nil
}

// runStopBlocking stops blocking through the node or, if the node does not
// answer, without it: it leaves the stop file for the node and removes the
// table inet obie itself.
func runStopBlocking(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl stop-blocking"
	flags := newFlagSet(program)
	limit := flags.String("for", "", "block again after this `duration`, e.g. 30m, 2h or 1d (default: only after release-blocking)")
	note := flags.String("note", "", "why you stop blocking, shown in the status, the console and the audit log (default: no note)")
	stateDir := flags.String("state-dir", "", "state `directory` for the stop file, if the node does not answer "+
		"(default: node.state_dir of "+config.DefaultPath+", or "+config.Default().Node.StateDir+")")
	asJSON := flags.Bool("json", false, "print the result as JSON, for scripts")
	if code, done := parseNoArgs(flags, args, stdout, stderr); done {
		return code
	}
	req := admin.BlockingRequest{Note: *note}
	if *limit != "" {
		d, err := parseLimit(*limit)
		if err != nil {
			usageProblem(program, err.Error()).write(stderr, program)
			return ExitUsage
		}
		req.ForSeconds = int64(d / time.Second)
	}
	asked, cancel := context.WithTimeout(ctx, stopTimeout)
	status, err := client.ChangeBlocking(asked, admin.BlockingStopPath, req)
	cancel()
	var apiErr *admin.APIError
	switch {
	case err == nil:
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound:
		stopUnknownProblem().write(stderr, program)
		return ExitFailure
	case apiErr != nil, errors.Is(err, fs.ErrPermission), ctx.Err() != nil:
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	default:
		if status, err = stopWithoutNode(req, *stateDir, stderr, program); err != nil {
			stopFailedProblem(err).write(stderr, program)
			return ExitFailure
		}
	}
	if status.WithdrawError != "" && runningAsRoot() {
		if _, err := removeTable(); err == nil {
			status.WithdrawError = ""
		}
	}
	code := writeBlockingResult(stdout, stderr, program, status, *asJSON, func(w io.Writer) error {
		node := " The node goes on receiving and deciding."
		if status.Stop.File {
			node = ""
		}
		_, err := fmt.Fprintf(w, "Blocking is stopped %s.%s\nTo block again: %s release-blocking\n", stopEnd(status.Stop), node,
			ctlCommandLine(client.Socket()))
		return err
	})
	if code == ExitOK && status.WithdrawError != "" {
		stopIncompleteProblem(status.WithdrawError).write(stderr, program)
		return ExitFailure
	}
	return code
}

// stopWithoutNode stops blocking for a node that does not answer. The stop
// file comes first, so that a node that is only slow does not put the
// table back, but a disk that does not answer does not hold up the rest.
func stopWithoutNode(req admin.BlockingRequest, dir string, stderr io.Writer, program string) (*blocking.Status, error) {
	if !runningAsRoot() {
		return nil, fmt.Errorf("the node does not answer, and removing the blocks without it needs root: %w", fs.ErrPermission)
	}
	now := time.Now()
	stop := &blocking.Stop{Actor: blocking.Actor{At: now, Origin: blocking.OriginStopFile, Note: req.Note}, File: true}
	var until time.Time
	if req.ForSeconds > 0 {
		until = now.Add(time.Duration(req.ForSeconds) * time.Second)
		stop.Until = &until
	}
	type written struct {
		path string
		err  error
	}
	file := make(chan written, 1)
	go func() {
		if dir == "" {
			dir = stateDirOf(configFile)
		}
		path, err := writeStopFile(dir, until, req.Note)
		file <- written{path, err}
	}()
	// The value goes back into the channel, for after the removal.
	select {
	case w := <-file:
		file <- w
	case <-time.After(fileTimeout):
	}
	removed, err := removeTable()
	if err != nil {
		return nil, err
	}
	stopFile := written{err: errors.New("the disk does not answer")}
	select {
	case stopFile = <-file:
	case <-time.After(fileTimeout):
	}
	if stopFile.err != nil {
		return nil, fmt.Errorf("nothing is blocked now, but the node blocks again once it runs: write the stop file: %w", stopFile.err)
	}
	table := "removed the table inet " + nft.Table + " without it"
	if !removed {
		table = "found no table inet " + nft.Table + " to remove"
	}
	_, _ = fmt.Fprintf(stderr, "%s: the node does not answer; %s and wrote %s, "+
		"which keeps the node from blocking when it runs\n", program, table, stopFile.path)
	return &blocking.Status{State: blocking.StateStopped, Stop: stop}, nil
}

// removeTable removes the table inet obie and reports whether there was one.
func removeTable() (removed bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), directTimeout)
	defer cancel()
	if removed, err = teardownFirewall(ctx); err != nil {
		return false, fmt.Errorf("remove the table inet %s: %w", nft.Table, err)
	}
	return removed, nil
}

// stateDirOf returns node.state_dir of the configuration file at path,
// even if the file is invalid otherwise, or the default.
func stateDirOf(path string) string {
	var cfg struct {
		Node struct {
			StateDir string `yaml:"state_dir"`
		} `yaml:"node"`
	}
	data, err := os.ReadFile(path) // #nosec G304 -- the configuration file.
	// What was decoded before an error counts; a wrong type is no reason
	// to look elsewhere.
	if err == nil {
		_ = yaml.Unmarshal(data, &cfg)
	}
	if cfg.Node.StateDir == "" {
		return config.Default().Node.StateDir
	}
	return cfg.Node.StateDir
}

// stopFailedProblem explains why blocking could not be stopped without the
// node.
func stopFailedProblem(err error) problem {
	return problem{id: "stop-failed", what: "blocking is not stopped for certain: " + err.Error(),
		why: "the node does not answer, so obiectl removes the blocks and leaves the stop file itself, which needs root",
		next: []string{"run it as root: sudo obiectl stop-blocking",
			"by hand: sudo nft delete table inet " + nft.Table + ", then create the file " + blocking.StopFileName +
				" in the node's state directory: sudo touch " + config.Default().Node.StateDir + "/" + blocking.StopFileName}}
}

// stopUnknownProblem explains that the running node is older than the
// emergency stop: it would put its blocks back if only the table were
// removed.
func stopUnknownProblem() problem {
	return problem{id: "stop-unknown", what: "blocking is not stopped: the running node is older than obiectl and has no emergency stop",
		why: "OBIE was updated, but the node was not restarted since",
		next: []string{"start the installed version with blocking stopped: sudo touch " + config.Default().Node.StateDir + "/" +
			blocking.StopFileName + " && sudo systemctl restart obied",
			"or, if it is still the old version, stop the node and remove its blocks: sudo systemctl stop obied && sudo obied teardown-firewall"}}
}

// stopIncompleteProblem explains that the node stopped, but could not
// remove its blocks.
func stopIncompleteProblem(reason string) problem {
	return problem{id: "stop-incomplete", what: "blocks may still be in the firewall: " + reason,
		why:  "the node stopped blocking and keeps trying to remove its blocks, but its access to the firewall fails",
		next: []string{"remove them without the node: sudo obied teardown-firewall"}}
}

func runReleaseBlocking(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl release-blocking"
	return runBlockingChange(ctx, client, program, admin.BlockingReleasePath, args, stdout, stderr,
		"why you let the node block again (default: no note)", func(w io.Writer, s *blocking.Status) error {
			var err error
			switch {
			case s.State == blocking.StateTrial:
				_, err = fmt.Fprintf(w, "Blocking is not stopped: it is on trial until %s.\n", formatTime(s.Trial.Until))
			case s.ConfiguredMode == config.ModeEnforce:
				_, err = fmt.Fprintln(w, "Blocking is released: the node applies the blocks valid now.")
			default:
				_, err = fmt.Fprintf(w, "Blocking is released, but node.mode is %s: the node blocks nothing.\n", s.ConfiguredMode)
			}
			return err
		})
}

func runConfirmBlocking(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl confirm-blocking"
	return runBlockingChange(ctx, client, program, admin.BlockingConfirmPath, args, stdout, stderr,
		"what you checked (default: no note)", func(w io.Writer, _ *blocking.Status) error {
			_, err := fmt.Fprintln(w, "The trial is confirmed: the node goes on blocking.")
			return err
		})
}

// runBlockingChange posts a change of the blocking switch that takes only
// a note, and prints its result with text.
func runBlockingChange(ctx context.Context, client *admin.Client, program, path string, args []string, stdout, stderr io.Writer,
	noteUsage string, text func(io.Writer, *blocking.Status) error) int {
	flags := newFlagSet(program)
	note := flags.String("note", "", noteUsage)
	asJSON := flags.Bool("json", false, "print the result as JSON, for scripts")
	if code, done := parseNoArgs(flags, args, stdout, stderr); done {
		return code
	}
	status, err := client.ChangeBlocking(ctx, path, admin.BlockingRequest{Note: *note})
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	return writeBlockingResult(stdout, stderr, program, status, *asJSON, func(w io.Writer) error { return text(w, status) })
}

func runTryBlocking(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl try-blocking"
	flags := newFlagSet(program)
	limit := flags.String("for", "", "block for this `duration`, between 10s and 7d, e.g. 10m (required)")
	note := flags.String("note", "", "what you try, shown in the status, the console and the audit log (default: no note)")
	asJSON := flags.Bool("json", false, "print the result as JSON, for scripts")
	if code, done := parseNoArgs(flags, args, stdout, stderr); done {
		return code
	}
	if *limit == "" {
		usageProblem(program, "--for is missing: say how long to block unless you confirm it, e.g. --for 10m").write(stderr, program)
		return ExitUsage
	}
	d, err := parseLimit(*limit)
	if err != nil {
		usageProblem(program, err.Error()).write(stderr, program)
		return ExitUsage
	}
	status, err := client.ChangeBlocking(ctx, admin.BlockingTrialPath, admin.BlockingRequest{ForSeconds: int64(d / time.Second), Note: *note})
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	ctl := ctlCommandLine(client.Socket())
	return writeBlockingResult(stdout, stderr, program, status, *asJSON, func(w io.Writer) error {
		next := "Check from another terminal that you still reach this server, then keep blocking: " + ctl + " confirm-blocking"
		if status.ConfiguredMode != config.ModeEnforce {
			next = "Check from another terminal that you still reach this server. To keep blocking, set node.mode: enforce,\n" +
				"reload (sudo systemctl reload obied) and confirm: " + ctl + " confirm-blocking"
		}
		_, err := fmt.Fprintf(w, "Blocking on trial until %s; without a confirmation the node then removes its blocks.\n%s\nTo stop at once: %s stop-blocking\n",
			formatTime(status.Trial.Until), next, ctl)
		return err
	})
}

// writeBlockingResult prints the state after a change, as JSON or as text
// writes it.
func writeBlockingResult(stdout, stderr io.Writer, program string, s *blocking.Status, asJSON bool, text func(io.Writer) error) int {
	var err error
	if asJSON {
		err = writeJSON(stdout, s)
	} else {
		err = text(stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing result: %v\n", err)
		return ExitIOError
	}
	if s.SaveError != "" {
		problem{id: "blocking-not-saved", what: "warning: a restart of the node would lose this: " + s.SaveError,
			why:  "the node keeps the state of blocking in its state directory, which it cannot write; it keeps trying",
			next: []string{"check the state directory and the free space: sudo obied self-check"}}.write(stderr, program)
	}
	return ExitOK
}

// stopEnd says when s ends.
func stopEnd(s *blocking.Stop) string {
	switch {
	case s == nil:
		return ""
	case s.Until != nil:
		return "until " + formatTime(*s.Until)
	default:
		return "until you release it"
	}
}

// blockingLines are the lines of the node status about the blocking
// switch, as pairs of a label and a text; none if it was never used.
func blockingLines(s *blocking.Status, ctl string) [][2]string {
	if s == nil {
		return nil
	}
	var lines [][2]string
	switch s.State {
	case blocking.StateStopped:
		lines = append(lines, [2]string{"Blocking:", "STOPPED " + stopEnd(s.Stop) + " " + by(s.Stop.Actor)},
			[2]string{"", "to block again: " + ctl + " release-blocking"})
	case blocking.StateTrial:
		lines = append(lines, [2]string{"Blocking:", "ON TRIAL until " + formatTime(s.Trial.Until) + " " + by(s.Trial.Actor)},
			[2]string{"", "to keep blocking: " + ctl + " confirm-blocking"})
	}
	if s.WithdrawError != "" {
		lines = append(lines, [2]string{"", "blocks may still be in the firewall: " + s.WithdrawError})
	}
	if s.SaveError != "" {
		lines = append(lines, [2]string{"", "a restart would lose this state: " + s.SaveError})
	}
	if l := s.Last; l != nil && (s.State == blocking.StateNormal || s.Stop != nil && l.Action != "blocking-stopped" && s.State == blocking.StateStopped) {
		lines = append(lines, [2]string{"Last change:", string(l.Action) + " " + by(l.Actor)})
	}
	return lines
}

// by says when, how and why a changed the switch.
func by(a blocking.Actor) string {
	text := "(" + formatTime(a.At) + ", " + a.Origin
	if a.UserName != "" {
		text += ", " + a.UserName
	}
	text += ")"
	if a.Note != "" {
		text += ": " + a.Note
	}
	return text
}
