package decision

import (
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// TestFirstReport: the first report is the earliest of those that count.
func TestFirstReport(t *testing.T) {
	at := func(v *obieproto.Event, minutes int) *obieproto.Event {
		v.IssuedAt = obieproto.NewTimestamp(t0.Add(time.Duration(minutes) * time.Minute))
		return v
	}
	tests := []struct {
		name     string
		verdicts []*obieproto.Event
		first    map[string]time.Time
		want     Report
	}{
		{"this node", []*obieproto.Event{at(ban(self, 1), -9), at(ban(pubA, 1), -5)}, nil, Report{ReportedByNode, t0.Add(-9 * time.Minute)}},
		{"another node", []*obieproto.Event{at(ban(self, 1), -5), at(ban(pubA, 1), -9)}, nil, Report{ReportedByPeer, t0.Add(-9 * time.Minute)}},
		{"the same second", []*obieproto.Event{at(ban(self, 1), -5), at(ban(pubA, 1), -5)}, nil, Report{ReportedByNode, t0.Add(-5 * time.Minute)}},
		{"another node that repeated it", []*obieproto.Event{at(ban(self, 1), -5), at(ban(pubA, 1), -1)},
			map[string]time.Time{pubA: t0.Add(-time.Hour)}, Report{ReportedByPeer, t0.Add(-time.Hour)}},
		{"a stranger does not count", []*obieproto.Event{at(ban(self, 1), -5), at(ban("12D3KooWStranger", 1), -9)}, nil,
			Report{ReportedByNode, t0.Add(-5 * time.Minute)}},
		{"a watch verdict does not count", []*obieproto.Event{at(ban(self, 1), -5), at(watch(pubA, 1), -9)}, nil,
			Report{ReportedByNode, t0.Add(-5 * time.Minute)}},
		{"nobody", nil, nil, Report{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(target, tt.verdicts, groupPolicy(1.8, nil), t0)
			if got := firstReport(&d, tt.first); got.By != tt.want.By || !got.At.Equal(tt.want.At) {
				t.Errorf("firstReport = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestEngineFirstReport: a block knows its first report although the
// publisher repeated it, also after a restart; a force-block without
// verdicts is the operator's.
func TestEngineFirstReport(t *testing.T) {
	f := newFixture(t, groupPolicy(1.8, nil))
	f.start(t)
	ind := ipv4("203.0.113.9")
	start := f.clock.Now().Truncate(time.Second)
	f.put(t, ind, pubA, 1, 2*time.Hour)
	f.clock.Advance(10 * time.Minute)
	f.put(t, ind, pubA, 1, 2*time.Hour)
	f.put(t, ind, pubB, 1, 2*time.Hour)
	f.engine.processDirty()
	want := Report{By: ReportedByPeer, At: start.UTC()}
	if d, _ := f.engine.Decision(ind.Key()); d.State != StateBlock || d.First != want {
		t.Errorf("kept decision = %+v, want its first report %+v", d, want)
	}
	if d, err := f.engine.Explain(ind); err != nil || d.First != want {
		t.Errorf("Explain = %+v, %v", d.First, err)
	}
	forced := ipv4("203.0.113.10")
	if err := f.store.SetOverride(store.Override{Indicator: forced, Action: store.ForceBlock}); err != nil {
		t.Fatal(err)
	}
	f.engine.processDirty()
	if d, _ := f.engine.Decision(forced.Key()); d.First != (Report{By: ReportedByOperator}) {
		t.Errorf("force-block = %+v", d.First)
	}
	again := New(f.store, groupPolicy(1.8, nil), discardLogger(), Options{Now: f.clock.Now})
	if err := again.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Stop(t.Context()) }()
	if d, _ := again.Decision(ind.Key()); d.First != want {
		t.Errorf("after a restart = %+v", d.First)
	}
}
