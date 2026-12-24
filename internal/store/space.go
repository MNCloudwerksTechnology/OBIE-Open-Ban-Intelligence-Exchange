package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Space the store keeps free (ADR 0037). Badger writes its files through
// memory maps: when the disk cannot provide a page, the kernel kills the
// process instead of returning an error. So the store never lets Badger
// write unless there is room for everything one write can set off.
const (
	// flushReserve is room to write a full memtable (memTableSize) out as a
	// table and to fill the next one.
	flushReserve = 2 * memTableSize
	// maxCompactionReserve caps the room kept for a compaction, which
	// writes the merged tables before it removes the old ones.
	maxCompactionReserve = 128 << 20
	// openSlack is the room Badger needs to open or close besides that for
	// the memtables it writes out: the first pages of its new files.
	openSlack = 4 << 20
	// minFreeInodes is the number of files Badger must be able to create:
	// it cannot go on without a new memtable log.
	minFreeInodes = 16
)

// Errors a *SpaceError matches.
var (
	// ErrDiskFull is returned for writes while the file system of the
	// database has less free space than the store's reserve.
	ErrDiskFull = errors.New("disk full")
	// ErrReadOnly is returned for writes while the file system of the
	// database is mounted read-only.
	ErrReadOnly = errors.New("read-only file system")
)

// SpaceError says why the file system of the database takes no writes. The
// database itself is not damaged.
type SpaceError struct {
	Dir string
	// ReadOnly is set for a read-only file system; otherwise it is full.
	ReadOnly bool
	// Free and Need are the free bytes and those the store keeps free.
	Free, Need uint64
	// Inodes is set when the file system can hold no more files.
	Inodes bool
}

// Error names the condition and what to do about it.
func (e *SpaceError) Error() string {
	switch {
	case e.ReadOnly:
		return fmt.Sprintf("the file system of %s is read-only; look for disk errors (sudo dmesg) and make it writable again", e.Dir)
	case e.Inodes:
		return fmt.Sprintf("the disk is full: the file system of %s can hold no more files; delete files on it", e.Dir)
	}
	return fmt.Sprintf("the disk is full: %s free for %s, but the event store needs %s; free up disk space",
		mebibytes(e.Free), e.Dir, mebibytes(e.Need))
}

// Is matches ErrReadOnly or ErrDiskFull.
func (e *SpaceError) Is(target error) bool {
	if e.ReadOnly {
		return target == ErrReadOnly
	}
	return target == ErrDiskFull
}

func mebibytes(n uint64) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }

// diskSpace is what the kernel tells about a file system.
type diskSpace struct {
	// free is what an unprivileged user may still use.
	free, total uint64
	// freeInodes is meaningless if inodes is 0, as on btrfs.
	freeInodes, inodes uint64
	readOnly           bool
}

// check returns the *SpaceError of a file system with less than need bytes
// free, or nil.
func (d diskSpace) check(dir string, need uint64) error {
	e := &SpaceError{Dir: dir, ReadOnly: d.readOnly, Free: d.free, Need: need,
		Inodes: d.inodes > 0 && d.freeInodes < minFreeInodes}
	if e.ReadOnly || e.Inodes || d.free < need {
		return e
	}
	return nil
}

// reserve is the free space the store insists on for a database whose
// tables take tables bytes, on a file system of total bytes. It is never
// more than a quarter of the file system, so that a small volume of its
// own stays usable.
func reserve(tables, total uint64) uint64 {
	return min(flushReserve+min(tables, maxCompactionReserve), total/4)
}

// checkSpace reports whether the database may be written: nil, or a
// *SpaceError. It logs when that changes and sets the metrics. A store that
// ran out of space takes writes again only once a quarter more than the
// reserve is free, so that it does not flap.
func (s *DB) checkSpace() error {
	if s.dir == "" {
		return nil
	}
	d, err := s.statfs(s.dir)
	if err != nil {
		return nil //nolint:nilerr // Unknown: Badger reports what is wrong.
	}
	s.spaceMu.Lock()
	defer s.spaceMu.Unlock()
	need := reserve(uint64(max(s.tableBytes.Load(), 0)), d.total) // #nosec G115 -- not negative.
	limit := need
	if s.unwritable {
		limit += need / 4
	}
	err = d.check(s.dir, limit)
	diskFreeGauge.Set(float64(d.free))
	diskReserveGauge.Set(float64(need))
	writableGauge.Set(1)
	if err != nil {
		writableGauge.Set(0)
	}
	if was := s.unwritable; was != (err != nil) {
		s.unwritable = err != nil
		if err != nil {
			s.log.Error("the event store takes no new verdicts: its disk is full or read-only", "error", err,
				"next", "free up disk space, or make the file system writable again; the node goes on by itself then, "+
					"and until then it keeps its blocks")
		} else {
			s.log.Info("the event store takes verdicts again", "dir", s.dir)
		}
	}
	return err
}

// CheckDir returns a *SpaceError if the file system of the state directory
// holding the database dir is too full to open the database, or read-only,
// and nil if it is not or this user may not look.
func CheckDir(dir string) error { return checkOpen(dir, statfs) }

// checkOpen checks that there is room to open or close the database in dir,
// which writes the memtable logs out as tables.
func checkOpen(dir string, statfs func(string) (diskSpace, error)) error {
	at := dir
	if _, err := os.Stat(dir); err != nil {
		at = filepath.Dir(dir)
	}
	d, err := statfs(at)
	if err != nil {
		return nil //nolint:nilerr // Unknown: opening reports what is wrong.
	}
	return d.check(dir, openSlack+sizeOf(dir, ".mem", allocated))
}

// sizeOf adds up size over the files in dir with extension ext; files that
// cannot be read count nothing.
func sizeOf(dir, ext string, size func(fs.FileInfo) int64) uint64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n uint64
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ext {
			continue
		}
		if info, err := e.Info(); err == nil {
			n += uint64(max(size(info), 0)) // #nosec G115 -- not negative.
		}
	}
	return n
}

// measureTables updates the size of the tables, which the reserve follows.
func (s *DB) measureTables() {
	if s.dir != "" {
		s.tableBytes.Store(int64(sizeOf(s.dir, ".sst", fs.FileInfo.Size))) // #nosec G115 -- a file size.
	}
}
