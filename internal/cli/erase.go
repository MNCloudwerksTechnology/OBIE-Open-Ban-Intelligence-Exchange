package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

const (
	// leavingReason is the reason of revoke --all without --reason.
	leavingReason = "node_leaving"
	// revokeAllWait is how long revoke --all waits without a withdrawal being
	// sent before it gives up.
	revokeAllWait = time.Minute
	// revokeCallTimeout is the least time a call of revoke --all gets: it
	// brings many withdrawals onto the disk.
	revokeCallTimeout = time.Minute
)

// How often revoke --all asks whether the withdrawals were sent, and how long
// it lets the last ones travel. Variables for tests.
var (
	revokePoll   = time.Second
	revokeSettle = 2 * time.Second
)

// revokeAllResult is what revoke --all prints with --json.
type revokeAllResult struct {
	// Withdrawn counts the verdicts withdrawn by this run; Unsent the
	// withdrawals that reached no peer yet, of which Events are the first.
	Withdrawn int                   `json:"withdrawn"`
	Unsent    int                   `json:"unsent"`
	Events    []admin.OutgoingEvent `json:"events"`
	Peers     int                   `json:"peers"`
}

// callContext is the context of one of several calls of a command, each with
// its own deadline of at least least.
func callContext(ctx context.Context, program string, least time.Duration) (context.Context, context.CancelFunc) {
	inv := invocationOf(ctx, program)
	inv.timeout = max(inv.timeout, least)
	return context.WithTimeout(withInvocation(context.WithoutCancel(ctx), inv), inv.timeout)
}

// revokeAll withdraws every verdict of this node, waits until the withdrawals
// were sent and reports those that were not: none was for as long as wait.
func revokeAll(ctx context.Context, client *admin.Client, reason string, wait time.Duration, asJSON bool, stdout, stderr io.Writer) int {
	const program = "obiectl revoke"
	fail := func(ctx context.Context, err error) int {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	res := revokeAllResult{Events: []admin.OutgoingEvent{}}
	for {
		call, cancel := callContext(ctx, program, revokeCallTimeout)
		resp, err := client.Revoke(call, admin.RevocationRequest{All: true, Reason: reason})
		cancel()
		if err != nil {
			return fail(call, err)
		}
		if len(resp.Revocations) == 0 {
			break
		}
		res.Withdrawn += len(resp.Revocations)
	}
	if !asJSON {
		_, _ = fmt.Fprintf(stdout, "Withdrew %s of this node.\n", countOf(res.Withdrawn, "active verdict"))
	}

	// left is how many waited last, -1 if none did.
	left, progress := -1, time.Now()
	for polls := 0; ; polls++ {
		call, cancel := callContext(ctx, program, requestTimeout)
		out, err := client.Outgoing(call, true, store.MaxPageLimit)
		cancel()
		if err != nil {
			return fail(call, err)
		}
		res.Unsent, res.Events, res.Peers = out.Withdrawals, out.Events, out.Peers
		if res.Unsent == 0 {
			break
		}
		if polls == 1 && !asJSON { // a few are sent at once
			_, _ = fmt.Fprintf(stdout, "Waiting until %s sent to the peers; this may take %s.\n",
				wasOrWere(res.Unsent, "withdrawal"), formatDuration(max(time.Duration(out.Seconds*float64(time.Second)), time.Second)))
		}
		if left < 0 || res.Unsent < left {
			left, progress = res.Unsent, time.Now()
		} else if time.Since(progress) >= wait {
			break
		}
		time.Sleep(revokePoll)
	}
	if res.Unsent == 0 && (left > 0 || res.Withdrawn > 0) {
		time.Sleep(revokeSettle) // handed to the connections; let them travel
	}

	var err error
	if asJSON {
		err = writeJSON(stdout, res)
	} else if res.Unsent == 0 {
		_, err = fmt.Fprintln(stdout, noneWaits(res, left > 0))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing the result: %v\n", err)
		return ExitIOError
	}
	if res.Unsent == 0 {
		return ExitOK
	}
	details := make([]string, 0, len(res.Events)+1)
	for _, ev := range res.Events {
		_, value, _ := strings.Cut(ev.Indicator, ":")
		details = append(details, value+" (verdict "+ev.Revokes+")")
	}
	if more := res.Unsent - len(res.Events); more > 0 {
		details = append(details, fmt.Sprintf("and %d more", more))
	}
	ctl := ctlCommandLine(client.Socket())
	problem{id: "withdrawals-unsent",
		what:    fmt.Sprintf("%s sent to no peer within %s:", wasOrWere(res.Unsent, "withdrawal"), durationFlag(wait)),
		details: details,
		why:     fmt.Sprintf("the node is connected to %s", countOf(res.Peers, "peer")),
		next: []string{"leave the node running: it sends them once a peer accepts them, also after a restart; " + ctl + " peers shows the peers",
			"run " + ctl + " revoke --all again to wait on",
			"if no peer can be reached any more, the verdicts expire at the peers on their own"}}.write(stderr, program)
	return ExitFailure
}

// noneWaits says what it means that no withdrawal waits to be sent; waited is
// set if one did.
func noneWaits(res revokeAllResult, waited bool) string {
	switch {
	case res.Withdrawn == 0 && !waited:
		return "Nothing had to be withdrawn, and no withdrawal waits to be sent."
	case res.Peers == 0:
		return "No withdrawal waits to be sent. The node is connected to no peer; a verdict that no peer got needs no withdrawal."
	default:
		return "No withdrawal waits any more: every connected peer was told of the verdicts it had."
	}
}

// wasOrWere is "1 withdrawal was" or "2 withdrawals were".
func wasOrWere(n int, noun string) string {
	if n == 1 {
		return countOf(n, noun) + " was"
	}
	return countOf(n, noun) + " were"
}

func runErase(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl erase"
	fs := newFlagSet(program)
	asJSON := fs.Bool("json", false, "print what was removed as JSON, for scripts")
	target, code, done := parseOneArg(fs, args, "address or range", stdout, stderr)
	if done {
		return code
	}
	if !checkAddress(program, target, stderr) {
		return ExitUsage
	}
	req := admin.ErasureRequest{Indicator: target}
	if _, err := req.Check(); err != nil {
		usageProblem(program, strings.TrimPrefix(err.Error(), "indicator: ")).write(stderr, program)
		return ExitUsage
	}
	call, cancel := callContext(ctx, program, admin.ErasureTimeout)
	defer cancel()
	resp, err := client.Erase(call, req)
	if err != nil {
		reportClientError(call, stderr, program, client, err)
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, resp)
	} else {
		err = writeErasure(stdout, resp)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing what was removed: %v\n", err)
		return ExitIOError
	}
	if len(resp.NotSearched) > 0 {
		problem{id: "erasure-incomplete", what: "the address may still be in files the node could not search:", details: resp.NotSearched,
			next: []string{"search these files yourself, or delete them"}}.write(stderr, program)
		return ExitFailure
	}
	return ExitOK
}

// writeErasure prints what an erasure removed.
func writeErasure(w io.Writer, r *admin.ErasureResponse) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "REMOVED\tENTRIES")
	for _, row := range []struct {
		what string
		n    int
	}{
		{"active verdicts of this node, withdrawn first", r.Withdrawn},
		{"latest verdicts of every publisher", r.Verdicts},
		{"ended verdicts", r.EndedVerdicts},
		{"signed events", r.Events},
		{"early withdrawals", r.EarlyRevocations},
		{"overrides", r.Overrides},
		{"blocks and their packet counts", r.Blocks},
		{"audit records", r.AuditRecords},
	} {
		_, _ = fmt.Fprintf(tw, "%s\t%d\n", row.what, row.n)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	var notes []string
	if r.Waiting > 0 {
		notes = append(notes, countOf(r.Waiting, "event")+" about it, such as the withdrawal, must still reach the peers and will be erased then.")
	}
	if r.Warning != "" {
		notes = append(notes, "Warning: "+r.Warning)
	}
	for _, entry := range r.Allowlisted {
		notes = append(notes, "The allow-list still names it, and protects it from being blocked: "+entry)
	}
	notes = append(notes, "Other nodes keep their copies until the verdicts expire. The system journal and backups are not",
		"searched. A new report stores the address again.")
	_, err := fmt.Fprintf(w, "\n%s\n", strings.Join(notes, "\n"))
	return err
}

// parseWait parses the value of --wait.
func parseWait(s string) (time.Duration, error) {
	if s == "" {
		return revokeAllWait, nil
	}
	d, err := config.ParseDuration(s)
	return d.Std(), err
}
