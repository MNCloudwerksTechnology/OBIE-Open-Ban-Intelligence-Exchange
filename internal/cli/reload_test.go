package cli

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// runObiectl runs obiectl with args.
func runObiectl(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = RunCtl(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// TestReloadAgainstInProcessDaemon: obiectl reload answers with what
// changed, or with every problem of a configuration the node rejects.
func TestReloadAgainstInProcessDaemon(t *testing.T) {
	n := newTestNodeWith(t, "", "mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\n")
	good, err := os.ReadFile(n.config)
	if err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(n.config, []byte(text), 0o600); err != nil { // #nosec G703 -- the test node's own file.
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs syncBuffer
	exit := startDaemon(ctx, t, n, &logs.buf, func(ctx context.Context, args []string) int {
		return runDaemonWith(ctx, nil, args, &bytes.Buffer{}, &logs)
	})

	code, stdout, stderr := runObiectl("--socket", n.socket, "reload")
	if code != ExitOK || stdout != "The node runs with the configuration as it is in the file now.\n" {
		t.Errorf("unchanged: exit code %d, %q, %q", code, stdout, stderr)
	}
	enforcing := strings.Replace(string(good), "node:\n", "node:\n  mode: enforce\n", 1)
	write(enforcing + "decision:\n  quorum: 3\nlog:\n  level: debug\n")
	code, stdout, stderr = runObiectl("--socket", n.socket, "reload")
	if want := "The new configuration applies. Changed: node.mode, decision.quorum\n" +
		"Not applied before a restart (sudo systemctl restart obied): log.level\n"; code != ExitOK || stdout != want {
		t.Errorf("changed: exit code %d, %q, %q; want %q", code, stdout, stderr, want)
	}
	if _, stdout, _ := runObiectl("--socket", n.socket, "status"); !strings.Contains(stdout, "ENFORCE") {
		t.Errorf("status right after the reload:\n%s", stdout)
	}
	write(strings.Replace(enforcing, "enforce", "enforced", 1) + "decision:\n  quorum: -1\n")
	code, stdout, stderr = runObiectl("--socket", n.socket, "reload")
	if code != ExitFailure || stdout != "" || !strings.Contains(stderr, "rejected the configuration and keeps the one it runs with\n  node.mode") ||
		!strings.Contains(stderr, "\n  decision.quorum") {
		t.Errorf("rejected: exit code %d, %q, %q", code, stdout, stderr)
	}
	if _, stdout, _ := runObiectl("--socket", n.socket, "status"); !strings.Contains(stdout, "ENFORCE") {
		t.Errorf("status after a rejected reload:\n%s", stdout)
	}
	cancel()
	if code := waitExit(t, exit, &logs.buf); code != ExitOK {
		t.Errorf("obied exit code = %d:\n%s", code, logs.String())
	}
}

// TestReloadAnswers covers the answers a node in order does not give, and
// that the reload of the unit finds the socket the node recorded.
func TestReloadAnswers(t *testing.T) {
	tests := []struct {
		name   string
		answer http.HandlerFunc
		code   int
		want   string
	}{
		{"older node", http.NotFound, ExitFailure, "the running node is older than obiectl"},
		{"firewall fails", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"applied":["node.mode"],"restart_required":[],"firewall_error":"netlink: boom"}`))
		}, ExitFailure, "the firewall does not match the new configuration yet: netlink: boom"},
		{"many problems", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, strings.Repeat("a: problem\n", 200)+"last: problem", http.StatusUnprocessableEntity)
		}, ExitFailure, "\n  last: problem\n"},
		{"stopping", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the configuration was not reloaded: the node is shutting down", http.StatusServiceUnavailable)
		}, ExitFailure, "was not reloaded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "obie")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(dir) }()
			socket := filepath.Join(dir, "own.sock")
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("POST "+admin.ReloadPath, tt.answer)
			srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
			go func() { _ = srv.Serve(ln) }()
			defer func() { _ = srv.Close() }()

			t.Setenv("RUNTIME_DIRECTORY", dir)
			cfg := config.Default()
			cfg.Admin.Socket = socket
			recordSocket(&cfg, slog.New(slog.DiscardHandler))
			if code, _, stderr := runObiectl("reload"); code != tt.code || !strings.Contains(stderr, tt.want) {
				t.Errorf("exit code %d, stderr %q; want %d, %q", code, stderr, tt.code, tt.want)
			}
		})
	}
}
