package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

// TestNotify checks what the service manager receives, on a socket in the
// file system and one in the abstract namespace.
func TestNotify(t *testing.T) {
	dir, err := os.MkdirTemp("", "obie") // socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for name, path := range map[string]string{"file": filepath.Join(dir, "notify"), "abstract": "@" + filepath.Join(dir, "notify")} {
		t.Run(name, func(t *testing.T) {
			conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			t.Setenv("NOTIFY_SOCKET", path)
			if err := notify(notifyReady); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 64)
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			n, err := conn.Read(buf)
			if err != nil || string(buf[:n]) != "READY=1" {
				t.Errorf("received %q, %v", buf[:n], err)
			}
		})
	}
	for path, fails := range map[string]bool{"": false, "vsock:2:1": true, filepath.Join(dir, "missing"): true} {
		t.Setenv("NOTIFY_SOCKET", path)
		if err := notify(notifyReady); (err != nil) != fails {
			t.Errorf("NOTIFY_SOCKET=%q: %v", path, err)
		}
	}
}

// TestReloadCalls: a reload call gets the outcome of the reload, once the
// firewall matches it, and is refused when the node stops.
func TestReloadCalls(t *testing.T) {
	f := newReloadFixture(t)
	var settleErr error
	calls := newReloadCalls(func(context.Context) error {
		if f.gate.Mode() != "enforce" {
			t.Errorf("the firewall was settled before the reload: %s", f.gate.Mode())
		}
		return settleErr
	})
	ctx, cancel := context.WithCancel(context.Background())
	early, giveUp := context.WithTimeout(ctx, 20*time.Millisecond)
	defer giveUp()
	if _, err := calls.Reload(early); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("before the node is ready: %v", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); waitForShutdown(ctx, nil, calls, f.rl) }()

	f.next.Node.Mode, f.next.Log.Level = "enforce", "debug"
	resp, err := calls.Reload(ctx)
	if err != nil || strings.Join(resp.Applied, " ") != "node.mode" || strings.Join(resp.RestartRequired, " ") != "log.level" || resp.FirewallError != "" {
		t.Errorf("Reload = %+v, %v", resp, err)
	}
	settleErr = errors.New("netlink: boom")
	if resp, err = calls.Reload(ctx); err != nil || resp.Applied == nil || len(resp.Applied) != 0 || resp.FirewallError != "netlink: boom" {
		t.Errorf("with a failing firewall: %+v, %v", resp, err)
	}
	f.err = errors.New("node.mode: unknown value")
	if _, err = calls.Reload(ctx); !errors.Is(err, admin.ErrReloadRejected) || !errors.Is(err, f.err) || err.Error() != f.err.Error() {
		t.Errorf("rejected: %v", err)
	}
	cancel()
	<-done
	if _, err = calls.Reload(context.Background()); !errors.Is(err, errStopping) {
		t.Errorf("while stopping: %v", err)
	}
}
