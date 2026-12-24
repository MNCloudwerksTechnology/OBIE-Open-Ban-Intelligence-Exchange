package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestTallyRecords(t *testing.T) {
	db := NewMemory(discardLogger(), Options{})
	if err := db.SaveTally([]TallyRecord{{Key: "a", Value: []byte("1")}}); !errors.Is(err, ErrClosed) {
		t.Errorf("SaveTally on a closed store = %v", err)
	}
	startDB(t, db)
	var recs []TallyRecord
	for i := range 2*tallyBatch + 1 { // more than one transaction
		recs = append(recs, TallyRecord{Key: fmt.Sprintf("b/%05d", i), Value: []byte("x")})
	}
	recs = append(recs, TallyRecord{Key: "a", Value: []byte("1")})
	if err := db.SaveTally(recs); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveTally([]TallyRecord{{Key: "b/00000"}, {Key: "b/none"}}); err != nil {
		t.Fatal(err)
	}
	count := func(prefix string) (n int, first string) {
		t.Helper()
		err := db.Tally(prefix, func(key string, value []byte) error {
			if n++; n == 1 {
				first = key + "=" + string(value)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return n, first
	}
	if n, first := count("b/"); n != 2*tallyBatch || first != "b/00001=x" {
		t.Errorf("b/ = %d from %s", n, first)
	}
	if n, first := count(""); n != 2*tallyBatch+1 || first != "a=1" {
		t.Errorf("all = %d from %s", n, first)
	}
	stop := errors.New("stop")
	if err := db.Tally("", func(string, []byte) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("Tally = %v, want the callback's error", err)
	}
	if err := db.Sweep(db.opts.Now()); err != nil {
		t.Error(err)
	}
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
