package cli

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

func runSummary(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl summary"
	fs := newFlagSet(program)
	from := fs.String("from", "", "first `day` of the period, e.g. 2026-11-01 (default: 29 days before the last)")
	to := fs.String("to", "", "last `day` of the period, e.g. 2026-11-30 (default: today, UTC)")
	asJSON := fs.Bool("json", false, "print the summary as JSON, for scripts")
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}
	if _, _, err := admin.SummaryPeriod(*from, *to, time.Now()); err != nil {
		usageProblem(program, err.Error()).write(stderr, program)
		return ExitUsage
	}
	resp, err := client.Summary(ctx, *from, *to)
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, resp)
	} else {
		err = writeSummary(stdout, resp)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing the summary: %v\n", err)
		return ExitIOError
	}
	return ExitOK
}

// gapReasons explains the reasons of a gap.
var gapReasons = map[string]string{
	"table_rebuilt":    "the firewall table was created anew",
	"node_stopped":     "the node was stopped and the firewall table gone",
	"counters_reset":   "something else reset the firewall's counters",
	"withdrawn_unread": "the blocks were withdrawn before they were read",
}

// writeSummary prints the summary for people.
func writeSummary(w io.Writer, s *admin.SummaryResponse) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Period:\t%s to %s (UTC)\n", s.From, s.To)
	_, _ = fmt.Fprintf(tw, "Addresses and ranges blocked:\t%d\n", s.Blocked)
	tried := "unknown: this kernel does not count per entry"
	if s.TriedWhileBlocked != nil {
		tried = fmt.Sprint(*s.TriedWhileBlocked)
	}
	_, _ = fmt.Fprintf(tw, "Tried to connect while blocked:\t%s\n", tried)
	elsewhere := fmt.Sprint(s.FirstReported.OtherNodes)
	if s.FirstReportedElsewhereShare != nil {
		elsewhere += fmt.Sprintf(" (%.0f %%)", 100**s.FirstReportedElsewhereShare)
	}
	_, _ = fmt.Fprintf(tw, "First reported by another node:\t%s\n", elsewhere)
	_, _ = fmt.Fprintf(tw, "First reported by this node:\t%d\n", s.FirstReported.ThisNode)
	_, _ = fmt.Fprintf(tw, "Blocked by the operator:\t%d\n", s.FirstReported.Operator)
	_, _ = fmt.Fprintf(tw, "Packets dropped:\t%d IPv4, %d IPv6\n", s.Dropped.IPv4.Packets, s.Dropped.IPv6.Packets)
	if s.UnassignedPackets > 0 {
		_, _ = fmt.Fprintf(tw, "  of no counted address:\t%d\n", s.UnassignedPackets)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if from, err := admin.ParseDay(s.From); err == nil && s.CompleteFrom.After(from) {
		if _, err := fmt.Fprintf(w, "\nThe counts begin at %s; before that, blocks may be missing.\n", formatTime(s.CompleteFrom)); err != nil {
			return err
		}
	}
	if len(s.Gaps) == 0 {
		return nil
	}
	_, _ = fmt.Fprintf(tw, "\nDropped packets may be missing:\nFROM\tTO\tBECAUSE\n")
	for _, g := range s.Gaps {
		reason, ok := gapReasons[g.Reason]
		if !ok {
			reason = g.Reason
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", formatTime(g.From), formatTime(g.To), reason)
	}
	return tw.Flush()
}
