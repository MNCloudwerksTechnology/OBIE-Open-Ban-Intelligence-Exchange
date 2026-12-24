package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

// TestRetentionOfARunningNode: node.retention reaches the parts that keep
// addresses: the audit log loses its old records, and a verdict lives no
// longer than the node can withdraw it.
func TestRetentionOfARunningNode(t *testing.T) {
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	old := func(age time.Duration, addr string) string {
		return fmt.Sprintf(`{"@timestamp":%q,"event":{"kind":"event","module":"obie","dataset":"obie.audit","action":"local-report"},"source":{"ip":%q},"obie":{"indicator":"ipv4:%s","mode":"enforce"}}`+"\n",
			time.Now().Add(-age).UTC().Format(time.RFC3339Nano), addr, addr)
	}
	if err := os.WriteFile(log, []byte(old(3*time.Hour, "85.10.0.1")+old(30*time.Minute, "85.10.0.2")), 0o600); err != nil {
		t.Fatal(err)
	}
	n := newTestNodeWith(t, "  retention: 2h\n", "mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\naudit:\n  path: "+log+"\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs syncBuffer
	exit := startDaemon(ctx, t, n, &logs.buf, func(ctx context.Context, args []string) int {
		return runDaemonWith(ctx, nil, args, &bytes.Buffer{}, &logs)
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		files, err := filepath.Glob(log + "*")
		if err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		for _, f := range files {
			data, err := os.ReadFile(f) // #nosec G304 -- the test node's audit log.
			if err == nil {
				text.Write(data)
			}
		}
		if !strings.Contains(text.String(), "85.10.0.1") && strings.Contains(text.String(), "85.10.0.2") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the audit log still has %q", text.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	code, stdout, stderr := runObiectl("--socket", n.socket, "report", "--protocol", "ssh", "--reason", "x", "--ttl", "7d", "--json", "85.10.0.3")
	var resp admin.ReportResponse
	if err := json.Unmarshal([]byte(stdout), &resp); code != ExitOK || err != nil {
		t.Fatalf("report: exit code %d, %v\n%s", code, err, stderr)
	}
	if got := resp.Event.Verdict.TTLSeconds; got != 7200 {
		t.Errorf("the verdict lives %d s, want the 2h of node.retention", got)
	}
	cancel()
	if code := waitExit(t, exit, &logs.buf); code != ExitOK {
		t.Errorf("obied exit code = %d:\n%s", code, logs.String())
	}
}
