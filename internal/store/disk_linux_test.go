package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dgraph-io/badger/v4"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"golang.org/x/sys/unix"

	"github.com/MNCloudwerksTechnology/obie/internal/disktest"
)

// TestFullDisk: a store whose disk fills up refuses verdicts, keeps what it
// has, lets the operator change overrides, stops and names the cause when it
// is started again; once there is space it goes on with everything.
func TestFullDisk(t *testing.T) {
	disk, ok := disktest.OnOwnDisk(t, "160m")
	if !ok {
		return
	}
	dir := filepath.Join(disk, "db")
	clk := newClock()
	opts := Options{Now: clk.Now, Self: pubA}
	db := New(dir, discardLogger(), opts)
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		mustPut(t, db, verdict(pubB, ipv4(ipv4Value(i)), clk.Now(), time.Hour), true)
	}
	before, blocked := ipv4("85.1.0.1"), ipv4("85.1.0.2")
	if err := db.SetOverride(Override{Indicator: before, Action: ForceBlock}); err != nil {
		t.Fatal(err)
	}
	free := disktest.Fill(t, disk)

	for i := range 60 {
		for _, pub := range []string{pubA, pubB} {
			if _, err := db.Put(verdict(pub, ipv4(ipv4Value(1000+i)), clk.Now(), time.Hour)); !errors.Is(err, ErrDiskFull) {
				t.Fatalf("Put by %s on a full disk = %v, want ErrDiskFull", pub, err)
			}
		}
	}
	if err := db.Ready(); !errors.Is(err, ErrDiskFull) || !strings.Contains(err.Error(), "free up disk space") {
		t.Errorf("Ready on a full disk = %v", err)
	}
	if got := testutil.ToFloat64(writableGauge); got != 0 {
		t.Errorf("obie_store_writable = %v, want 0", got)
	}
	if err := db.SetOverride(Override{Indicator: blocked, Action: ForceAllow, Note: "lockout"}); err != nil {
		t.Fatalf("SetOverride on a full disk: %v", err)
	}
	if deleted, err := db.DeleteOverride(before.Key()); err != nil || !deleted {
		t.Fatalf("DeleteOverride on a full disk = %v, %v", deleted, err)
	}
	checkOverrides := func(db *DB) {
		t.Helper()
		list, err := db.Overrides(clk.Now())
		if err != nil || len(list) != 1 || list[0].Indicator.Key() != blocked.Key() || list[0].Action != ForceAllow {
			t.Errorf("Overrides = %+v, %v; want only the force-allow", list, err)
		}
		if n := len(activeIDs(t, db, ipv4(ipv4Value(7)).Key(), clk.Now())); n != 1 {
			t.Errorf("%d active verdicts on an address reported before, want 1", n)
		}
	}
	checkOverrides(db)

	if err := db.Stop(context.Background()); err != nil {
		t.Errorf("Stop on a full disk: %v", err)
	}
	// The process that ends releases the directory lock; here the next
	// store gets a copy, as after a crash.
	copied := filepath.Join(t.TempDir(), "db")
	err := New(dir, discardLogger(), opts).Start(context.Background())
	if !errors.Is(err, ErrDiskFull) || errors.Is(err, ErrCorrupt) || strings.Contains(err.Error(), "mv ") {
		t.Errorf("Start on a full disk = %v, want only ErrDiskFull", err)
	}
	free()
	if err := os.CopyFS(copied, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	db = startDB(t, New(copied, discardLogger(), opts))
	checkOverrides(db)
	mustPut(t, db, verdict(pubB, ipv4(ipv4Value(1000)), clk.Now(), time.Hour), true)
	checkOverrides(db)
	if n := len(db.pendingOverrides()); n != 0 {
		t.Errorf("%d overrides still in the journal", n)
	}
	if err := db.Ready(); err != nil {
		t.Errorf("Ready with space again: %v", err)
	}
}

// TestOpenErrorNamesTheDisk: the library's own errors on a full and on a
// read-only file system name that, not corruption.
func TestOpenErrorNamesTheDisk(t *testing.T) {
	disk, ok := disktest.OnOwnDisk(t, "160m")
	if !ok {
		return
	}
	dir := filepath.Join(disk, "db")
	db := New(dir, discardLogger(), Options{})
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	check := func(name string, errno syscall.Errno, sentinel error, advice string) {
		t.Helper()
		_, err := badger.Open(db.badgerOptions())
		if err == nil || errors.Is(err, errno) {
			t.Fatalf("%s: badger.Open = %v; it passes its cause on now, the search in its text is not needed", name, err)
		}
		for _, got := range []struct {
			err  error
			want error
		}{{openError(dir, err), errno}, {New(dir, discardLogger(), Options{}).Start(context.Background()), sentinel}} {
			if msg := got.err.Error(); !errors.Is(got.err, got.want) || errors.Is(got.err, ErrCorrupt) ||
				strings.Contains(msg, "corrupt") || strings.Contains(msg, "mv ") || !strings.Contains(msg, advice) {
				t.Errorf("%s: %q, want %v and %q", name, msg, got.want, advice)
			}
		}
	}
	free := disktest.Fill(t, disk)
	check("full", syscall.ENOSPC, ErrDiskFull, "free up disk space")
	free()
	if err := unix.Mount("", disk, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		t.Fatal(err)
	}
	check("read-only", syscall.EROFS, ErrReadOnly, "make it writable again")
}

// TestStartNamesFullDisk is the part of TestOpenErrorNamesTheDisk that needs
// no namespace: Badger's lock file ends up on a full device.
func TestStartNamesFullDisk(t *testing.T) {
	dir := newDiskStore(t, 10)
	if err := os.Symlink("/dev/full", filepath.Join(dir, "LOCK")); err != nil {
		t.Fatal(err)
	}
	err := New(dir, discardLogger(), Options{}).Start(context.Background())
	if !errors.Is(err, syscall.ENOSPC) || errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "free up disk space") {
		t.Errorf("Start = %v, want the full disk named", err)
	}
}

// dirtyBytes returns how much of the memory-mapped memtable logs in dir the
// kernel has not written to disk yet.
func dirtyBytes(t *testing.T, dir string) int {
	t.Helper()
	smaps, err := os.ReadFile("/proc/self/smaps")
	if err != nil {
		t.Skip(err)
	}
	total, inLog := 0, false
	header := regexp.MustCompile(`^[0-9a-f]+-[0-9a-f]+ `)
	for _, line := range strings.Split(string(smaps), "\n") {
		if header.MatchString(line) {
			inLog = strings.Contains(line, dir) && strings.HasSuffix(line, ".mem")
		}
		var kb int
		if _, err := fmt.Sscanf(line, "Private_Dirty: %d kB", &kb); err == nil && inLog {
			total += kb << 10
		}
	}
	return total
}

// TestConfirmedWritesAreOnDisk asks the kernel whether what the store
// confirmed is on disk: a verdict of a peer is not, an override, a verdict
// of this node and its revocation are.
func TestConfirmedWritesAreOnDisk(t *testing.T) {
	clk := newClock()
	dir := filepath.Join(t.TempDir(), "db")
	var fsType unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(dir), &fsType); err != nil || fsType.Type == unix.TMPFS_MAGIC {
		t.Skip("the temporary directory is in memory: nothing is ever written to disk")
	}
	db := startDB(t, New(dir, discardLogger(), Options{Now: clk.Now, Self: pubA}))
	own := verdict(pubA, ipv4("85.0.0.1"), clk.Now(), time.Hour)
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"override set", func() error { return db.SetOverride(Override{Indicator: ipv4("85.0.0.2"), Action: ForceAllow}) }},
		{"override deleted", func() error { _, err := db.DeleteOverride("ipv4:85.0.0.2"); return err }},
		{"own verdict", func() error { _, err := db.Put(own); return err }},
		{"own revocation", func() error { _, err := db.Put(revoke(pubA, own, clk.Now())); return err }},
	} {
		mustPut(t, db, verdict(pubB, ipv4("85.0.0.3"), clk.Now(), time.Hour), true)
		clk.Advance(time.Second)
		if dirtyBytes(t, dir) == 0 {
			t.Skip("cannot see unwritten data here")
		}
		if err := step.do(); err != nil {
			t.Fatal(err)
		}
		if n := dirtyBytes(t, dir); n != 0 {
			t.Errorf("%s: confirmed with %d bytes not on disk", step.name, n)
		}
	}
}

// TestSyncBeforeNotify: the store syncs exactly what this node's operator
// was promised, before subscribers and the caller learn of it.
func TestSyncBeforeNotify(t *testing.T) {
	clk := newClock()
	db := New(filepath.Join(t.TempDir(), "db"), discardLogger(), Options{Now: clk.Now, Self: pubA})
	var steps []string
	var fail error
	db.syncDB = func(b *badger.DB) error {
		steps = append(steps, "sync")
		return errors.Join(fail, b.Sync())
	}
	startDB(t, db)
	db.Subscribe(func(Change) { steps = append(steps, "notify") })
	take := func() []string { out := steps; steps = nil; return out }
	synced, unsynced := []string{"sync", "notify"}, []string{"notify"}

	own, peers := verdict(pubA, ipv4("85.0.0.1"), clk.Now(), time.Hour), verdict(pubB, ipv4("85.0.0.1"), clk.Now(), time.Hour)
	mustPut(t, db, own, true)
	if got := take(); !slices.Equal(got, synced) {
		t.Errorf("own verdict: %v, want %v", got, synced)
	}
	mustPut(t, db, own, false)
	if got := take(); len(got) != 0 {
		t.Errorf("duplicate: %v, want nothing", got)
	}
	mustPut(t, db, peers, true)
	if got := take(); !slices.Equal(got, unsynced) {
		t.Errorf("a peer's verdict: %v, want %v", got, unsynced)
	}
	mustPut(t, db, revoke(pubA, own, clk.Now()), true)
	if got := take(); !slices.Equal(got, synced) {
		t.Errorf("own revocation: %v, want %v", got, synced)
	}

	// A failed sync is no confirmation, although the change took effect.
	fail = syscall.EIO
	if err := db.SetOverride(Override{Indicator: ipv4("85.0.0.2"), Action: ForceAllow}); !errors.Is(err, syscall.EIO) {
		t.Errorf("SetOverride with a failing disk = %v, want EIO", err)
	}
	if got := take(); !slices.Equal(got, synced) {
		t.Errorf("override: %v, want %v", got, synced)
	}
	if err := db.Ready(); !errors.Is(err, syscall.EIO) {
		t.Errorf("Ready after a failed sync = %v, want EIO", err)
	}
	fail = nil
	if deleted, err := db.DeleteOverride("ipv4:85.0.0.2"); err != nil || !deleted {
		t.Errorf("DeleteOverride = %v, %v", deleted, err)
	}
	if err := db.Ready(); err != nil {
		t.Errorf("Ready after a sync that worked: %v", err)
	}
}
