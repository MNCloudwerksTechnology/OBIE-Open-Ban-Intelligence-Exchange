//go:build privileged && linux

package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/daemon"
	"github.com/MNCloudwerksTechnology/obie/internal/testrights"
)

// trialLength is the shortest trial; trialEnd is within which the blocks
// must be gone, counted from its start.
const (
	trialLength = blocking.MinTrial
	trialEnd    = trialLength + 3*time.Second
)

// TestBlockingSwitchNFTables: X is the address the operator manages the
// server from, and a block locks it out. The emergency stop lets it in
// again within 5 seconds; a trial does so by itself, also if the node died
// during it, since the kernel ends the blocks.
func TestBlockingSwitchNFTables(t *testing.T) {
	if !isolated {
		testrights.Missing(t, "cannot create a network namespace (unshare -rn / unshare -n); not touching the host firewall")
	}
	ns := newNetNS(t)
	x := newTarget(t, ns, ipX)
	c := &cluster{byName: map[string]*node{}, opts: clusterOptions{backend: config.BackendNFTables}}
	for _, name := range []string{"A", "B", "C"} { // B and C only appear in A's trust list
		n := newNode(t, name)
		c.nodes = append(c.nodes, n)
		c.byName[name] = n
	}
	a := c.node("A")
	a.hooks = daemon.Testing{NFTablesNetNS: ns}
	t.Cleanup(func() { c.stopAll(t) })
	c.writeConfig(t, a, nil)
	a.start(t)

	change := func(t *testing.T, path string, limit time.Duration) *blocking.Status {
		t.Helper()
		var status *blocking.Status
		err := call(func(ctx context.Context) error {
			var err error
			status, err = a.client.ChangeBlocking(ctx, path, admin.BlockingRequest{ForSeconds: int64(limit / time.Second), Note: "e2e"})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	state := func(want blocking.State) func(context.Context) error {
		return func(ctx context.Context) error {
			s, err := a.client.Blocking(ctx)
			if err != nil {
				return err
			}
			if s.State != want {
				return fmt.Errorf("state %s, want %s", s.State, want)
			}
			return nil
		}
	}

	err := call(func(ctx context.Context) error {
		_, err := a.client.SetOverride(ctx, admin.OverrideRequest{Indicator: ipX, Action: admin.ActionForceBlock})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	within(t, enforcementBound, "the block locks X out", x.dropped)
	began := time.Now()
	change(t, admin.BlockingStopPath, 0)
	if err := x.reachable(t.Context()); err != nil {
		t.Fatalf("after the stop: %v", err)
	}
	t.Logf("the stop let X in after %s", time.Since(began).Round(time.Millisecond))
	holds(t, quietPeriod, "X stays in while blocking is stopped", x.reachable)

	began = time.Now()
	change(t, admin.BlockingTrialPath, trialLength)
	within(t, enforcementBound, "the trial locks X out", x.dropped)
	within(t, time.Until(began.Add(trialEnd)), "X gets in again by itself", x.reachable)
	within(t, 2*time.Second, "blocking is stopped after the trial", state(blocking.StateStopped))

	change(t, admin.BlockingReleasePath, 0)
	within(t, enforcementBound, "the release locks X out again", x.dropped)
	began = time.Now()
	change(t, admin.BlockingTrialPath, trialLength)
	// The pass that shortens the blocks to the trial runs within the
	// debounce delay.
	within(t, enforcementBound, "the applied block ends with the trial", func(ctx context.Context) error {
		resp, err := a.client.Enforced(ctx)
		if err != nil {
			return err
		}
		if len(resp.Entries) != 1 || resp.Entries[0].ExpiresAt.After(began.Add(trialEnd)) {
			return fmt.Errorf("entries %+v", resp.Entries)
		}
		return nil
	})
	a.stop(t) // like a crash, a stop leaves the blocks to the kernel
	if err := x.dropped(t.Context()); err != nil {
		t.Fatalf("right after the node died: %v", err)
	}
	within(t, time.Until(began.Add(trialEnd)), "X gets in again without the node", x.reachable)
	a.start(t)
	within(t, 2*time.Second, "the trial does not survive the restart", state(blocking.StateStopped))
	holds(t, quietPeriod, "X stays in after the restart", x.reachable)
}
