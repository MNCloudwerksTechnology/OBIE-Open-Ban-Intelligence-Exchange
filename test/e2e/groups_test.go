package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

// examples is the directory of the documented fleet example.
var examples = filepath.Join("..", "..", "documentation", "examples", "fleet")

// TestFleetExample runs the documented example of one operator with several
// customers: a server blocks an address that servers of two customers
// report, and not one that two servers of one customer report. The files are
// the documented ones; only the peer IDs, the paths and what the test needs
// to run on one host differ.
func TestFleetExample(t *testing.T) {
	c := &cluster{byName: map[string]*node{}}
	north1, north2, south := newNode(t, "north-web-1"), newNode(t, "north-web-2"), newNode(t, "south-shop-1")
	east := newNode(t, "east") // reads the example
	c.nodes = []*node{east, north1, north2, south}
	t.Cleanup(func() { c.stopAll(t) })

	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(examples, name)) // #nosec G304 -- fixed repository path.
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(text string, pairs ...string) string {
		t.Helper()
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(text, pairs[i]) {
				t.Fatalf("the example does not hold %q", pairs[i])
			}
			text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
		}
		return text
	}
	roster := filepath.Join(east.dir, "roster.yaml")
	write(roster, replace(read("roster.yaml"),
		"12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf", north1.peerID,
		"12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd", north2.peerID,
		"12D3KooWEyoppNCUx8Yx66oV9fJnriXwCcXwDDUA2kj6vnc6iDEp", south.peerID))
	local := func(n *node) string {
		return fmt.Sprintf("admin: {socket: %s, socket_group: obie-e2e-no-such-group}\naudit: {path: %s}\nlog: {level: debug}\n",
			filepath.Join(n.dir, "obie.sock"), filepath.Join(n.dir, "audit.log"))
	}
	write(east.config, replace(read("obie.yaml"),
		"/etc/obie/roster.yaml", roster,
		"  mode: enforce\n", "  mode: enforce\n  state_dir: "+filepath.Join(east.dir, "state")+"\n",
		"  membership: closed\n", "  membership: closed\n  listen: [/ip4/127.0.0.1/tcp/0]\n")+local(east))
	east.start(t)
	for _, n := range []*node{north1, north2, south} {
		write(n.config, fmt.Sprintf("node: {state_dir: %s}\nmesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\n  bootstrap: [%s/p2p/%s]\n",
			filepath.Join(n.dir, "state"), east.endpoints.Mesh[0], east.peerID)+local(n))
		n.start(t)
	}
	for _, n := range []*node{north1, north2, south} {
		c.awaitMesh(t, n, east)
	}

	const oneCustomer, twoCustomers = "203.0.113.50", "203.0.113.51"
	north1.report(t, oneCustomer, 0.8, "ban")
	north2.report(t, oneCustomer, 0.8, "ban")
	explain := func(ip string, check func(*admin.DecisionResponse) error) {
		t.Helper()
		within(t, propagationBound, "decision on "+ip, func(ctx context.Context) error {
			d, err := east.client.Explain(ctx, ip)
			if err != nil {
				return err
			}
			if err := check(d); err != nil {
				return fmt.Errorf("%w: %+v", err, d)
			}
			return nil
		})
	}
	explain(oneCustomer, func(d *admin.DecisionResponse) error {
		if len(d.Publishers) != 2 || d.State != admin.StateNone || d.Contributors != 1 || d.Score != 0.8 || !d.GroupsPreventedBlock {
			return fmt.Errorf("want no block, prevented by the group of two servers")
		}
		return nil
	})

	north1.report(t, twoCustomers, 0.8, "ban")
	south.report(t, twoCustomers, 0.8, "ban")
	explain(twoCustomers, func(d *admin.DecisionResponse) error {
		if d.State != admin.StateBlock || d.Contributors != 2 || len(d.Groups) != 2 || d.LocalAutoblock {
			return fmt.Errorf("want a block of two customers")
		}
		return nil
	})
	within(t, enforcementBound, "the block at the firewall backend", func(ctx context.Context) error {
		resp, err := east.client.Enforced(ctx)
		if err != nil {
			return err
		}
		if len(resp.Entries) != 1 || resp.Entries[0].Prefix != twoCustomers+"/32" {
			return fmt.Errorf("applied: %+v", resp.Entries)
		}
		return nil
	})
	within(t, propagationBound, "the audit log", func(context.Context) error {
		data, err := os.ReadFile(filepath.Join(east.dir, "audit.log"))
		if err != nil {
			return err
		}
		for _, want := range []string{`"action":"group-limited"`, `"groups":[{"group":"customer-north","publishers":2,"score":0.8}]`,
			`"groups":[{"group":"customer-north","publishers":1,"score":0.8},{"group":"customer-south","publishers":1,"score":0.8}]`} {
			if !strings.Contains(string(data), want) {
				return fmt.Errorf("%s is missing in\n%s", want, data)
			}
		}
		return nil
	})
	// A server's own report blocks at once, whatever its group.
	const own = "203.0.113.52"
	north1.report(t, own, 0.8, "ban")
	within(t, time.Second, "own report", func(ctx context.Context) error {
		d, err := north1.client.Explain(ctx, own)
		if err == nil && (d.State != admin.StateBlock || !d.LocalAutoblock) {
			err = fmt.Errorf("%+v", d)
		}
		return err
	})
}
