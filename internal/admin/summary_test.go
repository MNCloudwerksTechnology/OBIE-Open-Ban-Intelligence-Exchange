package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSummaryHandler(t *testing.T) {
	now := time.Date(2026, 12, 10, 23, 30, 0, 0, time.FixedZone("CET", 3600))
	tests := []struct {
		name, query string
		off         bool
		err         error
		code        int
		body        string
	}{
		{name: "the last 30 days", code: http.StatusOK, body: `{"from":"2026-11-11","to":"2026-12-10","complete_from":"0001-01-01T00:00:00Z",` +
			`"blocked":3,"tried_while_blocked":null,"first_reported":{"this_node":0,"other_nodes":0,"operator":0},` +
			`"first_reported_elsewhere_share":null,"dropped":{"ipv4":{"packets":0,"bytes":0},"ipv6":{"packets":0,"bytes":0}},` +
			`"unassigned_packets":0,"gaps":null}`},
		{name: "a month", query: "?from=2026-11-01&to=2026-11-30", code: http.StatusOK, body: `{"from":"2026-11-01","to":"2026-11-30",`},
		{name: "until a day", query: "?to=2026-11-30", code: http.StatusOK, body: `{"from":"2026-11-01","to":"2026-11-30",`},
		{name: "no day", query: "?from=yesterday", code: http.StatusBadRequest, body: `"yesterday" is no day; write it like 2026-12-31`},
		{name: "backwards", query: "?from=2026-11-30&to=2026-11-01", code: http.StatusBadRequest,
			body: "the period ends on 2026-11-01, before it begins on 2026-11-30"},
		{name: "a backend that blocks nothing", off: true, code: http.StatusServiceUnavailable, body: "nothing is counted"},
		{name: "a failure", err: errors.New("corrupt"), code: http.StatusInternalServerError, body: "see the obied log"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := testInfo()
			info.Now = func() time.Time { return now }
			if !tt.off {
				info.Summary = func(from, to time.Time) (SummaryResponse, error) {
					return SummaryResponse{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), Blocked: 3}, tt.err
				}
			}
			rec := httptest.NewRecorder()
			Handler(info, discardLogger()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, SummaryPath+tt.query, nil))
			if rec.Code != tt.code || !strings.HasPrefix(rec.Body.String(), tt.body) && !strings.Contains(rec.Body.String(), tt.body) {
				t.Errorf("GET %s%s = %d\n%s\nwant %d\n%s", SummaryPath, tt.query, rec.Code, rec.Body.String(), tt.code, tt.body)
			}
		})
	}
}
