package tally

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// keys returns the keys of the blocks in the store of n.
func (n *node) keys() []string {
	n.t.Helper()
	var out []string
	for _, prefix := range []string{keyActive, keyEnded} {
		if err := n.db.Tally(prefix, func(key string, _ []byte) error { out = append(out, key); return nil }); err != nil {
			n.t.Fatal(err)
		}
	}
	return out
}

func only(addr string) func(netip.Prefix) bool {
	return func(p netip.Prefix) bool { return p == prefix(addr) }
}

// TestErase: an erased address leaves no block, applied, ended or not saved
// yet, and the totals stay.
func TestErase(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, there(t0))
	n.block(addrB, time.Hour, there(t0))
	n.kernel.send(t, addrA, 3)
	n.pass()
	n.unblock(addrA)
	n.now = n.now.Add(time.Minute)
	n.block(addrA, time.Hour, there(t0)) // blocked again: one ended, one applied
	got, err := n.tally.Erase(only(addrA))
	if err != nil || got != 2 {
		t.Fatalf("Erase = %d, %v; want both blocks", got, err)
	}
	for _, key := range n.keys() {
		if strings.Contains(key, addrA) {
			t.Errorf("%s is left", key)
		}
	}
	if got := n.tally.Totals().IPv4.Packets; got != 3 {
		t.Errorf("total = %d, want 3", got)
	}
	if _, ok := n.tally.Lookup(prefix(addrB)); !ok {
		t.Error("the other block is gone")
	}
	n.unblock(addrA)
	n.unblock(addrB)
	n.stop()

	// Without a Tally, as on a node that counts no more.
	if got, err := Erase(n.db, only(addrB)); err != nil || got != 1 {
		t.Errorf("Erase of the records = %d, %v; want 1", got, err)
	}
}

// TestEraseWhileTheDiskIsStuck: an address erased while the counts are being
// saved does not come back with them, and an emergency stop waits for neither.
func TestEraseWhileTheDiskIsStuck(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, there(t0))
	n.block(addrB, time.Hour, there(t0))
	disk := &stuckStore{DB: n.db, writing: make(chan struct{}, 10), release: make(chan struct{})}
	n.tally.records = disk
	key := "ipv4:" + addrA
	n.gate.Handle(decision.Change{Type: decision.ChangeRemoved, Key: key, Decision: n.blocks[key]})
	pass := make(chan error, 1)
	go func() { pass <- n.rec.Reconcile(context.Background()) }() // the block ends and is saved
	<-disk.writing
	erased := make(chan error, 1)
	go func() {
		_, err := n.tally.Erase(only(addrA))
		erased <- err
	}()
	time.Sleep(50 * time.Millisecond) // it waits for the disk

	n.gate.SetMode(config.ModeObserve)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	withdrawn := make(chan error, 1)
	go func() { withdrawn <- n.rec.Withdraw(ctx) }()
	select {
	case err := <-withdrawn:
		if err != nil || n.kernel.exists {
			t.Errorf("Withdraw = %v, table left: %v", err, n.kernel.exists)
		}
	case <-ctx.Done():
		t.Error("the stop waits for the disk")
	}

	close(disk.release)
	for _, done := range []chan error{pass, erased} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	n.stop()
	for _, key := range n.keys() {
		if strings.Contains(key, addrA) {
			t.Errorf("%s is left", key)
		}
	}
}

// TestPrune: what an earlier run left is forgotten by when it ended, or was
// to end.
func TestPrune(t *testing.T) {
	n := newNode(t)
	n.block(addrA, time.Hour, there(t0))
	n.block(addrB, 3*time.Hour, there(t0))
	n.unblock(addrA)
	n.stop()
	if err := n.db.SaveTally([]store.TallyRecord{{Key: keyEnded + "x", Value: []byte("{}")}}); err != nil {
		t.Fatal(err)
	}
	if err := Prune(n.db, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := n.keys(); len(got) != 1 || !strings.Contains(got[0], addrB) {
		t.Errorf("left = %q, want only the block until later", got)
	}
	if err := Prune(n.db, t0.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := n.keys(); len(got) != 0 {
		t.Errorf("left = %q", got)
	}
}
