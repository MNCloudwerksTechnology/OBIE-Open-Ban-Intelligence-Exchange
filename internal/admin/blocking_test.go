package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/lifecycle"
)

// TestBlockingEndpoints walks the switch through its states over the API.
func TestBlockingEndpoints(t *testing.T) {
	c := blocking.New(blocking.Options{Dir: t.TempDir(), Configured: config.ModeEnforce, Now: func() time.Time { return started },
		Apply: func(config.Mode, time.Time) {}, Withdraw: func(context.Context) error { return nil },
		Audit: func(audit.Record) {}}, discardLogger())
	info := Info{Blocking: c, Status: func() []lifecycle.Status { return nil }, Mode: func() string { return string(c.Mode()) }}
	h := Handler(info, discardLogger())
	do := func(method, path, body string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	for _, step := range []struct {
		name, method, path, body string
		code                     int
		state                    blocking.State // of a 200
		want                     string         // in the body
	}{
		{"at first", "GET", BlockingPath, "", 200, blocking.StateNormal, `"configured_mode":"enforce"`},
		{"confirm nothing", "POST", BlockingConfirmPath, "{}", 409, "", "there is no trial to confirm"},
		{"stop", "POST", BlockingStopPath, `{"for_seconds":60,"note":"why"}`, 200, blocking.StateStopped, `"note":"why"`},
		{"negative limit", "POST", BlockingStopPath, `{"for_seconds":-1}`, 400, "", "out of range"},
		{"unknown field", "POST", BlockingStopPath, `{"ttl":1}`, 400, "", "invalid JSON body"},
		{"release", "POST", BlockingReleasePath, `{}`, 200, blocking.StateNormal, `"action":"blocking-released"`},
		{"no trial limit", "POST", BlockingTrialPath, `{}`, 400, "", "a trial lasts between"},
		{"trial", "POST", BlockingTrialPath, `{"for_seconds":600}`, 200, blocking.StateTrial, `"origin":"admin-api"`},
		{"confirm", "POST", BlockingConfirmPath, `{}`, 200, blocking.StateNormal, `"action":"blocking-trial-confirmed"`},
		{"wrong method", "GET", BlockingStopPath, "", 405, "", ""},
	} {
		code, body := do(step.method, step.path, step.body)
		if code != step.code || !strings.Contains(body, step.want) {
			t.Errorf("%s: %d %s", step.name, code, body)
		}
		var s blocking.Status
		if code == http.StatusOK && (json.Unmarshal([]byte(body), &s) != nil || s.State != step.state) {
			t.Errorf("%s: %s, want the state %s", step.name, body, step.state)
		}
	}
	if _, body := do("GET", StatusPath, ""); !strings.Contains(body, `"blocking":{"state":"normal"`) {
		t.Errorf("status = %s", body)
	}
	h = Handler(Info{}, discardLogger())
	if code, _ := do("POST", BlockingStopPath, "{}"); code != http.StatusServiceUnavailable {
		t.Errorf("without a switch: %d", code)
	}
}
