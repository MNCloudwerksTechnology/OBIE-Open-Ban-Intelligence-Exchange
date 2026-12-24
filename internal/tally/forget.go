package tally

import (
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// Prune forgets the blocks in records that ended before before, and those
// that expired before it while nothing counted any more: a node whose
// backend counts nothing has no Tally, but may have records of one it had.
func Prune(records Records, before time.Time) error {
	_, err := forget(records, func(key string, value []byte) bool {
		if until, _, err := parseEnded(key); strings.HasPrefix(key, keyEnded) {
			return err != nil || until < before.Unix()
		}
		b, err := parseBlock(value)
		return err != nil || b.Until < before.Unix()
	})
	return err
}

// Erase forgets the blocks in records on every range within keeps to, and
// returns how many. The packets they dropped stay in the totals, which name
// no address. If a Tally runs on records, use its Erase.
func Erase(records Records, within func(netip.Prefix) bool) (int, error) {
	return forget(records, func(key string, _ []byte) bool {
		if strings.HasPrefix(key, keyEnded) {
			_, p, err := parseEnded(key)
			return err == nil && within(p)
		}
		p, err := netip.ParsePrefix(strings.TrimPrefix(key, keyActive))
		return err == nil && within(p)
	})
}

// forget deletes the applied and the ended blocks that match, and returns how
// many.
func forget(records Records, match func(key string, value []byte) bool) (int, error) {
	var recs []store.TallyRecord
	for _, prefix := range []string{keyActive, keyEnded} {
		err := records.Tally(prefix, func(key string, value []byte) error {
			if match(key, value) {
				recs = append(recs, store.TallyRecord{Key: key})
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	return len(recs), records.SaveTally(recs)
}

// Erase forgets the blocks on every range within keeps to, applied, ended or
// not saved yet, and returns how many. An applied one is counted anew from
// the next pass on.
func (t *Tally) Erase(within func(netip.Prefix) bool) (int, error) {
	// Not during a save, which would bring back what is erased here.
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	t.mu.Lock()
	if !t.running {
		t.mu.Unlock()
		return 0, errors.New("the counts of blocks are not running")
	}
	unsaved := 0
	over := t.over[:0:0]
	for _, o := range t.over {
		if within(o.prefix) {
			unsaved++
		} else {
			over = append(over, o)
		}
	}
	t.over = over
	stored := map[string]bool{}
	for p := range t.blocks {
		if within(p) {
			stored[keyActive+p.String()] = true
			delete(t.blocks, p)
		}
	}
	t.mu.Unlock() // an emergency stop must not wait for the disk
	ended := 0
	n, err := forget(t.records, func(key string, _ []byte) bool {
		if strings.HasPrefix(key, keyActive) {
			p, err := netip.ParsePrefix(strings.TrimPrefix(key, keyActive))
			if err != nil || !within(p) {
				return false
			}
			delete(stored, key)
			return true
		}
		_, p, err := parseEnded(key)
		if err != nil || !within(p) {
			return false
		}
		ended++
		return true
	})
	if err != nil {
		return 0, err
	}
	t.mu.Lock()
	t.kept -= ended
	t.mu.Unlock()
	return n + unsaved + len(stored), nil
}
