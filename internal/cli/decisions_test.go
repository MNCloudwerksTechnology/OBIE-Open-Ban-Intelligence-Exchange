package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

var (
	explainAt    = time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	explainUntil = explainAt.Add(time.Hour)
	explained    = admin.DecisionResponse{
		Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: "203.0.113.7", Scope: "/32"},
		State:     admin.StateBlock, Score: 1.7999999999999998, Threshold: 1.8, Contributors: 2, Quorum: 2,
		ExpiresAt: &explainUntil, Reason: "consensus: score 1.8 >= threshold 1.8, 2 >= quorum 2", EvaluatedAt: explainAt,
		Publishers: []admin.ContributionResponse{
			{PeerID: "12D3KooWAAA", Name: "alpha", Action: "ban", Reason: "password_bruteforce", Protocol: "ssh",
				Weight: 1, Confidence: 0.8, Score: 0.8, Contributes: true, IssuedAt: explainAt.Add(-time.Hour), ExpiresAt: explainUntil},
			{PeerID: "12D3KooWBBB", Action: "watch", Weight: 0.5, Confidence: 1, IssuedAt: explainAt.Add(-time.Hour), ExpiresAt: explainUntil},
			{PeerID: "12D3KooWSSS", Local: true, Action: "ban", Weight: 1, Confidence: 1, Score: 1, Contributes: true,
				IssuedAt: explainAt.Add(-time.Hour), ExpiresAt: explainUntil},
		},
		Sovereignty: &admin.SovereigntyResponse{Applied: true, Note: "no allow-list entry or override applies"},
	}
)

func TestWriteExplanation(t *testing.T) {
	var out bytes.Buffer
	if err := writeExplanation(&out, &explained); err != nil {
		t.Fatal(err)
	}
	want := `Indicator:             ipv4:203.0.113.7
Decision:              block until 2026-09-28T13:00:00Z
Reason:                consensus: score 1.8 >= threshold 1.8, 2 >= quorum 2
Score:                 1.8 (threshold 1.8)
Publishers:            2 (quorum 2)
Local autoblock:       no
Allow-list/overrides:  none apply
Evaluated:             2026-09-28T12:00:00Z

PUBLISHER    PEER ID      ACTION  WEIGHT  CONFIDENCE  SCORE  COUNTS  PROTOCOL  REASON               ISSUED                EXPIRES
alpha        12D3KooWAAA  ban     1       0.8         0.8    yes     ssh       password_bruteforce  2026-09-28T11:00:00Z  2026-09-28T13:00:00Z
-            12D3KooWBBB  watch   0.5     1           0      no      -         -                    2026-09-28T11:00:00Z  2026-09-28T13:00:00Z
(this node)  12D3KooWSSS  ban     1       1           1      yes     -         -                    2026-09-28T11:00:00Z  2026-09-28T13:00:00Z
`
	if out.String() != want {
		t.Errorf("explanation =\n%s\nwant\n%s", out.String(), want)
	}

	// Groups show where they are used.
	out.Reset()
	grouped := explained
	grouped.State, grouped.ExpiresAt, grouped.GroupsPreventedBlock = admin.StateNone, nil, true
	grouped.Publishers = slices.Clone(explained.Publishers)
	grouped.Publishers[0].Group, grouped.Publishers[1].Group = "north", "north"
	at := time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC)
	grouped.FirstReport = &admin.FirstReport{By: admin.ReportedByNode, At: &at}
	grouped.Entry = &admin.EnforcedEntry{Prefix: "203.0.113.0/24", BlockedSince: &at, Dropped: &admin.CountResponse{Packets: 12}, LastDroppedAt: &at}
	grouped.Groups = []admin.GroupResponse{{Group: "north", Publishers: 2, Score: 0.8}, {Group: "south", Publishers: 1, Score: 0.7}}
	if err := writeExplanation(&out, &grouped); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Group north:           2 publishers count once, with the highest score 0.8\n",
		"Group south:           1 publisher, score 0.7\n",
		"Block prevented:       yes: it would be blocked if every publisher of a group counted\n",
		"First report:          this node, 2026-09-28T09:00:00Z\n",
		"Firewall entry:        203.0.113.0/24, blocked since 2026-09-28T09:00:00Z, 12 packets dropped, the last by 2026-09-28T09:00:00Z\n",
		"PUBLISHER    GROUP  PEER ID ", "alpha        north  12D3KooWAAA ", "(this node)  -      12D3KooWSSS ",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("explanation with groups lacks %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	none := admin.DecisionResponse{Indicator: explained.Indicator, State: admin.StateNone, Threshold: 1.8, Quorum: 2,
		Reason: "no active verdicts", EvaluatedAt: explainAt}
	if err := writeExplanation(&out, &none); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Decision:         none\n") || !strings.HasSuffix(out.String(), "\nNo active verdicts.\n") {
		t.Errorf("explanation without verdicts =\n%s", out.String())
	}
}

func TestWriteDecisionsTable(t *testing.T) {
	var out bytes.Buffer
	watched := admin.DecisionResponse{Indicator: obieproto.Indicator{Kind: obieproto.KindCIDR, Value: "198.51.100.0/24", Scope: "/24"},
		State: admin.StateNone, Score: 0.5, Contributors: 1, Reason: "below consensus"}
	allowed := admin.DecisionResponse{Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: "85.10.0.1"},
		State: admin.StateAllowed, Reason: "operator force-allow override"}
	if err := writeDecisionsTable(&out, []admin.DecisionResponse{watched, explained, allowed}, 0); err != nil {
		t.Fatal(err)
	}
	want := `Decisions: 3 (1 block, 1 allowed, 1 none)

INDICATOR             STATE    SCORE  PUBLISHERS  EXPIRES               REASON
ipv4:203.0.113.7      block    1.8    2           2026-09-28T13:00:00Z  consensus: score 1.8 >= threshold 1.8, 2 >= quorum 2
ipv4:85.10.0.1        allowed  0      0           -                     operator force-allow override
cidr:198.51.100.0/24  none     0.5    1           -                     below consensus
`
	if out.String() != want {
		t.Errorf("table =\n%s\nwant\n%s", out.String(), want)
	}
	out.Reset()
	if err := writeDecisionsTable(&out, []admin.DecisionResponse{watched, explained, allowed}, 2); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), " operator force-allow override\n\n"+
		"Showing 2 of 3 decisions, blocks first. Narrow them down with --state block, allowed or none. "+
		"See them all with --limit 0, or use --json.\n") || strings.Contains(out.String(), "cidr:198.51.100.0/24") {
		t.Errorf("limited table =\n%s", out.String())
	}
	out.Reset()
	if err := writeDecisionsTable(&out, nil, 100); err != nil || out.String() != "No decisions.\n" {
		t.Errorf("no decisions: %q, %v", out.String(), err)
	}
}

// TestLongListingsStayUsable lists thousands of decisions: a summary comes
// first and a hundred rows follow unless --limit says otherwise.
func TestLongListingsStayUsable(t *testing.T) {
	ds := make([]admin.DecisionResponse, 5000)
	for i := range ds {
		ds[i] = admin.DecisionResponse{Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: fmt.Sprintf("85.%d.%d.1", i/250, i%250)},
			State: admin.StateNone, Reason: "below consensus"}
	}
	ds[4999].State = admin.StateBlock
	var out bytes.Buffer
	if err := writeDecisionsTable(&out, ds, defaultRows); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if lines[0] != "Decisions: 5000 (1 block, 0 allowed, 4999 none)" || !strings.HasPrefix(lines[3], "ipv4:85.19.249.1  block") ||
		len(lines) != 3+defaultRows+2 || lines[len(lines)-1] != "Showing 100 of 5000 decisions, blocks first. "+
		"Narrow them down with --state block, allowed or none. See them all with --limit 0, or use --json." {
		t.Errorf("%d lines, first %q, fourth %q, last %q", len(lines), lines[0], lines[3], lines[len(lines)-1])
	}
	out.Reset()
	if err := writeDecisionsTable(&out, ds, 0); err != nil || strings.Count(out.String(), "\n") != 3+5000 {
		t.Errorf("--limit 0: %d lines, %v", strings.Count(out.String(), "\n"), err)
	}
}

func TestExplainUsage(t *testing.T) {
	for name, tc := range map[string]struct {
		args   []string
		code   int
		stderr string
	}{
		"no argument":    {[]string{"explain"}, ExitUsage, "missing the address or range"},
		"two arguments":  {[]string{"explain", "203.0.113.7", "203.0.113.8"}, ExitUsage, "expects one address or range, got 2 arguments"},
		"unknown flag":   {[]string{"explain", "--yaml", "203.0.113.7"}, ExitUsage, "unknown flag --yaml"},
		"flag after arg": {[]string{"explain", "203.0.113.7", "--yaml"}, ExitUsage, "unknown flag --yaml"},
		"not running":    {[]string{"explain", "203.0.113.7"}, ExitFailure, "obied is not running"},
		"decisions arg":  {[]string{"decisions", "block"}, ExitUsage, `unexpected argument "block"`},
		"decisions down": {[]string{"decisions"}, ExitFailure, "obied is not running"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := append([]string{"--socket", "/nonexistent/obie.sock"}, tc.args...)
			if code := RunCtl(args, &stdout, &stderr); code != tc.code || !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("exit code = %d, stderr %q; want %d containing %q", code, stderr.String(), tc.code, tc.stderr)
			}
		})
	}
}

// putVerdicts stores verdicts in the database of a node that is not
// running, as the mesh and local detection would.
func putVerdicts(t *testing.T, stateDir string, events ...*obieproto.Event) {
	t.Helper()
	db := store.New(filepath.Join(stateDir, "db"), slog.New(slog.NewTextHandler(io.Discard, nil)), store.Options{})
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Stop(context.Background()) }()
	for _, ev := range events {
		if ok, err := db.Put(ev); err != nil || !ok {
			t.Fatalf("Put: %v, %v", ok, err)
		}
	}
}

func banVerdict(id, publisher, value string, confidence float64) *obieproto.Event {
	return &obieproto.Event{
		ID:        id,
		Spec:      obieproto.Spec,
		Type:      obieproto.TypeVerdict,
		IssuedAt:  obieproto.NewTimestamp(time.Now().Add(-time.Minute)),
		Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: value, Scope: "/32"},
		Protocol:  "ssh",
		Evidence:  &obieproto.Evidence{Events: 5, Reason: "password_bruteforce"},
		Verdict:   &obieproto.Verdict{SuggestedAction: obieproto.ActionBan, Confidence: confidence, TTLSeconds: 3600},
		Publisher: obieproto.Publisher{PeerID: publisher},
	}
}

// TestObiectlExplainAgainstInProcessDaemon stores a local verdict and a
// verdict of a single trusted peer, and a local verdict on an address of
// the built-in allow-list, starts obied and explains them. The benchmarking
// range 198.18.0.0/15 stands in for public addresses: it is not on the
// built-in allow-list.
func TestObiectlExplainAgainstInProcessDaemon(t *testing.T) {
	const peer = "12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd"
	n := newTestNodeWith(t, "", "mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\n"+
		"trust:\n  publishers:\n    - {peer_id: "+peer+", name: seed, weight: 1}\n")
	key, err := identity.Create(n.stateDir, false)
	if err != nil {
		t.Fatal(err)
	}
	putVerdicts(t, n.stateDir,
		banVerdict("01900000-0000-7000-8000-000000000001", key.PeerID(), "198.18.0.7", 0.8),
		banVerdict("01900000-0000-7000-8000-000000000002", peer, "198.18.0.8", 1),
		banVerdict("01900000-0000-7000-8000-000000000003", key.PeerID(), "203.0.113.9", 1))

	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := startDaemon(ctx, t, n, &stderr, func(ctx context.Context, args []string) int {
		return runDaemon(ctx, args, &bytes.Buffer{}, &stderr)
	})
	ctl := func(args ...string) string {
		t.Helper()
		var stdout, ctlStderr bytes.Buffer
		if code := RunCtl(append([]string{"--socket", n.socket}, args...), &stdout, &ctlStderr); code != ExitOK {
			t.Fatalf("obiectl %v: exit code = %d, stderr %q", args, code, ctlStderr.String())
		}
		return stdout.String()
	}

	var local admin.DecisionResponse
	if err := json.Unmarshal([]byte(ctl("explain", "--json", "198.18.0.7")), &local); err != nil {
		t.Fatal(err)
	}
	if local.State != admin.StateBlock || !local.LocalAutoblock || len(local.Publishers) != 1 || !local.Publishers[0].Local ||
		local.Publishers[0].PeerID != key.PeerID() || local.ExpiresAt == nil || local.Sovereignty == nil || local.Sovereignty.Effect != "" {
		t.Errorf("local verdict explanation = %+v", local)
	}
	allowed := ctl("explain", "203.0.113.9")
	for _, want := range []string{"Decision:              allowed\n",
		"Allow-list/overrides:  allow-listed: built-in range 203.0.113.0/24 (documentation (TEST-NET-3))\n"} {
		if !strings.Contains(allowed, want) {
			t.Errorf("allow-listed explanation lacks %q:\n%s", want, allowed)
		}
	}

	single := ctl("explain", "198.18.0.8")
	for _, want := range []string{"Decision:              none\n", "Publishers:            1 (quorum 2)\n",
		"seed       " + peer + "  ban     1       1           1      yes"} {
		if !strings.Contains(single, want) {
			t.Errorf("single peer explanation lacks %q:\n%s", want, single)
		}
	}
	if out := ctl("explain", "198.18.0.1"); !strings.Contains(out, "No active verdicts.") || !strings.Contains(out, "Allow-list/overrides:  none apply\n") {
		t.Errorf("unknown indicator explanation:\n%s", out)
	}

	var blocked admin.DecisionsResponse
	if err := json.Unmarshal([]byte(ctl("decisions", "--state", "block", "--json")), &blocked); err != nil {
		t.Fatal(err)
	}
	if len(blocked.Decisions) != 1 || blocked.Decisions[0].Indicator.Value != "198.18.0.7" {
		t.Errorf("blocked decisions = %+v", blocked.Decisions)
	}
	if out := ctl("decisions", "--state", "allowed"); !strings.Contains(out, "ipv4:203.0.113.9") || strings.Contains(out, "198.18.0") {
		t.Errorf("allowed decisions:\n%s", out)
	}
	if out := ctl("decisions"); !strings.Contains(out, "ipv4:198.18.0.8") || !strings.Contains(out, "ipv4:198.18.0.7") {
		t.Errorf("decisions table:\n%s", out)
	}
	if out := ctl("status"); !strings.Contains(out, "decision   running  yes    -      1 blocked of 3 indicators") ||
		!strings.Contains(out, "enforce    running  yes    -      observing") {
		t.Errorf("status lacks the decision or enforce subsystem:\n%s", out)
	}
	if out := ctl("enforced"); out != "No entries applied: the node is in observe mode.\n" {
		t.Errorf("enforced in observe mode:\n%s", out)
	}

	var stdout, ctlStderr bytes.Buffer
	if code := RunCtl([]string{"--socket", n.socket, "explain", "not-an-ip"}, &stdout, &ctlStderr); code != ExitUsage ||
		!strings.Contains(ctlStderr.String(), `obiectl explain: "not-an-ip" is not an IP address or range`) {
		t.Errorf("explain of an invalid indicator: exit %d, stderr %q", code, ctlStderr.String())
	}

	cancel()
	if code := waitExit(t, exit, &stderr); code != ExitOK {
		t.Fatalf("obied exit code = %d:\n%s", code, stderr.String())
	}
}

// TestWriteExplanationProviderSet: an address a provider set protects is
// explained with the set's name, source and age.
func TestWriteExplanationProviderSet(t *testing.T) {
	for _, tt := range []struct {
		updated time.Time
		stale   bool
		want    string
	}{
		{explainAt.Add(-3 * time.Hour), false, "updated 2026-09-28T09:00:00Z (less than a day ago)\n"},
		{explainAt.Add(-25 * time.Hour), false, "updated 2026-09-27T11:00:00Z (1 day ago)\n"},
		{explainAt.Add(-40 * 24 * time.Hour), true, "updated 2026-08-19T12:00:00Z (40 days ago); older than its max_age, still protected\n"},
		{explainAt.Add(40 * 24 * time.Hour), true, "updated 2026-11-07T12:00:00Z (in the future); its date cannot be right, still protected\n"},
	} {
		d := explained
		d.State = admin.StateAllowed
		d.Sovereignty = &admin.SovereigntyResponse{Applied: true, Effect: "allow", Rule: "allowlist", Source: "set", Match: "203.0.113.0/24",
			Label: "Example CDN", ProviderSet: &admin.ProviderSetResponse{Name: "Example CDN", Source: "https://cdn.example.com/ips",
				UpdatedAt: tt.updated, Stale: tt.stale}}
		var out bytes.Buffer
		if err := writeExplanation(&out, &d); err != nil {
			t.Fatal(err)
		}
		if want := "Provider set:          Example CDN, from https://cdn.example.com/ips, " + tt.want; !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}
