package store

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// stranger returns the peer ID of the n-th publisher nobody trusts.
func stranger(n int) string { return fmt.Sprintf("12D3KooWStranger%034d", n) }

// address returns the n-th of many distinct public addresses.
func address(n int) obieproto.Indicator {
	return ipv4(fmt.Sprintf("85.%d.%d.%d", n>>16&0xff, n>>8&0xff, n&0xff))
}

const testMaxEarly = 20

// newGuestDB returns a started store that trusts pubB and pubC and is the
// node pubA, with room for few verdicts and early revocations.
func newGuestDB(t *testing.T, clk *clock, maxEarly int) *DB {
	t.Helper()
	return startDB(t, NewMemory(discardLogger(), Options{Now: clk.Now, MaxIndicators: 100, MaxEarlyRevocations: maxEarly,
		Self: pubA, Trusted: []string{pubB, pubC}}))
}

// early puts a revocation by publisher of a verdict the store never saw and
// returns that verdict.
func early(t *testing.T, db *DB, clk *clock, publisher string, n int, want bool) *obieproto.Event {
	t.Helper()
	v := verdict(publisher, address(n), clk.Now(), time.Hour)
	r := revoke(publisher, v, clk.Now())
	mustPut(t, db, r, want)
	return v
}

// TestStrangersShareTheEarlyRevocations: withdrawals of unknown verdicts by
// publishers nobody trusts are capped for all of them together, and take no
// room from this node or from trusted publishers, whose withdrawals still
// take effect (WP-4111).
func TestStrangersShareTheEarlyRevocations(t *testing.T) {
	clk := newClock()
	var log bytes.Buffer
	db := NewMemory(jsonLogger(&log), Options{Now: clk.Now, MaxEarlyRevocations: testMaxEarly, Self: pubA, Trusted: []string{pubB, pubC}})
	startDB(t, db)
	before := early(t, db, clk, pubB, 1, true)
	for n := range 10 * testMaxEarly {
		early(t, db, clk, stranger(n), 100+n, n < testMaxEarly)
	}
	if got := keys(t, db, prefixRevoke); got != testMaxEarly+1 {
		t.Errorf("%d early revocations kept, want %d", got, testMaxEarly+1)
	}
	if st := db.Stats(); st.RevokeFull != 9*testMaxEarly {
		t.Errorf("stats = %+v, want %d refused", st, 9*testMaxEarly)
	}
	if n := strings.Count(log.String(), "the most withdrawals"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, log.String())
	}

	after := early(t, db, clk, pubB, 2, true)
	own := early(t, db, clk, pubA, 3, true)
	for _, v := range []*obieproto.Event{before, after, own} {
		mustPut(t, db, v, true)
		if ids := activeIDs(t, db, v.Key(), clk.Now()); len(ids) != 0 {
			t.Errorf("verdict of %s is active although it was withdrawn first", v.Publisher.PeerID)
		}
	}
	if got := testutil.ToFloat64(earlyGauge); got != testMaxEarly+3 {
		t.Errorf("obie_store_early_revocations = %v, want %d", got, testMaxEarly+3)
	}
}

// TestTrustedPublishersHaveTheirOwnRoom: a trusted publisher is capped too,
// but on its own; this node is not.
func TestTrustedPublishersHaveTheirOwnRoom(t *testing.T) {
	clk := newClock()
	db := newGuestDB(t, clk, testMaxEarly)
	for n := range 2 * testMaxEarly {
		early(t, db, clk, pubB, n, n < testMaxEarly)
		early(t, db, clk, pubA, 1000+n, true)
	}
	early(t, db, clk, pubC, 2000, true)
	early(t, db, clk, stranger(0), 2001, true)
}

// TestEarlyRevocationsMakeRoomWhenTheyExpire: the count follows what
// Badger's TTL and a restart leave.
func TestEarlyRevocationsMakeRoomWhenTheyExpire(t *testing.T) {
	dir := t.TempDir()
	opts := Options{MaxEarlyRevocations: 3, Self: pubA}
	db := New(dir, discardLogger(), opts)
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	// put puts a revocation with left of its MaxTTLSeconds.
	put := func(n int, left time.Duration, want bool) {
		t.Helper()
		issued := time.Now().Add(left - obieproto.MaxTTLSeconds*time.Second)
		mustPut(t, db, revoke(stranger(n), verdict(stranger(n), address(n), issued, time.Hour), issued), want)
	}
	put(1, time.Hour, true)
	put(2, 2*time.Second, true)
	put(3, 2*time.Second, true)
	put(4, time.Hour, false)
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	db = startDB(t, New(dir, discardLogger(), opts))
	put(5, time.Hour, false) // counted again at the start
	time.Sleep(3 * time.Second)
	if err := db.Sweep(time.Now()); err != nil {
		t.Fatal(err)
	}
	put(6, time.Hour, true)
	put(7, time.Hour, true)
	put(8, time.Hour, false)
}

// TestSetTrustedMovesEarlyRevocations: whom the operator trusts after a
// reload has room of their own, and who lost the trust shares the
// strangers'.
func TestSetTrustedMovesEarlyRevocations(t *testing.T) {
	clk := newClock()
	db := newGuestDB(t, clk, 3)
	for n := range 3 {
		early(t, db, clk, stranger(n), n, true)
	}
	early(t, db, clk, stranger(0), 10, false)
	db.SetTrusted([]string{stranger(0)}, nil)
	early(t, db, clk, stranger(0), 11, true)
	early(t, db, clk, stranger(3), 12, true) // two strangers' are left
	early(t, db, clk, pubB, 13, false)
}

// TestStrangersCannotGrowTheStore floods a small store with every kind of
// event a stranger can sign: what it keeps must not grow with the events
// (WP-4111).
func TestStrangersCannotGrowTheStore(t *testing.T) {
	const rounds, perRound = 4, 2000
	// Each flood sends event n of a stranger.
	floods := map[string]func(clk *clock, put func(*obieproto.Event), n int){
		"withdrawals of unknown verdicts, new keys": func(clk *clock, put func(*obieproto.Event), n int) {
			put(revoke(stranger(n), verdict(stranger(n), address(n), clk.Now(), time.Hour), clk.Now()))
		},
		"withdrawals of one unknown verdict": func(clk *clock, put func(*obieproto.Event), _ int) {
			v := verdict(stranger(0), address(0), clk.Now(), time.Hour)
			v.ID = "01900000-0000-7000-8000-ffffffffffff"
			put(revoke(stranger(0), v, clk.Now()))
		},
		"withdrawals of verdicts just sent": func(clk *clock, put func(*obieproto.Event), n int) {
			v := verdict(stranger(n), address(n), clk.Now(), time.Hour+time.Duration(n)*time.Second)
			put(v)
			put(revoke(stranger(n), v, clk.Now()))
			put(revoke(stranger(n), v, clk.Now()))
		},
		"withdrawals of another's verdict": func(clk *clock, put func(*obieproto.Event), n int) {
			v := verdict(stranger(0), address(0), clk.Now(), time.Hour)
			put(v)
			put(revoke(stranger(n+1), v, clk.Now()))
		},
		"one verdict renewed": func(clk *clock, put func(*obieproto.Event), _ int) {
			clk.Advance(time.Second)
			put(verdict(stranger(0), address(0), clk.Now(), 24*time.Hour))
		},
		"verdicts on new addresses": func(clk *clock, put func(*obieproto.Event), n int) {
			put(verdict(stranger(n), address(n), clk.Now(), time.Hour+time.Duration(n)*time.Second))
		},
	}
	for name, flood := range floods {
		t.Run(name, func(t *testing.T) {
			clk := newClock()
			db := newGuestDB(t, clk, testMaxEarly)
			trusted := verdict(pubB, ipv4("11.0.0.1"), clk.Now(), 28*24*time.Hour)
			mustPut(t, db, trusted, true)
			var kept [rounds]int
			for round := range rounds {
				for n := range perRound {
					flood(clk, func(ev *obieproto.Event) {
						if _, err := db.Put(ev); err != nil {
							t.Fatal(err)
						}
					}, round*perRound+n)
				}
				kept[round] = keys(t, db, nil)
			}
			// At most three keys per verdict, ended verdict and early
			// revocation, and the seen markers.
			if limit := 3*100 + 2*minMaxEnded + 3*testMaxEarly + minMaxEnded + 10; kept[rounds-1] > limit {
				t.Errorf("keys after each round: %v, want at most %d", kept, limit)
			}
			if kept[rounds-1] > kept[rounds-2] {
				t.Errorf("keys after each round: %v; they still grow", kept)
			}
			if ids := activeIDs(t, db, trusted.Key(), clk.Now()); len(ids) != 1 {
				t.Error("the flood pushed out the verdict of a trusted publisher")
			}
		})
	}
}

// TestSeenMarkersAreBounded: at the limit strangers' events leave no
// marker, and are judged like the first time when they come again.
func TestSeenMarkersAreBounded(t *testing.T) {
	clk := newClock()
	db := newGuestDB(t, clk, testMaxEarly)
	cur := verdict(stranger(0), address(0), clk.Now().Add(time.Minute), time.Hour)
	mustPut(t, db, cur, true)
	var last *obieproto.Event
	for range minMaxEnded + 5 {
		last = verdict(stranger(0), address(0), clk.Now(), time.Hour)
		mustPut(t, db, last, false)
	}
	if got := keys(t, db, prefixSeen); got != minMaxEnded {
		t.Errorf("%d seen markers, want %d", got, minMaxEnded)
	}
	mustPut(t, db, last, false)
	if st := db.Stats(); st.Duplicate != 0 || st.Stale != minMaxEnded+6 {
		t.Errorf("stats = %+v, want the replay judged as stale again", st)
	}
	// A trusted publisher's replays stay duplicates.
	newer := verdict(pubB, address(1), clk.Now().Add(time.Minute), time.Hour)
	stale := verdict(pubB, address(1), clk.Now(), time.Hour)
	mustPut(t, db, newer, true)
	mustPut(t, db, stale, false)
	mustPut(t, db, stale, false)
	if st := db.Stats(); st.Duplicate != 1 {
		t.Errorf("stats = %+v, want 1 duplicate", st)
	}
}

// TestStrangersReplaysStayDuplicates: below the limits a stranger's
// withdrawal and replaced verdict are not judged twice.
func TestStrangersReplaysStayDuplicates(t *testing.T) {
	clk := newClock()
	db := newGuestDB(t, clk, testMaxEarly)
	old := verdict(stranger(0), address(0), clk.Now(), 10*time.Hour)
	cur := verdict(stranger(0), address(0), clk.Now().Add(time.Second), time.Hour)
	r := revoke(stranger(0), cur, clk.Now())
	mustPut(t, db, old, true)
	mustPut(t, db, cur, true)
	mustPut(t, db, r, true)
	for _, ev := range []*obieproto.Event{old, cur, r} {
		mustPut(t, db, ev, false)
	}
	if st := db.Stats(); st.Duplicate != 3 {
		t.Errorf("stats = %+v, want 3 duplicates", st)
	}
	clk.Advance(2 * time.Hour)
	if err := db.Sweep(clk.Now()); err != nil {
		t.Fatal(err)
	}
	mustPut(t, db, old, false) // it does not come back once its successor expired
}
