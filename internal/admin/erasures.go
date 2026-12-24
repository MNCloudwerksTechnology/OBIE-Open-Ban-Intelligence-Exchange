package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
)

// ErasuresPath erases an address or range everywhere on this node (ADR 0051).
const ErasuresPath = "/v1/erasures"

// ErasureTimeout bounds an erasure: every kept audit log is searched, also
// the compressed ones.
const ErasureTimeout = 10 * time.Minute

// AuditNotErased starts the answer to an erasure that removed the address
// everywhere but from the audit log, whose disk is full or read-only.
const AuditNotErased = "the address is still in the audit log: "

// The widest ranges that can be erased at once.
const (
	minEraseBits4 = 24
	minEraseBits6 = 48
)

// ErasureRequest is the JSON body of POST /v1/erasures.
type ErasureRequest struct {
	// Indicator is an address, a CIDR range or an indicator key. A range is
	// erased with every address and range inside it.
	Indicator string `json:"indicator"`
}

// ErasureResponse counts what was removed.
type ErasureResponse struct {
	// Withdrawn counts this node's active verdicts, which were withdrawn from
	// the peers first; Waiting the events about the address that are still to
	// be sent, and are erased once they were.
	Withdrawn int `json:"withdrawn"`
	Waiting   int `json:"waiting"`
	// Verdicts counts the latest verdict of each publisher, EndedVerdicts
	// those kept after they ended, Events the signed events as they were
	// received or issued, and EarlyRevocations the revocations of a verdict
	// the node never got.
	Verdicts         int `json:"verdicts"`
	EndedVerdicts    int `json:"ended_verdicts"`
	Events           int `json:"events"`
	EarlyRevocations int `json:"early_revocations"`
	// Overrides counts the operator's overrides, in effect or expired.
	Overrides int `json:"overrides"`
	// Blocks counts the blocks kept with what they dropped.
	Blocks int `json:"blocks"`
	// AuditRecords counts the records removed from the audit log and the
	// files it was moved to.
	AuditRecords int `json:"audit_records"`
	// NotSearched names the audit logs the node could not search, and why.
	NotSearched []string `json:"not_searched"`
	// Allowlisted names the entries of the allow-list that cover the address.
	// They stay: they protect it from being blocked.
	Allowlisted []string `json:"allowlisted"`
	// Warning says what went wrong after the address was erased; empty if
	// nothing did.
	Warning string `json:"warning,omitempty"`
}

// Eraser erases every address and range that p contains.
type Eraser interface {
	Erase(ctx context.Context, p netip.Prefix) (ErasureResponse, error)
}

// Check checks the request and returns the range to erase.
func (req *ErasureRequest) Check() (netip.Prefix, error) {
	if req.Indicator == "" {
		return netip.Prefix{}, errors.New("indicator: missing; give the address or range to erase")
	}
	ind, err := ParseIndicator(req.Indicator)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("indicator: %w", err)
	}
	p, err := sovereignty.PrefixOf(ind)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("indicator: %w", err)
	}
	least := minEraseBits4
	if p.Addr().Is6() {
		least = minEraseBits6
	}
	if p.Bits() < least {
		return netip.Prefix{}, fmt.Errorf("indicator: %s is too wide to be erased at once; the widest range is a /%d", p, least)
	}
	return p, nil
}

// handleErasures registers the endpoint on mux.
func handleErasures(mux router, info Info, log *slog.Logger) {
	mux.HandleFunc("POST "+ErasuresPath, func(w http.ResponseWriter, r *http.Request) {
		var req ErasureRequest
		if !decodeRequest(w, r, &req) {
			return
		}
		p, err := req.Check()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if info.Eraser == nil {
			http.Error(w, "erasing addresses is not available", http.StatusServiceUnavailable)
			return
		}
		// The audit logs may take longer to search than other calls take; a
		// writer without deadlines needs none extended.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(ErasureTimeout))
		// Once begun, it is finished, whether or not the caller waits.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(withOrigin(r)), ErasureTimeout)
		defer cancel()
		resp, err := info.Eraser.Erase(ctx, p)
		if err != nil {
			writeServiceError(w, "erasing the address", err, log)
			return
		}
		writeJSON(w, resp, log)
	})
}

// Erase erases an address or range on the node.
func (c *Client) Erase(ctx context.Context, req ErasureRequest) (*ErasureResponse, error) {
	var resp ErasureResponse
	if err := c.post(ctx, ErasuresPath, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
