package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
)

// Paths of the blocking switch (ADR 0039): the first reports it, the
// others change it with a BlockingRequest and answer with the state after
// the change.
const (
	BlockingPath        = "/v1/blocking"
	BlockingStopPath    = BlockingPath + "/stop"
	BlockingReleasePath = BlockingPath + "/release"
	BlockingTrialPath   = BlockingPath + "/trial"
	BlockingConfirmPath = BlockingPath + "/confirm"
)

// maxBlockingBody bounds the body of a blocking request.
const maxBlockingBody = 16 << 10

// BlockingRequest is the JSON body of the POST requests; an empty object
// is a stop until it is released, a release or a confirmation.
type BlockingRequest struct {
	// ForSeconds is the time limit of a stop (0: until released) or of a
	// trial (required).
	ForSeconds int64  `json:"for_seconds,omitempty"`
	Note       string `json:"note,omitempty"`
}

// Blocking is the emergency stop and the trial; *blocking.Control
// implements it.
type Blocking interface {
	Status() blocking.Status
	StopBlocking(ctx context.Context, limit time.Duration, note string) (blocking.Status, error)
	Release(ctx context.Context, note string) (blocking.Status, error)
	StartTrial(ctx context.Context, limit time.Duration, note string) (blocking.Status, error)
	Confirm(ctx context.Context, note string) (blocking.Status, error)
}

var _ Blocking = (*blocking.Control)(nil)

// handleBlocking registers the endpoints of the blocking switch on mux.
func handleBlocking(mux *http.ServeMux, info Info, log *slog.Logger) {
	available := func(w http.ResponseWriter) bool {
		if info.Blocking == nil {
			http.Error(w, "the blocking switch is not available", http.StatusServiceUnavailable)
			return false
		}
		return true
	}
	mux.HandleFunc("GET "+BlockingPath, func(w http.ResponseWriter, _ *http.Request) {
		if available(w) {
			writeJSON(w, info.Blocking.Status(), log)
		}
	})
	change := func(path string, do func(ctx context.Context, limit time.Duration, note string) (blocking.Status, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if !available(w) {
				return
			}
			var req BlockingRequest
			if !decodeLimited(w, r, &req, maxBlockingBody) {
				return
			}
			if req.ForSeconds < 0 || req.ForSeconds > MaxTTLSeconds {
				http.Error(w, "invalid request: for_seconds is out of range", http.StatusBadRequest)
				return
			}
			status, err := do(withOrigin(r), time.Duration(req.ForSeconds)*time.Second, req.Note)
			switch {
			case errors.Is(err, blocking.ErrInvalid):
				http.Error(w, err.Error(), http.StatusBadRequest)
			case errors.Is(err, blocking.ErrConflict):
				http.Error(w, err.Error(), http.StatusConflict)
			case err != nil:
				log.Error("changing the blocking switch failed", "path", path, "error", err)
				http.Error(w, "nothing was changed: "+err.Error(), http.StatusInternalServerError)
			default:
				writeJSON(w, status, log)
			}
		})
	}
	change(BlockingStopPath, func(ctx context.Context, limit time.Duration, note string) (blocking.Status, error) {
		return info.Blocking.StopBlocking(ctx, limit, note)
	})
	change(BlockingReleasePath, func(ctx context.Context, _ time.Duration, note string) (blocking.Status, error) {
		return info.Blocking.Release(ctx, note)
	})
	change(BlockingTrialPath, func(ctx context.Context, limit time.Duration, note string) (blocking.Status, error) {
		return info.Blocking.StartTrial(ctx, limit, note)
	})
	change(BlockingConfirmPath, func(ctx context.Context, _ time.Duration, note string) (blocking.Status, error) {
		return info.Blocking.Confirm(ctx, note)
	})
}

// Blocking fetches the state of the blocking switch.
func (c *Client) Blocking(ctx context.Context) (*blocking.Status, error) {
	var resp blocking.Status
	if err := c.get(ctx, BlockingPath, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ChangeBlocking posts req to path, one of the paths above.
func (c *Client) ChangeBlocking(ctx context.Context, path string, req BlockingRequest) (*blocking.Status, error) {
	var resp blocking.Status
	if err := c.post(ctx, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
