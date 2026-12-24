package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/lifecycle"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/version"
)

func TestStatusDaemonNotRunning(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "obie.sock")
	var stdout, stderr bytes.Buffer
	if code := RunCtl([]string{"--socket", socket, "status"}, &stdout, &stderr); code != ExitFailure {
		t.Errorf("exit code = %d, want %d", code, ExitFailure)
	}
	want := "obiectl status: obied is not running: there is no admin socket " + socket + "\n" +
		"  Why:  the node was not started, has stopped, or uses another socket\n" +
		"  Next: start it: sudo systemctl start obied\n" +
		"  Next: if it does not stay up, see why: sudo journalctl -u obied -n 20, or sudo obied self-check\n" +
		"  Next: if it listens on another socket (admin.socket), name that: obiectl --socket <path> status\n"
	if stderr.String() != want || stdout.Len() != 0 {
		t.Errorf("stderr = %q, want %q (stdout %q)", stderr.String(), want, stdout.String())
	}
}

func TestWriteStatusTable(t *testing.T) {
	status := &admin.StatusResponse{
		Version: "v0.1.0", Mode: "enforce", UptimeSeconds: 3723.6, Ready: false,
		Subsystems: map[string]admin.SubsystemStatus{
			"ops":   {State: lifecycle.StateRunning, Ready: true},
			"admin": {State: lifecycle.StateFailed, Error: "boom"},
			"mesh":  {State: lifecycle.StateRunning, Ready: true, Detail: "degraded: 0 peers connected"},
		},
	}
	var out bytes.Buffer
	if err := writeStatusTable(&out, status, "sudo obiectl"); err != nil {
		t.Fatal(err)
	}
	want := `Mode:     ENFORCE (blocks are sent to the enforcer)
Version:  v0.1.0
Uptime:   1h2m3s
Ready:    no

SUBSYSTEM  STATE    READY  ERROR  DETAIL
admin      failed   no     boom   -
mesh       running  yes    -      degraded: 0 peers connected
ops        running  yes    -      -
`
	if out.String() != want {
		t.Errorf("table =\n%s\nwant\n%s", out.String(), want)
	}
	for mode, want := range map[string]string{
		"observe": "Mode:     OBSERVE (decisions are logged, nothing is blocked)\n",
		"shadow":  "Mode:     SHADOW\n",
	} {
		out.Reset()
		status.Mode = mode
		if err := writeStatusTable(&out, status, "sudo obiectl"); err != nil || !strings.HasPrefix(out.String(), want) {
			t.Errorf("mode %s: %q, %v", mode, out.String(), err)
		}
	}
	// A backend that blocks nothing must not look as if it did; in observe
	// mode the backend does not matter.
	for _, tt := range []struct{ mode, backend, want string }{
		{"enforce", "nftables", "Mode:     ENFORCE (blocks are sent to the enforcer)\n"},
		{"enforce", "dryrun", "Mode:     ENFORCE, but nothing is blocked (enforce.backend: dryrun only logs the blocks)\n"},
		{"observe", "dryrun", "Mode:     OBSERVE (decisions are logged, nothing is blocked)\n"},
	} {
		out.Reset()
		status.Mode, status.EnforceBackend = tt.mode, tt.backend
		if err := writeStatusTable(&out, status, "sudo obiectl"); err != nil || !strings.HasPrefix(out.String(), tt.want) {
			t.Errorf("mode %s with %s: %q, %v", tt.mode, tt.backend, out.String(), err)
		}
	}
}

func TestOutgoingLine(t *testing.T) {
	for _, tt := range []struct {
		name string
		o    *admin.OutgoingStatus
		want string
	}{
		{"a node without it", nil, ""},
		{"nothing waits", &admin.OutgoingStatus{Peers: 2}, ""},
		{"a burst", &admin.OutgoingStatus{Withdrawals: 500, Reports: 1, Seconds: 62.4, Peers: 2},
			"500 withdrawals and 1 report to the peers, sent within about 1m2s"},
		{"almost done", &admin.OutgoingStatus{Withdrawals: 1, Seconds: 0.1, Peers: 1},
			"1 withdrawal and 0 reports to the peers, sent within about 1s"},
		{"no peer", &admin.OutgoingStatus{Reports: 3, Seconds: 0}, "0 withdrawals and 3 reports to the peers, until a peer is connected"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := outgoingLine(tt.o); got != tt.want {
				t.Errorf("outgoingLine = %q, want %q", got, tt.want)
			}
		})
	}
	var out bytes.Buffer
	status := &admin.StatusResponse{Mode: "observe", Outgoing: &admin.OutgoingStatus{Reports: 3}}
	if err := writeStatusTable(&out, status, "sudo obiectl"); err != nil || !strings.Contains(out.String(), "Waiting:  0 withdrawals and 3 reports") {
		t.Errorf("status = %s, %v", out.String(), err)
	}
}

func TestStatusWriteError(t *testing.T) {
	n := newTestNode(t, "")
	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := startDaemon(ctx, t, n, &stderr, func(ctx context.Context, args []string) int {
		return runDaemon(ctx, args, &bytes.Buffer{}, &stderr)
	})
	defer func() { cancel(); waitExit(t, exit, &stderr) }()

	var ctlStderr bytes.Buffer
	if code := RunCtl([]string{"--socket", n.socket, "status"}, failingWriter{}, &ctlStderr); code != ExitIOError {
		t.Errorf("exit code = %d, want %d (stderr %q)", code, ExitIOError, ctlStderr.String())
	}
}

// TestObiectlStatusAgainstInProcessDaemon starts obied in-process on a
// temporary socket and queries it through the obiectl code path.
func TestObiectlStatusAgainstInProcessDaemon(t *testing.T) {
	n := newTestNode(t, "  mode: enforce\n")
	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := startDaemon(ctx, t, n, &stderr, func(ctx context.Context, args []string) int {
		return runDaemon(ctx, args, &bytes.Buffer{}, &stderr)
	})

	t.Run("json", func(t *testing.T) {
		var stdout, ctlStderr bytes.Buffer
		if code := RunCtl([]string{"--socket", n.socket, "status", "--json"}, &stdout, &ctlStderr); code != ExitOK {
			t.Fatalf("exit code = %d, stderr %q", code, ctlStderr.String())
		}
		var got admin.StatusResponse
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, stdout.String())
		}
		if got.Version != version.Version || got.Mode != "enforce" || !got.Ready {
			t.Errorf("status = %+v", got)
		}
		if got.UptimeSeconds < 0 || time.Since(got.StartedAt) > time.Minute {
			t.Errorf("implausible uptime %v / start %v", got.UptimeSeconds, got.StartedAt)
		}
		for _, name := range []string{store.Name, admin.Name, "ops", "mesh"} {
			if s := got.Subsystems[name]; s.State != lifecycle.StateRunning || !s.Ready {
				t.Errorf("subsystem %s = %+v, want running and ready", name, s)
			}
		}
	})
	t.Run("table", func(t *testing.T) {
		var stdout, ctlStderr bytes.Buffer
		if code := RunCtl([]string{"--socket=" + n.socket, "status"}, &stdout, &ctlStderr); code != ExitOK {
			t.Fatalf("exit code = %d, stderr %q", code, ctlStderr.String())
		}
		for _, want := range []string{"Version:  dev\n", "Mode:     ENFORCE, but nothing is blocked (enforce.backend: dryrun only logs the blocks)\n", "Ready:    yes\n",
			"admin      running  yes    -      -\n", "ops        running  yes    -      -\n",
			"mesh       running  yes    -      degraded: 0 peers connected (0/0 bootstrap peers)\n",
			"store      running  yes    -      -\n"} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("table lacks %q:\n%s", want, stdout.String())
			}
		}
	})

	cancel()
	if code := waitExit(t, exit, &stderr); code != ExitOK {
		t.Fatalf("obied exit code = %d:\n%s", code, stderr.String())
	}
	var stdout, ctlStderr bytes.Buffer
	if code := RunCtl([]string{"--socket", n.socket, "status"}, &stdout, &ctlStderr); code != ExitFailure ||
		!strings.Contains(ctlStderr.String(), "obied is not running") {
		t.Errorf("after shutdown: exit %d, stderr %q", code, ctlStderr.String())
	}
}
