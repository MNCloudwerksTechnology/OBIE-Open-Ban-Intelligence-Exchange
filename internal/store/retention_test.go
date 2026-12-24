package store

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dgraph-io/badger/v4"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// entries calls fn with everything in the database.
func entries(t *testing.T, db *DB, fn func(key, value []byte, expires time.Time)) {
	t.Helper()
	err := db.view(func(txn *badger.Txn) error {
		it := txn.NewIterator(badger.DefaultIteratorOptions)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			value, err := it.Item().ValueCopy(nil)
			if err != nil {
				return err
			}
			var expires time.Time
			if at := it.Item().ExpiresAt(); at > 0 {
				expires = time.Unix(int64(at), 0) // #nosec G115 -- a Unix time the store wrote.
			}
			fn(it.Item().KeyCopy(nil), value, expires)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// checkMaxAge fails if anything in the database is older than limit at now,
// or would be before Badger forgets it.
func checkMaxAge(t *testing.T, db *DB, now time.Time, limit time.Duration) {
	t.Helper()
	entries(t, db, func(key, value []byte, expires time.Time) {
		var issued time.Time
		var v struct {
			Event    *obieproto.Event `json:"event"`
			IssuedAt *time.Time       `json:"issued_at"`
			At       *time.Time       `json:"at"`
			Expires  *time.Time       `json:"expires_at"`
		}
		_ = json.Unmarshal(value, &v)
		switch {
		case bytes.HasPrefix(key, prefixExpiry), bytes.HasPrefix(key, []byte("m/")):
			return // names a record that is checked
		case v.Event != nil:
			issued = v.Event.IssuedAt.Time
		case v.IssuedAt != nil:
			issued = *v.IssuedAt
		case v.At != nil:
			issued = *v.At
		case v.Expires != nil: // an override counts from its expiry
			issued = *v.Expires
		default: // a marker, which knows no time
			issued = now
		}
		if !now.Before(issued.Add(limit)) {
			t.Errorf("%q from %s is older than %s", key, issued, limit)
		}
		if expires.IsZero() || expires.After(issued.Add(limit)) {
			t.Errorf("%q from %s is kept until %s, longer than %s", key, issued, expires, limit)
		}
	})
}

// fill puts verdicts issued age ago in every state a store keeps, on
// addresses in 11.0.<n>.0/24, and returns the active one.
func fill(t *testing.T, db *DB, n string, issued time.Time) *obieproto.Event {
	t.Helper()
	on := func(host string) obieproto.Indicator { return ipv4("11.0." + n + "." + host) }
	const ttl = 30 * 24 * time.Hour
	active := verdict(pubA, on("1"), issued, ttl)
	mustPut(t, db, active, true)
	mustPut(t, db, verdict(pubB, on("1"), issued, ttl), true)
	gone := verdict(pubB, on("2"), issued, ttl)
	mustPut(t, db, gone, true)
	mustPut(t, db, revoke(pubB, gone, issued), true)
	early := verdict(pubB, on("3"), issued, ttl)
	mustPut(t, db, revoke(pubB, early, issued), true)
	mustPut(t, db, verdict(pubB, on("4"), issued.Add(-time.Second), ttl), true)
	mustPut(t, db, verdict(pubB, on("4"), issued.Add(-2*time.Second), ttl), false)
	out := verdict(pubA, on("5"), issued, ttl)
	if _, err := db.PutOutgoing(out); err != nil {
		t.Fatal(err)
	}
	return active
}

// TestMaxAge: with a limit, nothing about an address is older than it: not
// what is stored with it, nor what an earlier run stored without, and a limit
// raised or removed again finds a store in order.
func TestMaxAge(t *testing.T) {
	const limit = 24 * time.Hour
	dir := filepath.Join(t.TempDir(), "db")
	clk := newClock()
	open := func(maxAge time.Duration) *DB {
		return New(dir, discardLogger(), Options{Now: clk.Now, Self: pubA, Trusted: []string{pubB}, MaxAge: maxAge, SweepInterval: time.Hour})
	}
	ctx := context.Background()
	db := open(0)
	if err := db.Start(ctx); err != nil {
		t.Fatal(err)
	}
	now := clk.Now()
	old, young := fill(t, db, "1", now.Add(-limit)), fill(t, db, "2", now.Add(-limit+time.Hour))
	expired := verdict(pubB, ipv4("11.0.3.1"), now.Add(-2*limit), 47*time.Hour+time.Second)
	clk.Advance(-2 * time.Hour)
	mustPut(t, db, expired, true)
	clk.Advance(2 * time.Hour)
	sweep(t, db, now)
	if got := db.Verdicts(); got != 10 {
		t.Fatalf("verdicts without a limit = %d, want 10", got)
	}

	restart := func(maxAge time.Duration) {
		t.Helper()
		if err := db.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		db = open(maxAge)
		if err := db.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	restart(limit)
	defer func() { _ = db.Stop(ctx) }()
	checkMaxAge(t, db, now, limit)
	if got := activeIDs(t, db, old.Key(), now); len(got) != 0 {
		t.Errorf("active on the old address = %v, want none", got)
	}
	if got := activeIDs(t, db, young.Key(), now); !slices.Contains(got, young.ID) || len(got) != 2 {
		t.Errorf("active on the young address = %v, want both", got)
	}
	if got := db.Verdicts(); got != 5 {
		t.Errorf("verdicts = %d, want the 5 young ones", got)
	}
	mustPut(t, db, verdict(pubB, ipv4("11.0.4.1"), now.Add(-limit), 48*time.Hour), false)
	fill(t, db, "5", now)
	checkMaxAge(t, db, now, limit)

	// Another start with the same limit, and one without, keep the rest.
	restart(limit)
	checkMaxAge(t, db, now, limit)
	restart(0)
	if got := activeIDs(t, db, young.Key(), now); len(got) != 2 {
		t.Errorf("active on the young address without a limit = %v, want both", got)
	}
	restart(limit)

	var changed []string
	defer db.Subscribe(func(c Change) { changed = append(changed, c.Key) })()
	clk.Advance(time.Hour)
	sweep(t, db, clk.Now())
	if got := activeIDs(t, db, young.Key(), clk.Now()); len(got) != 0 {
		t.Errorf("active at the limit = %v, want none", got)
	}
	if !slices.Contains(changed, young.Key()) {
		t.Errorf("no change was notified when %s reached the limit: %v", young.Key(), changed)
	}
	if got := db.Verdicts(); got != 5 {
		t.Errorf("verdicts at the limit = %d, want the 5 new ones", got)
	}
	if got := ended(t, db, EndedFilter{}); slices.ContainsFunc(got.Verdicts, func(v EndedVerdict) bool { return v.Event.IssuedAt.Before(clk.Now().Add(-limit)) }) {
		t.Errorf("an ended verdict is older than the limit: %+v", got.Verdicts)
	}
}

// TestInterruptedMaxAge: a pass that did not finish runs again, also under
// the limit there was before.
func TestInterruptedMaxAge(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	clk := newClock()
	ctx := context.Background()
	db := New(dir, discardLogger(), Options{Now: clk.Now})
	if err := db.Start(ctx); err != nil {
		t.Fatal(err)
	}
	v := verdict(pubA, ipv4("11.0.0.1"), clk.Now(), time.Hour)
	mustPut(t, db, v, true)
	err := db.update(func(txn *badger.Txn) error {
		if err := txn.Set(maxAgeKey, nil); err != nil {
			return err
		}
		return txn.Delete(expiryKey(v.ExpiresAt(), verdictKey(v.Key(), pubA)))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	db = New(dir, discardLogger(), Options{Now: clk.Now})
	if err := db.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Stop(ctx) }()
	checkVerdicts(t, db, 1)
}

// TestExpiredOverrideMaxAge: an expired override is kept no longer than the
// limit; one in effect stays.
func TestExpiredOverrideMaxAge(t *testing.T) {
	clk := newClock()
	db := startDB(t, NewMemory(discardLogger(), Options{Now: clk.Now, MaxAge: 2 * time.Hour}))
	expires := clk.Now().Add(time.Hour)
	set := func(addr string, at time.Time) {
		t.Helper()
		if err := db.SetOverride(Override{Indicator: ipv4(addr), Action: ForceBlock, ExpiresAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	set("11.0.0.1", expires)
	set("11.0.0.2", time.Time{})
	want := expires.Add(2 * time.Hour)
	if got := ttlOf(t, db, overrideKey(ipv4("11.0.0.1").Key())); !got.Equal(want) {
		t.Errorf("record kept until %s, want %s", got, want)
	}
	clk.Advance(time.Hour)
	sweep(t, db, clk.Now())
	if got := ttlOf(t, db, expiredOverrideKey(ipv4("11.0.0.1").Key())); !got.Equal(want) {
		t.Errorf("expired override kept until %s, want %s", got, want)
	}
	clk.Advance(1000 * time.Hour)
	sweep(t, db, clk.Now())
	if list, err := db.Overrides(clk.Now()); err != nil || len(list) != 1 {
		t.Errorf("overrides in effect = %v, %v; want the one without an expiry", list, err)
	}
}

// mentions returns the keys of what the database holds about text.
func mentions(t *testing.T, db *DB, text string) []string {
	t.Helper()
	var out []string
	entries(t, db, func(key, value []byte, _ time.Time) {
		if bytes.Contains(key, []byte(text)) || bytes.Contains(value, []byte(text)) {
			out = append(out, string(key))
		}
	})
	return out
}

// TestErase: nothing about an erased address is left, other addresses keep
// all of theirs, and neither a replay nor a late withdrawal brings it back.
func TestErase(t *testing.T) {
	clk := newClock()
	db := startDB(t, NewMemory(discardLogger(), Options{Now: clk.Now, Self: pubA, Trusted: []string{pubB}, MaxIndicators: 100}))
	var seen []*obieproto.Event
	put := func(ev *obieproto.Event) *obieproto.Event {
		t.Helper()
		if _, err := db.Put(ev); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ev)
		return ev
	}
	var late *obieproto.Event
	for _, addr := range []string{"11.0.0.1", "11.0.0.10"} {
		ind := ipv4(addr)
		late = nil
		for _, pub := range []string{pubA, pubB, pubC} {
			first := put(verdict(pub, ind, clk.Now().Add(-time.Minute), time.Hour))
			put(revoke(pub, first, clk.Now()))
			put(verdict(pub, ind, clk.Now(), time.Hour)) // replaces it
			unknown := verdict(pub, ind, clk.Now(), time.Hour)
			put(revoke(pub, unknown, clk.Now()))
			seen = append(seen, unknown)
		}
		for _, o := range []Override{{Action: ForceBlock, ExpiresAt: clk.Now().Add(time.Second)}, {Action: ForceBlock, Note: addr}} {
			o.Indicator = ind
			if err := db.SetOverride(o); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			sweep(t, db, clk.Now())
		}
	}
	const other = `11.0.0.10`
	before := len(mentions(t, db, other))
	total := db.Verdicts()
	var changed []Change
	defer db.Subscribe(func(c Change) { changed = append(changed, c) })()

	about := func(key string) bool { return key == "ipv4:11.0.0.1" }
	got, err := db.Erase(about)
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdicts != 3 || got.Ended != 3 || got.Revocations != 3 || got.Overrides != 2 || got.Events == 0 || got.Waiting != 0 {
		t.Errorf("erased = %+v", got)
	}
	left := func() []string {
		return slices.DeleteFunc(mentions(t, db, "11.0.0.1"), func(key string) bool { return slices.Contains(mentions(t, db, other), key) })
	}
	if keys := left(); len(keys) != 0 {
		t.Errorf("left after the erasure: %q", keys)
	}
	if n := len(mentions(t, db, other)); n != before {
		t.Errorf("entries about the other address = %d, want %d", n, before)
	}
	checkVerdicts(t, db, total-3)
	if !slices.Contains(changed, Change{Key: "ipv4:11.0.0.1", Reason: ReasonRevoke}) ||
		!slices.Contains(changed, Change{Key: "ipv4:11.0.0.1", Reason: ReasonOverride}) {
		t.Errorf("changes = %v", changed)
	}

	for _, ev := range seen {
		if ev.Key() != "ipv4:11.0.0.1" {
			continue
		}
		if accepted, err := db.Put(ev); err != nil || accepted {
			t.Errorf("replay of the erased %s %s = %v, %v", ev.Type, ev.ID, accepted, err)
		}
		if ev.Type == obieproto.TypeVerdict {
			late = revoke(ev.Publisher.PeerID, ev, clk.Now())
			if _, err := db.Put(late); err != nil {
				t.Fatal(err)
			}
		}
	}
	if keys := left(); len(keys) != 0 {
		t.Errorf("replays and late withdrawals brought back %q", keys)
	}
	if again, err := db.Erase(about); err != nil || again != (Erased{}) {
		t.Errorf("second erasure = %+v, %v; want nothing", again, err)
	}
	// A new report is new.
	mustPut(t, db, verdict(pubB, ipv4("11.0.0.1"), clk.Now(), time.Hour), true)
}

// TestEraseWaiting: what still has to reach the peers does, and is erased
// then, also after a restart.
func TestEraseWaiting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	clk := newClock()
	ctx := context.Background()
	open := func() *DB { return New(dir, discardLogger(), Options{Now: clk.Now, Self: pubA}) }
	db := open()
	if err := db.Start(ctx); err != nil {
		t.Fatal(err)
	}
	v := verdict(pubA, ipv4("11.0.0.1"), clk.Now(), time.Hour)
	r := revoke(pubA, v, clk.Now())
	if _, err := db.PutOutgoing(v); err != nil {
		t.Fatal(err)
	}
	if err := db.Sent(v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutOutgoing(r); err != nil {
		t.Fatal(err)
	}
	got, err := db.Erase(func(key string) bool { return key == v.Key() })
	if err != nil || got.Waiting != 1 {
		t.Fatalf("Erase = %+v, %v; want the withdrawal waiting", got, err)
	}
	if err := db.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	db = open()
	if err := db.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Stop(ctx) }()
	if next, err := db.NextOutgoing(); err != nil || next.ID != r.ID {
		t.Fatalf("NextOutgoing = %v, %v; want the withdrawal", next, err)
	}
	if err := db.Sent(r.ID); err != nil {
		t.Fatal(err)
	}
	if keys := mentions(t, db, "11.0.0.1"); len(keys) != 0 {
		t.Errorf("left once it was sent: %s", strings.Join(keys, ", "))
	}
	for _, ev := range []*obieproto.Event{v, r} {
		mustPut(t, db, ev, false)
	}
}
