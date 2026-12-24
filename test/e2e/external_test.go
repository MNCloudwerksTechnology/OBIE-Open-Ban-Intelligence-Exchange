package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// wiretap is an external peer that writes down everything it is sent:
// events, announcements of events and control messages.
type wiretap struct {
	host   host.Host
	mu     sync.Mutex
	frames []string
}

func (w *wiretap) RecvRPC(rpc *pubsub.RPC) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.frames = append(w.frames, rpc.String())
	for _, m := range rpc.Publish {
		w.frames = append(w.frames, string(m.Data))
	}
}

// saw reports whether anything the peer was sent contains text.
func (w *wiretap) saw(text string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, f := range w.frames {
		if strings.Contains(f, text) {
			return true
		}
	}
	return false
}

func (*wiretap) OnNewOutboundStream(peer.ID, protocol.ID) {}
func (*wiretap) OnClosedOutboundStream(peer.ID)           {}
func (*wiretap) Join(string)                              {}
func (*wiretap) Leave(string)                             {}
func (*wiretap) Graft(peer.ID, string)                    {}
func (*wiretap) Prune(peer.ID, string)                    {}
func (*wiretap) ValidateMessage(*pubsub.Message)          {}
func (*wiretap) DeliverMessage(*pubsub.Message)           {}
func (*wiretap) RejectMessage(*pubsub.Message, string)    {}
func (*wiretap) DuplicateMessage(*pubsub.Message)         {}
func (*wiretap) ThrottlePeer(peer.ID)                     {}
func (*wiretap) SendRPC(*pubsub.RPC, peer.ID)             {}
func (*wiretap) DropRPC(*pubsub.RPC, peer.ID)             {}
func (*wiretap) UndeliverableMessage(*pubsub.Message)     {}

// newWiretap returns an external peer that takes part in the topic.
func newWiretap(t *testing.T) *wiretap {
	t.Helper()
	h, err := libp2p.New(libp2p.NoListenAddrs, libp2p.DisableRelay())
	if err != nil {
		t.Fatal(err)
	}
	w := &wiretap{host: h}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = h.Close()
	})
	ps, err := pubsub.NewGossipSub(ctx, h, pubsub.WithMessageSignaturePolicy(pubsub.StrictNoSign), pubsub.WithNoAuthor(),
		pubsub.WithMessageIdFn(func(m *pb.Message) string {
			var ev struct{ ID string }
			_ = json.Unmarshal(m.Data, &ev)
			return ev.ID
		}), pubsub.WithRawTracer(w))
	if err != nil {
		t.Fatal(err)
	}
	topic, err := ps.Join(obieproto.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := topic.Subscribe(); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *wiretap) connect(t *testing.T, addr string) {
	t.Helper()
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		t.Fatal(err)
	}
	pi, err := peer.AddrInfoFromP2pAddr(m)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), meshBound)
	defer cancel()
	if err := w.host.Connect(ctx, *pi); err != nil {
		t.Fatal(err)
	}
}

// externalCluster is a hub with two servers in its mesh, one of which agreed
// to the export, and external peers: a node of another operator and a
// wiretap.
type externalCluster struct {
	*cluster
	hub, agreed, private, partner *node
	tap                           *wiretap
}

// configureHub writes the configuration of the hub; agreed says whether the
// first server agrees to the export.
func (c *externalCluster) configureHub(t *testing.T, agreed bool, external string) {
	t.Helper()
	n := c.hub
	roster := filepath.Join(n.dir, "roster.yaml")
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(roster, fmt.Sprintf("peers:\n  - {peer_id: %s, name: agreed, weight: 0.5, export: %v}\n  - {peer_id: %s, name: private, weight: 0.5}\n"+
		// Listing it as a server as well must not let it into the mesh.
		"  - {peer_id: %s, name: partner, weight: 0.5}\n...\n",
		c.agreed.peerID, agreed, c.private.peerID, c.partner.peerID))
	write(n.config, baseConfig(n)+fmt.Sprintf("mesh:\n  listen: [/ip4/127.0.0.1/tcp/0]\n  membership: closed\nroster: {files: [%s]}\n"+
		"external:\n  listen: [/ip4/127.0.0.2/tcp/0]\n  peers:\n    - {peer_id: %s, name: partner, weight: 0.5}\n    - {peer_id: %s, name: tap, weight: 0}\n%s",
		roster, c.partner.peerID, c.tap.host.ID(), external))
}

func baseConfig(n *node) string {
	return fmt.Sprintf("node: {state_dir: %s}\nadmin: {socket: %s, socket_group: obie-e2e-no-such-group}\nlog: {level: debug}\n",
		filepath.Join(n.dir, "state"), filepath.Join(n.dir, "obie.sock"))
}

func newExternalCluster(t *testing.T, external string) *externalCluster {
	t.Helper()
	c := &externalCluster{cluster: &cluster{byName: map[string]*node{}}, hub: newNode(t, "hub"), agreed: newNode(t, "agreed"),
		private: newNode(t, "private"), partner: newNode(t, "partner"), tap: newWiretap(t)}
	c.nodes = []*node{c.hub, c.agreed, c.private, c.partner}
	t.Cleanup(func() { c.stopAll(t) })
	c.hub.reload = make(chan struct{}, 1)
	c.configureHub(t, true, external)
	c.hub.start(t)
	for n, addr := range map[*node]string{c.agreed: c.hub.endpoints.Mesh[0], c.private: c.hub.endpoints.Mesh[0], c.partner: c.hub.endpoints.External[0]} {
		text := baseConfig(n) + fmt.Sprintf("mesh: {listen: [/ip4/127.0.0.1/tcp/0], bootstrap: [%s/p2p/%s]}\n", addr, c.hub.peerID)
		if err := os.WriteFile(n.config, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		n.start(t)
	}
	c.tap.connect(t, c.hub.endpoints.External[0]+"/p2p/"+c.hub.peerID)
	c.awaitMesh(t, c.agreed, c.hub)
	c.awaitMesh(t, c.private, c.hub)
	c.awaitMesh(t, c.hub, c.agreed, c.private)
	within(t, meshBound, "the external peers at the hub", func(ctx context.Context) error {
		resp, err := c.hub.client.Peers(ctx)
		if err != nil {
			return err
		}
		n := 0
		for _, p := range resp.Peers {
			if p.External {
				n++
			}
		}
		if n != 2 || len(resp.Peers) != 4 {
			return fmt.Errorf("%d of %d peers are external", n, len(resp.Peers))
		}
		return nil
	})
	return c
}

// reloadHub makes the hub read its configuration again and waits until it
// did.
func (c *externalCluster) reloadHub(t *testing.T) {
	t.Helper()
	if err := call(func(ctx context.Context) error {
		_, err := c.hub.client.Reload(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (n *node) awaitVerdict(t *testing.T, ip string, of *node, held bool) {
	t.Helper()
	within(t, propagationBound, fmt.Sprintf("the verdict on %s of %s at %s: %v", ip, of.name, n.name, held), func(ctx context.Context) error {
		err := n.hasVerdict(ctx, ip, of, "ban")
		if held {
			return err
		}
		if err == nil {
			return errors.New("still there")
		}
		return nil
	})
}

// heartbeats is long enough for GossipSub to announce what it holds back.
const heartbeats = 3500 * time.Millisecond

// TestExternalPeersGetWhatWasAgreed: nothing of a publisher that did not
// agree reaches an external peer, neither as an event nor as an
// announcement, and what was exported is withdrawn there even after its
// publisher no longer agrees.
func TestExternalPeersGetWhatWasAgreed(t *testing.T) {
	c := newExternalCluster(t, "  export: opted_in\n")
	c.awaitMesh(t, c.agreed, c.partner)

	private := c.private.report(t, "203.0.113.1", 0.9, "ban")
	own := c.hub.report(t, "203.0.113.2", 0.9, "ban")
	exported := c.agreed.report(t, "203.0.113.3", 0.9, "ban")
	c.hub.awaitVerdict(t, "203.0.113.1", c.private, true)
	c.agreed.awaitVerdict(t, "203.0.113.1", c.private, true) // the mesh works as ever
	c.partner.awaitVerdict(t, "203.0.113.3", c.agreed, true)
	c.private.revoke(t, "203.0.113.1")
	c.hub.awaitVerdict(t, "203.0.113.1", c.private, false)

	c.configureHub(t, false, "  export: opted_in\n")
	c.reloadHub(t)
	late := c.agreed.report(t, "203.0.113.4", 0.9, "ban")
	c.hub.awaitVerdict(t, "203.0.113.4", c.agreed, true)
	c.agreed.revoke(t, "203.0.113.3")
	c.partner.awaitVerdict(t, "203.0.113.3", c.agreed, false)

	time.Sleep(heartbeats)
	for what, id := range map[string]string{"the private verdict": private.Event.ID, "the hub's own": own.Event.ID,
		"the one after the opt-in ended": late.Event.ID, "a private address": "203.0.113.1", "the hub's address": "203.0.113.2",
		"the late address": "203.0.113.4", "the private publisher": c.private.peerID} {
		if c.tap.saw(id) {
			t.Errorf("%s reached an external peer", what)
		}
	}
	if !c.tap.saw(exported.Event.ID) {
		t.Error("the wiretap did not see the exported verdict: the test proves nothing")
	}
	if err := call(func(ctx context.Context) error { return c.partner.hasVerdict(ctx, "203.0.113.1", c.private, "ban") }); err == nil {
		t.Error("the partner holds the private verdict")
	}
}

// TestExternalPeersGetNothingByDefault: a hub with an external group passes
// nothing either way until it is told to, and import works on its own.
func TestExternalPeersGetNothingByDefault(t *testing.T) {
	c := newExternalCluster(t, "")
	out := c.agreed.report(t, "203.0.113.1", 0.9, "ban")
	c.partner.report(t, "203.0.113.2", 0.9, "ban")
	c.hub.awaitVerdict(t, "203.0.113.1", c.agreed, true)
	time.Sleep(heartbeats)
	if c.tap.saw(out.Event.ID) {
		t.Error("a verdict of the mesh reached an external peer")
	}
	for _, n := range []*node{c.hub, c.agreed} {
		if err := call(func(ctx context.Context) error { return n.hasVerdict(ctx, "203.0.113.2", c.partner, "ban") }); err == nil {
			t.Errorf("%s holds a verdict of the external peer", n.name)
		}
	}

	c.configureHub(t, true, "  import: true\n")
	c.reloadHub(t)
	c.awaitMesh(t, c.partner, c.hub, c.agreed)
	in := c.partner.report(t, "203.0.113.3", 0.9, "ban")
	c.agreed.awaitVerdict(t, "203.0.113.3", c.partner, true)
	again := c.agreed.report(t, "203.0.113.4", 0.9, "ban")
	c.hub.awaitVerdict(t, "203.0.113.4", c.agreed, true)

	c.configureHub(t, true, "")
	c.reloadHub(t)
	c.partner.revoke(t, "203.0.113.3")
	c.hub.awaitVerdict(t, "203.0.113.3", c.partner, false)
	c.agreed.awaitVerdict(t, "203.0.113.3", c.partner, false)
	time.Sleep(heartbeats)
	if c.tap.saw(again.Event.ID) {
		t.Error("importing exported, too")
	}
	if !c.tap.saw(in.Event.ID) {
		t.Error("the external peers do not hear of each other's events that the hub takes in")
	}
}

// TestUnpublishedReportsStayHere: with publishing switched off a report
// still blocks here and reaches no peer, while the withdrawal of an earlier
// one does.
func TestUnpublishedReportsStayHere(t *testing.T) {
	c := &cluster{byName: map[string]*node{}}
	quiet, tap := newNode(t, "quiet"), newWiretap(t)
	c.nodes = []*node{quiet}
	t.Cleanup(func() { c.stopAll(t) })
	configure := func(publish bool) {
		t.Helper()
		text := strings.Replace(baseConfig(quiet), "node: {", "node: {mode: enforce, ", 1) +
			fmt.Sprintf("mesh: {listen: [/ip4/127.0.0.1/tcp/0], publish: %v}\n", publish)
		if err := os.WriteFile(quiet.config, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sees := func(what, id string) {
		t.Helper()
		within(t, propagationBound, what+" at the peer", func(context.Context) error {
			if !tap.saw(id) {
				return errors.New("not seen")
			}
			return nil
		})
	}
	configure(true)
	quiet.start(t)
	tap.connect(t, quiet.endpoints.Mesh[0]+"/p2p/"+quiet.peerID)
	before := quiet.report(t, "203.0.113.1", 0.9, "ban")
	sees("the published report", before.Event.ID)

	quiet.stop(t)
	configure(false)
	quiet.start(t)
	tap.connect(t, quiet.endpoints.Mesh[0]+"/p2p/"+quiet.peerID)
	own := quiet.report(t, "203.0.113.2", 0.9, "ban")
	if !own.Local {
		t.Error("the answer does not say that the report stays here")
	}
	within(t, enforcementBound, "the block of its own report", func(ctx context.Context) error { return quiet.blocks(ctx, "203.0.113.2") })
	quiet.revoke(t, "203.0.113.1")
	sees("the withdrawal of the published report", `"revokes":"`+before.Event.ID)
	quiet.revoke(t, "203.0.113.2")
	time.Sleep(heartbeats)
	if tap.saw(own.Event.ID) || tap.saw("203.0.113.2") {
		t.Error("the report or its withdrawal reached the peer")
	}
}

// guideBlock returns the YAML block of the guide "Exchange with other
// operators" that holds text.
func guideBlock(t *testing.T, text string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "documentation", "operations", "federation.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(data), "\n## Exchange with other operators\n")
	section, _, _ = strings.Cut(section, "\n## ")
	for i, block := range strings.Split(section, "```") {
		if yaml, ok := strings.CutPrefix(block, "yaml\n"); ok && i%2 == 1 && strings.Contains(yaml, text) {
			return yaml
		}
	}
	t.Fatalf("the guide has no YAML block with %q", text)
	return ""
}

// try connects to addr if it can, as a partner that wants more than it was
// offered.
func (w *wiretap) try(addr string) {
	if pi, err := peer.AddrInfoFromString(addr); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = w.host.Connect(ctx, *pi)
	}
}

// TestPartnerCannotConnectToTheFleet follows the guide "Exchange with other
// operators" with import: every node reads one roster that lists the partner
// as the guide says. The partner's verdicts count on a server that is not
// the hub. The partner also connects to the servers directly, again and
// again, and still learns nothing of the server that did not agree.
func TestPartnerCannotConnectToTheFleet(t *testing.T) {
	c := &cluster{byName: map[string]*node{}}
	hub, agreed, private, partner := newNode(t, "hub"), newNode(t, "agreed"), newNode(t, "private"), newNode(t, "partner")
	c.nodes = []*node{hub, agreed, private, partner}
	tap := newWiretap(t) // a second node of the partner, which writes down what it gets
	t.Cleanup(func() { c.stopAll(t) })
	replace := func(text string, pairs ...string) string {
		t.Helper()
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(text, pairs[i]) {
				t.Fatalf("the guide does not hold %q:\n%s", pairs[i], text)
			}
			text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
		}
		return text
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listed := guideBlock(t, "external: true")
	_, entry, _ := strings.Cut(listed, "\n")
	roster := filepath.Join(hub.dir, "roster.yaml")
	write(roster, replace(listed, "12D3KooWPartner", partner.peerID)+replace(entry, "12D3KooWPartner", tap.host.ID().String())+
		fmt.Sprintf("  - {peer_id: %s, name: hub, weight: 0}\n  - {peer_id: %s, name: agreed, weight: 0.5, export: true}\n"+
			"  - {peer_id: %s, name: private, weight: 0.5}\n...\n", hub.peerID, agreed.peerID, private.peerID))
	useRoster := fmt.Sprintf("roster: {files: [%s]}\n", roster)
	write(hub.config, baseConfig(hub)+useRoster+replace(guideBlock(t, "export: opted_in"),
		"/ip4/0.0.0.0/tcp/4001", "/ip4/127.0.0.1/tcp/0", "/ip4/0.0.0.0/tcp/4002", "/ip4/127.0.0.2/tcp/0",
		"      addresses: [/dns4/hub.partner.example/tcp/4001] # leave out if they dial you\n",
		fmt.Sprintf("    - {peer_id: %s, name: tap, weight: 0}\n", tap.host.ID()),
		"12D3KooWPartner", partner.peerID))
	hub.start(t)
	for _, n := range []*node{agreed, private} {
		write(n.config, baseConfig(n)+useRoster+fmt.Sprintf("mesh: {membership: closed, listen: [/ip4/127.0.0.1/tcp/0], bootstrap: [%s/p2p/%s]}\n",
			hub.endpoints.Mesh[0], hub.peerID))
		n.start(t)
	}
	servers := []string{agreed.endpoints.Mesh[0] + "/p2p/" + agreed.peerID, private.endpoints.Mesh[0] + "/p2p/" + private.peerID,
		hub.endpoints.Mesh[0] + "/p2p/" + hub.peerID}
	outside := hub.endpoints.External[0] + "/p2p/" + hub.peerID
	write(partner.config, baseConfig(partner)+fmt.Sprintf("mesh: {listen: [/ip4/127.0.0.1/tcp/0], bootstrap: [%s, %s, %s]}\n",
		outside, servers[0], servers[1]))
	partner.start(t)

	tap.connect(t, outside)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			for _, addr := range servers {
				tap.try(addr)
			}
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	defer func() { close(stop); <-stopped }()

	c.awaitMesh(t, private, hub, agreed)
	c.awaitMesh(t, agreed, hub, private)
	c.awaitMesh(t, partner, hub, agreed, private) // through the hub only
	exported := agreed.report(t, "203.0.113.1", 0.9, "ban")
	held := private.report(t, "203.0.113.2", 0.9, "ban")
	partner.awaitVerdict(t, "203.0.113.1", agreed, true)
	agreed.awaitVerdict(t, "203.0.113.2", private, true)
	private.revoke(t, "203.0.113.2")
	agreed.awaitVerdict(t, "203.0.113.2", private, false)
	agreed.revoke(t, "203.0.113.1")
	partner.awaitVerdict(t, "203.0.113.1", agreed, false)
	time.Sleep(heartbeats)

	for _, n := range []*node{agreed, private} {
		resp, err := n.client.Peers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Peers) != 1 || resp.Peers[0].PeerID != hub.peerID {
			t.Errorf("%s is connected to %+v, want the hub only", n.name, resp.Peers)
		}
	}
	if !tap.saw(exported.Event.ID) {
		t.Error("the partner did not see the exported verdict: the test proves nothing")
	}
	if tap.saw(held.Event.ID) || tap.saw("203.0.113.2") || tap.saw(private.peerID) {
		t.Error("something of the server that did not agree reached the partner")
	}
	if err := call(func(ctx context.Context) error { return partner.hasVerdict(ctx, "203.0.113.2", private, "ban") }); err == nil {
		t.Error("the partner holds the private verdict")
	}
}
