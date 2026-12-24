package decision

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// groupPolicy is the default decision of node self, which trusts A to D
// with weight 1 and the groups given by peer ID.
func groupPolicy(threshold float64, groups map[string]string) Policy {
	cfg := config.Default()
	cfg.Decision.Threshold = threshold
	for _, id := range []string{pubA, pubB, pubC, pubD} {
		cfg.Trust.Publishers = append(cfg.Trust.Publishers, config.Publisher{PeerID: id, Name: "n", Weight: 1, Group: groups[id]})
	}
	return NewPolicy(self, cfg.Trust, cfg.Decision)
}

func TestGroupsCountOnce(t *testing.T) {
	ab := map[string]string{pubA: "acme", pubB: "acme", pubC: "acme"}
	tests := []struct {
		name      string
		groups    map[string]string
		threshold float64
		verdicts  []*obieproto.Event
		state     State
		score     float64
		count     int
		prevented bool
		tallies   []GroupTally
	}{
		{"three servers of one group", ab, 1.8, []*obieproto.Event{ban(pubA, 0.8), ban(pubB, 0.9), ban(pubC, 0.7)},
			StateNone, 0.9, 1, true, []GroupTally{{"acme", 3, 0.9}}},
		{"a low threshold does not replace the quorum", ab, 0.5, []*obieproto.Event{ban(pubA, 0.8), ban(pubB, 0.9)},
			StateNone, 0.9, 1, true, []GroupTally{{"acme", 2, 0.9}}},
		{"two servers of different groups", map[string]string{pubA: "acme", pubB: "globex"}, 1.8,
			[]*obieproto.Event{ban(pubA, 0.9), ban(pubB, 0.9)}, StateBlock, 1.8, 2, false, []GroupTally{{"acme", 1, 0.9}, {"globex", 1, 0.9}}},
		{"a group and a publisher without one", ab, 1.8, []*obieproto.Event{ban(pubA, 0.8), ban(pubB, 0.9), ban(pubD, 0.9)},
			StateBlock, 1.8, 2, false, []GroupTally{{"acme", 2, 0.9}}},
		{"without the group it would be no block either", ab, 1.8, []*obieproto.Event{ban(pubA, 0.4), ban(pubB, 0.5)},
			StateNone, 0.5, 1, false, []GroupTally{{"acme", 2, 0.5}}},
		{"the group keeps the score below the threshold", ab, 1.8, []*obieproto.Event{ban(pubA, 0.9), ban(pubB, 0.9), ban(pubD, 0.5)},
			StateNone, 1.4, 2, true, []GroupTally{{"acme", 2, 0.9}}},
		{"a watch verdict of the group does not count", ab, 1.8, []*obieproto.Event{watch(pubA, 1), ban(pubB, 0.6)},
			StateNone, 0.6, 1, false, []GroupTally{{"acme", 1, 0.6}}},
		{"a group named like a peer is another voice", map[string]string{pubA: pubB}, 1.8,
			[]*obieproto.Event{ban(pubA, 0.9), ban(pubB, 0.9)}, StateBlock, 1.8, 2, false, []GroupTally{{pubB, 1, 0.9}}},
		{"no groups", nil, 1.8, []*obieproto.Event{ban(pubA, 0.6), ban(pubB, 0.6), ban(pubC, 0.6)}, StateBlock, 1.8, 3, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(target, tt.verdicts, groupPolicy(tt.threshold, tt.groups), t0)
			if d.State != tt.state || !near(d.Score, tt.score) || d.Contributors != tt.count || d.GroupsPrevented != tt.prevented {
				t.Errorf("Evaluate = %s, score %v of %d, prevented %v (%s); want %s, %v of %d, %v", d.State, d.Score, d.Contributors,
					d.GroupsPrevented, d.Reason, tt.state, tt.score, tt.count, tt.prevented)
			}
			if !reflect.DeepEqual(d.Groups, tt.tallies) {
				t.Errorf("groups = %+v, want %+v", d.Groups, tt.tallies)
			}
			if said := strings.Contains(d.Reason, "without groups it would be a block"); said != tt.prevented {
				t.Errorf("reason = %q", d.Reason)
			}
		})
	}
}

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// TestGroupsDoNotTouchLocal: this node's own verdict counts as before, even
// if the fleet's list puts the node itself in a group.
func TestGroupsDoNotTouchLocal(t *testing.T) {
	cfg := config.Default()
	cfg.Trust.Publishers = []config.Publisher{
		{PeerID: self, Name: "me", Weight: 1, Group: "acme"}, {PeerID: pubA, Name: "a", Weight: 1, Group: "acme"}}
	p := NewPolicy(self, cfg.Trust, cfg.Decision)
	if d := Evaluate(target, []*obieproto.Event{ban(self, 1)}, p, t0); d.State != StateBlock || !d.Autoblock || d.GroupsPrevented {
		t.Errorf("own verdict alone = %+v, want a local autoblock", d)
	}
	p.LocalAutoblock = false
	if d := Evaluate(target, []*obieproto.Event{ban(self, 0.9), ban(pubA, 0.9)}, p, t0); d.State != StateBlock || d.Contributors != 2 {
		t.Errorf("own verdict and one of the group = %+v, want a block of two", d)
	}
}

// TestUngroupedDecidesAsBefore compares the decisions of random verdicts
// without groups with the rule before groups: every publisher counts.
func TestUngroupedDecidesAsBefore(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- test input only.
	for range 2000 {
		p := testPolicy()
		p.Threshold, p.Quorum = 0.2+2*rng.Float64(), 1+rng.IntN(4)
		var vs []*obieproto.Event
		var score float64
		n := 0
		for _, id := range []string{pubA, pubB, pubC, pubD} { // ordered by peer ID
			p.Weights[id] = rng.Float64()
			if rng.IntN(3) > 0 {
				v := ban(id, rng.Float64())
				vs = append(vs, v)
				score += p.Weights[id] * v.Verdict.Confidence
				n++
			}
		}
		block := score >= p.Threshold-scoreTolerance && n >= p.Quorum
		d := Evaluate(target, vs, p, t0)
		if d.Score != score || d.Contributors != n || (d.State == StateBlock) != block || d.GroupsPrevented || d.Groups != nil {
			t.Fatalf("Evaluate = %+v, want score %v of %d, block %v", d, score, n, block)
		}
	}
}

// TestDecideOverrulesGroups: where the operator's rule decides, the groups
// prevented nothing.
func TestDecideOverrulesGroups(t *testing.T) {
	p := groupPolicy(1.8, map[string]string{pubA: "acme", pubB: "acme"})
	vs := []*obieproto.Event{ban(pubA, 1), ban(pubB, 1)}
	if d := Decide(target, vs, p, Rules{}, t0); !d.GroupsPrevented {
		t.Fatalf("Decide = %+v, want it prevented by the group", d)
	}
	for _, action := range []store.Action{store.ForceAllow, store.ForceBlock} {
		r := Rules{Overrides: sovereignty.NewOverrides([]store.Override{{Indicator: target, Action: action}})}
		if d := Decide(target, vs, p, r, t0); d.GroupsPrevented {
			t.Errorf("%s: %+v", action, d)
		}
	}
}

func TestReasonNamesFewGroups(t *testing.T) {
	d := Decision{State: StateNone}
	for _, g := range []string{"a", "b", "c", "d", "e"} {
		d.Groups = append(d.Groups, GroupTally{g, 2, 1})
	}
	want := "; a group counts once: a (2 publishers), b (2 publishers), c (2 publishers), 2 more"
	if got := groupsReason(&d); got != want {
		t.Errorf("groupsReason = %q, want %q", got, want)
	}
}

// TestEngineGroupLimited: what is no block only because of a group is
// streamed once with its contributors, and a change of the groups on a
// reload decides again.
func TestEngineGroupLimited(t *testing.T) {
	grouped := groupPolicy(1.8, map[string]string{pubA: "acme", pubB: "acme", pubC: "acme"})
	f := newFixture(t, grouped)
	var got []Transition
	f.engine.SubscribeTransitions(func(tr Transition) { got = append(got, tr) })
	f.start(t)
	ind := ipv4("203.0.113.9")
	for _, id := range []string{pubA, pubB, pubC} {
		f.put(t, ind, id, 1, time.Hour)
		f.engine.processDirty()
	}
	if len(got) != 1 || got[0].From != StateNone || got[0].Decision.State != StateNone || !got[0].Decision.GroupsPrevented {
		t.Fatalf("transitions = %+v, want one that a group prevented", got)
	}
	if tallies := GroupsOf(got[0].Contributors); !slices.Equal(tallies, []GroupTally{{"acme", 2, 1}}) {
		t.Errorf("contributors = %+v", got[0].Contributors)
	}
	if d, _ := f.engine.Decision(ind.Key()); !d.GroupsPrevented || d.Groups != nil {
		t.Errorf("kept decision = %+v", d)
	}
	f.rec.take()
	f.engine.Reload(groupPolicy(1.8, map[string]string{pubA: "acme", pubB: "acme"}), nil)
	changes := f.rec.take()
	wantChanges(t, changes, "added/reload")
	if tallies := GroupsOf(changes[0].Contributors); !slices.Equal(tallies, []GroupTally{{"acme", 2, 1}}) {
		t.Errorf("block's groups = %+v", tallies)
	}
	f.engine.Reload(grouped, nil)
	wantChanges(t, f.rec.take(), "removed/reload")
	if len(got) != 3 || !got[2].Decision.GroupsPrevented || len(got[2].Contributors) != 3 {
		t.Errorf("transitions = %+v", got)
	}
}
