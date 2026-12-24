package selfcheck

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// stampFormat marks the state directory as used by a started node.
func (h *testHost) stampFormat(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(h.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.stateDir, "FORMAT"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckNode(t *testing.T) {
	h := newTestHost(t, "")
	assertCheck(t, h.run(t, "node"), Warning, "the node has not been started yet", "sudo systemctl enable --now obied")

	h.stampFormat(t)
	assertCheck(t, h.run(t, "node"), Problem, "the node is not running: nothing answers on "+h.socket,
		"sudo systemctl start obied; if it stops again, see why: sudo journalctl -u obied")

	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	assertCheck(t, h.run(t, "node"), OK, "obied 1.2.3 is running and ready in observe mode, up 1h2m5s")

	h.node.status = readyStatus("1.2.2", "observe")
	c := h.run(t, "node")
	assertCheck(t, c, Warning, "obied 1.2.2 is running, but the installed obied is 1.2.3", "sudo systemctl restart obied")
	if len(c.Details) != 1 || !strings.Contains(c.Details[0], "running and ready") {
		t.Errorf("details = %q", c.Details)
	}

	h.node.status = readyStatus("1.2.3", "enforce")
	h.node.status.Ready = false
	h.node.status.Subsystems["enforce"] = admin.SubsystemStatus{State: "running", Error: "nftables access denied"}
	c = h.run(t, "node")
	assertCheck(t, c, Problem, "the node is running, but not ready: enforce", h.obiectl()+" status")
	if len(c.Details) != 1 || c.Details[0] != "enforce: nftables access denied" {
		t.Errorf("details = %q", c.Details)
	}

	for _, err := range []error{
		fmt.Errorf("%w on admin socket %s: run as root", os.ErrPermission, h.socket),
		&admin.APIError{StatusCode: http.StatusForbidden, Status: "403 Forbidden", Message: "not allowed"},
	} {
		h.node.status, h.node.statusErr = nil, err
		assertCheck(t, h.run(t, "node"), Warning, "cannot ask the node as user root", "sudo obied self-check")
	}
	h.node.statusErr = errors.New("connection reset")
	assertCheck(t, h.run(t, "node"), Problem, "cannot ask the node: connection reset", "sudo systemctl status obied")

	// With an unusable configuration, a stopped node cannot be told from
	// one that never started; without one, it never started.
	h.writeConfig(t, "log:\n  level: loud\n")
	h.node.statusErr = admin.ErrDaemonNotRunning
	assertCheck(t, h.run(t, "node"), Problem, "the node is not running", "sudo systemctl start obied")
	if err := os.Remove(h.config); err != nil {
		t.Fatal(err)
	}
	assertCheck(t, h.run(t, "node"), Warning, "the node has not been started yet", "sudo systemctl enable --now obied")
}

// TestCheckNodeStartFailures: a node that does not run and cannot start is
// reported with the cause, not with the advice to start it.
func TestCheckNodeStartFailures(t *testing.T) {
	const mesh = "mesh:\n  listen: [/ip4/0.0.0.0/tcp/4001, /ip6/::/tcp/4001, /ip4/0.0.0.0/udp/4001/quic-v1]\n"
	inUse := os.NewSyscallError("bind", syscall.EADDRINUSE)
	for _, tt := range []struct {
		name, config string
		host         func(*testing.T, *testHost)
		text         string // empty: no cause is found
		next         []string
	}{
		{"nothing wrong", mesh, nil, "", nil},
		{"metrics port taken", "", func(_ *testing.T, h *testHost) { h.listenErr = map[string]error{"tcp 127.0.0.1:9464": inUse} },
			"another process uses TCP port 9464 (metrics.listen: 127.0.0.1:9464)", []string{"sudo ss -ltnp 'sport = :9464'; stop it, or change metrics.listen in "}},
		{"other metrics port taken", "metrics:\n  listen: 127.0.0.1:9999\n", func(_ *testing.T, h *testHost) { h.listenErr = map[string]error{"tcp 127.0.0.1:9999": inUse} },
			"another process uses TCP port 9999", []string{"'sport = :9999'"}},
		{"every mesh address taken", mesh, func(_ *testing.T, h *testHost) {
			h.listenErr = map[string]error{"tcp4 0.0.0.0:4001": inUse, "tcp6 [::]:4001": syscall.EAFNOSUPPORT, "udp4 0.0.0.0:4001": inUse}
		}, "another process uses TCP port 4001 (mesh.listen: 0.0.0.0:4001)", []string{"sudo ss -ltnp 'sport = :4001'", "sudo ss -lunp 'sport = :4001'"}},
		// The node starts on the address that is left.
		{"one mesh address taken", mesh, func(_ *testing.T, h *testHost) { h.listenErr = map[string]error{"tcp4 0.0.0.0:4001": inUse} }, "", nil},
		{"newer state format", "", func(t *testing.T, h *testHost) {
			if err := os.WriteFile(filepath.Join(h.stateDir, "FORMAT"), []byte("2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "state directory has a newer format: ", []string{"Run that newer obied again, or restore a backup"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t, tt.config)
			h.stampFormat(t)
			if tt.host != nil {
				tt.host(t, h)
			}
			c := h.run(t, "node")
			if tt.text == "" {
				assertCheck(t, c, Problem, "the node is not running: nothing answers on", "sudo systemctl start obied")
				return
			}
			assertCheck(t, c, Problem, "the node is not running and cannot start: "+tt.text, tt.next...)

			// A running node uses its own ports.
			h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
			assertCheck(t, h.run(t, "node"), OK, "is running and ready")
		})
	}
}

// TestCheckSocketGroupOfTheService: the shipped unit gives the admin socket
// only to the group the service runs in, so another admin.socket_group keeps
// the node from starting.
func TestCheckSocketGroupOfTheService(t *testing.T) {
	const locked = "SystemCallFilter=read write fchmod\n"
	for _, tt := range []struct {
		name, unit string // what systemctl show prints; empty: no systemd
		member     bool   // of the service user in the group
		wrong      string // empty: the node may use the group
	}{
		{"the unit's group", "LoadState=loaded\nGroup=obie-test\n" + locked, false, ""},
		{"another group", "LoadState=loaded\nGroup=obie\n" + locked, false, ", because it runs in the group obie"},
		// Membership does not help: the unit's filter leaves out chown.
		{"another group, member", "LoadState=loaded\nGroup=obie\nSupplementaryGroups=obie-test\n" + locked, true, ", because it runs in the group obie"},
		{"unit that may chown", "LoadState=loaded\nGroup=obie\nSupplementaryGroups=obie-test\nSystemCallFilter=chown read\n", false, ""},
		{"unit with a deny list", "LoadState=loaded\nGroup=obie\nSupplementaryGroups=obie-test\nSystemCallFilter=~mount chown\n", true, ", because it runs in the group obie"},
		{"unit without a filter, no member", "LoadState=loaded\nGroup=obie\n", false, ", because it runs in the group obie"},
		{"no systemd, no member", "", false, "admin.socket_group)"},
		{"no systemd, member", "", true, ""},
		{"no unit, member", "LoadState=not-found\n", true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t, "")
			h.stampFormat(t)
			// Not the primary group of the service user, as in the other tests.
			h.env.LookupGroup = func(name string) (*user.Group, error) { return &user.Group{Name: name, Gid: "4711"}, nil }
			h.env.InGroup = func(name, gid string) (bool, error) { return name == "obie-test" && gid == "4711" && tt.member, nil }
			if tt.unit != "" {
				h.commands["systemctl"] = func([]string) ([]byte, error) { return []byte(tt.unit), nil }
			}
			admin, node := h.run(t, "admin"), h.run(t, "node")
			if tt.wrong == "" {
				assertCheck(t, admin, OK, "appears when the node runs")
				assertCheck(t, node, Problem, "the node is not running: nothing answers on", "sudo systemctl start obied")
				return
			}
			const text = "the service may not give the admin socket to the group obie-test (admin.socket_group"
			assertCheck(t, admin, Problem, text, "set admin.socket_group to ")
			if next := strings.Join(admin.NextSteps, " "); !strings.Contains(next, "sudo usermod -aG ") || !strings.HasSuffix(next, " <user>") {
				t.Errorf("next = %q, want the whole usermod command", next)
			}
			assertCheck(t, node, Problem, "the node is not running and cannot start: "+text, "set admin.socket_group to ")
			if !strings.Contains(node.Summary, tt.wrong) {
				t.Errorf("summary = %q, want %q in it", node.Summary, tt.wrong)
			}
		})
	}
}

const (
	friendID  = "12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf"
	partnerID = "12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd"
)

// federatedConfig configures two bootstrap peers: the friend, trusted and
// named, at an IP address, and the partner at a DNS name.
var federatedConfig = `mesh:
  bootstrap:
    - /ip4/198.51.100.20/tcp/4001/p2p/` + friendID + `
    - /dns4/obie.partner.example/tcp/4001/p2p/` + partnerID + `
trust:
  publishers:
    - {peer_id: ` + friendID + `, name: friend, weight: 0.8}
`

func TestCheckPeersStandAlone(t *testing.T) {
	h := newTestHost(t, "")
	assertCheck(t, h.run(t, "peers"), Warning, "stand-alone node: no peers are configured", "if that is what you want, there is nothing to do")
}

func TestCheckPeersBeforeStart(t *testing.T) {
	h := newTestHost(t, federatedConfig)
	h.dialer.up["198.51.100.20:4001"] = true
	c := h.run(t, "peers")
	assertCheck(t, c, Warning, "not every peer in mesh.bootstrap answers (2 configured)", "TCP and UDP port 4001")
	if len(c.Details) != 2 || c.Details[0] != "friend answers at /ip4/198.51.100.20/tcp/4001/p2p/"+friendID ||
		!strings.HasPrefix(c.Details[1], partnerID+" does not answer at /dns4/obie.partner.example/tcp/4001/p2p/"+partnerID+": dial tcp4") {
		t.Errorf("details = %q", c.Details)
	}

	h.dialer.up["obie.partner.example:4001"] = true
	assertCheck(t, h.run(t, "peers"), OK, "2 peers in mesh.bootstrap; whether they connect shows once the node runs")

	h.writeConfig(t, "mesh:\n  bootstrap: [/ip6/2001:db8::20/udp/4001/quic-v1/p2p/"+friendID+"]\n")
	c = h.run(t, "peers")
	if c.Status != OK || len(c.Details) != 1 || !strings.Contains(c.Details[0], "has no TCP port to test") {
		t.Errorf("QUIC-only peer = %+v", c)
	}
}

func TestCheckPeersRunning(t *testing.T) {
	h := newTestHost(t, federatedConfig)
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.dialer.up["198.51.100.20:4001"] = true
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}, {PeerID: "12D3KooWOther"}}
	c := h.run(t, "peers")
	assertCheck(t, c, Warning, "1 of 2 peers in mesh.bootstrap connected; 2 connected in all", "TCP and UDP port 4001")
	if len(c.Details) != 2 || c.Details[0] != "friend is connected" || !strings.Contains(c.Details[1], "is not connected and does not answer") {
		t.Errorf("details = %q", c.Details)
	}

	// None connected: the node works on its own and keeps dialing, also
	// right after its start, so it is no problem.
	h.node.peers = nil
	c = h.run(t, "peers")
	assertCheck(t, c, Warning, "0 of 2 peers in mesh.bootstrap connected", "TCP and UDP port 4001", "check the peer ID")
	if !strings.Contains(c.Details[0], "friend is not connected, although it answers at") {
		t.Errorf("details = %q", c.Details)
	}

	h.node.peers = []admin.PeerResponse{{PeerID: friendID}, {PeerID: partnerID}}
	assertCheck(t, h.run(t, "peers"), OK, "2 of 2 peers in mesh.bootstrap connected; 2 connected in all")

	h.node.peersErr = errors.New("boom")
	assertCheck(t, h.run(t, "peers"), Warning, "cannot list the node's peers: boom", h.obiectl()+" peers")
}

// TestCheckPeersSkipsThisNode checks that a bootstrap entry naming this
// node, which the node skips, is neither probed nor counted: by the peer ID
// of the key before the start, and of the running node after it.
func TestCheckPeersSkipsThisNode(t *testing.T) {
	h := newTestHost(t, "")
	selfID := createKey(t, h.stateDir)
	selfAddr := "/ip4/192.0.2.10/tcp/4001/p2p/" + selfID
	h.writeConfig(t, "mesh:\n  bootstrap: ["+selfAddr+"]\n")
	c := h.run(t, "peers")
	assertCheck(t, c, Warning, "stand-alone node", "if that is what you want")
	if len(c.Details) != 1 || c.Details[0] != "mesh.bootstrap names this node itself at "+selfAddr+", which the node skips" {
		t.Errorf("details = %q", c.Details)
	}

	h.writeConfig(t, "mesh:\n  bootstrap:\n    - "+selfAddr+"\n    - /ip4/198.51.100.20/tcp/4001/p2p/"+friendID+"\n")
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.node.identity.PeerID = selfID
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}}
	c = h.run(t, "peers")
	assertCheck(t, c, OK, "1 of 1 peer in mesh.bootstrap connected")
	if len(c.Details) != 2 || !strings.Contains(c.Details[1], "names this node itself") {
		t.Errorf("details = %q", c.Details)
	}
}

func TestCheckPeersTrustedOnly(t *testing.T) {
	h := newTestHost(t, "trust:\n  publishers:\n    - {peer_id: "+friendID+", name: friend, weight: 1}\n")
	assertCheck(t, h.run(t, "peers"), OK, "1 peer trusted, none in mesh.bootstrap")
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	assertCheck(t, h.run(t, "peers"), Warning, "none of the 1 trusted peer is connected", "add their addresses to mesh.bootstrap")
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}}
	assertCheck(t, h.run(t, "peers"), OK, "1 of 1 trusted peer connected")
}

// TestCheckPeersRefused: while the node refuses connections, a trusted peer
// that is not connected may be locked out, and the check says so although
// other peers are connected.
func TestCheckPeersRefused(t *testing.T) {
	h := newTestHost(t, "trust:\n  publishers:\n    - {peer_id: "+friendID+", name: friend, weight: 1}\n    - {peer_id: "+partnerID+", name: partner, weight: 1}\n")
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}}
	assertCheck(t, h.run(t, "peers"), OK, "1 of 2 trusted peers connected")
	h.node.refused = &admin.RefusedResponse{Count: 12, LastReason: "connection_limit"}
	c := h.run(t, "peers")
	assertCheck(t, c, Warning, "refused 12 connections in the last 10 minutes before it knew whose they were (last reason: connection_limit)",
		"add the addresses of these peers to mesh.bootstrap")
	if !strings.HasSuffix(c.Summary, "may be among them: partner") || !slices.Contains(c.Details, "1 of 2 trusted peers connected") {
		t.Errorf("check = %+v", c)
	}
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}, {PeerID: partnerID}}
	assertCheck(t, h.run(t, "peers"), OK, "2 of 2 trusted peers connected")
}

// TestCheckPeersExternal: publishers that may not connect are not missed, but
// somebody has to deliver their verdicts.
func TestCheckPeersExternal(t *testing.T) {
	const closed = "mesh: {membership: closed}\ntrust:\n  publishers:\n    - {peer_id: " + partnerID + ", name: partner, weight: 1, external: true}\n"
	h := newTestHost(t, closed)
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	assertCheck(t, h.run(t, "peers"), Warning, "1 publisher listed with external: true, and no peer that delivers", "list the hub")
	h.writeConfig(t, closed+"    - {peer_id: "+friendID+", name: hub, weight: 1}\n")
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}}
	assertCheck(t, h.run(t, "peers"), OK, "1 of 1 trusted peer connected")
}

// TestCheckPeersRosterNamesThisNode: servers that share a roster file each
// find themselves in it; a node does not wait for its own connection.
func TestCheckPeersRosterNamesThisNode(t *testing.T) {
	h := newTestHost(t, "")
	selfID := createKey(t, h.stateDir)
	roster := filepath.Join(h.dir, "roster.yaml")
	if err := os.WriteFile(roster, []byte("peers:\n  - {peer_id: "+friendID+", name: friend, weight: 1}\n  - {peer_id: "+selfID+
		", name: me, weight: 1, addresses: [/ip4/192.0.2.10/tcp/4001]}\n...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.writeConfig(t, "roster: {files: ["+roster+"]}\n")
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.node.identity.PeerID = selfID
	h.node.peers = []admin.PeerResponse{{PeerID: friendID}}
	assertCheck(t, h.run(t, "peers"), OK, "1 of 1 trusted peer connected")
}

func TestCheckClock(t *testing.T) {
	h := newTestHost(t, "")
	assertCheck(t, h.run(t, "clock"), OK, "the clock is synchronized (estimated error 12ms)")
	h.clock = ClockState{Synced: false}
	assertCheck(t, h.run(t, "clock"), Warning, "the clock is not synchronized", "sudo timedatectl set-ntp true")
	h.clock = ClockState{Synced: true, MaxError: 20 * time.Second}
	assertCheck(t, h.run(t, "clock"), Warning, "the clock is not synchronized", "sudo timedatectl set-ntp true")
	h.env.Clock = func() (ClockState, error) { return ClockState{}, errors.New("not supported") }
	assertCheck(t, h.run(t, "clock"), Warning, "cannot tell whether the clock is synchronized: not supported", "timedatectl")
	h.env.Now = func() time.Time { return time.Unix(0, 0) }
	assertCheck(t, h.run(t, "clock"), Problem, "the clock shows 1970-01-01T00:00:00Z, which cannot be right", "set the time")
}

func TestKernelClock(t *testing.T) {
	state, err := KernelClock()
	if runtime.GOOS != "linux" {
		if err == nil {
			t.Error("KernelClock succeeded without Linux")
		}
		return
	}
	if err != nil || state.MaxError < 0 {
		t.Errorf("KernelClock = %+v, %v", state, err)
	}
}

// TestObiectlNamesTheSocket checks how next steps run obiectl: with the
// admin socket of the configuration, unless it is the default one.
func TestObiectlNamesTheSocket(t *testing.T) {
	standard, custom := config.Default(), config.Default()
	custom.Admin.Socket = "/srv/node a/obie.sock"
	for _, tc := range []struct {
		cfg  *config.Config
		want string
	}{
		{nil, "sudo obiectl"},
		{&standard, "sudo obiectl"},
		{&custom, "sudo obiectl --socket '/srv/node a/obie.sock'"},
	} {
		if got := (&run{cfg: tc.cfg}).obiectl(); got != tc.want {
			t.Errorf("obiectl() = %q, want %q", got, tc.want)
		}
	}
}
