package gossip

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// TestPublishedCases runs the published test cases against the validator and
// the store of the node, from the files alone, as another implementation
// would.
func TestPublishedCases(t *testing.T) {
	files, err := filepath.Glob("../../documentation/spec/test-cases/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test cases: %v", err)
	}
	for _, file := range files {
		t.Run(strings.TrimSuffix(filepath.Base(file), ".json"), func(t *testing.T) { runCase(t, file) })
	}
}

func runCase(t *testing.T, file string) {
	data, err := os.ReadFile(file) // #nosec G304 -- fixed path below the repository
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Steps []struct {
			Note, Message string
			At            time.Time
			Accept        *bool
			GossipSub     []string
			InEffect      []string `json:"in_effect"`
		}
	}
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	var now time.Time
	db := store.NewMemory(discardLogger(), store.Options{Now: func() time.Time { return now }})
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	v := validator{store: db, metrics: &countingMetrics{}, log: discardLogger(), now: func() time.Time { return now },
		publishers: newLimiter(1000, 1000), peers: newLimiter(1000, 1000), admits: func(string) bool { return true }}
	results := map[pubsub.ValidationResult]string{pubsub.ValidationAccept: "accept", pubsub.ValidationIgnore: "ignore", pubsub.ValidationReject: "reject"}
	indicators := map[string]bool{}
	for i, s := range c.Steps {
		now = s.At
		if s.Message != "" {
			if s.Accept == nil {
				t.Fatalf("step %d has a message and no accept", i+1)
			}
			var ev obieproto.Event
			if json.Unmarshal([]byte(s.Message), &ev) == nil {
				indicators[ev.Indicator.Key()] = true
			}
			want := s.GossipSub
			if *s.Accept {
				want = []string{"accept"}
			}
			got := results[v.validate(context.Background(), peer.ID("forwarder"), &pubsub.Message{Message: &pb.Message{Data: []byte(s.Message)}})]
			if !slices.Contains(want, got) {
				t.Errorf("step %d (%s): %s, want %v", i+1, s.Note, got, want)
			}
		}
		inEffect := []string{}
		for key := range indicators {
			active, err := db.ActiveVerdicts(key, now)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range active {
				inEffect = append(inEffect, a.ID)
			}
		}
		slices.Sort(inEffect)
		slices.Sort(s.InEffect)
		if !slices.Equal(inEffect, s.InEffect) {
			t.Errorf("step %d (%s): in effect are %v, want %v", i+1, s.Note, inEffect, s.InEffect)
		}
	}
}
