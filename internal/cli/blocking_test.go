package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
)

// asRoot makes stop-blocking believe it runs as root, or not.
func asRoot(t *testing.T, root bool) {
	t.Helper()
	orig := runningAsRoot
	runningAsRoot = func() bool { return root }
	t.Cleanup(func() { runningAsRoot = orig })
}

// TestBlockingSwitch runs the stop, its release and the trial against a
// real node: a stop works with an invalid configuration, outlasts a
// restart, and the release applies the blocks valid then.
func TestBlockingSwitch(t *testing.T) {
	fakeTeardown(t, errors.New("only the node touches the firewall here"))
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	n := newTestNodeWith(t, "  mode: enforce\n", "mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\naudit:\n  path: "+auditPath+"\n")
	valid, err := os.ReadFile(n.config)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) {
		if err := os.WriteFile(n.config, data, 0o600); err != nil { // #nosec G703 -- the test's own configuration file.
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	var cancel context.CancelFunc
	var exit <-chan int
	start := func() {
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background()) // #nosec G118 -- stop calls it.
		exit = startDaemon(ctx, t, n, &logs, func(ctx context.Context, args []string) int {
			return runDaemon(ctx, args, &bytes.Buffer{}, &logs)
		})
	}
	stop := func() {
		cancel()
		if code := waitExit(t, exit, &logs); code != ExitOK {
			t.Fatalf("obied exited with %d:\n%s", code, logs.String())
		}
	}
	ctl := func(want string, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := RunCtl(append([]string{"--socket", n.socket}, args...), &stdout, &stderr)
		if code != ExitOK || !strings.Contains(stdout.String(), want) {
			t.Fatalf("obiectl %s: exit %d, lacks %q\n%s%s", strings.Join(args, " "), code, want, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	enforced := func(want string) {
		t.Helper()
		var out string
		eventually(t, "the applied blocks are "+want, func() bool {
			var stdout bytes.Buffer
			RunCtl([]string{"--socket", n.socket, "enforced", "--json"}, &stdout, &bytes.Buffer{})
			var resp admin.EnforcedResponse
			if json.Unmarshal(stdout.Bytes(), &resp) != nil {
				return false
			}
			var got []string
			for _, e := range resp.Entries {
				got = append(got, e.Prefix)
			}
			out = strings.Join(got, " ")
			return out == want
		})
	}
	start()
	ctl("Override set", "block", "85.10.30.1")
	enforced("85.10.30.1/32")

	write([]byte("node: [broken\n"))
	began := time.Now()
	ctl("Blocking is stopped until you release it.", "stop-blocking", "--note", "locked out")
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the stop took %s", took)
	}
	enforced("")
	// The node goes on deciding and explaining.
	ctl("block", "block", "85.10.30.2")
	ctl("force-block override", "explain", "85.10.30.2")
	ctl("Override on 85.10.30.1 removed.", "unoverride", "85.10.30.1")
	write(valid)
	stop()
	start()
	if out := ctl("Blocking:  STOPPED until you release it (", "status"); !strings.Contains(out, "): locked out\n") ||
		!strings.Contains(out, "admin-api") || !strings.Contains(out, "release-blocking") {
		t.Errorf("status =\n%s", out)
	}
	enforced("")
	ctl("the node applies the blocks valid now", "release-blocking", "--note", "fixed")
	enforced("85.10.30.2/32")
	ctl("Last change:  blocking-released (", "status")

	ctl("Blocking on trial until", "try-blocking", "--for", "10m", "--note", "first")
	ctl("ON TRIAL until", "status")
	ctl("Blocking is not stopped: it is on trial", "release-blocking")
	stop()
	start() // a restart ends the trial
	if out := ctl("Blocking:     STOPPED until you release it (", "status"); !strings.Contains(out, "blocking-trial-ended (") {
		t.Errorf("status =\n%s", out)
	}
	ctl("Blocking on trial until", "try-blocking", "--for", "10m")
	ctl(`"action": "blocking-trial-confirmed"`, "confirm-blocking", "--json")
	enforced("85.10.30.2/32")

	var stdout, stderr bytes.Buffer
	if code := RunCtl([]string{"--socket", n.socket, "confirm-blocking"}, &stdout, &stderr); code != ExitFailure ||
		!strings.Contains(stderr.String(), "there is no trial to confirm") {
		t.Errorf("confirm without a trial: exit %d, %s", code, stderr.String())
	}
	stop()
	data, err := os.ReadFile(auditPath) // #nosec G304 -- the test's own audit log.
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for line := range strings.Lines(string(data)) {
		var e struct {
			Event struct{ Action string }
			Obie  struct{ Origin string }
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if a, ok := strings.CutPrefix(e.Event.Action, "blocking-"); ok {
			actions = append(actions, a+" "+e.Obie.Origin)
		}
	}
	want := "stopped admin-api, released admin-api, trial-started admin-api, trial-ended restart, trial-started admin-api, trial-confirmed admin-api"
	if got := strings.Join(actions, ", "); got != want {
		t.Errorf("audit records = %s\nwant %s", got, want)
	}
}

// TestStopWithoutNode: if the node does not answer, root stops blocking
// without it: the table goes, and the stop file keeps the node from
// blocking later.
func TestStopWithoutNode(t *testing.T) {
	hung := filepath.Join(t.TempDir(), "hung.sock")
	l, err := net.Listen("unix", hung) // accepts by the backlog, never answers
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	for name, socket := range map[string]string{"not running": filepath.Join(t.TempDir(), "none.sock"), "hung": hung} {
		t.Run(name, func(t *testing.T) {
			asRoot(t, true)
			calls := fakeTeardown(t, nil)
			dir := t.TempDir()
			orig := configFile
			configFile = writeConfig(t, "node:\n  state_dir: "+dir+"\n  mode: 7\nunknown: {\n")
			t.Cleanup(func() { configFile = orig })
			if name == "not running" { // the file is no YAML at all: name the directory
				configFile = writeConfig(t, "node:\n  state_dir: "+dir+"\n  mode: [7]\nunknown: 1\n")
			}
			var stdout, stderr bytes.Buffer
			args := []string{"--socket", socket, "stop-blocking", "--note", "down"}
			if name == "hung" {
				args = append(args, "--state-dir", dir)
			}
			began := time.Now()
			code := RunCtl(args, &stdout, &stderr)
			if code != ExitOK || *calls != 1 || !strings.Contains(stdout.String(), "Blocking is stopped until you release it.") ||
				!strings.Contains(stderr.String(), "the node does not answer; removed the table inet obie without it") {
				t.Errorf("exit %d, %d teardowns\n%s%s", code, *calls, stdout.String(), stderr.String())
			}
			// Without a table, it does not claim to have removed one.
			var again bytes.Buffer
			if code := RunCtl(args, io.Discard, &again); code != ExitOK || strings.Contains(again.String(), "removed the table") ||
				!strings.Contains(again.String(), "found no table inet obie to remove and wrote ") {
				t.Errorf("without a table: exit %d\n%s", code, again.String())
			}
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("took %s", took)
			}
			data, err := os.ReadFile(filepath.Join(dir, blocking.StopFileName)) // #nosec G304 -- test file.
			if err != nil || string(data) != "note: down\n" {
				t.Errorf("stop file = %q, %v", data, err)
			}
		})
	}
}

// TestStopWithoutNodeAndDisk: a disk that does not answer does not keep the
// blocks in the firewall, and the command says that they may return
// (WP-4192).
func TestStopWithoutNodeAndDisk(t *testing.T) {
	asRoot(t, true)
	calls := fakeTeardown(t, nil)
	orig, release, returned := writeStopFile, make(chan struct{}), make(chan struct{})
	writeStopFile = func(string, time.Time, string) (string, error) {
		defer close(returned)
		<-release
		return "", nil
	}
	t.Cleanup(func() {
		close(release)
		<-returned
		writeStopFile = orig
	})
	var stdout, stderr bytes.Buffer
	began := time.Now()
	code := RunCtl([]string{"--socket", filepath.Join(t.TempDir(), "none.sock"), "stop-blocking", "--state-dir", t.TempDir()}, &stdout, &stderr)
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
	if code != ExitFailure || *calls != 1 || stdout.Len() > 0 || !strings.Contains(stderr.String(), "the disk does not answer") ||
		!strings.Contains(stderr.String(), "nothing is blocked now") {
		t.Errorf("exit %d, %d teardowns\n%s%s", code, *calls, stdout.String(), stderr.String())
	}
}

// TestStopWithoutNodeFails: without root, or if the firewall or the state
// directory refuses, the command says that blocking may go on.
func TestStopWithoutNodeFails(t *testing.T) {
	for name, tt := range map[string]struct {
		root bool
		err  error
		dir  string
		want string
	}{
		"not root":           {root: false, dir: t.TempDir(), want: "needs root"},
		"firewall refuses":   {root: true, err: errors.New("netlink: boom"), dir: t.TempDir(), want: "netlink: boom"},
		"no state directory": {root: true, dir: filepath.Join(t.TempDir(), "none"), want: "the node blocks again once it runs"},
	} {
		t.Run(name, func(t *testing.T) {
			asRoot(t, tt.root)
			fakeTeardown(t, tt.err)
			var stdout, stderr bytes.Buffer
			code := RunCtl([]string{"--socket", filepath.Join(t.TempDir(), "none.sock"), "stop-blocking", "--state-dir", tt.dir}, &stdout, &stderr)
			if code != ExitFailure || !strings.Contains(stderr.String(), tt.want) || stdout.Len() > 0 {
				t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
		})
	}
}

// TestStopOnOlderNode: a node from before the emergency stop would put its
// blocks back, so the command does not claim to have stopped it.
func TestStopOnOlderNode(t *testing.T) {
	asRoot(t, true)
	calls := fakeTeardown(t, nil)
	socket := filepath.Join(t.TempDir(), "old.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	var stdout, stderr bytes.Buffer
	code := RunCtl([]string{"--socket", socket, "stop-blocking"}, &stdout, &stderr)
	if code != ExitFailure || *calls != 0 || stdout.Len() > 0 ||
		!strings.Contains(stderr.String(), "/var/lib/obie/stop-blocking && sudo systemctl restart obied") {
		t.Errorf("exit %d, %d teardowns, stdout %q, stderr %q", code, *calls, stdout.String(), stderr.String())
	}
}

// TestBlockingUsage: the time limits are checked before the node is asked.
func TestBlockingUsage(t *testing.T) {
	for _, args := range [][]string{{"try-blocking"}, {"try-blocking", "--for", "soon"}, {"stop-blocking", "--for", "-1h"},
		{"stop-blocking", "now"}, {"release-blocking", "now"}} {
		var stdout, stderr bytes.Buffer
		if code := RunCtl(args, &stdout, &stderr); code != ExitUsage {
			t.Errorf("%q: exit %d, %s", args, code, stderr.String())
		}
	}
}
