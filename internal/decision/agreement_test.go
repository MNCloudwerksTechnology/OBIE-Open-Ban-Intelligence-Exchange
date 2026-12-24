package decision

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// TestAgreeMatchesEvaluate compares Agree, which decides what a full store
// keeps, with the decisions themselves, and Spare with the decision without
// the vote.
func TestAgreeMatchesEvaluate(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 190)) // #nosec G404 -- reproducible test data.
	publishers := []string{self, pubA, pubB, pubC, pubD}
	blocked, spare := 0, 0
	for range 20_000 {
		trust := config.Trust{LocalWeight: float64(rng.IntN(3)) / 2}
		for _, id := range publishers[1:] {
			trust.Publishers = append(trust.Publishers, config.Publisher{PeerID: id, Name: id[len(id)-4:],
				Weight: float64(rng.IntN(5)) / 4, Group: []string{"", "", "g", "h"}[rng.IntN(4)]})
		}
		p := NewPolicy(self, trust, config.Decision{Threshold: float64(1+rng.IntN(8)) / 4, Quorum: 1 + rng.IntN(3),
			MaxTTL: config.Duration(24 * time.Hour), LocalAutoblock: rng.IntN(4) == 0})
		var events []*obieproto.Event
		var votes []store.Vote
		for _, id := range publishers {
			if rng.IntN(3) > 0 {
				confidence := float64(rng.IntN(11)) / 10
				events = append(events, verdict(id, obieproto.ActionBan, confidence, t0, time.Hour))
				votes = append(votes, store.Vote{Publisher: id, Confidence: confidence})
			}
		}
		block := func(events []*obieproto.Event) bool { return Evaluate(target, events, p, t0).State == StateBlock }
		want := block(events)
		if got := p.Agree(votes); got != want {
			t.Fatalf("Agree(%+v) = %v, want %v; policy %+v", votes, got, want, p)
		}
		if !want {
			continue
		}
		blocked++
		for i, v := range votes {
			if v.Publisher == self {
				continue // never makes room
			}
			without := append(append([]*obieproto.Event{}, events[:i]...), events[i+1:]...)
			if v.Spare != block(without) {
				t.Fatalf("Spare of %s = %v, want %v; votes %+v, policy %+v", v.Publisher, v.Spare, !v.Spare, votes, p)
			}
			if v.Spare {
				spare++
			}
		}
	}
	if blocked < 1000 || spare < 1000 {
		t.Errorf("only %d blocks and %d spare votes tried", blocked, spare)
	}
}
