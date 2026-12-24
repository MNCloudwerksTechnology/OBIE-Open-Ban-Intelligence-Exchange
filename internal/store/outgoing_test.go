package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// drain returns the names of the waiting events in the order they are sent,
// and sends them.
func drain(t *testing.T, s *DB, names map[string]string) []string {
	t.Helper()
	var out []string
	for {
		ev, err := s.NextOutgoing()
		if errors.Is(err, ErrNotFound) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, names[ev.ID])
		if err := s.Sent(ev.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// TestOutgoing: which of this node's events wait, and in which order they
// are sent, for what an operator may do before and after some were sent.
func TestOutgoing(t *testing.T) {
	// A step is "+a" for a verdict on the address a, "-a" for the revocation
	// of the last one; "send" sends one event, "try" hands one out without
	// confirming it was sent, "restart" stops and starts the store.
	for _, tt := range []struct {
		name  string
		steps []string
		// want are the events sent afterwards: verdicts are counted per
		// address.
		want []string
	}{
		{"reports in order", []string{"+a", "+b", "+c"}, []string{"+a1", "+b1", "+c1"}},
		{"withdrawals first", []string{"+a", "+b", "send", "send", "+c", "+d", "-a", "-b"}, []string{"-a1", "-b1", "+c1", "+d1"}},
		{"a verdict withdrawn before it was sent", []string{"+a", "+b", "-a"}, []string{"+b1"}},
		{"a refresh takes the place of the verdict that waits", []string{"+a", "+b", "+a"}, []string{"+a2", "+b1"}},
		{"withdrawn after two refreshes nobody knows", []string{"+a", "+a", "+a", "-a"}, nil},
		{"a refresh of a verdict that was sent, withdrawn", []string{"+b", "+a", "send", "send", "+b", "+a", "-a"},
			[]string{"+a2", "-a2", "+b2"}},
		{"a refresh of a refresh that waits, withdrawn", []string{"+a", "send", "+a", "+a", "-a"}, []string{"+a3", "-a3"}},
		{"handed out, but maybe not sent", []string{"+a", "try", "-a"}, []string{"-a1"}},
		{"refreshed while it is being sent", []string{"+a", "try", "+a", "-a"}, []string{"+a2", "-a2"}},
		{"reported again after a withdrawal that waits", []string{"+a", "send", "-a", "+a"}, []string{"-a1", "+a2"}},
		{"withdrawn twice while the first withdrawal waits", []string{"+a", "send", "-a", "+a", "-a"}, []string{"-a1"}},
		{"a restart keeps what waits and its order", []string{"+a", "send", "+b", "-a", "+c", "restart", "+d"},
			[]string{"-a1", "+b1", "+c1", "+d1"}},
		{"a restart may have lost that it was sent", []string{"+a", "restart", "-a"}, []string{"-a1"}},
		{"what was sent stays sent after a restart", []string{"+a", "+b", "send", "restart"}, []string{"+b1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clk := newClock()
			s := New(t.TempDir(), discardLogger(), Options{Now: clk.Now, Self: pubA})
			if err := s.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Stop(context.Background()) })
			names, last, count := map[string]string{}, map[string]*obieproto.Event{}, map[string]int{}
			put := func(ev *obieproto.Event, name string) {
				names[ev.ID] = name
				if ok, err := s.PutOutgoing(ev); err != nil || !ok {
					t.Fatalf("PutOutgoing(%s) = %v, %v", name, ok, err)
				}
			}
			for _, step := range tt.steps {
				addr := step[1:]
				switch {
				case step == "send" || step == "try":
					ev, err := s.NextOutgoing()
					if err == nil && step == "send" {
						err = s.Sent(ev.ID)
					}
					if err != nil {
						t.Fatal(err)
					}
				case step == "restart":
					if err := errors.Join(s.Stop(context.Background()), s.Start(context.Background())); err != nil {
						t.Fatal(err)
					}
				case step[0] == '+':
					count[addr]++
					v := verdict(pubA, ipv4(fmt.Sprintf("85.0.0.%d", addr[0])), clk.Now(), time.Hour)
					last[addr] = v
					put(v, fmt.Sprintf("+%s%d", addr, count[addr]))
				default:
					put(revoke(pubA, last[addr], clk.Now()), fmt.Sprintf("-%s%d", addr, count[addr]))
				}
			}
			waiting := s.Outgoing()
			got := drain(t, s, names)
			if !slices.Equal(got, tt.want) {
				t.Errorf("sent %v, want %v", got, tt.want)
			}
			withdrawals := 0
			for _, name := range tt.want {
				if name[0] == '-' {
					withdrawals++
				}
			}
			if waiting.Withdrawals != withdrawals || waiting.Total() != len(tt.want) || s.Outgoing().Total() != 0 {
				t.Errorf("Outgoing = %+v before and %+v after", waiting, s.Outgoing())
			}
		})
	}
}

// TestOutgoingLeavesOutOthers: neither the events of other nodes nor what
// Put stores waits to be sent, nor does an event past its expiry.
func TestOutgoingLeavesOutOthers(t *testing.T) {
	clk := newClock()
	s := newCappedDB(t, clk, 0, pubA)
	mustPut(t, s, verdict(pubB, ipv4("85.0.0.1"), clk.Now(), time.Hour), true)
	mustPut(t, s, verdict(pubA, ipv4("85.0.0.2"), clk.Now(), time.Hour), true)
	if n := s.Outgoing().Total(); n != 0 {
		t.Errorf("%d events wait after Put", n)
	}
	v := verdict(pubA, ipv4("85.0.0.3"), clk.Now(), time.Hour)
	for range 2 {
		if _, err := s.PutOutgoing(v); err != nil {
			t.Fatal(err)
		}
	}
	if !s.Waiting(v.ID) || s.Outgoing() != (Outgoing{Reports: 1}) {
		t.Errorf("Waiting = %v, Outgoing = %+v after the same event twice", s.Waiting(v.ID), s.Outgoing())
	}
	list, err := s.WaitingEvents(false, 10)
	if err != nil || len(list) != 1 || list[0].ID != v.ID {
		t.Errorf("WaitingEvents = %v, %v", list, err)
	}
	if list, err := s.WaitingEvents(true, 10); err != nil || len(list) != 0 {
		t.Errorf("WaitingEvents(withdrawals) = %v, %v; want none", list, err)
	}
}
