package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

type fakeOutgoing struct {
	events []*obieproto.Event
	err    error
}

func (f fakeOutgoing) Status() OutgoingStatus {
	return OutgoingStatus{Withdrawals: 1, Reports: 2, Seconds: 0.5, Peers: 3}
}

func (f fakeOutgoing) Events(withdrawals bool, limit int) ([]*obieproto.Event, error) {
	var out []*obieproto.Event
	for _, ev := range f.events {
		if len(out) < limit && (!withdrawals || ev.Type == obieproto.TypeRevoke) {
			out = append(out, ev)
		}
	}
	return out, f.err
}

func TestOutgoingEndpoint(t *testing.T) {
	ind := obieproto.Indicator{Kind: obieproto.KindIPv4, Value: "203.0.113.7", Scope: "/32"}
	waiting := fakeOutgoing{events: []*obieproto.Event{
		{ID: "r1", Type: obieproto.TypeRevoke, Revokes: "v0", Indicator: ind},
		{ID: "v1", Type: obieproto.TypeVerdict, Indicator: ind},
	}}
	const counts = `"withdrawals":1,"reports":2,"seconds":0.5,"peers":3`
	const first = `{"event_id":"r1","type":"indicator.revoke","revokes":"v0","indicator":"ipv4:203.0.113.7"}`
	for _, tt := range []struct {
		name, query string
		outgoing    Outgoing
		status      int
		body        string
	}{
		{"all", "", waiting, 200, `{` + counts + `,"events":[` + first + `,{"event_id":"v1","type":"indicator.verdict","indicator":"ipv4:203.0.113.7"}]}`},
		{"withdrawals", "?withdrawals=true", waiting, 200, `{` + counts + `,"events":[` + first + `]}`},
		{"limit", "?limit=1", waiting, 200, `{` + counts + `,"events":[` + first + `]}`},
		{"none", "", fakeOutgoing{}, 200, `{` + counts + `,"events":[]}`},
		{"bad filter", "?withdrawals=no", waiting, 400, `withdrawals: "no" must be true`},
		{"bad limit", "?limit=0", waiting, 400, `limit: "0" must be a whole number`},
		{"failure", "", fakeOutgoing{err: errors.New("broken")}, 500, "failed; see the obied log"},
		{"unavailable", "", nil, 503, "not available"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, OutgoingPath+tt.query, nil)
			info := Info{Outgoing: tt.outgoing}
			Handler(info, discardLogger()).ServeHTTP(rec, req)
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.body) {
				t.Errorf("answer %d %s; want %d %s", rec.Code, rec.Body, tt.status, tt.body)
			}
		})
	}
}
