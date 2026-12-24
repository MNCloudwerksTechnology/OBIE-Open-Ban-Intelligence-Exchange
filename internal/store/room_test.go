package store

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/dgraph-io/badger/v4"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// two is the agreement of any two publishers.
func two(votes []Vote) bool {
	for i := range votes {
		votes[i].Spare = len(votes) > 2
	}
	return len(votes) >= 2
}

// newRoomDB returns a started store for limit verdicts of the node "own",
// that trusts pubA, pubB and pubC and blocks what two agree on.
func newRoomDB(t testing.TB, clk *clock, limit int) *DB {
	t.Helper()
	return startDB(t, NewMemory(discardLogger(), roomOptions(clk, limit)))
}

func roomOptions(clk *clock, limit int) Options {
	return Options{Now: clk.Now, MaxIndicators: limit, Self: "own", Trusted: []string{pubA, pubB, pubC}, Agreement: two}
}

// holds lists what the store holds: "1a" for the verdict of pubA on
// 85.0.0.1, "2s" for one of a stranger, "3o" for one of this node.
func holds(t testing.TB, db *DB) string {
	t.Helper()
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	names := map[string]string{pubA: "a", pubB: "b", pubC: "c", "own": "o"}
	var out []string
	for key, first := range db.room.first {
		for h := first; h != nil; h = h.next {
			name, ok := names[h.by.id]
			if !ok {
				name = "s"
			}
			out = append(out, strings.TrimPrefix(key, "ipv4:85.0.0.")+name)
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func on(n int) obieproto.Indicator { return ipv4(fmt.Sprintf("85.0.0.%d", n)) }

// TestFullStoreMakesRoom checks which verdict goes for which.
func TestFullStoreMakesRoom(t *testing.T) {
	type put struct {
		publisher string
		n         int
		ttl       time.Duration
	}
	const h = time.Hour
	tests := []struct {
		name  string
		held  []put
		later time.Duration // until the new one comes
		new   put
		want  string // what is held then
	}{
		{"a stranger's verdict never replaces a trusted one", []put{{pubA, 1, h}, {pubB, 2, h}}, 0, put{"stranger", 3, 720 * h}, "1a 2b"},
		{"nor one that waited in vain", []put{{pubA, 1, 9 * h}, {pubB, 2, 9 * h}}, 2 * h, put{"stranger", 3, 720 * h}, "1a 2b"},
		{"among strangers, the one that expires first goes", []put{{"s1", 1, h}, {"s2", 2, 2 * h}, {pubA, 3, h}}, 0, put{"s3", 4, 3 * h}, "2s 3a 4s"},
		{"or is refused", []put{{"s1", 1, 2 * h}, {pubA, 3, h}}, 0, put{"s3", 4, h}, "1s 3a"},
		{"a trusted one replaces a stranger's that expires later", []put{{"s1", 1, 720 * h}, {pubA, 2, h}}, 0, put{pubA, 3, h}, "2a 3a"},
		{"but not a trusted one that another may still support", []put{{pubA, 1, 9 * h}, {pubA, 2, 9 * h}}, h / 2, put{pubA, 3, 10 * h}, "1a 2a"},
		{"unless none did for an hour", []put{{pubA, 1, 9 * h}, {pubA, 2, 9 * h}}, h, put{pubA, 3, 10 * h}, "2a 3a"},
		{"an agreement replaces the newest that stands alone", []put{{pubA, 1, 9 * h}, {pubA, 2, 9 * h}, {pubA, 3, 9 * h}}, 0, put{pubB, 1, h}, "1a 1b 2a"},
		{"but never the one it agrees with", []put{{pubA, 1, 9 * h}, {pubA, 2, 9 * h}}, 0, put{pubB, 2, h}, "2a 2b"},
		{"not even if that is the only one", []put{{pubA, 1, 9 * h}}, 0, put{pubB, 1, h}, "1a"},
		{"nor another agreement", []put{{pubA, 1, h}, {pubB, 1, h}, {pubA, 2, 9 * h}}, 0, put{pubB, 2, 9 * h}, "1a 1b 2a"},
		{"but a third verdict where two are enough", []put{{pubA, 1, 9 * h}, {pubB, 1, 9 * h}, {pubC, 1, h}, {pubA, 2, h}}, 0, put{pubB, 2, h}, "1a 1b 2a 2b"},
		{"a third verdict replaces none", []put{{pubA, 1, h}, {pubB, 1, h}, {pubA, 2, h}}, 0, put{pubC, 1, 9 * h}, "1a 1b 2a"},
		{"an own one replaces what stands alone", []put{{pubA, 1, h}, {pubB, 1, h}, {pubA, 2, 9 * h}}, 0, put{"own", 3, h}, "1a 1b 3o"},
		{"else a block", []put{{pubA, 1, 2 * h}, {pubB, 1, h}}, 0, put{"own", 3, h}, "1a 3o"},
		{"an own one counts for an agreement", []put{{"own", 1, h}, {pubA, 2, h}}, 0, put{pubA, 1, h}, "1a 1o"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clk := newClock()
			db := newRoomDB(t, clk, len(tt.held))
			for _, p := range tt.held {
				mustPut(t, db, verdict(p.publisher, on(p.n), clk.Now(), p.ttl), true)
			}
			clk.Advance(tt.later)
			if _, err := db.Put(verdict(tt.new.publisher, on(tt.new.n), clk.Now(), tt.new.ttl)); err != nil {
				t.Fatal(err)
			}
			if got := holds(t, db); got != tt.want {
				t.Errorf("held = %s, want %s", got, tt.want)
			}
			checkRoom(t, db, clk.Now())
		})
	}
}

// TestHeldIsSmall: the index takes memory for every verdict held.
func TestHeldIsSmall(t *testing.T) {
	if size := unsafe.Sizeof(held{}); size > 64 {
		t.Errorf("held takes %d bytes, want at most 64", size)
	}
}

// TestRevokedVerdictMakesRoomFirst: a verdict that its publisher withdrew
// counts for nothing.
func TestRevokedVerdictMakesRoomFirst(t *testing.T) {
	clk := newClock()
	db := newRoomDB(t, clk, 3)
	withdrawn := verdict(pubB, on(1), clk.Now(), 9*time.Hour)
	for _, ev := range []*obieproto.Event{verdict(pubA, on(1), clk.Now(), 9*time.Hour), withdrawn, verdict(pubA, on(2), clk.Now(), time.Hour)} {
		mustPut(t, db, ev, true)
	}
	mustPut(t, db, revoke(pubB, withdrawn, clk.Now()), true)
	mustPut(t, db, verdict(pubA, on(3), clk.Now(), time.Hour), true)
	if got, want := holds(t, db), "1a 2a 3a"; got != want {
		t.Errorf("held = %s, want %s", got, want)
	}
	checkRoom(t, db, clk.Now())
}

// TestTrustedLossIsReported: the operator learns that trusted publishers'
// verdicts are lost, by a metric and by a warning every ten minutes at most.
func TestTrustedLossIsReported(t *testing.T) {
	clk := newClock()
	var log bytes.Buffer
	db := startDB(t, NewMemory(jsonLogger(&log), roomOptions(clk, 3)))
	count := func(how string) float64 { return testutil.ToFloat64(trustedLossTotal.WithLabelValues(how)) }
	evicted, refused := count(lossEvicted), count(lossRefused)
	for n := range 3 {
		mustPut(t, db, verdict(pubA, on(n), clk.Now(), 9*time.Hour), true)
	}
	mustPut(t, db, verdict("stranger", on(9), clk.Now(), 99*time.Hour), false)
	const warning = "verdicts of trusted publishers are removed or refused"
	if strings.Contains(log.String(), warning) || count(lossRefused) != refused {
		t.Errorf("a stranger's verdict counted as a loss:\n%s", log.String())
	}
	mustPut(t, db, verdict(pubB, on(0), clk.Now(), 9*time.Hour), true) // instead of 2a
	for n := range 5 {
		mustPut(t, db, verdict(pubA, on(20+n), clk.Now(), 9*time.Hour), false)
	}
	if e, r := count(lossEvicted)-evicted, count(lossRefused)-refused; e != 1 || r != 5 {
		t.Errorf("counted %v evicted and %v refused, want 1 and 5", e, r)
	}
	if n := strings.Count(log.String(), warning); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, log.String())
	}
	clk.Advance(trustedLossInterval)
	mustPut(t, db, verdict(pubA, on(30), clk.Now(), 9*time.Hour), false)
	if n := strings.Count(log.String(), warning); n != 2 || !strings.Contains(log.String(), `"removed":0,"refused":6`) {
		t.Errorf("warned %d times, want twice, the second time with 6 refused:\n%s", n, log.String())
	}
}

// checkRoom compares the index with one read anew from the database.
func checkRoom(t testing.TB, db *DB, now time.Time) {
	t.Helper()
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	describe := func(r *room) string {
		var out []string
		total := 0
		for i := range r.queues {
			q := &r.queues[i]
			total += q.Len()
			for at := range q.items {
				if !q.has(q.items[at]) || (at > 0 && q.Less(at, (at-1)/2)) {
					t.Fatalf("queue %d is out of order at %d", i, at)
				}
			}
		}
		queued := 0
		for key, first := range r.first {
			for h := first; h != nil; h = h.next {
				queued += len(queuesOf[h.rank])
				for _, i := range queuesOf[h.rank] {
					if !r.queues[i].has(h) {
						t.Fatalf("%s by %s is not in queue %d", key, h.by.id, i)
					}
				}
				out = append(out, fmt.Sprint(key, " ", h.by.id, " ", h.expires, " ", h.rank, " ", h.by.n))
			}
		}
		if queued != total {
			t.Fatalf("the queues hold %d entries, want %d", total, queued)
		}
		slices.Sort(out)
		return strings.Join(out, "\n")
	}
	got := describe(db.room)
	saved := db.room
	defer func() { db.room = saved }()
	db.room = newRoom(saved.self)
	db.room.trusted, db.room.agree = saved.trusted, saved.agree
	err := db.view(func(txn *badger.Txn) error {
		if n := db.readRoom(txn, now); n != db.Verdicts() {
			t.Errorf("%d verdicts read, %d counted", n, db.Verdicts())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := describe(db.room); got != want {
		t.Fatalf("the index holds\n%s\nthe database\n%s", got, want)
	}
}

// TestRoomFollowsTheDatabase does everything that changes verdicts in random
// order and compares the index with the database after each step.
func TestRoomFollowsTheDatabase(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 190)) // #nosec G404 -- reproducible test data.
	clk := newClock()
	const limit = 40
	opts := roomOptions(clk, limit)
	opts.MaxAge = 200 * time.Minute // shorter than some verdicts live
	db := startDB(t, NewMemory(discardLogger(), opts))
	publishers := []string{pubA, pubB, pubC, "s1", "s2", "s3"}
	var sent []*obieproto.Event
	owns := 0
	for step := range 1200 {
		now := clk.Now()
		switch k := rng.IntN(40); {
		case k < 28:
			ev := verdict(publishers[rng.IntN(len(publishers))], on(rng.IntN(30)), now, time.Duration(1+rng.IntN(300))*time.Minute)
			if rng.IntN(8) == 0 {
				ev.Verdict.SuggestedAction = obieproto.ActionWatch
			}
			if _, err := db.Put(ev); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, ev)
		case k < 29 && owns < limit/4:
			owns++
			mustPut(t, db, verdict("own", on(rng.IntN(30)), now, time.Hour), true)
		case k < 34 && len(sent) > 0:
			v := sent[len(sent)-1-rng.IntN(min(len(sent), 50))]
			if _, err := db.Put(revoke(v.Publisher.PeerID, v, now)); err != nil {
				t.Fatal(err)
			}
		case k < 37:
			clk.Advance(time.Duration(rng.IntN(20)) * time.Minute)
			if err := db.Sweep(clk.Now()); err != nil {
				t.Fatal(err)
			}
		case k < 38 && rng.IntN(3) == 0:
			key := on(rng.IntN(30)).Key()
			if _, err := db.Erase(func(indicator string) bool { return indicator == key }); err != nil {
				t.Fatal(err)
			}
		case k < 38:
			db.SetTrusted(publishers[:1+rng.IntN(4)], two)
		default: // what a failed write undoes
			db.writeMu.Lock()
			for range 3 {
				if h := db.room.victim(newcomer{own: true, key: on(rng.IntN(30)).Key()}, now); h != nil {
					db.room.remove(h, now)
					db.removed = append(db.removed, h)
				}
			}
			for _, h := range db.removed {
				db.room.restore(h, now)
			}
			db.removed = nil
			db.writeMu.Unlock()
		}
		clk.Advance(time.Second)
		if err := db.Sweep(clk.Now()); err != nil {
			t.Fatal(err)
		}
		if held := db.Verdicts(); held > limit {
			t.Fatalf("step %d: %d verdicts held, limit %d", step, held, limit)
		}
		checkRoom(t, db, clk.Now())
	}
	if st := db.Stats(); st.Evicted < 50 || st.Full < 50 {
		t.Errorf("stats = %+v, want many evicted and refused", st)
	}
}

// TestFullStoreAfterRestart: the next start knows what agrees, and gives
// what stands alone its time again.
func TestFullStoreAfterRestart(t *testing.T) {
	clk := newClock()
	dir := t.TempDir()
	db := New(dir, discardLogger(), roomOptions(clk, 4))
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []*obieproto.Event{
		verdict(pubA, on(1), clk.Now(), 9*time.Hour), verdict(pubB, on(1), clk.Now(), 9*time.Hour),
		verdict(pubA, on(2), clk.Now(), 9*time.Hour), verdict("stranger", on(3), clk.Now(), 99*time.Hour),
	} {
		mustPut(t, db, ev, true)
	}
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)
	db = startDB(t, New(dir, discardLogger(), roomOptions(clk, 4)))
	checkRoom(t, db, clk.Now())
	mustPut(t, db, verdict(pubA, on(4), clk.Now(), time.Hour), true) // instead of the stranger's
	mustPut(t, db, verdict(pubA, on(5), clk.Now(), time.Hour), false)
	if got, want := holds(t, db), "1a 1b 2a 4a"; got != want {
		t.Errorf("held = %s, want %s", got, want)
	}
	clk.Advance(matchWindow)
	mustPut(t, db, verdict(pubA, on(6), clk.Now(), time.Hour), true)
	if got, want := holds(t, db), "1a 1b 4a 6a"; got != want && got != "1a 1b 2a 6a" {
		t.Errorf("held = %s, want %s", got, want)
	}
}

// TestStoreShrinksToALoweredLimit: after the operator lowered the limit, new
// verdicts bring the store back within it, and none keeps it above.
func TestStoreShrinksToALoweredLimit(t *testing.T) {
	for _, publisher := range []string{pubA, "stranger"} {
		clk := newClock()
		dir := t.TempDir()
		db := New(dir, discardLogger(), roomOptions(clk, 9))
		if err := db.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		for n := range 9 {
			mustPut(t, db, verdict(pubA, on(n), clk.Now(), 9*time.Hour), true)
		}
		if err := db.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		const limit = 4
		db = startDB(t, New(dir, discardLogger(), roomOptions(clk, limit)))
		for n := range 9 {
			if _, err := db.Put(verdict(publisher, on(20+n), clk.Now(), 9*time.Hour)); err != nil {
				t.Fatal(err)
			}
			checkRoom(t, db, clk.Now())
		}
		if held := db.Verdicts(); held != limit {
			t.Errorf("new ones of %s: %d verdicts held, limit %d", publisher, held, limit)
		}
	}
}

// BenchmarkFullStore measures an on-disk store that holds its default limit
// of 1,000,000 verdicts, half of them two each on an address and half alone:
// a Put that replaces a verdict and one that is refused, the memory of the
// index, and how long a start and a reload take to fill it.
func BenchmarkFullStore(b *testing.B) {
	const limit = DefaultMaxIndicators
	clk := newClock()
	dir := b.TempDir()
	address := func(i int) obieproto.Indicator {
		return ipv4(fmt.Sprintf("%d.%d.%d.%d", 80+i>>24, i>>16&0xff, i>>8&0xff, i&0xff))
	}
	heapInUse := func() float64 {
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return float64(ms.HeapInuse) / (1 << 20)
	}
	db := New(dir, discardLogger(), roomOptions(clk, limit))
	if err := db.Start(context.Background()); err != nil {
		b.Fatal(err)
	}
	put := func(publisher string, i int, ttl time.Duration) {
		if _, err := db.Put(verdict(publisher, address(i), clk.Now(), ttl)); err != nil {
			b.Fatal(err)
		}
	}
	const pairs = limit / 4
	for i := range limit - pairs {
		put(pubA, i, 24*time.Hour+time.Duration(i%7200)*time.Second)
		if i < pairs {
			put(pubB, i, 24*time.Hour)
		}
	}
	if db.Verdicts() != limit {
		b.Fatalf("%d verdicts held, want %d", db.Verdicts(), limit)
	}
	b.Run("replaces", func(b *testing.B) {
		b.ReportAllocs()
		for i := range b.N {
			put(pubB, pairs+(i%pairs), 24*time.Hour)
		}
	})
	b.Run("refused", func(b *testing.B) {
		b.ReportAllocs()
		for i := range b.N {
			put("stranger", 2*limit+i, 24*30*time.Hour)
		}
	})
	db.writeMu.Lock()
	with := heapInUse()
	db.room.reset()
	size := with - heapInUse()
	begin := time.Now()
	err := db.view(func(txn *badger.Txn) error { db.readRoom(txn, clk.Now()); return nil })
	read := time.Since(begin)
	db.writeMu.Unlock()
	if err != nil {
		b.Fatal(err)
	}
	begin = time.Now()
	db.SetTrusted([]string{pubA, pubB, pubC}, two)
	reload := time.Since(begin)
	b.Run("index", func(b *testing.B) {
		b.ReportMetric(size, "MiB")
		b.ReportMetric(read.Seconds(), "s/start")
		b.ReportMetric(reload.Seconds(), "s/reload")
	})
	if err := db.Stop(context.Background()); err != nil {
		b.Fatal(err)
	}
}
