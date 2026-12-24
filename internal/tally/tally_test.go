package tally

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// t0 is noon, so that a test's hours stay on one day.
var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

const (
	addrA = "198.18.0.1"
	addrB = "198.18.0.2"
	addrC = "198.18.0.3"
)

// kernel is a backend that counts like nftables: an entry counts from zero
// when it is added anew, the family's rule while the table exists.
type kernel struct {
	now     func() time.Time
	exists  bool
	created bool
	blind   bool
	stuck   bool // List does not answer
	entries map[netip.Prefix]enforce.Entry
	rules   [2]enforce.Count
}

func (k *kernel) Setup(context.Context) error {
	if !k.exists {
		k.exists, k.created = true, true
		k.entries, k.rules = map[netip.Prefix]enforce.Entry{}, [2]enforce.Count{}
	}
	return nil
}

func (k *kernel) List(ctx context.Context) ([]enforce.Entry, error) {
	if k.stuck {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if !k.exists {
		return nil, errors.New("no table")
	}
	var out []enforce.Entry
	for p, e := range k.entries {
		if !k.now().Before(e.Expires) {
			delete(k.entries, p)
			continue
		}
		if k.blind {
			e.Dropped = enforce.Count{}
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b enforce.Entry) int { return comparePrefix(a.Prefix, b.Prefix) })
	return out, nil
}

func (k *kernel) Apply(_ context.Context, add, remove []enforce.Entry) error {
	for _, e := range remove {
		delete(k.entries, e.Prefix)
	}
	for _, e := range add {
		e.Dropped = k.entries[e.Prefix].Dropped
		k.entries[e.Prefix] = e
	}
	return nil
}

func (k *kernel) Teardown(context.Context) error {
	k.exists, k.entries = false, nil
	return nil
}

func (k *kernel) Reading() enforce.Reading {
	r := enforce.Reading{New: k.created, IPv4: k.rules[0], IPv6: k.rules[1], PerEntry: !k.blind}
	k.created = false
	return r
}

// send drops n packets of 60 bytes from addr if it is blocked.
func (k *kernel) send(t *testing.T, addr string, n uint64) {
	t.Helper()
	p := prefix(addr)
	e, ok := k.entries[p]
	if !ok || !k.now().Before(e.Expires) {
		t.Fatalf("%s is not blocked", addr)
	}
	c := enforce.Count{Packets: n, Bytes: 60 * n}
	e.Dropped = e.Dropped.Plus(c)
	k.entries[p] = e
	i := 0
	if p.Addr().Is6() {
		i = 1
	}
	k.rules[i] = k.rules[i].Plus(c)
}

func prefix(addr string) netip.Prefix {
	a := netip.MustParseAddr(addr)
	return netip.PrefixFrom(a, a.BitLen())
}

// node is the part of a node between the decisions and the firewall.
type node struct {
	t      *testing.T
	now    time.Time
	db     *store.DB
	kernel *kernel
	gate   *enforce.Gate
	rec    *enforce.Reconciler
	tally  *Tally
	blocks map[string]decision.Decision
}

func newNode(t *testing.T) *node {
	t.Helper()
	n := &node{t: t, now: t0, blocks: map[string]decision.Decision{}}
	n.kernel = &kernel{now: func() time.Time { return n.now }}
	n.db = store.NewMemory(discard(), store.Options{})
	if err := n.db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.db.Stop(context.Background()) })
	n.start()
	return n
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// start starts the node's parts anew over the same kernel and store.
func (n *node) start() {
	n.t.Helper()
	now := func() time.Time { return n.now }
	n.tally = New(n.db, Options{Retention: 30 * 24 * time.Hour, Now: now}, discard())
	if err := n.tally.Start(context.Background()); err != nil {
		n.t.Fatal(err)
	}
	n.gate = enforce.NewGate(config.ModeEnforce, func() {}, discard())
	n.rec = enforce.NewReconciler(n.gate, n.kernel, enforce.Options{Backend: "kernel", MaxEntries: 100, Interval: time.Hour,
		Tally: n.tally, Now: now}, discard())
	for key, d := range n.blocks {
		n.gate.Handle(decision.Change{Type: decision.ChangeAdded, Key: key, Decision: d})
	}
}

// stop stops the node like the daemon: the reconciler reads once more.
func (n *node) stop() {
	n.t.Helper()
	n.pass()
	if err := n.tally.Stop(context.Background()); err != nil {
		n.t.Fatal(err)
	}
}

func (n *node) pass() {
	n.t.Helper()
	for range 2 { // the second sets up what the first found missing
		if err := n.rec.Reconcile(context.Background()); err == nil {
			return
		}
	}
	n.t.Fatal("the pass failed")
}

func (n *node) block(addr string, ttl time.Duration, first decision.Report) {
	n.t.Helper()
	kind := obieproto.KindIPv4
	if netip.MustParseAddr(addr).Is6() {
		kind = obieproto.KindIPv6
	}
	d := decision.Decision{Indicator: obieproto.Indicator{Kind: kind, Value: addr}, State: decision.StateBlock, Score: 1,
		ExpiresAt: n.now.Add(ttl), First: first}
	key := d.Indicator.Key()
	n.blocks[key] = d
	n.gate.Handle(decision.Change{Type: decision.ChangeUpdated, Key: key, Decision: d})
	n.pass()
}

func (n *node) unblock(addr string) {
	n.t.Helper()
	key := "ipv4:" + addr
	n.gate.Handle(decision.Change{Type: decision.ChangeRemoved, Key: key, Decision: n.blocks[key]})
	delete(n.blocks, key)
	n.pass()
}

// wantDropped reads the kernel again and checks an entry's packets.
func (n *node) wantDropped(addr string, packets uint64) {
	n.t.Helper()
	n.pass()
	b, ok := n.tally.Lookup(prefix(addr))
	if !ok || b.Dropped != (enforce.Count{Packets: packets, Bytes: 60 * packets}) {
		n.t.Errorf("%s = %+v %v, want %d packets", addr, b, ok, packets)
	}
}

func (n *node) summary(from, to time.Time) Summary {
	n.t.Helper()
	s, err := n.tally.Summarize(from, to)
	if err != nil {
		n.t.Fatal(err)
	}
	return s
}

func here(at time.Time) decision.Report  { return decision.Report{By: decision.ReportedByNode, At: at} }
func there(at time.Time) decision.Report { return decision.Report{By: decision.ReportedByPeer, At: at} }

func gapReasons(gaps []Gap) []string {
	var out []string
	for _, g := range gaps {
		out = append(out, g.Reason)
	}
	return out
}

// TestCountsSurvive: a replaced entry, a pass, a restart and a new table do
// not lose what was read, and only what may be lost is a gap.
func TestCountsSurvive(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, there(t0.Add(-time.Minute)))
	n.kernel.send(t, addrA, 3)
	n.wantDropped(addrA, 3)
	n.wantDropped(addrA, 3)

	n.kernel.send(t, addrA, 2)
	n.block(addrA, 2*time.Hour, there(t0)) // another expiry replaces it
	n.kernel.send(t, addrA, 1)
	n.wantDropped(addrA, 6)

	n.kernel.send(t, addrA, 4)
	n.stop()
	n.kernel.send(t, addrA, 5) // blocked while the node is stopped
	n.now = n.now.Add(time.Minute)
	n.start()
	n.wantDropped(addrA, 15)

	// A crash: nothing is saved since the restart, but the kernel has it.
	n.kernel.send(t, addrA, 1)
	n.pass()
	n.start()
	n.wantDropped(addrA, 16)
	if s := n.summary(t0, t0); len(s.Gaps) != 0 || s.IPv4.Packets != 16 || s.Unassigned != 0 {
		t.Errorf("summary = %+v, want 16 packets and no gap", s)
	}

	n.kernel.exists = false // e.g. nft delete table
	n.now = n.now.Add(time.Minute)
	n.pass()
	n.kernel.send(t, addrA, 2)
	n.wantDropped(addrA, 18)
	s := n.summary(t0, t0)
	if !slices.Equal(gapReasons(s.Gaps), []string{GapRebuilt}) || !s.Gaps[0].From.Equal(t0.Add(time.Minute)) || !s.Gaps[0].To.Equal(n.now) {
		t.Errorf("gaps = %+v, want one from the last reading to now", s.Gaps)
	}

	n.stop()
	n.kernel.exists = false // a reboot
	n.now = n.now.Add(time.Hour)
	n.start()
	n.pass()
	n.kernel.send(t, addrA, 1)
	n.wantDropped(addrA, 19)
	s = n.summary(t0, t0)
	if !slices.Equal(gapReasons(s.Gaps), []string{GapRebuilt, GapStopped}) || s.IPv4 != (enforce.Count{Packets: 19, Bytes: 19 * 60}) {
		t.Errorf("summary = %+v", s)
	}
	if b, _ := n.tally.Lookup(prefix(addrA)); !b.Since.Equal(t0) || b.First != there(t0.Add(-time.Minute)) {
		t.Errorf("block = %+v, want it to begin at %v", b, t0)
	}
	if got := n.tally.Totals(); got.IPv4.Packets != 19 || !got.Since.Equal(t0) || !got.ReadAt.Equal(n.now) {
		t.Errorf("Totals = %+v", got)
	}

	// Somebody resets the counters.
	n.kernel.send(t, addrA, 2)
	n.wantDropped(addrA, 21)
	n.kernel.rules[0] = enforce.Count{}
	e := n.kernel.entries[prefix(addrA)]
	e.Dropped = enforce.Count{}
	n.kernel.entries[e.Prefix] = e
	n.kernel.send(t, addrA, 1)
	n.wantDropped(addrA, 22)
	if s = n.summary(t0, t0); !slices.Equal(gapReasons(s.Gaps), []string{GapRebuilt, GapStopped, GapReset}) {
		t.Errorf("gaps = %+v", s.Gaps)
	}
}

// TestWithdraw: observe mode reads the counters before it withdraws the
// blocks, so that nothing is missing.
func TestWithdraw(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, here(t0))
	n.kernel.send(t, addrA, 3)
	n.gate.SetMode(config.ModeObserve)
	n.now = n.now.Add(time.Minute)
	n.pass()
	if _, ok := n.tally.Lookup(prefix(addrA)); ok {
		t.Error("the entry is still applied")
	}
	n.now = n.now.Add(time.Hour)
	n.gate.SetMode(config.ModeEnforce)
	n.block(addrA, time.Hour, here(t0))
	n.kernel.send(t, addrA, 1)
	n.wantDropped(addrA, 1)
	s := n.summary(t0, t0)
	if s.IPv4.Packets != 4 || len(s.Gaps) != 0 || s.Blocked != 1 || s.Tried != 1 {
		t.Errorf("summary = %+v, want one address, 4 packets and no gap", s)
	}

	// Without a table there is nothing to read before.
	n.kernel.exists = false
	n.gate.SetMode(config.ModeObserve)
	n.pass()
	if s := n.summary(t0, t0); !slices.Equal(gapReasons(s.Gaps), []string{GapUnread}) {
		t.Errorf("gaps = %+v", s.Gaps)
	}
}

func TestSummarize(t *testing.T) {
	n := newNode(t)
	n.block(addrA, 10*24*time.Hour, there(t0.Add(-time.Hour)))
	n.block(addrB, time.Hour, here(t0))
	n.block(addrC, time.Hour, decision.Report{By: decision.ReportedByOperator})
	n.block("2001:db8::1", time.Hour, there(t0))
	n.kernel.send(t, addrA, 5)
	n.kernel.send(t, "2001:db8::1", 2)
	n.pass()
	n.unblock(addrB)
	n.now = t0.Add(2 * time.Hour) // the others expired
	n.pass()
	n.block(addrB, time.Hour, there(n.now)) // a second time: it counts once
	n.now = t0.Add(3 * 24 * time.Hour)
	n.pass()
	n.kernel.send(t, addrA, 7)
	n.pass()

	day := func(d int) time.Time { return t0.AddDate(0, 0, d) }
	tests := []struct {
		name           string
		from, to       time.Time
		blocked, tried int
		by             [4]int // by decision.Reporter
		ipv4, ipv6     uint64
	}{
		{"the first day", t0, t0, 4, 2, [4]int{0, 1, 2, 1}, 5, 2},
		{"a day without traffic", day(1), day(2), 1, 0, [4]int{0, 0, 1, 0}, 0, 0},
		{"the last day", day(3), day(3), 1, 1, [4]int{0, 0, 1, 0}, 7, 0},
		{"everything", day(-5), day(5), 4, 2, [4]int{0, 1, 2, 1}, 12, 2},
		{"before", day(-5), day(-1), 0, 0, [4]int{}, 0, 0},
	}
	for restarted := range 2 {
		for _, tt := range tests {
			s := n.summary(tt.from, tt.to)
			by := [4]int{}
			for r, c := range s.ByReporter {
				by[r] = c
			}
			if s.Blocked != tt.blocked || s.Tried != tt.tried || !s.TriedKnown || by != tt.by || s.IPv4.Packets != tt.ipv4 ||
				s.IPv6.Packets != tt.ipv6 || s.Unassigned != 0 || len(s.Gaps) != 0 {
				t.Errorf("%s (restarts: %d): %+v", tt.name, restarted, s)
			}
		}
		n.stop()
		n.start()
	}
	if s := n.summary(day(-5), day(5)); !s.CompleteFrom.Equal(t0) || !s.From.Equal(day(-5).Truncate(24*time.Hour)) || !s.To.Equal(day(6).Truncate(24*time.Hour)) {
		t.Errorf("period = %+v", s)
	}
	if _, err := n.tally.Summarize(day(1), day(0)); err == nil {
		t.Error("a period that ends before it begins was accepted")
	}

	// 30 days after they ended, the blocks of the first day are forgotten.
	n.now = t0.AddDate(0, 0, 31)
	n.pass()
	if s := n.summary(t0, t0); s.Blocked != 1 || s.IPv4.Packets != 0 || !s.CompleteFrom.Equal(t0.AddDate(0, 0, 1)) {
		t.Errorf("after the retention: %+v", s)
	}
}

// TestUnassigned: what an entry dropped after its last reading is in the
// total, and shown as not assigned.
func TestUnassigned(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, here(t0))
	n.kernel.send(t, addrA, 3)
	n.pass()
	n.kernel.send(t, addrA, 2)
	n.now = t0.Add(time.Hour)
	n.pass()
	if s := n.summary(t0, t0); s.IPv4.Packets != 5 || s.Unassigned != 2 {
		t.Errorf("summary = %+v, want 2 of 5 packets not assigned", s)
	}
}

// TestBlindKernel: without counts per entry, whether an address tried is
// unknown rather than no.
func TestBlindKernel(t *testing.T) {
	n := newNode(t)
	n.kernel.blind = true
	n.block(addrA, time.Hour, here(t0))
	n.kernel.send(t, addrA, 3)
	n.pass()
	if s := n.summary(t0, t0); s.TriedKnown || s.IPv4.Packets != 3 {
		t.Errorf("summary = %+v", s)
	}
	if b, _ := n.tally.Lookup(prefix(addrA)); b.Counted {
		t.Errorf("block = %+v, want it not counted", b)
	}
}

// TestFirstReport: the earliest report of a block stays, whatever follows.
func TestFirstReport(t *testing.T) {
	operator := decision.Report{By: decision.ReportedByOperator}
	tests := []struct {
		name    string
		reports []decision.Report
		want    decision.Report
	}{
		{"a later one", []decision.Report{here(t0), there(t0.Add(time.Minute))}, here(t0)},
		{"an earlier one that arrives later", []decision.Report{here(t0), there(t0.Add(-time.Minute))}, there(t0.Add(-time.Minute))},
		{"at the same second", []decision.Report{here(t0), there(t0)}, here(t0)},
		{"the operator, then a peer", []decision.Report{operator, there(t0.Add(time.Minute))}, operator},
		{"the operator, but a peer before", []decision.Report{operator, there(t0.Add(-time.Minute))}, there(t0.Add(-time.Minute))},
		{"a peer whose verdict ends under a force-block", []decision.Report{there(t0), operator}, there(t0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(t)
			for _, r := range tt.reports {
				n.block(addrA, time.Hour, r)
			}
			n.stop()
			n.start()
			if b, ok := n.tally.Lookup(prefix(addrA)); !ok || b.First != tt.want {
				t.Errorf("first report = %+v, want %+v", b.First, tt.want)
			}
		})
	}
}

// failing is a store that refuses to write while fail is set.
type failing struct {
	*store.DB
	fail bool
}

func (f *failing) SaveTally(r []store.TallyRecord) error {
	if f.fail {
		return store.ErrDiskFull
	}
	return f.DB.SaveTally(r)
}

// TestFullDisk: what cannot be saved is still counted, and saved later.
func TestFullDisk(t *testing.T) {
	n := newNode(t)
	records := &failing{DB: n.db, fail: true}
	n.tally.records = records
	n.block(addrA, time.Hour, here(t0))
	n.kernel.send(t, addrA, 3)
	n.pass()
	n.unblock(addrA)
	want := func(when string) {
		t.Helper()
		if s := n.summary(t0, t0); s.Blocked != 1 || s.Tried != 1 || s.IPv4.Packets != 3 {
			t.Errorf("%s: %+v", when, s)
		}
	}
	want("while the disk is full")
	records.fail = false
	n.stop()
	n.start()
	want("after a restart")
}

// TestForgetsTheOldest: beyond maxEnded, what ended first goes, and the
// summary says from when it is complete.
func TestForgetsTheOldest(t *testing.T) {
	n := newNode(t)
	var recs []store.TallyRecord
	for i := range 3 {
		b := block{Since: t0.Unix(), Until: t0.Add(time.Duration(i) * time.Hour).Unix(), By: decision.ReportedByPeer}
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 18, 1, byte(i)}), 32)
		recs = append(recs, store.TallyRecord{Key: endedKey(p, &b), Value: []byte(`{"since":1,"until":2,"by":2}`)})
	}
	if err := n.db.SaveTally(recs); err != nil {
		t.Fatal(err)
	}
	n.now = t0.Add(4 * time.Hour)
	n.tally.kept = maxEnded + 2
	n.tally.prune(n.now)
	if n.tally.kept != maxEnded {
		t.Errorf("kept = %d, want %d", n.tally.kept, maxEnded)
	}
	if s := n.summary(t0, t0); !s.CompleteFrom.Equal(t0.Add(time.Hour)) {
		t.Errorf("complete from %v, want the end of the last one forgotten", s.CompleteFrom)
	}
}

// TestStuckReadingDoesNotHoldUpAWithdrawal: an emergency stop removes the
// blocks in the time it has, even if the counters cannot be read; the
// summary then says that packets may be missing.
func TestStuckReadingDoesNotHoldUpAWithdrawal(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, there(t0))
	n.pass()
	n.kernel.stuck = true
	n.gate.SetMode(config.ModeObserve)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := n.rec.Withdraw(ctx); err != nil || n.kernel.exists {
		t.Fatalf("Withdraw = %v, table left: %v", err, n.kernel.exists)
	}
	s, err := n.tally.Summarize(t0, t0)
	if err != nil || len(s.Gaps) != 1 || s.Gaps[0].Reason != GapUnread {
		t.Errorf("summary = %+v, %v; want the gap of the unread counters", s, err)
	}
}

// stuckStore is a store whose writes wait for release.
type stuckStore struct {
	*store.DB
	writing chan struct{}
	release chan struct{}
}

func (s *stuckStore) SaveTally(r []store.TallyRecord) error {
	s.writing <- struct{}{}
	<-s.release
	return s.DB.SaveTally(r)
}

// TestStuckDiskDoesNotHoldUpAWithdrawal: an emergency stop removes the
// blocks, and says so, although the disk does not answer: not to what is due
// after the stop, and not to a pass that is saving counts (WP-4192).
func TestStuckDiskDoesNotHoldUpAWithdrawal(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during a pass=%v", during), func(t *testing.T) {
			n := newNode(t)
			n.block(addrA, 3*time.Hour, there(t0))
			n.kernel.send(t, addrA, 2)
			n.now = n.now.Add(2 * time.Hour) // saving and pruning are due
			disk := &stuckStore{DB: n.db, writing: make(chan struct{}, 10), release: make(chan struct{})}
			n.tally.records = disk
			pass := make(chan error, 1)
			if during {
				go func() { pass <- n.rec.Reconcile(context.Background()) }()
				<-disk.writing
			} else {
				pass <- nil
			}
			n.gate.SetMode(config.ModeObserve)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := n.rec.Withdraw(ctx); err != nil || n.kernel.exists {
				t.Errorf("Withdraw = %v, table left: %v", err, n.kernel.exists)
			}
			want := func(when string) {
				t.Helper()
				if s := n.summary(t0, t0); s.IPv4.Packets != 2 || s.Tried != 1 || s.Blocked != 1 || len(s.Gaps) != 0 {
					t.Errorf("%s: summary = %+v, want one block, the 2 packets and no gap", when, s)
				}
			}
			want("while the disk is stuck")
			close(disk.release)
			if err := <-pass; err != nil {
				t.Fatal(err)
			}
			n.stop()
			n.start()
			want("after a restart")
		})
	}
}

// TestUnreadableRecords: records the node cannot read cost their counts,
// not the start.
func TestUnreadableRecords(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, here(t0))
	n.kernel.send(t, addrA, 3)
	n.stop()
	if err := n.db.SaveTally([]store.TallyRecord{
		{Key: keyDay + "someday", Value: []byte(`{}`)}, {Key: keyGap + "x", Value: []byte(`[`)},
		{Key: keyActive + prefix(addrB).String(), Value: []byte(`{"since":"x"}`)}, {Key: "z/later", Value: []byte(`?`)},
	}); err != nil {
		t.Fatal(err)
	}
	n.start()
	n.pass()
	n.wantDropped(addrA, 3)
	if s := n.summary(t0, t0); s.Blocked != 1 || len(s.Gaps) != 0 {
		t.Errorf("summary = %+v, want the block that can be read", s)
	}
}

// BenchmarkPass100k measures what a pass costs beyond the backend with
// 100,000 entries, of which every tenth dropped something since the last.
func BenchmarkPass100k(b *testing.B) {
	db := store.New(b.TempDir(), discard(), store.Options{})
	if err := db.Start(b.Context()); err != nil {
		b.Fatal(err)
	}
	defer func() { _ = db.Stop(context.Background()) }()
	now := t0
	tl := New(db, Options{Retention: 30 * 24 * time.Hour, Now: func() time.Time { return now }}, discard())
	if err := tl.Start(b.Context()); err != nil {
		b.Fatal(err)
	}
	entries := make([]enforce.Entry, 100_000)
	first := make([]decision.Report, len(entries))
	for i := range entries {
		entries[i] = enforce.Entry{Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{100, byte(i >> 16), byte(i >> 8), byte(i)}), 32), // #nosec G115 -- parts of i.
			Expires: t0.AddDate(0, 0, 7)}
		first[i] = there(t0)
	}
	tl.Read(now, enforce.Reading{New: true, PerEntry: true}, nil)
	tl.Save(now)
	start := time.Now()
	tl.Applied(now, entries, entries, nil, entries, first)
	b.Logf("100,000 new entries took %v", time.Since(start))
	for b.Loop() {
		now = now.Add(10 * time.Second)
		for i := 0; i < len(entries); i += 10 {
			entries[i].Dropped.Packets++
			entries[i].Dropped.Bytes += 60
		}
		tl.Read(now, enforce.Reading{PerEntry: true}, entries)
		tl.Save(now)
		tl.Applied(now, entries, nil, nil, entries, first)
	}
	if _, err := tl.Summarize(t0, now); err != nil {
		b.Fatal(err)
	}
}
