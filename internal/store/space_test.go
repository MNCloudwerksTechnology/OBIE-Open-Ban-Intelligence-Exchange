package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReserve(t *testing.T) {
	const mib = 1 << 20
	tests := []struct {
		name          string
		tables, total uint64
		want          uint64
	}{
		{"new store", 0, 40_000 * mib, 32 * mib},
		{"tables to compact", 60 * mib, 40_000 * mib, 92 * mib},
		{"large store", 900 * mib, 40_000 * mib, 160 * mib},
		{"small volume", 0, 64 * mib, 16 * mib},
	}
	for _, tt := range tests {
		if got := reserve(tt.tables, tt.total); got != tt.want {
			t.Errorf("%s: reserve = %d MiB, want %d", tt.name, got/mib, tt.want/mib)
		}
	}
}

// fakeDisk is a disk whose space a test sets.
type fakeDisk struct{ space diskSpace }

func (d *fakeDisk) statfs(string) (diskSpace, error) { return d.space, nil }

var roomy = diskSpace{free: 10 << 30, total: 40 << 30, freeInodes: 1000, inodes: 2000}

// TestWritesFollowTheDisk covers what a real full disk cannot everywhere:
// every condition that stops writes, and that they resume.
func TestWritesFollowTheDisk(t *testing.T) {
	with := func(change func(*diskSpace)) diskSpace { d := roomy; change(&d); return d }
	tests := []struct {
		name  string
		space diskSpace
		want  error // of Put
		// override is the error of SetOverride: a full disk takes one.
		override error
	}{
		{"full", with(func(d *diskSpace) { d.free = 0 }), ErrDiskFull, nil},
		{"below the reserve", with(func(d *diskSpace) { d.free = flushReserve - 1 }), ErrDiskFull, nil},
		{"no inodes", with(func(d *diskSpace) { d.freeInodes = 3 }), ErrDiskFull, nil},
		{"read-only", with(func(d *diskSpace) { d.readOnly = true }), ErrReadOnly, ErrReadOnly},
		{"no inode count", with(func(d *diskSpace) { d.inodes, d.freeInodes = 0, 0 }), nil, nil},
		{"room", roomy, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clk, disk := newClock(), &fakeDisk{space: roomy}
			db := New(filepath.Join(t.TempDir(), "db"), discardLogger(), Options{Now: clk.Now, SweepInterval: time.Hour})
			db.statfs = disk.statfs
			startDB(t, db)
			disk.space = tt.space
			defer func() { disk.space = roomy }()

			_, err := db.Put(verdict(pubB, ipv4("85.0.0.1"), clk.Now(), time.Hour))
			if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
				t.Errorf("Put = %v, want %v", err, tt.want)
			}
			if got := db.Stats().Refused; (got == 1) != (tt.want != nil) {
				t.Errorf("Stats().Refused = %d", got)
			}
			if err := db.Ready(); !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
				t.Errorf("Ready = %v, want %v", err, tt.want)
			}
			if err := db.Sweep(clk.Now()); !errors.Is(err, tt.want) {
				t.Errorf("Sweep = %v, want %v", err, tt.want)
			}
			err = db.SetOverride(Override{Indicator: ipv4("85.0.0.2"), Action: ForceAllow})
			if !errors.Is(err, tt.override) || (err == nil) != (tt.override == nil) {
				t.Errorf("SetOverride = %v, want %v", err, tt.override)
			}
			disk.space = roomy
			mustPut(t, db, verdict(pubB, ipv4("85.0.0.3"), clk.Now(), time.Hour), true)
			if err := db.Ready(); err != nil {
				t.Errorf("Ready with space again = %v", err)
			}
		})
	}
}

// TestSpaceStateDoesNotFlap: the store logs the change once and waits for
// more than the reserve before it takes writes again.
func TestSpaceStateDoesNotFlap(t *testing.T) {
	var logs bytes.Buffer
	disk := &fakeDisk{space: roomy}
	db := New(t.TempDir(), jsonLogger(&logs), Options{})
	db.statfs = disk.statfs
	for _, step := range []struct {
		free uint64
		full bool
	}{{flushReserve, false}, {flushReserve - 1, true}, {flushReserve, true}, {flushReserve + flushReserve/4, false}, {flushReserve, false}} {
		disk.space.free = step.free
		if err := db.checkSpace(); (err != nil) != step.full {
			t.Errorf("checkSpace with %d bytes free = %v, want full %v", step.free, err, step.full)
		}
	}
	if n := strings.Count(logs.String(), `"level":"ERROR"`); n != 1 {
		t.Errorf("%d errors logged, want 1:\n%s", n, logs.String())
	}
}

// TestJournal: overrides changed on a full disk behave like others — also
// expired ones, and after a restart — and reach the database in the end.
func TestJournal(t *testing.T) {
	clk, disk := newClock(), &fakeDisk{space: roomy}
	dir := filepath.Join(t.TempDir(), "db")
	open := func() *DB {
		db := New(dir, discardLogger(), Options{Now: clk.Now, SweepInterval: time.Hour})
		db.statfs = disk.statfs
		if err := db.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		return db
	}
	set := func(db *DB, ip string, a Action, ttl time.Duration) {
		t.Helper()
		o := Override{Indicator: ipv4(ip), Action: a}
		if ttl > 0 {
			o.ExpiresAt = clk.Now().Add(ttl)
		}
		if err := db.SetOverride(o); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(list []Override, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range list {
			out = append(out, o.Indicator.Value+" "+string(o.Action))
		}
		return strings.Join(out, ", ")
	}
	db := open()
	set(db, "85.0.0.1", ForceBlock, 0)
	set(db, "85.0.0.2", ForceBlock, 0)
	set(db, "85.0.0.3", ForceBlock, 0)
	disk.space.free = 40 << 20
	db.tableBytes.Store(40 << 20) // the reserve is above what is free, opening needs less
	set(db, "85.0.0.4", ForceAllow, time.Minute)
	set(db, "85.0.0.0", ForceAllow, 0)
	set(db, "85.0.0.1", ForceAllow, 0)
	if ok, err := db.DeleteOverride("ipv4:85.0.0.2"); !ok || err != nil {
		t.Fatalf("DeleteOverride = %v, %v", ok, err)
	}
	if ok, err := db.DeleteOverride("ipv4:85.0.0.2"); ok || err != nil {
		t.Errorf("second DeleteOverride = %v, %v, want false", ok, err)
	}
	if n := len(db.pendingOverrides()); n != 4 {
		t.Fatalf("%d changes in the journal, want 4", n)
	}
	check := func(when string) {
		t.Helper()
		const want = "85.0.0.0 force_allow, 85.0.0.1 force_allow, 85.0.0.3 force_block"
		if got := keys(db.Overrides(clk.Now())); got != want {
			t.Errorf("%s: Overrides = %s, want %s", when, got, want)
		}
		if got := keys(db.ExpiredOverrides(clk.Now())); got != "85.0.0.4 force_allow" {
			t.Errorf("%s: ExpiredOverrides = %s", when, got)
		}
		if o, err := db.Override("ipv4:85.0.0.1", clk.Now()); err != nil || o.Action != ForceAllow {
			t.Errorf("%s: Override = %+v, %v", when, o, err)
		}
		for _, key := range []string{"ipv4:85.0.0.2", "ipv4:85.0.0.4"} {
			if _, err := db.Override(key, clk.Now()); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: Override(%s) = %v, want ErrNotFound", when, key, err)
			}
		}
	}
	clk.Advance(2 * time.Minute)
	check("full disk")
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	db = open()
	defer func() { _ = db.Stop(context.Background()) }()
	check("restarted")
	disk.space = roomy
	if err := db.Sweep(clk.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(db.pendingOverrides()); n != 0 {
		t.Errorf("%d changes left in the journal", n)
	}
	check("space again")
	data, err := os.ReadFile(filepath.Join(dir, journalFile)) // #nosec G304 -- a test file.
	if err != nil || len(data) != journalSize || len(bytes.Trim(data, "\x00")) != 0 {
		t.Errorf("the journal has %d bytes and is not empty, %v", len(data), err)
	}
}

// TestJournalDropsTornLine: a line a crash cut off was never confirmed.
func TestJournalDropsTornLine(t *testing.T) {
	dir := t.TempDir()
	line, err := json.Marshal(pendingOverride{Key: "ipv4:85.0.0.1", Override: &Override{Indicator: ipv4("85.0.0.1"), Action: ForceAllow}})
	if err != nil {
		t.Fatal(err)
	}
	whole := string(line) + "\n"
	for name, tail := range map[string]string{"cut": whole[:20] + strings.Repeat("\x00", 100), "garbage": "\x00\x01{\n", "none": ""} {
		if err := os.WriteFile(filepath.Join(dir, journalFile), []byte(whole+tail), 0o600); err != nil {
			t.Fatal(err)
		}
		j, err := openJournal(dir)
		if err != nil || len(j.ops) != 1 || j.used != int64(len(whole)) {
			t.Errorf("%s: %d changes, %d bytes, %v; want the whole line", name, len(j.ops), j.used, err)
		}
	}
}

// TestJournalClearIsAtomic: lines left behind a cleared start, as by a power
// loss in between, do not come back, not even after a new line of the same
// length.
func TestJournalClearIsAtomic(t *testing.T) {
	dir := t.TempDir()
	open := func() *journal {
		t.Helper()
		j, err := openJournal(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.allocate(); err != nil {
			t.Fatal(err)
		}
		return j
	}
	add := func(j *journal, ip string) {
		t.Helper()
		if err := j.add("ipv4:"+ip, &Override{Indicator: ipv4(ip), Action: ForceAllow}); err != nil {
			t.Fatal(err)
		}
	}
	j := open()
	add(j, "85.0.0.1")
	add(j, "85.0.0.2")
	if err := j.write(0, []byte{0}, 0); err != nil { // the first step of clear
		t.Fatal(err)
	}
	j = open()
	if len(j.ops) != 0 {
		t.Fatalf("%d changes after an interrupted clear, want none", len(j.ops))
	}
	add(j, "85.0.0.3")
	j = open()
	if len(j.ops) != 1 || j.ops["ipv4:85.0.0.3"] == nil {
		t.Errorf("changes = %v, want only the new one", j.ops)
	}
	if err := j.clear(); err != nil {
		t.Fatal(err)
	}
	if j = open(); len(j.ops) != 0 || j.dirty {
		t.Errorf("after clear: %d changes, dirty %v", len(j.ops), j.dirty)
	}
}

// TestExpiryOnAFullDisk: what expires while nothing can be written is still
// notified, once, so that a block ends when one of its verdicts does.
func TestExpiryOnAFullDisk(t *testing.T) {
	clk, disk := newClock(), &fakeDisk{space: roomy}
	db := New(filepath.Join(t.TempDir(), "db"), discardLogger(), Options{Now: clk.Now, SweepInterval: time.Hour})
	db.statfs = disk.statfs
	startDB(t, db)
	defer func() { disk.space = roomy }()
	mustPut(t, db, verdict(pubA, ipv4("85.0.0.1"), clk.Now(), time.Hour), true)
	mustPut(t, db, verdict(pubB, ipv4("85.0.0.1"), clk.Now(), 3*time.Hour), true)
	if err := db.SetOverride(Override{Indicator: ipv4("85.0.0.2"), Action: ForceAllow, ExpiresAt: clk.Now().Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var got []string
	db.Subscribe(func(c Change) { got = append(got, c.Key+" "+string(c.Reason)) })
	disk.space.free = 0
	sweep := func(want ...string) {
		t.Helper()
		got = nil
		if err := db.Sweep(clk.Now()); !errors.Is(err, ErrDiskFull) {
			t.Fatalf("Sweep = %v, want ErrDiskFull", err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("notified %v, want %v", got, want)
		}
	}
	sweep()
	clk.Advance(time.Hour + time.Minute)
	sweep("ipv4:85.0.0.1 expiry")
	sweep()
	clk.Advance(time.Hour)
	sweep("ipv4:85.0.0.2 expiry")
}
