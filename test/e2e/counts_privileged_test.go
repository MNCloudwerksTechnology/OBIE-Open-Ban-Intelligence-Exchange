//go:build privileged && linux

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/nftables"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/daemon"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
	"github.com/MNCloudwerksTechnology/obie/internal/testrights"
)

// TestBlockedTrafficIsCounted: B acts on A's reports and counts the packets
// its firewall drops, per address and family. The numbers are exactly what
// was sent through a renewed block, a restart and a new table, and the
// summary of the day names nobody (ADR 0044).
func TestBlockedTrafficIsCounted(t *testing.T) {
	if !isolated {
		testrights.Missing(t, "cannot create a network namespace (unshare -rn / unshare -n); not touching the host firewall")
	}
	const (
		seenByA  = "203.0.113.60"
		seenByA6 = "2001:db8::60"
		seenByB  = "203.0.113.61"
	)
	netns := newNetNS(t)
	err := inNetNS(netns, func() error {
		for _, args := range []string{"link set lo up", "addr add " + seenByA + "/32 dev lo", "addr add " + seenByA6 + "/128 dev lo nodad"} {
			if out, err := exec.Command("ip", strings.Fields(args)...).CombinedOutput(); err != nil { // #nosec G204 -- fixed commands.
				return fmt.Errorf("ip %s: %w: %s", args, err, out)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	c := &cluster{byName: map[string]*node{}}
	a, b := newNode(t, "A"), newNode(t, "B")
	b.hooks = daemon.Testing{NFTablesNetNS: netns}
	c.nodes = []*node{a, b}
	t.Cleanup(func() { c.stopAll(t) })
	configure := func(n *node, rest string) {
		t.Helper()
		text := fmt.Sprintf("admin: {socket: %s, socket_group: obie-e2e-no-such-group}\nlog: {level: debug}\n", filepath.Join(n.dir, "obie.sock")) + rest
		if err := os.WriteFile(n.config, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		n.start(t)
	}
	configure(a, fmt.Sprintf("node: {state_dir: %s}\nmesh: {listen: [/ip4/127.0.0.1/tcp/0]}\n", filepath.Join(a.dir, "state")))
	configure(b, fmt.Sprintf("node: {state_dir: %s, mode: enforce}\nmesh: {listen: [/ip4/127.0.0.1/tcp/0], bootstrap: [%s/p2p/%s]}\n"+
		"trust: {publishers: [{peer_id: %s, name: colleague, weight: 1.0}]}\ndecision: {threshold: 0.8, quorum: 1}\n"+
		"enforce: {backend: nftables, reconcile_interval: 1s}\n",
		filepath.Join(b.dir, "state"), a.endpoints.Mesh[0], a.peerID, a.peerID))
	c.awaitMesh(t, a, b)

	// send sends n packets of 100 bytes from ip, which B's firewall drops.
	send := func(ip string, n int) {
		t.Helper()
		err := inNetNS(netns, func() error {
			conn, err := net.DialUDP("udp", &net.UDPAddr{IP: net.ParseIP(ip)}, &net.UDPAddr{IP: net.ParseIP(ip), Port: 9})
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			for range n {
				if _, err := conn.Write(make([]byte, 72)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	entries := func(ctx context.Context) (map[string]admin.EnforcedEntry, *admin.EnforcedResponse, error) {
		resp, err := b.client.Enforced(ctx)
		if err != nil {
			return nil, nil, err
		}
		out := map[string]admin.EnforcedEntry{}
		for _, e := range resp.Entries {
			out[strings.TrimSuffix(strings.TrimSuffix(e.Prefix, "/32"), "/128")] = e
		}
		return out, resp, nil
	}
	var first map[string]admin.EnforcedEntry
	// want waits until B shows the packets each address sent while blocked.
	want := func(when string, a4, a6, b4 uint64) {
		t.Helper()
		within(t, enforcementBound, when, func(ctx context.Context) error {
			got, resp, err := entries(ctx)
			if err != nil {
				return err
			}
			for ip, n := range map[string]uint64{seenByA: a4, seenByA6: a6, seenByB: b4} {
				e, ok := got[ip]
				if !ok || e.Dropped == nil || e.Dropped.Packets != n || e.FirstReport == nil || (n > 0) != (e.LastDroppedAt != nil) {
					return fmt.Errorf("%s = %+v, want %d packets", ip, e, n)
				}
				if first != nil && (!e.BlockedSince.Equal(*first[ip].BlockedSince) || e.FirstReport.By != first[ip].FirstReport.By ||
					!e.FirstReport.At.Equal(*first[ip].FirstReport.At)) {
					return fmt.Errorf("%s = %+v, want its block to begin like %+v", ip, e, first[ip])
				}
			}
			if d := resp.Dropped; d == nil || d.IPv4 != (admin.CountResponse{Packets: a4 + b4, Bytes: 100 * (a4 + b4)}) ||
				d.IPv6 != (admin.CountResponse{Packets: a6, Bytes: 120 * a6}) {
				return fmt.Errorf("dropped = %+v, want %d and %d packets", resp.Dropped, a4+b4, a6)
			}
			first = got
			return nil
		})
	}

	// The metrics belong to the process, which other tests ran in before.
	const (
		packets4 = `obie_enforcer_dropped_packets_total{family="ipv4"}`
		packets6 = `obie_enforcer_dropped_packets_total{family="ipv6"}`
		bytes4   = `obie_enforcer_dropped_bytes_total{family="ipv4"}`
		gaps     = `obie_enforcer_count_gaps_total`
	)
	before := map[string]float64{}
	for _, sample := range []string{packets4, packets6, bytes4, gaps} {
		before[sample] = metricValue(t, b, sample)
	}

	a.report(t, seenByA, 0.9, "ban")
	a.report(t, seenByA6, 0.9, "ban")
	b.report(t, seenByB, 0.9, "ban")
	want("three blocks", 0, 0, 0)
	for ip, by := range map[string]string{seenByA: admin.ReportedByPeer, seenByA6: admin.ReportedByPeer, seenByB: admin.ReportedByNode} {
		if e := first[ip]; e.FirstReport.By != by || time.Since(*e.FirstReport.At).Abs() > time.Minute {
			t.Errorf("%s first reported by %+v, want %s just now", ip, e.FirstReport, by)
		}
	}
	send(seenByA, 5)
	send(seenByA6, 2)
	want("the first packets", 5, 2, 0)

	// B sees it too and reports it for longer, which replaces the entry.
	longer := reportRequest(seenByA, 0.9, "ban")
	longer.TTL = admin.TTL(20 * 24 * time.Hour)
	if _, err := b.client.Report(t.Context(), longer); err != nil {
		t.Fatal(err)
	}
	within(t, enforcementBound, "the new expiry", func(ctx context.Context) error {
		got, _, err := entries(ctx)
		if err == nil && time.Until(got[seenByA].ExpiresAt) < 19*24*time.Hour {
			err = fmt.Errorf("%+v", got[seenByA])
		}
		return err
	})
	send(seenByA, 3)
	want("a replaced entry", 8, 2, 0)
	for sample, n := range map[string]float64{packets4: 8, packets6: 2, bytes4: 800, gaps: 0} {
		if got := metricValue(t, b, sample) - before[sample]; got != n {
			t.Errorf("%s = %v, want %v", sample, got, n)
		}
	}

	b.stop(t)
	send(seenByA, 4) // the kernel goes on blocking
	b.start(t)
	want("a restart", 12, 2, 0)
	day := time.Now().UTC().Format(time.DateOnly)
	if s, err := b.client.Summary(t.Context(), "", ""); err != nil || len(s.Gaps) != 0 {
		t.Errorf("summary = %+v, %v; want no gap after a restart", s, err)
	}

	conn, err := nftables.New(nftables.WithNetNSFd(netns))
	if err != nil {
		t.Fatal(err)
	}
	conn.DelTable(&nftables.Table{Name: nft.Table, Family: nftables.TableFamilyINet})
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	want("a new table", 12, 2, 0)
	send(seenByA, 2)
	want("a new table that counts", 14, 2, 0)

	// An emergency stop withdraws the blocks and keeps what they dropped.
	if _, err := b.client.ChangeBlocking(t.Context(), admin.BlockingStopPath, admin.BlockingRequest{}); err != nil {
		t.Fatal(err)
	}
	send(seenByA, 1) // reaches the server, so it is not counted
	if _, err := b.client.ChangeBlocking(t.Context(), admin.BlockingReleasePath, admin.BlockingRequest{}); err != nil {
		t.Fatal(err)
	}
	within(t, enforcementBound, "the blocks after the stop", func(ctx context.Context) error {
		if got, _, err := entries(ctx); err != nil || len(got) != 3 {
			return fmt.Errorf("%d entries, %w", len(got), err)
		}
		return nil
	})
	send(seenByA, 1)
	within(t, enforcementBound, "the packet after the stop", func(ctx context.Context) error {
		_, resp, err := entries(ctx) // reads the counters
		if err == nil && resp.Dropped.IPv4.Packets != 15 {
			err = fmt.Errorf("dropped = %+v, want 15 packets", resp.Dropped)
		}
		return err
	})

	s, err := b.client.Summary(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if s.To < day || s.Blocked != 3 || s.TriedWhileBlocked == nil || *s.TriedWhileBlocked != 2 ||
		s.FirstReported != (admin.FirstReportedResponse{ThisNode: 1, OtherNodes: 2}) || s.FirstReportedElsewhereShare == nil ||
		!near(*s.FirstReportedElsewhereShare, 2.0/3) || s.Dropped.IPv4.Packets != 15 || s.Dropped.IPv6.Packets != 2 || s.UnassignedPackets != 0 {
		t.Errorf("summary = %+v", s)
	}
	if len(s.Gaps) != 1 || s.Gaps[0].Reason != "table_rebuilt" {
		t.Errorf("gaps = %+v, want the new table", s.Gaps)
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{a.peerID, b.peerID, "colleague", seenByA, seenByA6, seenByB} {
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("the summary names %s: %s", secret, data)
		}
	}
}
