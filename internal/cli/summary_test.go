package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

func TestWriteSummary(t *testing.T) {
	tried, share := 9, 0.75
	at := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	s := &admin.SummaryResponse{From: "2026-11-01", To: "2026-11-30", CompleteFrom: at, Blocked: 40, TriedWhileBlocked: &tried,
		FirstReported:               admin.FirstReportedResponse{ThisNode: 8, OtherNodes: 30, Operator: 2},
		FirstReportedElsewhereShare: &share, UnassignedPackets: 4,
		Dropped: admin.PeriodDroppedResponse{IPv4: admin.CountResponse{Packets: 1234, Bytes: 74040}, IPv6: admin.CountResponse{Packets: 5}},
		Gaps: []admin.GapResponse{{From: at, To: at.Add(time.Minute), Reason: "table_rebuilt"},
			{From: at.Add(time.Hour), To: at.Add(2 * time.Hour), Reason: "something_new"}}}
	var out bytes.Buffer
	if err := writeSummary(&out, s); err != nil {
		t.Fatal(err)
	}
	want := `Period:                          2026-11-01 to 2026-11-30 (UTC)
Addresses and ranges blocked:    40
Tried to connect while blocked:  9
First reported by another node:  30 (75 %)
First reported by this node:     8
Blocked by the operator:         2
Packets dropped:                 1234 IPv4, 5 IPv6
  of no counted address:         4

The counts begin at 2026-11-12T08:00:00Z; before that, blocks may be missing.

Dropped packets may be missing:
FROM                  TO                    BECAUSE
2026-11-12T08:00:00Z  2026-11-12T08:01:00Z  the firewall table was created anew
2026-11-12T09:00:00Z  2026-11-12T10:00:00Z  something_new
`
	if out.String() != want {
		t.Errorf("summary =\n%s\nwant\n%s", out.String(), want)
	}
	out.Reset()
	if err := writeSummary(&out, &admin.SummaryResponse{From: "2026-11-01", To: "2026-11-30"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "blocked:  unknown: this kernel does not count per entry\n") ||
		!strings.Contains(got, "another node:  0\n") || strings.Contains(got, "missing") {
		t.Errorf("empty summary =\n%s", got)
	}
}

func TestSummaryUsage(t *testing.T) {
	for name, tc := range map[string]struct {
		args   []string
		code   int
		stderr string
	}{
		"no day":      {[]string{"--from", "yesterday"}, ExitUsage, `"yesterday" is no day`},
		"backwards":   {[]string{"--from", "2026-11-02", "--to", "2026-11-01"}, ExitUsage, "before it begins"},
		"argument":    {[]string{"november"}, ExitUsage, `unexpected argument "november"`},
		"not running": {nil, ExitFailure, "obied is not running"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := append([]string{"--socket", "/nonexistent/obie.sock", "summary"}, tc.args...)
			if code := RunCtl(args, &stdout, &stderr); code != tc.code || !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("exit code = %d, stderr %q; want %d containing %q", code, stderr.String(), tc.code, tc.stderr)
			}
		})
	}
}
