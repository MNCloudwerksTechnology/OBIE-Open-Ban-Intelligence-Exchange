package admin

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// OutgoingPath lists this node's events that wait to be sent to its peers.
const OutgoingPath = "/v1/outgoing"

// OutgoingStatus counts this node's events that wait to be sent to its
// peers, which accept only so many a second (ADR 0050).
type OutgoingStatus struct {
	// Withdrawals are revocations, which are sent first; Reports verdicts.
	Withdrawals int `json:"withdrawals"`
	Reports     int `json:"reports"`
	// Seconds estimates how long sending them all takes from now, or from
	// when a peer connects.
	Seconds float64 `json:"seconds"`
	// Peers counts the connected peers they are sent to.
	Peers int `json:"peers"`
}

// OutgoingResponse is the JSON body of GET /v1/outgoing.
type OutgoingResponse struct {
	OutgoingStatus
	// Events are the first of them, in the order they are sent.
	Events []OutgoingEvent `json:"events"`
}

// OutgoingEvent is an event that waits to be sent.
type OutgoingEvent struct {
	EventID string `json:"event_id"`
	// Type is "indicator.verdict" or "indicator.revoke"; Revokes names the
	// verdict a revocation withdraws.
	Type    string `json:"type"`
	Revokes string `json:"revokes,omitempty"`
	// Indicator is the key of the address or range, e.g.
	// "ipv4:203.0.113.7".
	Indicator string `json:"indicator"`
}

// Outgoing tells what waits to be sent.
type Outgoing interface {
	// Status counts it.
	Status() OutgoingStatus
	// Events returns the first limit events, in the order they are sent;
	// only revocations if withdrawals is set.
	Events(withdrawals bool, limit int) ([]*obieproto.Event, error)
}

// handleOutgoing registers the endpoint on mux.
func handleOutgoing(mux router, info Info, log *slog.Logger) {
	mux.HandleFunc("GET "+OutgoingPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		only := q.Get("withdrawals")
		if only != "" && only != "true" {
			http.Error(w, fmt.Sprintf("withdrawals: %q must be true, or omitted for every event", only), http.StatusBadRequest)
			return
		}
		limit := store.DefaultPageLimit
		if s := q.Get("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > store.MaxPageLimit {
				http.Error(w, fmt.Sprintf("limit: %q must be a whole number from 1 to %d", s, store.MaxPageLimit), http.StatusBadRequest)
				return
			}
			limit = n
		}
		if info.Outgoing == nil {
			http.Error(w, "the events waiting to be sent are not available", http.StatusServiceUnavailable)
			return
		}
		events, err := info.Outgoing.Events(only != "", limit)
		if err != nil {
			writeServiceError(w, "listing the events waiting to be sent", err, log)
			return
		}
		resp := OutgoingResponse{OutgoingStatus: info.Outgoing.Status(), Events: make([]OutgoingEvent, len(events))}
		for i, ev := range events {
			resp.Events[i] = OutgoingEvent{EventID: ev.ID, Type: ev.Type, Revokes: ev.Revokes, Indicator: ev.Key()}
		}
		writeJSON(w, resp, log)
	})
}

// Outgoing fetches the first limit events that wait to be sent; only
// revocations if withdrawals is set.
func (c *Client) Outgoing(ctx context.Context, withdrawals bool, limit int) (*OutgoingResponse, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if withdrawals {
		q.Set("withdrawals", "true")
	}
	var resp OutgoingResponse
	if err := c.get(ctx, OutgoingPath+"?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
