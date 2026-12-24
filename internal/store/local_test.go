package store

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// TestPutLocal: what peers have, and still get, of an address whose verdicts
// stay on this node.
func TestPutLocal(t *testing.T) {
	// A step is "+" for a verdict that is published, "=" for one that stays
	// here, "send" sends what waits, "-" withdraws the last verdict and what
	// PeersHave names.
	for _, tt := range []struct {
		name  string
		steps []string
		want  []string // what is sent, in order
	}{
		{"stays", []string{"=", "send"}, nil},
		{"withdrawn", []string{"=", "-", "send"}, nil},
		{"refreshed and withdrawn", []string{"=", "=", "-", "send"}, nil},
		{"replaces a published one", []string{"+", "send", "="}, []string{"+1"}},
		{"and is withdrawn", []string{"+", "send", "=", "-", "send"}, []string{"+1", "-1"}},
		{"and is refreshed and withdrawn", []string{"+", "send", "=", "=", "-", "send"}, []string{"+1", "-1"}},
		{"replaces one that waits", []string{"+", "=", "send", "-", "send"}, nil},
		{"replaces a refresh that waits", []string{"+", "send", "+", "=", "-", "send"}, []string{"+1", "+2", "-2"}},
		{"published again", []string{"=", "+", "send", "-", "send"}, []string{"+2", "-2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clk := newClock()
			s := newCappedDB(t, clk, 0, pubA)
			names := map[string]string{}
			var verdicts []*obieproto.Event
			put := func(ev *obieproto.Event, name string, fn func(*obieproto.Event) (bool, error)) {
				t.Helper()
				names[ev.ID] = name
				if ok, err := fn(ev); err != nil || !ok {
					t.Fatalf("%s: %v, %v", name, ok, err)
				}
			}
			number := func() string { return strconv.Itoa(len(verdicts)) }
			var sent []string
			for _, step := range tt.steps {
				switch step {
				case "+", "=":
					v := verdict(pubA, ipv4("85.0.0.1"), clk.Now(), time.Hour)
					verdicts = append(verdicts, v)
					fn := s.PutOutgoing
					if step == "=" {
						fn = s.PutLocal
					}
					put(v, step+number(), fn)
				case "send":
					sent = append(sent, drain(t, s, names)...)
				case "-":
					v := verdicts[len(verdicts)-1]
					before, _, err := s.PeersHave(v.ID)
					if err != nil {
						t.Fatal(err)
					}
					put(revoke(pubA, v, clk.Now()), "-"+number(), s.PutOutgoing)
					if i := slices.IndexFunc(verdicts, func(v *obieproto.Event) bool { return v.ID == before }); i >= 0 {
						put(revoke(pubA, verdicts[i], clk.Now()), "-"+strconv.Itoa(1+i), s.PutOutgoing)
					}
				}
			}
			if !slices.Equal(sent, tt.want) {
				t.Errorf("sent %v, want %v", sent, tt.want)
			}
		})
	}
}

// TestCrossings: a waiting event is there after a restart, a verdict that
// went across is remembered without its address until it expires, and an
// erasure removes what no peer has yet.
func TestCrossings(t *testing.T) {
	clk := newClock()
	s := New(t.TempDir(), discardLogger(), Options{Now: clk.Now, Self: pubC})
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	sent := verdict(pubA, ipv4("85.0.0.1"), clk.Now(), time.Hour)
	tried := verdict(pubA, ipv4("85.0.0.1"), clk.Now(), time.Hour)
	waits := verdict(pubB, ipv4("85.0.0.1"), clk.Now(), time.Hour)
	withdrawal := revoke(pubA, sent, clk.Now())
	for _, c := range []struct {
		ev             *obieproto.Event
		waiting, tried bool
	}{{sent, true, true}, {sent, false, true}, {tried, true, true}, {waits, true, false}, {withdrawal, true, false}} {
		if err := s.SaveCrossing(WayOut, c.ev, c.waiting, c.tried); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(s.Stop(context.Background()), s.Start(context.Background())); err != nil {
		t.Fatal(err)
	}
	ids := func() []string {
		t.Helper()
		list, err := s.WaitingCrossings(WayOut)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			out = append(out, c.ID)
		}
		return out
	}
	if got, want := ids(), []string{tried.ID, waits.ID, withdrawal.ID}; !slices.Equal(got, want) {
		t.Errorf("waiting = %v, want %v", got, want)
	}
	if c, err := s.Crossing(WayOut, sent.ID); err != nil || !c.Tried || c.Publisher != pubA || c.Event != nil {
		t.Errorf("Crossing = %+v, %v; want it remembered without the event", c, err)
	}
	if _, err := s.Crossing(WayIn, sent.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the other way: %v, want ErrNotFound", err)
	}

	if _, err := s.Erase(func(key string) bool { return key == "ipv4:85.0.0.1/32" || key == sent.Key() }); err != nil {
		t.Fatal(err)
	}
	if got, want := ids(), []string{tried.ID, withdrawal.ID}; !slices.Equal(got, want) {
		t.Errorf("waiting after the erasure = %v, want %v", got, want)
	}
	if err := s.DropCrossing(WayOut, withdrawal.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Crossing(WayOut, withdrawal.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a dropped crossing: %v", err)
	}
}

// TestCrossingMaxAge: a limit set later also ends what waits to pass, which
// holds an address.
func TestCrossingMaxAge(t *testing.T) {
	clk, ctx, dir := newClock(), context.Background(), t.TempDir()
	s := New(dir, discardLogger(), Options{Now: clk.Now})
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	old := verdict(pubA, ipv4("85.0.0.1"), clk.Now().Add(-25*time.Hour), 48*time.Hour)
	young := verdict(pubA, ipv4("85.0.0.2"), clk.Now().Add(-23*time.Hour), 48*time.Hour)
	for _, ev := range []*obieproto.Event{old, young} {
		if err := s.SaveCrossing(WayOut, ev, true, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	s = New(dir, discardLogger(), Options{Now: clk.Now, MaxAge: 24 * time.Hour})
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop(ctx) }()
	list, err := s.WaitingCrossings(WayOut)
	if err != nil || len(list) != 1 || list[0].ID != young.ID {
		t.Errorf("waiting = %+v, %v; want only %s", list, err, young.ID)
	}
}

// TestPassedCrossingOutlivesMaxAge: what is remembered of a verdict that the
// other peers have names no address, and stays as long as they may count it,
// whatever the retention limit is, also one that is set later: else its
// withdrawal would not follow.
func TestPassedCrossingOutlivesMaxAge(t *testing.T) {
	clk, ctx, dir := newClock(), context.Background(), t.TempDir()
	open := func(maxAge time.Duration) *DB {
		t.Helper()
		s := New(dir, discardLogger(), Options{Now: clk.Now, MaxAge: maxAge})
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	issued := clk.Now().Add(-25 * time.Hour)
	passed := verdict(pubA, ipv4("85.0.0.1"), issued, 10*24*time.Hour)
	tried := verdict(pubA, ipv4("85.0.0.2"), issued, 10*24*time.Hour)
	late := verdict(pubA, ipv4("85.0.0.3"), issued, 10*24*time.Hour)
	save := func(s *DB, ev *obieproto.Event, waiting bool) {
		t.Helper()
		if err := s.SaveCrossing(WayOut, ev, waiting, true); err != nil {
			t.Fatal(err)
		}
	}
	s := open(0)
	save(s, passed, false)
	save(s, tried, true)
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	s = open(24 * time.Hour)
	defer func() { _ = s.Stop(ctx) }()
	save(s, late, false)
	found := 0
	entries(t, s, func(key, _ []byte, expires time.Time) {
		if !bytes.HasPrefix(key, prefixCrossing) {
			return
		}
		found++
		if want := passed.ExpiresAt(); expires.Before(want) || expires.After(want.Add(2*time.Second)) {
			t.Errorf("%q is kept until %s, want %s", key, expires, want)
		}
	})
	if found != 3 {
		t.Errorf("%d crossings are left, want 3", found)
	}
	for _, ev := range []*obieproto.Event{passed, tried, late} {
		if c, err := s.Crossing(WayOut, ev.ID); err != nil || !c.Tried || c.Event != nil || c.Publisher != pubA {
			t.Errorf("Crossing(%s) = %+v, %v; want it remembered without the event", ev.Key(), c, err)
		}
	}
}
