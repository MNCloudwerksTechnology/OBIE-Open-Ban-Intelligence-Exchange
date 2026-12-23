package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dgraph-io/badger/v4"
)

const (
	// journalFile holds, in the database directory, the operator's changes
	// of overrides made while the disk was full.
	journalFile = "OVERRIDES"
	// journalSize is its size, taken when the database opens: writing into
	// it later needs no free space. It holds a thousand overrides with
	// short notes.
	journalSize = 256 << 10
)

// pendingOverride is a line of the journal: the override set on an
// indicator, or none if it was deleted.
type pendingOverride struct {
	Key      string    `json:"key"`
	Override *Override `json:"override"`
}

// journal keeps the operator's overrides while the disk is full and Badger
// must not write (ADR 0037): a file of fixed size with one JSON line per
// change, followed by zeros, and the changes in memory. They take
// precedence over the database, which gets them once there is space.
// Changes are serialized by DB.writeMu; mu guards the map for readers.
type journal struct {
	path string
	mu   sync.RWMutex
	ops  map[string]*Override
	used int64
}

// openJournal reads the journal in dir. A line cut off by a crash was never
// confirmed; it and what follows are dropped.
func openJournal(dir string) (*journal, error) {
	j := &journal{path: filepath.Join(dir, journalFile), ops: map[string]*Override{}}
	data, err := os.ReadFile(j.path)
	if errors.Is(err, fs.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	for {
		line, _, complete := bytes.Cut(data[j.used:], []byte{'\n'})
		var op pendingOverride
		if !complete || json.Unmarshal(line, &op) != nil || op.Key == "" {
			return j, nil
		}
		j.ops[op.Key] = op.Override
		j.used += int64(len(line)) + 1
	}
}

// allocate gives the journal its size on disk.
func (j *journal) allocate() error {
	info, err := os.Stat(j.path)
	if err == nil && info.Size() >= journalSize {
		return nil
	}
	return j.write(j.used, make([]byte, journalSize-j.used), os.O_CREATE)
}

// write writes data at off and returns once it is on disk.
func (j *journal) write(off int64, data []byte, flags int) error {
	f, err := os.OpenFile(j.path, os.O_WRONLY|flags, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(data, off)
	if err == nil {
		err = f.Sync() // also makes the file's name durable on Linux file systems
	}
	return errors.Join(err, f.Close())
}

// add records that o is the override on key from now on, or none if o is
// nil, and returns once that is on disk.
func (j *journal) add(key string, o *Override) error {
	line, err := json.Marshal(pendingOverride{Key: key, Override: o})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if j.used+int64(len(line)) > journalSize {
		return errors.New("too many overrides changed while the disk is full")
	}
	if err := j.write(j.used, line, 0); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ops[key] = o
	j.used += int64(len(line))
	return nil
}

// clear forgets every change, once the database has them.
func (j *journal) clear() error {
	if err := j.write(0, make([]byte, j.used), 0); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ops, j.used = map[string]*Override{}, 0
	return nil
}

// pending returns the changes the database does not have yet; nil overrides
// are deletions. Read it before the database: a change is in one of them at
// any time.
func (j *journal) pending() map[string]*Override {
	if j == nil {
		return nil
	}
	j.mu.RLock()
	defer j.mu.RUnlock()
	return maps.Clone(j.ops)
}

// writable prepares a write: it returns a *SpaceError while the disk takes
// none, and else first brings the overrides changed meanwhile into the
// database, so that no older one replaces a newer one. Callers hold writeMu.
func (s *DB) writable() error {
	if err := s.checkSpace(); err != nil {
		return err
	}
	pending := s.pendingOverrides()
	if len(pending) == 0 {
		return nil
	}
	now := s.opts.Now()
	for _, key := range slices.Sorted(maps.Keys(pending)) {
		err := s.update(func(txn *badger.Txn) error { return replaceOverride(txn, key, pending[key], now) })
		if err != nil {
			return fmt.Errorf("store the override on %s set while the disk was full: %w", key, err)
		}
	}
	if err := s.sync(); err != nil {
		return err
	}
	if err := s.journal.Load().clear(); err != nil {
		return fmt.Errorf("clear %s: %w", journalFile, err)
	}
	s.log.Info("stored the overrides changed while the disk was full", "overrides", len(pending))
	return nil
}

func (s *DB) pendingOverrides() map[string]*Override { return s.journal.Load().pending() }

// journalOverride records an override, or its deletion if o is nil, in the
// journal, because the disk is full: full is the *SpaceError.
func (s *DB) journalOverride(full error, key string, o *Override) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return ErrClosed
	}
	j := s.journal.Load()
	if j == nil || !errors.Is(full, ErrDiskFull) {
		return full
	}
	if err := j.add(key, o); err != nil {
		return errors.Join(full, err)
	}
	return nil
}

// replaceOverride makes o the override on the indicator key, or removes it
// if o is nil. An override that expired before now and is replaced is kept
// as expired.
func replaceOverride(txn *badger.Txn, indicator string, o *Override, now time.Time) error {
	key := overrideKey(indicator)
	old, err := deleteOverride(txn, key)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return err
	case !old.Active(now):
		if err := archiveOverride(txn, &old); err != nil {
			return err
		}
	}
	if o == nil {
		return nil
	}
	data, err := json.Marshal(o)
	if err != nil {
		return err
	}
	e := badger.NewEntry(key, data)
	if o.ExpiresAt.IsZero() {
		return txn.SetEntry(e)
	}
	e.ExpiresAt = badgerExpiry(o.ExpiresAt.Add(OverrideRetention))
	if err := txn.SetEntry(e); err != nil {
		return err
	}
	return txn.Set(expiryKey(o.ExpiresAt, key), nil)
}
