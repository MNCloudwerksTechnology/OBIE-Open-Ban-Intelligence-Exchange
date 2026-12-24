package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

func runEnforced(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl enforced"
	fs := newFlagSet(program)
	asJSON := fs.Bool("json", false, "print the entries as JSON, for scripts")
	limit := limitFlag(fs)
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}
	if !checkLimit(program, *limit, stderr) {
		return ExitUsage
	}
	resp, err := client.Enforced(ctx)
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, resp)
	} else {
		err = writeEnforcedTable(stdout, resp, time.Now(), *limit)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing enforced entries: %v\n", err)
		return ExitIOError
	}
	return ExitOK
}

// writeEnforcedTable prints how many entries are applied, then at most
// limit rows (0: every row), in the order the daemon sends them (sorted by
// prefix), with the time left at now.
func writeEnforcedTable(w io.Writer, resp *admin.EnforcedResponse, now time.Time, limit int) error {
	applied := "Entries applied"
	if blocksNothing(resp.Mode, resp.Backend) {
		applied = "Entries it would block"
		if _, err := fmt.Fprintln(w, "Nothing is blocked: enforce.backend is dryrun, which only logs the blocks."); err != nil {
			return err
		}
	}
	if len(resp.Entries) == 0 {
		msg := "No entries applied."
		switch {
		case blocksNothing(resp.Mode, resp.Backend):
			msg = applied + ": 0"
		case resp.Mode == string(config.ModeObserve):
			msg = "No entries applied: the node is in observe mode."
		}
		_, err := fmt.Fprintln(w, msg)
		return err
	}
	if _, err := fmt.Fprintf(w, "%s: %d\n", applied, len(resp.Entries)); err != nil {
		return err
	}
	if d := resp.Dropped; d != nil {
		if _, err := fmt.Fprintf(w, "Packets dropped since %s: %d IPv4, %d IPv6\n", formatTime(d.Since), d.IPv4.Packets, d.IPv6.Packets); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	rows := resp.Entries[:shownRows(len(resp.Entries), limit)]
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	// A backend that drops nothing has nothing to count.
	counted := ""
	if resp.Dropped != nil {
		counted = "\tDROPPED\tFIRST REPORT"
	}
	_, _ = fmt.Fprintf(tw, "PREFIX\tEXPIRES\tREMAINING%s\n", counted)
	for _, e := range rows {
		remaining := formatDuration(max(e.ExpiresAt.Sub(now), 0))
		if resp.Dropped != nil {
			counted = "\t" + droppedText(e.Dropped) + "\t" + firstReportText(e.FirstReport)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s%s\n", e.Prefix, formatTime(e.ExpiresAt), remaining, counted)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return writeMoreRows(w, len(rows), len(resp.Entries), "entries", "")
}

// droppedText is the number of packets an entry dropped; "-" if unknown.
func droppedText(c *admin.CountResponse) string {
	if c == nil {
		return "-"
	}
	return strconv.FormatUint(c.Packets, 10)
}

// firstReportText says who reported an address first, and when.
func firstReportText(r *admin.FirstReport) string {
	if r == nil {
		return "-"
	}
	by, ok := map[string]string{admin.ReportedByNode: "this node", admin.ReportedByPeer: "another node", admin.ReportedByOperator: "operator"}[r.By]
	if !ok {
		by = r.By
	}
	if r.At == nil {
		return by
	}
	return by + ", " + formatTime(*r.At)
}
