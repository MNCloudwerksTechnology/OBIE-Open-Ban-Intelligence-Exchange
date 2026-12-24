package admin

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// EnforcedPath lists the entries the enforcement backend applies.
const EnforcedPath = "/v1/enforced"

// EnforcedResponse is the JSON body of GET /v1/enforced.
type EnforcedResponse struct {
	// Mode is the current node.mode; in observe mode nothing is applied.
	Mode string `json:"mode"`
	// Backend is enforce.backend as the node runs with it; dryrun only keeps
	// the entries and blocks nothing. Omitted by nodes without it.
	Backend string `json:"backend,omitempty"`
	// Entries are the applied entries, ordered by prefix.
	Entries []EnforcedEntry `json:"entries"`
	// Dropped is what every entry dropped together, those that are gone
	// included; omitted if the backend drops nothing (dryrun).
	Dropped *DroppedResponse `json:"dropped,omitempty"`
}

// DroppedResponse is the traffic the firewall dropped, by address family.
type DroppedResponse struct {
	IPv4 CountResponse `json:"ipv4"`
	IPv6 CountResponse `json:"ipv6"`
	// Since is when counting began.
	Since time.Time `json:"since"`
	// ReadAt is when the kernel's counters were last read; omitted before
	// the first time.
	ReadAt *time.Time `json:"read_at,omitempty"`
}

// CountResponse is an amount of dropped traffic.
type CountResponse struct {
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

// Values of FirstReport.By.
const (
	ReportedByNode     = "this_node"
	ReportedByPeer     = "other_node"
	ReportedByOperator = "operator"
)

// FirstReport is who reported an address or range first, and when.
type FirstReport struct {
	// By is ReportedByNode, ReportedByPeer or ReportedByOperator, for the
	// operator's own force-block. It does not name the other node.
	By string `json:"by"`
	// At is when the report was issued, by its publisher's clock; omitted
	// for the operator.
	At *time.Time `json:"at,omitempty"`
}

// EnforcedEntry is one entry applied by the enforcement backend.
type EnforcedEntry struct {
	// Prefix is the blocked address or range in CIDR notation.
	Prefix string `json:"prefix"`
	// ExpiresAt is when the backend drops the entry on its own.
	ExpiresAt time.Time `json:"expires_at"`
	// BlockedSince is when it was first applied; FirstReport the first
	// report on it. Omitted, like Dropped, if the backend drops nothing.
	BlockedSince *time.Time   `json:"blocked_since,omitempty"`
	FirstReport  *FirstReport `json:"first_report,omitempty"`
	// Dropped is what it dropped since then; omitted also if the kernel does
	// not count per entry. LastDroppedAt is when that last grew; omitted if
	// it dropped nothing.
	Dropped       *CountResponse `json:"dropped,omitempty"`
	LastDroppedAt *time.Time     `json:"last_dropped_at,omitempty"`
}

// handleEnforced registers the enforcement endpoint on mux.
func handleEnforced(mux router, info Info, log *slog.Logger) {
	mux.HandleFunc("GET "+EnforcedPath, func(w http.ResponseWriter, r *http.Request) {
		if info.Enforced == nil {
			http.Error(w, "the enforcement backend is not available", http.StatusServiceUnavailable)
			return
		}
		resp, err := info.Enforced(r.Context())
		if err != nil {
			log.Error("listing the enforced entries failed", "error", err)
			http.Error(w, "listing the enforced entries failed; see the obied log", http.StatusInternalServerError)
			return
		}
		resp.Mode, resp.Backend, resp.Entries = info.Mode(), info.EnforceBackend, append([]EnforcedEntry{}, resp.Entries...)
		writeJSON(w, resp, log)
	})
}

// Enforced fetches the entries the enforcement backend applies.
func (c *Client) Enforced(ctx context.Context) (*EnforcedResponse, error) {
	var resp EnforcedResponse
	if err := c.get(ctx, EnforcedPath, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
