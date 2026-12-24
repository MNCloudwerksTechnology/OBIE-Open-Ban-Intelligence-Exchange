package admin

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"
)

// SummaryPath sums up the blocks of a period.
const SummaryPath = "/v1/summary"

// DefaultSummaryDays is how many days a summary covers by default, today
// included.
const DefaultSummaryDays = 30

// SummaryResponse is the JSON body of GET /v1/summary: what the node's
// blocks did in a period of whole days (UTC). It names no address, peer or
// group.
type SummaryResponse struct {
	// From and To are the first and the last day, e.g. "2026-12-01".
	From string `json:"from"`
	To   string `json:"to"`
	// CompleteFrom is when the counts begin: later than From if counting
	// began later or older blocks are forgotten (store.ended_retention).
	CompleteFrom time.Time `json:"complete_from"`
	// ReadAt is when the kernel's counters were last read; omitted if never.
	ReadAt *time.Time `json:"read_at,omitempty"`
	// Blocked counts the addresses and ranges blocked in the period, each
	// once.
	Blocked int `json:"blocked"`
	// TriedWhileBlocked counts those of them that sent packets while they
	// were blocked; null if the kernel does not count per entry.
	TriedWhileBlocked *int `json:"tried_while_blocked"`
	// FirstReported splits Blocked by who reported them first.
	FirstReported FirstReportedResponse `json:"first_reported"`
	// FirstReportedElsewhereShare is the share of Blocked, from 0 to 1, that
	// another node reported first; null if nothing was blocked.
	FirstReportedElsewhereShare *float64 `json:"first_reported_elsewhere_share"`
	// Dropped is what was dropped in the period. UnassignedPackets of the
	// packets belong to no counted address: those an entry dropped after
	// its counter was read for the last time.
	Dropped           PeriodDroppedResponse `json:"dropped"`
	UnassignedPackets uint64                `json:"unassigned_packets"`
	// Gaps are the times in which dropped packets may be missing.
	Gaps []GapResponse `json:"gaps"`
}

// FirstReportedResponse counts blocked addresses by their first reporter.
type FirstReportedResponse struct {
	ThisNode   int `json:"this_node"`
	OtherNodes int `json:"other_nodes"`
	Operator   int `json:"operator"`
}

// PeriodDroppedResponse is the traffic dropped in a period, by address
// family.
type PeriodDroppedResponse struct {
	IPv4 CountResponse `json:"ipv4"`
	IPv6 CountResponse `json:"ipv6"`
}

// GapResponse is a time in which dropped packets may be missing.
type GapResponse struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Reason is "table_rebuilt", "node_stopped", "counters_reset" or
	// "withdrawn_unread".
	Reason string `json:"reason"`
}

// ParseDay parses a day such as 2026-12-31.
func ParseDay(s string) (time.Time, error) {
	at, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is no day; write it like 2026-12-31", s)
	}
	return at, nil
}

// SummaryPeriod returns the days a summary covers: from and to, each empty
// for its default: to today (UTC), from DefaultSummaryDays before the end.
func SummaryPeriod(from, to string, now time.Time) (first, last time.Time, err error) {
	last = now.UTC().Truncate(24 * time.Hour)
	if to != "" {
		if last, err = ParseDay(to); err != nil {
			return first, last, err
		}
	}
	first = last.AddDate(0, 0, 1-DefaultSummaryDays)
	if from != "" {
		if first, err = ParseDay(from); err != nil {
			return first, last, err
		}
	}
	if last.Before(first) {
		return first, last, fmt.Errorf("the period ends on %s, before it begins on %s", last.Format(time.DateOnly), first.Format(time.DateOnly))
	}
	return first, last, nil
}

// handleSummary registers the summary endpoint on mux.
func handleSummary(mux *http.ServeMux, info Info, now func() time.Time, log *slog.Logger) {
	mux.HandleFunc("GET "+SummaryPath, func(w http.ResponseWriter, r *http.Request) {
		if info.Summary == nil {
			http.Error(w, "nothing is counted: the enforcement backend blocks nothing (enforce.backend: dryrun)", http.StatusServiceUnavailable)
			return
		}
		q := r.URL.Query()
		from, to, err := SummaryPeriod(q.Get("from"), q.Get("to"), now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := info.Summary(from, to)
		if err != nil {
			log.Error("summing up the blocks failed", "error", err)
			http.Error(w, "summing up the blocks failed; see the obied log", http.StatusInternalServerError)
			return
		}
		writeJSON(w, resp, log)
	})
}

// Summary fetches the summary of the days from from to to, each empty for
// its default.
func (c *Client) Summary(ctx context.Context, from, to string) (*SummaryResponse, error) {
	q := url.Values{}
	for key, day := range map[string]string{"from": from, "to": to} {
		if day != "" {
			q.Set(key, day)
		}
	}
	path := SummaryPath
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var resp SummaryResponse
	if err := c.get(ctx, path, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
