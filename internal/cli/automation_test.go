package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/admin/apidoc"
)

// TestNodeAnswersAsDescribed makes every stable call to a running node and
// checks each answer against the committed description, and follows the
// configuration through reloads in the status and the metrics.
func TestNodeAnswersAsDescribed(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path) // #nosec G304 -- a file of the repository or the test.
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	checker, err := apidoc.NewChecker(read(filepath.Join("../..", apidoc.Path)), read("../../documentation/spec/obie-0.1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	allow := filepath.Join(dir, "allow.txt")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil { // #nosec G703 -- the test node's own file.
			t.Fatal(err)
		}
	}
	write(allow, "85.30.0.0/24\n")
	n := newTestNodeWith(t, "  mode: enforce\n", "mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\nallowlist:\n  files: ["+allow+"]\n")
	good := string(read(n.config))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs syncBuffer
	exit := startDaemon(ctx, t, n, &logs.buf, func(ctx context.Context, args []string) int {
		return runDaemonWith(ctx, nil, args, &bytes.Buffer{}, &logs)
	})

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", n.socket)
	}}}
	succeeded := map[string]bool{}
	do := func(call, path, body string, status int) []byte {
		t.Helper()
		method, described, _ := strings.Cut(call, " ")
		if path == "" {
			path = described
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://obied"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Errorf("%s = %d %s, want %d", call, resp.StatusCode, data, status)
		}
		if err := checker.Check(call, resp.StatusCode, resp.Header.Get("Content-Type"), data); err != nil {
			t.Error(err)
		}
		succeeded[call] = succeeded[call] || resp.StatusCode < 300
		return data
	}
	configuration := func() admin.ConfigurationStatus {
		t.Helper()
		var s admin.StatusResponse
		if err := json.Unmarshal(do("GET /v1/status", "", "", 200), &s); err != nil || s.Configuration == nil {
			t.Fatalf("status without the configuration: %v", err)
		}
		return *s.Configuration
	}

	const report = `{"ip":"85.10.0.7","protocol":"ssh","reason":"password_bruteforce","events":3}`
	do("GET /v1/identity", "", "", 200)
	do("GET /v1/peers", "", "", 200)
	do("POST /v1/reports", "", report, 201)
	do("POST /v1/reports", "", report, 200)
	do("POST /v1/reports", "", `{"ip":"10.0.0.1","protocol":"ssh","reason":"x","events":3}`, 422)
	do("POST /v1/reports", "", `{}`, 400)
	do("GET /v1/outgoing", "", "", 200)
	do("GET /v1/outgoing", "/v1/outgoing?withdrawals=x", "", 400)
	do("GET /v1/indicators", "/v1/indicators?limit=1", "", 200)
	do("GET /v1/indicators", "/v1/indicators?limit=x", "", 400)
	do("GET /v1/indicators/{indicator}", "/v1/indicators/85.10.0.7", "", 200)
	do("GET /v1/decisions", "", "", 200)
	do("GET /v1/decisions/{indicator}", "/v1/decisions/85.10.0.7", "", 200)
	do("GET /v1/decisions/{indicator}", "/v1/decisions/x", "", 400)
	do("POST /v1/overrides", "", `{"indicator":"85.10.0.8","action":"force_block","note":"n","ttl_seconds":60}`, 200)
	do("GET /v1/overrides", "", "", 200)
	do("GET /v1/enforced", "", "", 200)
	do("DELETE /v1/overrides/{indicator}", "/v1/overrides/85.10.0.8", "", 200)
	do("DELETE /v1/overrides/{indicator}", "/v1/overrides/85.10.0.8", "", 404)
	do("POST /v1/revocations", "", `{"indicator":"85.10.0.7","reason":"false_positive"}`, 201)
	do("POST /v1/revocations", "", `{"indicator":"85.10.0.7","reason":"false_positive"}`, 404)
	do("POST /v1/revocations", "", `{"all":true,"reason":"node_leaving"}`, 201)
	do("POST /v1/revocations", "", `{"all":true,"indicator":"85.10.0.7","reason":"node_leaving"}`, 400)
	do("POST /v1/erasures", "", `{"indicator":"85.10.0.7"}`, 200)
	do("POST /v1/erasures", "", `{"indicator":"85.10.0.0/23"}`, 400)
	do("POST /v1/erasures", "", `{}`, 400)
	do("POST /v1/blocking/confirm", "", `{}`, 409)
	do("POST /v1/blocking/stop", "", `{"note":"n"}`, 200)
	do("POST /v1/blocking/trial", "", `{"for_seconds":60}`, 200)
	do("GET /v1/blocking", "", "", 200)
	do("POST /v1/blocking/confirm", "", `{}`, 200)
	do("POST /v1/blocking/stop", "", `{"for_seconds":3600}`, 200)
	do("POST /v1/blocking/release", "", `{}`, 200)
	do("GET /v1/summary", "", "", 503) // the backend dryrun counts nothing

	start := configuration()
	if !strings.HasPrefix(start.Digest, "sha256:") || time.Since(start.LoadedAt) > time.Minute || len(start.RestartRequired) != 0 ||
		start.LastReload != nil || start.LastRejected != nil {
		t.Errorf("configuration at start: %+v", start)
	}
	metric := func(want string) {
		t.Helper()
		resp, err := http.Get("http://" + n.metrics + "/metrics") // #nosec G107 -- test daemon URL.
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if body, err := io.ReadAll(resp.Body); err != nil || !strings.Contains(string(body), "\n"+want+"\n") {
			t.Errorf("the metrics have no line %q", want)
		}
	}
	metric("obie_config_last_reload_success 1")

	// Unchanged: the same digest, loaded later.
	do("POST /v1/reload", "", "", 200)
	same := configuration()
	if same.Digest != start.Digest || !same.LoadedAt.After(start.LoadedAt) || same.LastReload == nil || !same.LastReload.Success {
		t.Errorf("after an unchanged reload: %+v", same)
	}

	// Rejected: every problem of the file, its roster and its allow-list.
	write(allow, "nope\n85.30.0.0/33\n")
	write(n.config, strings.Replace(good, "enforce", "enforced", 1)+"decision:\n  quorum: 0\nroster:\n  files: ["+dir+"/none.yaml]\n")
	var rejected admin.RejectedReload
	if err := json.Unmarshal(do("POST /v1/reload", "", "", 422), &rejected); err != nil {
		t.Fatal(err)
	}
	var where []string
	for _, p := range rejected.Problems {
		where = append(where, strings.TrimPrefix(p.File, dir)+" "+p.Key)
	}
	if want := []string{" node.mode", " decision.quorum", "/none.yaml ", "/allow.txt ", "/allow.txt "}; !slices.Equal(where, want) {
		t.Errorf("problems of %q, want %q", where, want)
	}
	bad := configuration()
	if bad.Digest != start.Digest || !bad.LoadedAt.Equal(same.LoadedAt) || bad.LastReload == nil || bad.LastReload.Success ||
		bad.LastRejected == nil || len(bad.LastRejected.Problems) != 5 || bad.LastRejected.Message != rejected.Message {
		t.Errorf("after a rejected reload: %+v", bad)
	}
	metric("obie_config_last_reload_success 0")
	code, stdout, stderr := runObiectl("--socket", n.socket, "reload", "--json")
	if err := json.Unmarshal([]byte(stdout), &rejected); code != ExitFailure || err != nil || len(rejected.Problems) != 5 ||
		!strings.Contains(stderr, "rejected the configuration") {
		t.Errorf("reload --json: exit code %d, %v, %q, %q", code, err, stdout, stderr)
	}
	if _, stdout, _ := runObiectl("--socket", n.socket, "status"); !strings.Contains(stdout, "rejected at 2") {
		t.Errorf("status after a rejected reload:\n%s", stdout)
	}
	code, _, stderr = runObied(t, "--config", n.config, "--check-config")
	if code != ExitInvalidConfig || strings.Count(stderr, "allow.txt:") != 2 || !strings.Contains(stderr, "decision.quorum") {
		t.Errorf("--check-config: exit code %d, %s", code, stderr)
	}

	// A single mistake in an allow-list file also comes with file and line.
	write(n.config, good)
	write(allow, "85.30.0.0/24\nnope\n")
	if err := json.Unmarshal(do("POST /v1/reload", "", "", 422), &rejected); err != nil {
		t.Fatal(err)
	}
	if p := rejected.Problems; len(p) != 1 || p[0].File != allow || p[0].Line != 2 {
		t.Errorf("problems of one bad line: %+v", p)
	}

	// Accepted, with a changed allow-list only, then a setting that waits.
	write(n.config, good)
	write(allow, "85.31.0.0/24\n")
	do("POST /v1/reload", "", "", 200)
	if got := configuration(); got.Digest == start.Digest || got.LastRejected == nil || !got.LastReload.Success {
		t.Errorf("after a changed allow-list file: %+v", got)
	}
	write(allow, "85.30.0.0/24\n")
	write(n.config, good+"log:\n  level: debug\n")
	code, stdout, stderr = runObiectl("--socket", n.socket, "reload", "--json")
	var applied admin.ReloadResponse
	if err := json.Unmarshal([]byte(stdout), &applied); code != ExitOK || err != nil || applied.Digest != start.Digest ||
		!slices.Equal(applied.RestartRequired, []string{"log.level"}) || applied.LoadedAt.IsZero() {
		t.Errorf("reload --json: exit code %d, %v, %q, %q", code, err, stdout, stderr)
	}
	if got := configuration(); got.Digest != applied.Digest || !got.LoadedAt.Equal(applied.LoadedAt) || !slices.Equal(got.RestartRequired, applied.RestartRequired) {
		t.Errorf("status %+v, the reload said %+v", got, applied)
	}
	metric("obie_config_last_reload_success 1")
	if _, stdout, _ := runObiectl("--socket", n.socket, "status"); !strings.Contains(stdout, "needed to apply log.level") || strings.Contains(stdout, "rejected") {
		t.Errorf("status with a setting that waits:\n%s", stdout)
	}

	for _, call := range checker.Calls() {
		if !succeeded[call] && call != "GET /v1/summary" { // its form is checked in package apidoc
			t.Errorf("%s was not tested", call)
		}
	}
	cancel()
	if code := waitExit(t, exit, &logs.buf); code != ExitOK {
		t.Errorf("obied exit code = %d:\n%s", code, logs.String())
	}
}
