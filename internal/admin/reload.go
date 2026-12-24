package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
)

// ReloadPath reloads the configuration (POST without a body) and answers
// once the new one applies (ADR 0045).
const ReloadPath = "/v1/reload"

// ErrReloadRejected marks an error of Info.Reload: the configuration file or
// a file it names is not valid, and the running configuration is kept. The
// endpoint answers it with 422 and every problem, as text.
var ErrReloadRejected = errors.New("the configuration was rejected")

// ReloadResponse is the JSON body of POST /v1/reload once the new
// configuration applies.
type ReloadResponse struct {
	// Applied are the keys whose new values took effect.
	Applied []string `json:"applied"`
	// RestartRequired are the keys whose new values need a restart.
	RestartRequired []string `json:"restart_required"`
	// FirewallError says why the firewall does not match the new
	// configuration yet; the node keeps trying. Omitted if it does.
	FirewallError string `json:"firewall_error,omitempty"`
}

// handleReload registers the reload endpoint on mux.
func handleReload(mux *http.ServeMux, info Info, log *slog.Logger) {
	mux.HandleFunc("POST "+ReloadPath, func(w http.ResponseWriter, r *http.Request) {
		if info.Reload == nil {
			http.Error(w, "reloading is not available", http.StatusServiceUnavailable)
			return
		}
		resp, err := info.Reload(r.Context())
		switch {
		case errors.Is(err, ErrReloadRejected):
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		case err != nil:
			http.Error(w, "the configuration was not reloaded: "+err.Error(), http.StatusServiceUnavailable)
		default:
			writeJSON(w, resp, log)
		}
	})
}

// Reload reloads the node's configuration and waits until it applies. A
// rejection is an *APIError with http.StatusUnprocessableEntity.
func (c *Client) Reload(ctx context.Context) (*ReloadResponse, error) {
	var resp ReloadResponse
	if err := c.post(ctx, ReloadPath, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
