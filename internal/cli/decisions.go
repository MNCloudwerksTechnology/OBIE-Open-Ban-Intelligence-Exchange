package cli

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

func runExplain(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl explain"
	fs := newFlagSet(program)
	asJSON := fs.Bool("json", false, "print the explanation as JSON, for scripts")
	target, code, done := parseAddressArg(fs, args, stdout, stderr)
	if done {
		return code
	}
	d, err := client.Explain(ctx, target)
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, d)
	} else {
		err = writeExplanation(stdout, d)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing explanation: %v\n", err)
		return ExitIOError
	}
	return ExitOK
}

func runDecisions(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl decisions"
	fs := newFlagSet(program)
	asJSON := fs.Bool("json", false, "print the decisions as JSON, for scripts")
	state := fs.String("state", "", "list only the decisions in `state`: block, none or allowed (default: every state)")
	limit := limitFlag(fs)
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}
	if !checkLimit(program, *limit, stderr) {
		return ExitUsage
	}
	resp, err := client.Decisions(ctx, *state)
	if err != nil {
		reportClientError(ctx, stderr, program, client, err)
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, resp)
	} else {
		err = writeDecisionsTable(stdout, resp.Decisions, *limit)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing decisions: %v\n", err)
		return ExitIOError
	}
	return ExitOK
}

// writeExplanation prints the decision summary followed by one row per
// publisher, in the order the daemon sends them (sorted by peer ID).
func writeExplanation(w io.Writer, d *admin.DecisionResponse) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Indicator:\t%s\n", d.Indicator.Key())
	decision := d.State
	if d.ExpiresAt != nil {
		decision += " until " + formatTime(*d.ExpiresAt)
	}
	_, _ = fmt.Fprintf(tw, "Decision:\t%s\n", decision)
	_, _ = fmt.Fprintf(tw, "Reason:\t%s\n", d.Reason)
	_, _ = fmt.Fprintf(tw, "Score:\t%s (threshold %s)\n", formatScore(d.Score), formatScore(d.Threshold))
	_, _ = fmt.Fprintf(tw, "Publishers:\t%d (quorum %d)\n", d.Contributors, d.Quorum)
	for _, g := range d.Groups {
		_, _ = fmt.Fprintf(tw, "Group %s:\t%s\n", g.Group, groupText(g))
	}
	if d.GroupsPreventedBlock {
		_, _ = fmt.Fprintf(tw, "Block prevented:\tyes: it would be blocked if every publisher of a group counted\n")
	}
	_, _ = fmt.Fprintf(tw, "Local autoblock:\t%s\n", yesNo(d.LocalAutoblock))
	if s := d.Sovereignty; s != nil {
		_, _ = fmt.Fprintf(tw, "Allow-list/overrides:\t%s\n", sovereigntyText(s))
		if p := s.ProviderSet; p != nil {
			_, _ = fmt.Fprintf(tw, "Provider set:\t%s\n", providerSetText(p, d.EvaluatedAt))
		}
		if s.OverrideNote != "" {
			_, _ = fmt.Fprintf(tw, "Override note:\t%s\n", s.OverrideNote)
		}
	}
	if d.FirstReport != nil {
		_, _ = fmt.Fprintf(tw, "First report:\t%s\n", firstReportText(d.FirstReport))
	}
	if e := d.Entry; e != nil {
		_, _ = fmt.Fprintf(tw, "Firewall entry:\t%s\n", entryText(e))
	}
	_, _ = fmt.Fprintf(tw, "Evaluated:\t%s\n", formatTime(d.EvaluatedAt))
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(d.Publishers) == 0 {
		_, err := fmt.Fprintln(w, "\nNo active verdicts.")
		return err
	}
	// The group column shows only where groups are used.
	grouped := slices.ContainsFunc(d.Publishers, func(p admin.ContributionResponse) bool { return p.Group != "" })
	column := func(text string) string {
		if !grouped {
			return ""
		}
		return text + "\t"
	}
	_, _ = fmt.Fprintf(tw, "\nPUBLISHER\t%sPEER ID\tACTION\tWEIGHT\tCONFIDENCE\tSCORE\tCOUNTS\tPROTOCOL\tREASON\tISSUED\tEXPIRES\n",
		column("GROUP"))
	for _, p := range d.Publishers {
		name := p.Name
		if p.Local {
			name = "(this node)"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", orDash(name), column(orDash(p.Group)), p.PeerID, p.Action,
			formatScore(p.Weight), formatScore(p.Confidence), formatScore(p.Score), yesNo(p.Contributes),
			orDash(p.Protocol), orDash(p.Reason), formatTime(p.IssuedAt), formatTime(p.ExpiresAt))
	}
	return tw.Flush()
}

// providerSetText names a provider set with its source and its age at now.
func providerSetText(p *admin.ProviderSetResponse, now time.Time) string {
	days := int(now.Sub(p.UpdatedAt) / (24 * time.Hour))
	age := fmt.Sprintf("%d days ago", days)
	switch {
	case days == 1:
		age = "1 day ago"
	case days == 0:
		age = "less than a day ago"
	case days < 0:
		age = "in the future"
	}
	s := fmt.Sprintf("%s, from %s, updated %s (%s)", p.Name, p.Source, formatTime(p.UpdatedAt), age)
	switch {
	case p.Stale && days < 0:
		s += "; its date cannot be right, still protected"
	case p.Stale:
		s += "; older than its max_age, still protected"
	}
	return s
}

// entryText says what the firewall entry e holds and did.
func entryText(e *admin.EnforcedEntry) string {
	s := e.Prefix
	if e.BlockedSince != nil {
		s += ", blocked since " + formatTime(*e.BlockedSince)
	}
	switch {
	case e.Dropped == nil:
	case e.Dropped.Packets == 0:
		s += ", no packets dropped"
	default:
		s += fmt.Sprintf(", %d packets dropped", e.Dropped.Packets)
		if e.LastDroppedAt != nil {
			s += ", the last by " + formatTime(*e.LastDroppedAt)
		}
	}
	return s
}

// groupText says how a group of publishers counts.
func groupText(g admin.GroupResponse) string {
	if g.Publishers == 1 {
		return "1 publisher, score " + formatScore(g.Score)
	}
	return fmt.Sprintf("%d publishers count once, with the highest score %s", g.Publishers, formatScore(g.Score))
}

// sovereigntyText says how the allow-list and overrides affect a decision.
func sovereigntyText(s *admin.SovereigntyResponse) string {
	switch {
	case !s.Applied:
		return "not applied (" + s.Note + ")"
	case s.Effect == "":
		return "none apply"
	default:
		return s.Note
	}
}

// stateOrder ranks the decision states for listings: blocks first, then
// what is allowed, then the rest.
var stateOrder = map[string]int{admin.StateBlock: 0, admin.StateAllowed: 1, admin.StateNone: 2}

// writeDecisionsTable prints how many decisions there are in each state,
// then at most limit rows (0: every row), blocks first, then allowed and
// none, each in the order the daemon sends them (sorted by indicator key).
func writeDecisionsTable(w io.Writer, ds []admin.DecisionResponse, limit int) error {
	if len(ds) == 0 {
		_, err := fmt.Fprintln(w, "No decisions.")
		return err
	}
	counts := map[string]int{}
	for _, d := range ds {
		counts[d.State]++
	}
	if _, err := fmt.Fprintf(w, "Decisions: %d (%d block, %d allowed, %d none)\n\n", len(ds),
		counts[admin.StateBlock], counts[admin.StateAllowed], counts[admin.StateNone]); err != nil {
		return err
	}
	rank := func(state string) int {
		if r, ok := stateOrder[state]; ok {
			return r
		}
		return len(stateOrder)
	}
	rows := slices.Clone(ds)
	slices.SortStableFunc(rows, func(a, b admin.DecisionResponse) int { return rank(a.State) - rank(b.State) })
	rows = rows[:shownRows(len(rows), limit)]
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "INDICATOR\tSTATE\tSCORE\tPUBLISHERS\tEXPIRES\tREASON\n")
	for _, d := range rows {
		expires := "-"
		if d.ExpiresAt != nil {
			expires = formatTime(*d.ExpiresAt)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", d.Indicator.Key(), d.State, formatScore(d.Score),
			d.Contributors, expires, d.Reason)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return writeMoreRows(w, len(rows), len(ds), "decisions, blocks first", "Narrow them down with --state block, allowed or none. ")
}

// formatScore prints a score, weight or confidence rounded to four decimals,
// hiding float noise such as 1.7999999999999998.
func formatScore(f float64) string {
	return strconv.FormatFloat(math.Round(f*1e4)/1e4, 'f', -1, 64)
}
