package console

import (
	"testing"
	"time"
)

func TestBlockFactsText(t *testing.T) {
	at := decisionsNow
	for _, tc := range []struct{ got, want string }{
		{droppedText(nil), ""},
		{droppedText(&BlockFacts{Since: at}), "Unknown: this kernel does not count per entry"},
		{droppedText(&BlockFacts{Since: at, Counted: true}), "No packets since 2026-09-28 12:00:00 UTC"},
		{droppedText(&BlockFacts{Since: at, Counted: true, Packets: 1, LastDropped: at.Add(time.Second)}),
			"1 packet since 2026-09-28 12:00:00 UTC, the last by 2026-09-28 12:00:01 UTC"},
		{firstReportText(FirstReport{}), ""},
		{firstReportText(FirstReport{By: ReportedByNode, At: at}), "This node, 2026-09-28 12:00:00 UTC"},
		{firstReportText(FirstReport{By: ReportedByPeer, At: at}), "Another node, 2026-09-28 12:00:00 UTC"},
		{firstReportText(FirstReport{By: ReportedByOperator}), "The operator"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}
