package store

import (
	"fmt"

	"github.com/dgraph-io/badger/v4"
)

// tallyBatch is how many records SaveTally writes in one transaction, well
// below what Badger takes with the memtable size of badgerOptions.
const tallyBatch = 1000

// TallyRecord is a record of package tally: opaque bytes under a key. An
// empty Value deletes the record.
type TallyRecord struct {
	Key   string
	Value []byte
}

// SaveTally writes records, each as a whole but not all at once: after an
// error or a crash, the first ones may be stored. It does not wait for the
// disk, so a power loss may undo the last writes. While the disk is full or
// read-only it stores nothing and returns an error matching ErrDiskFull or
// ErrReadOnly.
func (s *DB) SaveTally(records []TallyRecord) error {
	for len(records) > 0 {
		n := min(len(records), tallyBatch)
		if err := s.saveTally(records[:n]); err != nil {
			return fmt.Errorf("save the counts of blocks: %w", err)
		}
		records = records[n:]
	}
	return nil
}

func (s *DB) saveTally(records []TallyRecord) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.writable(); err != nil {
		return err
	}
	return s.update(func(txn *badger.Txn) error {
		for _, r := range records {
			key := join(prefixTally, []byte(r.Key))
			var err error
			if len(r.Value) == 0 {
				err = txn.Delete(key)
			} else {
				err = txn.Set(key, r.Value)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Tally calls fn for every record whose key starts with prefix, by key.
// value is only valid during the call.
func (s *DB) Tally(prefix string, fn func(key string, value []byte) error) error {
	return s.view(func(txn *badger.Txn) error {
		it := txn.NewIterator(badger.IteratorOptions{Prefix: join(prefixTally, []byte(prefix)), PrefetchValues: true, PrefetchSize: 100})
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			key := string(it.Item().Key()[len(prefixTally):])
			if err := it.Item().Value(func(v []byte) error { return fn(key, v) }); err != nil {
				return fmt.Errorf("read the counts of blocks: %w", err)
			}
		}
		return nil
	})
}
