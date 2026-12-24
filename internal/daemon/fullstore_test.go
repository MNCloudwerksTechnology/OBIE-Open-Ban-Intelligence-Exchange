package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// TestFullStoreKeepsAgreedBlocks: two trusted publishers report the same
// addresses, one four times as fast as the other, until the store is full
// and long after. What both reported stays blocked, and a publisher without
// trust cannot change that, whatever lifetime its verdicts have.
func TestFullStoreKeepsAgreedBlocks(t *testing.T) {
	const limit, faster = 1000, 4
	const addresses = 8 * limit
	cfg := config.Default()
	cfg.Node.StateDir = t.TempDir()
	cfg.Store.MaxIndicators = limit
	cfg.Trust.Publishers = []config.Publisher{{PeerID: "fast", Name: "fast", Weight: 1}, {PeerID: "slow", Name: "slow", Weight: 1}}
	cfg.Decision.Quorum, cfg.Decision.Threshold = 2, 1.5
	logs := logging.New(io.Discard, slog.LevelInfo)
	ctx := context.Background()
	db := nodeStore(&cfg, "self", logs)
	if err := db.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(ctx) })

	now := time.Now().Add(-time.Minute)
	n := 0
	report := func(publisher string, address int, ttl time.Duration) {
		t.Helper()
		n++
		_, err := db.Put(&obieproto.Event{ID: fmt.Sprintf("01900000-0000-7000-8000-%012x", n), Spec: obieproto.Spec, Type: obieproto.TypeVerdict,
			// The faster one's verdicts are older, so they expire first.
			IssuedAt:  obieproto.NewTimestamp(now.Add(time.Duration(n) * time.Millisecond)),
			Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: fmt.Sprintf("85.0.%d.%d", address>>8, address&0xff), Scope: "/32"},
			Protocol:  "ssh", Evidence: &obieproto.Evidence{Events: 9, Reason: "password_bruteforce"},
			Verdict:   &obieproto.Verdict{SuggestedAction: obieproto.ActionBan, Confidence: 1, TTLSeconds: int64(ttl / time.Second)},
			Publisher: obieproto.Publisher{PeerID: publisher}})
		if err != nil {
			t.Fatal(err)
		}
		if held := db.Verdicts(); held > limit {
			t.Fatalf("the store holds %d verdicts, more than its limit of %d", held, limit)
		}
	}
	policy := decision.NewPolicy("self", cfg.Trust, cfg.Decision)
	blocked := func() map[string]bool {
		t.Helper()
		keys := map[string]bool{}
		for address := range addresses {
			ind := obieproto.Indicator{Kind: obieproto.KindIPv4, Value: fmt.Sprintf("85.0.%d.%d", address>>8, address&0xff), Scope: "/32"}
			events, err := db.ActiveVerdicts(ind.Key(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if decision.Evaluate(ind, events, policy, time.Now()).State == decision.StateBlock {
				keys[ind.Key()] = true
			}
		}
		return keys
	}
	var before map[string]bool
	check := func(when string) {
		t.Helper()
		after := blocked()
		for key := range before {
			if !after[key] {
				t.Fatalf("%s: %s is no longer blocked; %d blocks before, %d now", when, key, len(before), len(after))
			}
		}
		before = after
	}
	for address := range addresses {
		report("fast", address, 24*time.Hour)
		if address%faster == 0 {
			report("slow", address/faster, 24*time.Hour)
		}
		if address%limit == 0 {
			check(fmt.Sprintf("after %d addresses", address))
		}
	}
	check("at the end")
	if len(before) < limit/2-1 {
		t.Errorf("%d addresses blocked at the end, want the %d that a store of %d verdicts has room for", len(before), limit/2, limit)
	}
	for address := range 2 * limit {
		report(fmt.Sprintf("stranger-%d", address), addresses+address, 30*24*time.Hour)
	}
	check("after a flood without trust")
}
