package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// requestTimeout bounds every admin API call of obiectl unless --timeout
// says otherwise.
const requestTimeout = 10 * time.Second

// RunCtl runs obiectl with args and returns the process exit code.
func RunCtl(args []string, stdout, stderr io.Writer) int {
	const program = ctlName
	fs := newFlagSet(program)
	socket := fs.String("socket", config.Default().Admin.Socket, "path of the node's admin `socket`, admin.socket in its configuration")
	timeout := fs.Duration("timeout", requestTimeout, "give up on the node after this `duration`, e.g. 5s")
	if code, done := parse(fs, args, stdout, stderr); done {
		return code
	}
	if *timeout <= 0 {
		usageProblem(program, fmt.Sprintf("--timeout must be positive, e.g. 5s, got %s", *timeout)).write(stderr, program)
		return ExitUsage
	}
	t := ctlTool()
	if fs.NArg() == 0 {
		t.overview(stderr)
		return ExitUsage
	}
	name := fs.Arg(0)
	if name == "help" {
		return t.runHelp(fs.Args()[1:], stdout, stderr)
	}
	cmds := ctlCommands()
	i := slices.IndexFunc(cmds, func(c command) bool { return c.name == name })
	if i < 0 {
		t.unknownCommand(stderr, name)
		return ExitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	ctx = withInvocation(ctx, invocation{args: fs.Args(), timeout: *timeout})
	return cmds[i].run(ctx, admin.NewClient(*socket), fs.Args()[1:], stdout, stderr)
}

func runStatus(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl status"
	fs := newFlagSet(program)
	asJSON := fs.Bool("json", false, "print the status as JSON, for scripts")
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}

	status, err := client.Status(ctx)
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, status)
	} else {
		err = writeStatusTable(stdout, status, ctlCommandLine(client.Socket()))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing status: %v\n", err)
		return ExitIOError
	}
	if !*asJSON && !status.Ready {
		_, _ = fmt.Fprintf(stderr, "%s: the node is not ready; sudo obied self-check says what to do about each subsystem "+
			"that is not, and sudo journalctl -u obied -n 50 shows the node's log\n", program)
	}
	return ExitOK
}

func writeJSON(w io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}

// blocksNothing reports whether a node in this mode and with this enforcement
// backend looks as if it blocked, but only logs what it would block.
func blocksNothing(mode, backend string) bool {
	return mode == string(config.ModeEnforce) && backend == string(config.BackendDryRun)
}

// modeText describes the node mode prominently.
var modeText = map[string]string{
	string(config.ModeObserve): "OBSERVE (decisions are logged, nothing is blocked)",
	string(config.ModeEnforce): "ENFORCE (blocks are sent to the enforcer)",
}

// writeStatusTable prints the node summary, the mode first, followed by
// one row per subsystem, sorted by name. ctl is how to run obiectl.
func writeStatusTable(w io.Writer, s *admin.StatusResponse, ctl string) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	mode, ok := modeText[s.Mode]
	switch {
	case blocksNothing(s.Mode, s.EnforceBackend):
		mode = "ENFORCE, but nothing is blocked (enforce.backend: dryrun only logs the blocks)"
	case !ok:
		mode = strings.ToUpper(s.Mode)
	}
	_, _ = fmt.Fprintf(tw, "Mode:\t%s\n", mode)
	for _, line := range blockingLines(s.Blocking, ctl) {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", line[0], line[1])
	}
	_, _ = fmt.Fprintf(tw, "Version:\t%s\n", s.Version)
	_, _ = fmt.Fprintf(tw, "Uptime:\t%s\n", formatDuration(s.Uptime()))
	_, _ = fmt.Fprintf(tw, "Ready:\t%s\n", yesNo(s.Ready))
	if line := outgoingLine(s.Outgoing); line != "" {
		_, _ = fmt.Fprintf(tw, "Waiting:\t%s\n", line)
	}
	for _, line := range configurationLines(s.Configuration) {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", line[0], line[1])
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	names := make([]string, 0, len(s.Subsystems))
	for name := range s.Subsystems {
		names = append(names, name)
	}
	sort.Strings(names)
	_, _ = fmt.Fprintf(tw, "\nSUBSYSTEM\tSTATE\tREADY\tERROR\tDETAIL\n")
	for _, name := range names {
		sub := s.Subsystems[name]
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", name, sub.State, yesNo(sub.Ready), orDash(sub.Error), orDash(sub.Detail))
	}
	return tw.Flush()
}

// outgoingLine says what waits to be sent to the peers; empty if nothing
// does.
func outgoingLine(o *admin.OutgoingStatus) string {
	if o == nil || o.Withdrawals+o.Reports == 0 {
		return ""
	}
	when := "until a peer is connected"
	if o.Peers > 0 {
		when = "sent within about " + formatDuration(max(time.Duration(o.Seconds*float64(time.Second)).Round(time.Second), time.Second))
	}
	return fmt.Sprintf("%s and %s to the peers, %s", countOf(o.Withdrawals, "withdrawal"), countOf(o.Reports, "report"), when)
}

// countOf writes a number of things named by a noun with a regular plural.
func countOf(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

// configurationLines says what the operator must know about the
// configuration: that the last reload was rejected, and what waits for a
// restart; nothing if all is well. --json has the rest.
func configurationLines(c *admin.ConfigurationStatus) [][2]string {
	var lines [][2]string
	if c == nil {
		return nil
	}
	if c.LastReload != nil && !c.LastReload.Success && c.LastRejected != nil {
		lines = append(lines, [2]string{"Reload:", fmt.Sprintf("rejected at %s, the configuration of %s still applies; sudo obied --check-config names every problem",
			c.LastRejected.At.UTC().Format(time.RFC3339), c.LoadedAt.UTC().Format(time.RFC3339))})
	}
	if len(c.RestartRequired) > 0 {
		lines = append(lines, [2]string{"Restart:", "needed to apply " + strings.Join(c.RestartRequired, ", ") + " (sudo systemctl restart obied)"})
	}
	return lines
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
