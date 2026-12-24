package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/cli"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// obiectl runs obiectl against the node.
func (n *node) obiectl(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = cli.RunCtl(append([]string{"--socket", filepath.Join(n.dir, "obie.sock")}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// hasNoVerdict checks that the node holds no verdict of publisher on ip.
func (n *node) hasNoVerdict(ctx context.Context, ip string, publisher *node) error {
	d, err := n.explain(ctx, ip)
	if err != nil {
		return err
	}
	if _, ok := contribution(d, publisher); ok {
		return fmt.Errorf("node %s holds a verdict of %s on %s", n.name, publisher.name, ip)
	}
	return nil
}

// TestLeave: a node withdraws everything it published, and obiectl returns
// once the peers were told, or says which withdrawals reached nobody; those
// follow when a peer is back.
func TestLeave(t *testing.T) {
	c := newCluster(t, clusterOptions{backend: config.BackendDryRun}, "A", "B", "C")
	a, b := c.node("A"), c.node("B")
	addrs := make([]string, 40)
	for i := range addrs {
		addrs[i] = fmt.Sprintf("203.0.113.%d", 100+i)
		a.report(t, addrs[i], 0.8, obieproto.ActionBan)
	}
	within(t, startBound, "B gets every report of A", func(ctx context.Context) error {
		var errs []error
		for _, ip := range addrs {
			errs = append(errs, b.hasVerdict(ctx, ip, a, obieproto.ActionBan))
		}
		return errors.Join(errs...)
	})
	code, stdout, stderr := a.obiectl("revoke", "--all")
	// The cluster's warm-up reported some addresses, too.
	var withdrawn int
	if _, err := fmt.Sscanf(stdout, "Withdrew %d active verdicts of this node.", &withdrawn); err != nil || code != cli.ExitOK || withdrawn < len(addrs) {
		t.Fatalf("revoke --all: exit code %d\n%s%s", code, stdout, stderr)
	}
	const told = "every connected peer was told of the verdicts it had"
	if !strings.Contains(stdout, told) {
		t.Errorf("revoke --all does not say that the peers were told:\n%s", stdout)
	}
	for _, peer := range []*node{b, c.node("C")} {
		within(t, requestTimeout, "every verdict of A is withdrawn", func(ctx context.Context) error {
			var errs []error
			for _, ip := range addrs {
				errs = append(errs, peer.hasNoVerdict(ctx, ip, a))
			}
			return errors.Join(errs...)
		})
	}
	if code, stdout, stderr := a.obiectl("revoke", "--all"); code != cli.ExitOK || !strings.Contains(stdout, "Withdrew 0 active verdicts") ||
		!strings.Contains(stdout, "Nothing had to be withdrawn") || strings.Contains(stdout, "told of") {
		t.Errorf("revoke --all again: exit code %d\n%s%s", code, stdout, stderr)
	}

	const ip = "203.0.113.90"
	a.report(t, ip, 0.8, obieproto.ActionBan)
	within(t, meshBound, "B gets the report", func(ctx context.Context) error { return b.hasVerdict(ctx, ip, a, obieproto.ActionBan) })
	b.stop(t)
	c.node("C").stop(t)
	alone := func(what string) {
		t.Helper()
		within(t, meshBound, what, func(ctx context.Context) error {
			resp, err := a.client.Peers(ctx)
			if err == nil && len(resp.Peers) > 0 {
				err = fmt.Errorf("%d peers still connected", len(resp.Peers))
			}
			return err
		})
	}
	alone("A notices that its peers are gone")
	code, stdout, stderr = a.obiectl("revoke", "--all", "--wait", "1s", "--json")
	var res struct {
		Withdrawn, Unsent, Peers int
		Events                   []admin.OutgoingEvent
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("%v\n%s", err, stdout)
	}
	if code != cli.ExitFailure || res.Withdrawn != 1 || res.Unsent != 1 || len(res.Events) != 1 || res.Events[0].Indicator != "ipv4:"+ip ||
		!strings.Contains(stderr, "1 withdrawal was sent to no peer") || !strings.Contains(stderr, ip) {
		t.Errorf("revoke --all without a peer: exit code %d, %+v\n%s", code, res, stderr)
	}
	c.writeConfig(t, b, []*node{a})
	b.start(t)
	within(t, startBound, "the withdrawal reaches B", func(ctx context.Context) error { return b.hasNoVerdict(ctx, ip, a) })

	// A verdict that no peer got needs no withdrawal, and nobody was told.
	b.stop(t)
	alone("A notices that B is gone")
	a.report(t, "203.0.113.89", 0.8, obieproto.ActionBan)
	code, stdout, stderr = a.obiectl("revoke", "--all")
	if code != cli.ExitOK || !strings.Contains(stdout, "Withdrew 1 active verdict of") ||
		!strings.Contains(stdout, "connected to no peer") || strings.Contains(stdout, "told of") {
		t.Errorf("revoke --all of a verdict no peer got: exit code %d\n%s%s", code, stdout, stderr)
	}
}

// TestEraseAddress: an erased address is gone from what the node decides,
// lists, blocks and recorded, the peers were told, and it does not return
// with a restart.
func TestEraseAddress(t *testing.T) {
	c := newCluster(t, clusterOptions{backend: config.BackendDryRun}, "A", "B", "C")
	a, b := c.node("A"), c.node("B")
	const ip, other = "203.0.113.91", "203.0.113.9"
	for _, n := range []*node{a, b} {
		n.report(t, ip, 0.95, obieproto.ActionBan)
		n.report(t, other, 0.95, obieproto.ActionBan)
	}
	within(t, meshBound, "both nodes block both addresses", func(ctx context.Context) error {
		return errors.Join(a.blocks(ctx, ip), a.blocks(ctx, other), b.hasVerdict(ctx, ip, a, obieproto.ActionBan))
	})
	audit := func() string {
		data, err := os.ReadFile(filepath.Join(a.dir, "audit.log"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if !strings.Contains(audit(), `"`+ip+`"`) {
		t.Fatal("the audit log has nothing to erase")
	}

	code, stdout, stderr := a.obiectl("erase", ip, "--json")
	var res admin.ErasureResponse
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("%v\n%s%s", err, stdout, stderr)
	}
	if code != cli.ExitOK || res.Withdrawn != 1 || res.Verdicts != 2 || res.AuditRecords < 2 || res.Warning != "" {
		t.Errorf("erase: exit code %d, %+v\n%s", code, res, stderr)
	}
	within(t, meshBound, "B is told that A withdrew its verdict", func(ctx context.Context) error { return b.hasNoVerdict(ctx, ip, a) })

	check := func(when string) {
		t.Helper()
		within(t, requestTimeout, "A holds nothing "+when, func(ctx context.Context) error {
			d, err := a.explain(ctx, ip)
			if err == nil && (d.State != admin.StateNone || len(d.Publishers) > 0) {
				err = fmt.Errorf("decision %+v", d)
			}
			if blocked, enfErr := a.enforced(ctx, ip); blocked || enfErr != nil {
				err = errors.Join(err, enfErr, fmt.Errorf("blocked: %v", blocked))
			}
			return errors.Join(err, a.blocks(ctx, other))
		})
		if log := audit(); strings.Contains(log, ip) || !strings.Contains(log, other) || !strings.Contains(log, `"action":"address-erased"`) {
			t.Errorf("the audit log %s:\n%s", when, log)
		}
	}
	check("after the erasure")
	a.stop(t)
	c.writeConfig(t, a, []*node{b})
	a.start(t)
	check("after a restart")

	code, stdout, stderr = a.obiectl("erase", ip)
	if code != cli.ExitOK || !strings.Contains(stdout, "audit records") {
		t.Errorf("erase again: exit code %d\n%s%s", code, stdout, stderr)
	}
}
