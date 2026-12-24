package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// ReloadPath reloads the configuration (POST without a body) and answers
// once the new one applies (ADR 0045).
const ReloadPath = "/v1/reload"

// ErrReloadRejected marks a *RejectedReload.
var ErrReloadRejected = errors.New("the configuration was rejected")

// RejectedReload is the error of a reload for which the configuration file
// or a file it names is not valid, and the running configuration is kept.
// The endpoint answers it with 422 and this as JSON body.
type RejectedReload struct {
	// Message says why, as text with every problem.
	Message string `json:"error"`
	// Problems are the problems one by one. Of a roster or allow-list file
	// they are the first 20 and the number of the others.
	Problems []ConfigProblem `json:"problems"`
}

func (r *RejectedReload) Error() string { return r.Message }

// Unwrap returns ErrReloadRejected.
func (r *RejectedReload) Unwrap() error { return ErrReloadRejected }

// ConfigProblem is one problem of the configuration.
type ConfigProblem struct {
	// File is the roster or allow-list file the problem is in; omitted for
	// the configuration file itself.
	File string `json:"file,omitempty"`
	// Key is the setting, such as "trust.publishers[1].weight"; omitted if
	// the problem concerns none.
	Key string `json:"key,omitempty"`
	// Line is the line in the file, from 1; omitted if not known.
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// ConfigurationStatus describes the running configuration.
type ConfigurationStatus struct {
	// Digest identifies the running configuration: the values of all its
	// settings, its roster entries and the content of its allow-list files.
	// It is equal after a reload and a restart that change none of them.
	Digest string `json:"digest"`
	// LoadedAt is when it was loaded: at start or by the last accepted
	// reload.
	LoadedAt time.Time `json:"loaded_at"`
	// RestartRequired are the keys whose values in the file, as of the last
	// accepted reload, wait for a restart.
	RestartRequired []string `json:"restart_required"`
	// LastReload is the last reload, accepted or not; omitted if there was
	// none since the start.
	LastReload *ReloadStatus `json:"last_reload,omitempty"`
	// LastRejected is the last reload that was rejected since the start; it
	// stays when a later one is accepted. Omitted if there was none.
	LastRejected *RejectedStatus `json:"last_rejected_reload,omitempty"`
}

// ReloadStatus is the outcome of a reload.
type ReloadStatus struct {
	At time.Time `json:"at"`
	// Success is set if the node accepted the configuration.
	Success bool `json:"success"`
}

// RejectedStatus is a rejected reload and when it was.
type RejectedStatus struct {
	At time.Time `json:"at"`
	RejectedReload
}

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
	// Digest and LoadedAt are those of ConfigurationStatus now.
	Digest   string    `json:"digest"`
	LoadedAt time.Time `json:"loaded_at"`
}

// handleReload registers the reload endpoint on mux.
func handleReload(mux router, info Info, log *slog.Logger) {
	mux.HandleFunc("POST "+ReloadPath, func(w http.ResponseWriter, r *http.Request) {
		if info.Reload == nil {
			http.Error(w, "reloading is not available", http.StatusServiceUnavailable)
			return
		}
		resp, err := info.Reload(r.Context())
		var rejected *RejectedReload
		switch {
		case errors.As(err, &rejected):
			writeJSONStatus(w, http.StatusUnprocessableEntity, rejected, log)
		case err != nil:
			http.Error(w, "the configuration was not reloaded: "+err.Error(), http.StatusServiceUnavailable)
		default:
			writeJSON(w, resp, log)
		}
	})
}

// Reload reloads the node's configuration and waits until it applies. A
// rejection is a *RejectedReload.
func (c *Client) Reload(ctx context.Context) (*ReloadResponse, error) {
	var resp ReloadResponse
	err := c.post(ctx, ReloadPath, nil, &resp)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity {
		var rejected RejectedReload
		if json.Unmarshal([]byte(apiErr.Message), &rejected) != nil || rejected.Message == "" {
			return nil, &RejectedReload{Message: apiErr.Message, Problems: []ConfigProblem{{Message: apiErr.Message}}}
		}
		return nil, &rejected
	}
	if err != nil {
		return nil, err
	}
	return &resp, nil
}
