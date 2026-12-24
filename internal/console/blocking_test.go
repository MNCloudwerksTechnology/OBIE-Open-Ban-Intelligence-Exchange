package console

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestBlockingFacts: the overview, the firewall view and the timeline show
// an emergency stop and a trial with time, origin, note and what to do.
func TestBlockingFacts(t *testing.T) {
	stopped := BlockingChange{Action: "blocking-stopped", Origin: "admin-api", UserID: "0", UserName: "root", Note: "ticket 4711",
		At: overviewNow.Add(-time.Minute)}
	in := healthyInput()
	in.mode, in.facts.Enforce = "observe", EnforceFacts{Backend: "nftables", Mode: "observe"}
	in.facts.Blocking = BlockingFacts{State: "stopped", ConfiguredMode: "enforce", Change: stopped, Last: stopped,
		WithdrawErr: "netlink: busy", SaveErr: "disk full"}
	p := buildOverview(in)
	const by = "By root (uid 0) with obiectl or another client of the admin socket. Note: ticket 4711."
	if len(p.Conditions) != 3 || !p.Conditions[0].Warning || !strings.HasPrefix(p.Conditions[0].Title, "Blocking is stopped until it is released: ") ||
		!strings.HasSuffix(p.Conditions[0].Title, "Blocking stopped at "+stamp(stopped.At).Text+". "+by) ||
		p.Conditions[0].Command != "obiectl release-blocking" {
		t.Errorf("conditions = %+v", p.Conditions)
	}
	if p.Node.ModeLabel != "Stopped" || !strings.Contains(p.Node.ModeText, "whatever node.mode (enforce) says") ||
		!strings.HasSuffix(p.Node.BlockingChange, by) {
		t.Errorf("node = %+v", p.Node)
	}
	if k := numberOf(t, p, "Firewall entries"); k.Note != "blocking is stopped" {
		t.Errorf("entries = %+v", k)
	}
	fw := Firewall{Facts: in.facts.Enforce, Blocking: in.facts.Blocking, Pass: &FirewallPass{Mode: "observe", At: overviewNow}}
	s := buildFirewallSummary(overviewNow, "observe", &fw)
	if s.Summary.Title != "Blocking is stopped until it is released." || !strings.Contains(s.Summary.Text, by) ||
		s.Facts[0].Note != "blocking is stopped; node.mode is enforce" {
		t.Errorf("summary = %+v", s)
	}
	if f := buildFirewall(firewallInput{now: overviewNow, mode: "observe", firewall: fw}); !strings.HasPrefix(f.Observe, "Blocking is stopped") {
		t.Errorf("observe = %q", f.Observe)
	}

	in = healthyInput()
	until := overviewNow.Add(10 * time.Minute)
	in.facts.Blocking = BlockingFacts{State: "trial", ConfiguredMode: "observe", Until: until,
		Change: BlockingChange{Action: "blocking-trial-started", Origin: "admin-api", At: overviewNow}}
	p = buildOverview(in)
	if !slices.ContainsFunc(p.Conditions, func(c condition) bool {
		return strings.HasPrefix(c.Title, "Blocking is on trial until "+stamp(until).Text+". Blocking trial started at ") &&
			strings.Contains(c.Next, "Set node.mode to enforce") && c.Command == "obiectl confirm-blocking"
	}) || p.Node.ModeLabel != "Enforce, on trial" {
		t.Errorf("conditions = %+v, node %+v", p.Conditions, p.Node)
	}

	row := newActivityRow(&ActivityEntry{Action: "blocking-stopped", Origin: "stop-file", Note: "why", ExpiresAt: until})
	if row.Kind != "mode" || row.Label != "Blocking stopped" || row.Href != "/enforcement" ||
		!slices.Equal(row.Facts, []string{"By the stop file", "Until " + stamp(until).Text, "Note: why"}) {
		t.Errorf("row = %+v", row)
	}
}
