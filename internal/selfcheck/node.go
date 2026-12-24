package selfcheck

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// Timeouts of the calls to the node and of the peer reachability test.
const (
	callTimeout = 5 * time.Second
	dialTimeout = 3 * time.Second
)

// NodeClient is what the checks ask a running node; *admin.Client
// implements it.
type NodeClient interface {
	Status(ctx context.Context) (*admin.StatusResponse, error)
	Identity(ctx context.Context) (*admin.IdentityResponse, error)
	Peers(ctx context.Context) (*admin.PeersResponse, error)
	Explain(ctx context.Context, indicator string) (*admin.DecisionResponse, error)
	Overrides(ctx context.Context) (*admin.OverridesResponse, error)
	Indicators(ctx context.Context, q admin.IndicatorsQuery) (*admin.IndicatorsResponse, error)
}

var _ NodeClient = (*admin.Client)(nil)

// queryNode asks the node for its status, over the socket of the
// configuration, or the default one if the configuration is unusable.
func (r *run) queryNode() {
	socket := config.Default().Admin.Socket
	if r.cfg != nil {
		socket = r.cfg.Admin.Socket
	}
	r.socket = socket
	r.node = r.env.Node(socket)
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	r.status, r.statusErr = r.node.Status(ctx)
}

// obiectl is how a next step runs obiectl against the node's socket, the
// one queryNode asks: with --socket unless it is the default.
func (r *run) obiectl() string {
	if r.cfg == nil || r.cfg.Admin.Socket == config.Default().Admin.Socket {
		return "sudo obiectl"
	}
	return "sudo obiectl --socket " + config.QuotePath(r.cfg.Admin.Socket)
}

// running reports whether the node answered.
func (r *run) running() bool { return r.statusErr == nil }

// denied reports whether the node may run but this user may not ask it.
func (r *run) denied() bool { return deniedByNode(r.statusErr) }

// cannotAsk is the finding of a check that needs to ask the node what, when
// this user may not ask it.
func (r *run) cannotAsk(what string) finding {
	return warn(fmt.Sprintf("cannot ask the node %s as user %s", what, r.me()), r.asRoot())
}

// deniedByNode reports whether err means that this user may not use the
// admin socket: the kernel refused the connection, or obied the user.
func deniedByNode(err error) bool {
	var apiErr *admin.APIError
	return errors.Is(err, fs.ErrPermission) || errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// checkNode: the node runs and every subsystem is ready. Before the first
// start, a stopped node is expected.
func (r *run) checkNode() Check {
	const id, name = "node", "Node"
	s, err := r.status, r.statusErr
	switch {
	case err == nil && s.Ready:
		findings := []finding{ok(fmt.Sprintf("obied %s is running and ready in %s mode, up %s",
			s.Version, s.Mode, s.Uptime().Truncate(time.Second)))}
		if s.Version != r.env.Version {
			findings = append(findings, warn(fmt.Sprintf("obied %s is running, but the installed obied is %s", s.Version, r.env.Version),
				"restart the node to run the installed version: sudo systemctl restart obied"))
		}
		return newCheck(id, name, findings...)
	case err == nil:
		c := newCheck(id, name, problem("the node is running, but not ready: "+strings.Join(notReady(s), ", "),
			"see what the node says: "+r.obiectl()+" status; sudo journalctl -u obied -n 50"))
		for _, sub := range notReady(s) {
			if e := s.Subsystems[sub].Error; e != "" {
				c.Details = append(c.Details, sub+": "+e)
			}
		}
		return c
	case errors.Is(err, admin.ErrDaemonNotRunning):
		if failures := r.startFailures(); len(failures) > 0 {
			return newCheck(id, name, failures...)
		}
		started, known := r.startedIfConfigured()
		switch {
		case known && !started:
			return newCheck(id, name, warn("the node has not been started yet", "start it: sudo systemctl enable --now obied"))
		case !known && r.env.Euid() != 0:
			// Stopped is a problem only after the first start, which this
			// user cannot see.
			return newCheck(id, name, warn(fmt.Sprintf("the node is not running, and whether it has run before cannot be told as user %s", r.me()),
				r.asRoot()+"; to start the node: sudo systemctl enable --now obied"))
		}
		return newCheck(id, name, problem(fmt.Sprintf("the node is not running: nothing answers on %s", r.socket),
			"start it: sudo systemctl start obied; if it stops again, see why: sudo journalctl -u obied -n 20"))
	case deniedByNode(err):
		return newCheck(id, name, warn(fmt.Sprintf("cannot ask the node as user %s: %v", r.me(), err), r.asRoot()))
	default:
		return newCheck(id, name, problem(fmt.Sprintf("cannot ask the node: %v", err),
			"check that it runs: sudo systemctl status obied; sudo journalctl -u obied -n 20"))
	}
}

// storeDir is the directory of the node's store.
func (r *run) storeDir() string { return filepath.Join(r.cfg.Node.StateDir, store.DirName) }

// startedIfConfigured is started; without a configuration file obied
// never started, and with an unusable one it cannot be told.
func (r *run) startedIfConfigured() (started, known bool) {
	switch {
	case r.cfg != nil:
		return r.started()
	case errors.Is(r.cfgErr, fs.ErrNotExist):
		return false, true
	}
	return false, false
}

// notReady lists the subsystems that are not ready, sorted.
func notReady(s *admin.StatusResponse) []string {
	var names []string
	for name, sub := range s.Subsystems {
		if !sub.Ready {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// Next steps of the peer check.
const (
	nextReach  = "check that the peer's node runs and that TCP and UDP port 4001 are open between both servers; see documentation/operations/troubleshooting.md#no-peers"
	nextPeerID = "check the peer ID at the end of the address: it must be the one sudo obiectl identity shows on that node; " +
		"the node redials every few minutes, and sudo systemctl restart obied dials at once"
)

// peerProbe is what the peer check found out about a bootstrap peer.
type peerProbe struct {
	addr, peerID, label string
	// tested is false for an address without a TCP port; err is why the
	// peer did not answer.
	tested bool
	err    error
}

// checkPeers: peers are configured, answer at their address and, while the
// node runs, are connected. A node without peers is a warning: it may be
// on purpose.
func (r *run) checkPeers() Check {
	const id, name = "peers", "Peers"
	if r.cfg == nil {
		return r.notChecked(id, name)
	}
	// A shared bootstrap list or roster may name this node, which the node skips.
	var bootstrap []string
	var self []finding
	selfID := r.selfPeerID()
	for _, addr := range r.cfg.Dialed() {
		if selfID != "" && peerIDOf(addr) == selfID {
			self = append(self, ok(fmt.Sprintf("mesh.bootstrap names this node itself at %s, which the node skips", addr)))
			continue
		}
		bootstrap = append(bootstrap, addr)
	}
	publishers := make([]config.Publisher, 0, len(r.cfg.Trust.Publishers))
	delivered := 0 // publishers that may not connect: others deliver their verdicts
	external := r.cfg.External.PeerIDs()
	for _, p := range r.cfg.Trust.Publishers {
		switch {
		case p.PeerID == selfID:
		case p.External && !slices.Contains(external, p.PeerID):
			delivered++
		default:
			publishers = append(publishers, p)
		}
	}
	if len(bootstrap) == 0 && len(publishers) == 0 && delivered > 0 {
		return newCheck(id, name, append([]finding{warn(fmt.Sprintf("%s listed with external: true, and no peer that delivers their verdicts",
			plural(delivered, "publisher")), "list the hub that exchanges verdicts with them in mesh.bootstrap or a roster file and reload; "+
			"see documentation/operations/federation.md#exchange-with-other-operators")}, self...)...)
	}
	if len(bootstrap) == 0 && len(publishers) == 0 {
		return newCheck(id, name, append([]finding{warn("stand-alone node: no peers are configured, so the node acts only on what this server detects",
			"if that is what you want, there is nothing to do; to exchange verdicts with other nodes, run sudo obied setup again "+
				"or see documentation/operations/federation.md")}, self...)...)
	}
	connected := map[string]bool{}
	var refused *admin.RefusedResponse
	if r.running() {
		ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
		peers, err := r.node.Peers(ctx)
		cancel()
		if err != nil {
			return newCheck(id, name, warn(fmt.Sprintf("cannot list the node's peers: %v", err), "list them yourself: "+r.obiectl()+" peers"))
		}
		for _, p := range peers.Peers {
			connected[p.PeerID] = true
		}
		refused = peers.Refused
	}
	var findings []finding
	if len(bootstrap) == 0 {
		findings = append(findings, r.publishersOnly(publishers, connected))
	} else {
		probes := r.probePeers(bootstrap, publishers)
		findings = append(findings, r.peersSummary(probes, connected))
		for _, p := range probes {
			findings = append(findings, r.peerFinding(p, connected[p.peerID]))
		}
	}
	if f, ok := refusedFinding(refused, publishers, connected); ok {
		// The first finding is the summary; a peer locked out outranks
		// that others are connected.
		findings = append([]finding{f}, findings...)
	}
	if r.denied() {
		findings = append(findings, r.cannotAsk("which peers are connected"))
	}
	return newCheck(id, name, append(findings, self...)...)
}

// maxNamed is how many peers a finding names.
const maxNamed = 3

// refusedFinding warns if the node refuses connections while trusted peers
// are not connected. Whose they are shows only after a handshake, which a
// refused connection never gets.
func refusedFinding(refused *admin.RefusedResponse, publishers []config.Publisher, connected map[string]bool) (finding, bool) {
	var missing []string
	for _, p := range publishers {
		if !connected[p.PeerID] {
			missing = append(missing, p.Name)
		}
	}
	if refused == nil || refused.Count == 0 || len(missing) == 0 {
		return finding{}, false
	}
	names := strings.Join(missing[:min(len(missing), maxNamed)], ", ")
	if more := len(missing) - maxNamed; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return warn(fmt.Sprintf("the node refused %s in the last 10 minutes before it knew whose they were (last reason: %s); "+
		"trusted peers that are not connected may be among them: %s", plural(refused.Count, "connection"), refused.LastReason, names),
		"add the addresses of these peers to mesh.bootstrap or the roster and reload, so that this node dials them; "+
			"for the reason see documentation/operations/troubleshooting.md#no-peers"), true
}

// selfPeerID returns this node's peer ID: as the running node tells it, or
// else as the identity check read it from the key; "" if neither could.
func (r *run) selfPeerID() string {
	if r.running() {
		ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
		defer cancel()
		if id, err := r.node.Identity(ctx); err == nil {
			return id.PeerID
		}
	}
	return r.keyPeerID
}

// peerIDOf returns the peer ID at the end of a bootstrap address, or "".
func peerIDOf(addr string) string {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		return ""
	}
	if _, last := ma.SplitLast(m); last != nil && last.Code() == ma.P_P2P {
		return last.Value()
	}
	return ""
}

// publishersOnly judges trusted peers when mesh.bootstrap lists none: they
// have to connect to this node.
func (r *run) publishersOnly(publishers []config.Publisher, connected map[string]bool) finding {
	if !r.running() {
		text := fmt.Sprintf("%s trusted, none in mesh.bootstrap: they connect to this node", plural(len(publishers), "peer"))
		if !r.denied() {
			text += ", which shows once it runs"
		}
		return ok(text)
	}
	n := 0
	for _, p := range publishers {
		if connected[p.PeerID] {
			n++
		}
	}
	if n == 0 {
		return warn(fmt.Sprintf("none of the %s is connected, and mesh.bootstrap lists none to dial", plural(len(publishers), "trusted peer")),
			"add their addresses to mesh.bootstrap and reload, or ask their operators to list this node")
	}
	return ok(fmt.Sprintf("%d of %s connected", n, plural(len(publishers), "trusted peer")))
}

// dialedKeys names where the configuration lists the peers the node dials.
func (r *run) dialedKeys() string {
	if len(r.cfg.External.Dialed()) > 0 {
		return "mesh.bootstrap and external.peers"
	}
	return "mesh.bootstrap"
}

// probePeers tests every bootstrap peer's address at once.
func (r *run) probePeers(bootstrap []string, publishers []config.Publisher) []peerProbe {
	names := make(map[string]string, len(publishers))
	for _, p := range publishers {
		names[p.PeerID] = p.Name
	}
	probes := make([]peerProbe, len(bootstrap))
	var wg sync.WaitGroup
	for i, addr := range bootstrap {
		p := peerProbe{addr: addr, peerID: peerIDOf(addr)}
		p.label = names[p.peerID]
		if p.label == "" {
			p.label = p.peerID
		}
		probes[i] = p
		wg.Add(1)
		go func() {
			defer wg.Done()
			probes[i].tested, probes[i].err = r.reach(addr)
		}()
	}
	wg.Wait()
	return probes
}

// reach connects to the TCP address of a peer's multiaddr; tested is false
// if it has none (QUIC only).
func (r *run) reach(addr string) (tested bool, err error) {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		return true, err
	}
	network, host, port := "tcp", "", ""
	for _, c := range m {
		switch c.Code() {
		case ma.P_IP4, ma.P_IP6, ma.P_DNS:
			host = c.Value()
		case ma.P_DNS4:
			network, host = "tcp4", c.Value()
		case ma.P_DNS6:
			network, host = "tcp6", c.Value()
		case ma.P_TCP:
			port = c.Value()
		}
	}
	if host == "" || port == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, dialTimeout)
	defer cancel()
	conn, err := r.env.Dial(ctx, network, net.JoinHostPort(host, port))
	if err != nil {
		return true, err
	}
	_ = conn.Close()
	return true, nil
}

// peersSummary sums the bootstrap peers up, with the check's worst status.
func (r *run) peersSummary(probes []peerProbe, connected map[string]bool) finding {
	if !r.running() {
		for _, p := range probes {
			if p.err != nil {
				return warn(fmt.Sprintf("not every peer in %s answers (%d configured)", r.dialedKeys(), len(probes)), nextReach)
			}
		}
		if r.denied() {
			return ok(fmt.Sprintf("every peer in %s answers (%d configured)", r.dialedKeys(), len(probes)))
		}
		return ok(fmt.Sprintf("%s in %s; whether they connect shows once the node runs", plural(len(probes), "peer"), r.dialedKeys()))
	}
	n := 0
	for _, p := range probes {
		if connected[p.peerID] {
			n++
		}
	}
	text := fmt.Sprintf("%d of %s in %s connected; %d connected in all", n, plural(len(probes), "peer"), r.dialedKeys(), len(connected))
	if n == len(probes) {
		return ok(text)
	}
	// The node works without its peers, and dials them in the background,
	// also right after its start: a warning, as for trusted peers.
	return warn(text, nextReach)
}

// peerFinding describes one bootstrap peer.
func (r *run) peerFinding(p peerProbe, connected bool) finding {
	answer := "answers at " + p.addr
	switch {
	case !p.tested:
		answer = "has no TCP port to test at " + p.addr
	case p.err != nil:
		answer = fmt.Sprintf("does not answer at %s: %v", p.addr, p.err)
	}
	switch {
	case r.running() && connected:
		return ok(p.label + " is connected")
	case r.running() && p.err == nil:
		return warn(fmt.Sprintf("%s is not connected, although it %s", p.label, answer), nextPeerID)
	case r.running():
		return warn(fmt.Sprintf("%s is not connected and %s", p.label, answer), nextReach)
	case p.err != nil:
		return warn(fmt.Sprintf("%s %s", p.label, answer), nextReach)
	default:
		return ok(fmt.Sprintf("%s %s", p.label, answer))
	}
}
