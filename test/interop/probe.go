package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	"github.com/libp2p/go-msgio"
	"google.golang.org/protobuf/proto"
)

// The wire format, written down here once more instead of being taken from
// the packages of OBIE: a check that shares a constant with a program cannot
// tell that the constant is wrong.
const (
	meshProtocol protocol.ID = "/meshsub/1.1.0"
	topicName                = "obie/0.1/verdicts"
	maxRPC                   = 1 << 20
)

// message is an event a probe was sent.
type message struct {
	data string
	// envelope names the fields besides topic and data that were set.
	envelope []string
	topic    string
}

// probe is a peer of the program under test that speaks GossipSub's messages
// itself, so that it sees and sends exactly what is on the wire.
type probe struct {
	name string
	key  ed25519.PrivateKey
	host host.Host

	mu sync.Mutex
	// out is the open stream to the one peer on the topic.
	out  msgio.WriteCloser
	peer peer.ID
	// topics are those the peer subscribed to, over the whole run.
	topics []string
	// got are the events received, announced and requested the IDs the peer
	// told (IHAVE) and asked for (IWANT).
	got                  []message
	announced, requested []string
	// offered are the events the probe hands over when asked for their ID.
	offered map[string]string
	// changed is closed and replaced whenever something arrived.
	changed chan struct{}
}

func newProbe(name string, key ed25519.PrivateKey, listen string) (*probe, error) {
	sk, err := crypto.UnmarshalEd25519PrivateKey(key)
	if err != nil {
		return nil, err
	}
	h, err := libp2p.New(libp2p.Identity(sk), libp2p.ListenAddrStrings(listen), libp2p.Transport(tcp.NewTCPTransport),
		libp2p.Security(noise.ID, noise.New), libp2p.Muxer(yamux.ID, yamux.DefaultTransport), libp2p.DisableRelay(),
		libp2p.DisableIdentifyAddressDiscovery(), libp2p.UserAgent("obie-interop-check"))
	if err != nil {
		return nil, err
	}
	p := &probe{name: name, key: key, host: h, offered: map[string]string{}, changed: make(chan struct{})}
	h.SetStreamHandler(meshProtocol, p.receive)
	h.Network().Notify(&network.NotifyBundle{ConnectedF: func(_ network.Network, c network.Conn) { go p.greet(c.RemotePeer()) }})
	return p, nil
}

func (p *probe) close() { _ = p.host.Close() }

// address is where the program under test reaches the probe.
func (p *probe) address() string {
	return p.host.Addrs()[0].String() + "/p2p/" + p.host.ID().String()
}

// greet opens the stream to a new peer and subscribes to the topic.
func (p *probe) greet(id peer.ID) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := p.host.NewStream(ctx, id, meshProtocol)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.out, p.peer = msgio.NewVarintWriter(s), id
	p.mu.Unlock()
	_ = p.send(&pb.RPC{Subscriptions: []*pb.RPC_SubOpts{{Subscribe: proto.Bool(true), Topicid: proto.String(topicName)}}})
}

func (p *probe) send(rpc *pb.RPC) error {
	data, err := proto.Marshal(rpc)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.out == nil {
		return errors.New("not connected")
	}
	return p.out.WriteMsg(data)
}

// receive reads what a peer sends.
func (p *probe) receive(s network.Stream) {
	defer func() { _ = s.Close() }()
	r := msgio.NewVarintReaderSize(s, maxRPC)
	for {
		data, err := r.ReadMsg()
		if err != nil {
			return
		}
		rpc := &pb.RPC{}
		err = proto.Unmarshal(data, rpc)
		r.ReleaseMsg(data)
		if err != nil {
			continue
		}
		if answer := p.take(rpc); answer != nil {
			_ = p.send(answer)
		}
	}
}

// take records an RPC and returns what a GossipSub peer answers: it joins
// the peer's mesh, asks for what is announced and hands over what is asked
// for.
func (p *probe) take(rpc *pb.RPC) *pb.RPC {
	p.mu.Lock()
	defer p.mu.Unlock()
	answer := &pb.RPC{Control: &pb.ControlMessage{}}
	for _, s := range rpc.GetSubscriptions() {
		if s.GetSubscribe() {
			p.topics = append(p.topics, s.GetTopicid())
			if s.GetTopicid() == topicName {
				answer.Control.Graft = append(answer.Control.Graft, &pb.ControlGraft{TopicID: proto.String(topicName)})
			}
		}
	}
	for _, m := range rpc.GetPublish() {
		got := message{data: string(m.GetData()), topic: m.GetTopic()}
		for name, set := range map[string]bool{"from": m.From != nil, "seqno": m.Seqno != nil, "signature": m.Signature != nil, "key": m.Key != nil} {
			if set {
				got.envelope = append(got.envelope, name)
			}
		}
		slices.Sort(got.envelope)
		p.got = append(p.got, got)
	}
	for _, have := range rpc.GetControl().GetIhave() {
		for _, id := range have.GetMessageIDs() {
			p.announced = append(p.announced, id)
			if p.countLocked(id) == 0 {
				answer.Control.Iwant = append(answer.Control.Iwant, &pb.ControlIWant{MessageIDs: []string{id}})
			}
		}
	}
	for _, want := range rpc.GetControl().GetIwant() {
		for _, id := range want.GetMessageIDs() {
			p.requested = append(p.requested, id)
			if data, ok := p.offered[id]; ok {
				answer.Publish = append(answer.Publish, eventMessage(data))
			}
		}
	}
	close(p.changed)
	p.changed = make(chan struct{})
	if proto.Size(answer.Control) == 0 {
		answer.Control = nil
	}
	if answer.Control == nil && answer.Publish == nil {
		return nil
	}
	return answer
}

func eventMessage(data string) *pb.Message {
	return &pb.Message{Data: []byte(data), Topic: proto.String(topicName)}
}

// publish sends events in one RPC.
func (p *probe) publish(events ...string) error {
	rpc := &pb.RPC{}
	for _, ev := range events {
		rpc.Publish = append(rpc.Publish, eventMessage(ev))
	}
	return p.send(rpc)
}

// announce tells the peer that the probe has the events with these IDs.
func (p *probe) announce(ids ...string) error {
	return p.send(&pb.RPC{Control: &pb.ControlMessage{Ihave: []*pb.ControlIHave{{TopicID: proto.String(topicName), MessageIDs: ids}}}})
}

// join asks the peer to take the probe into its mesh of the topic. The answer
// to its subscription asked already, but is lost if the peer subscribed
// before the probe's own stream was open.
func (p *probe) join() error {
	return p.send(&pb.RPC{Control: &pb.ControlMessage{Graft: []*pb.ControlGraft{{TopicID: proto.String(topicName)}}}})
}

// request asks the peer for the event with an ID.
func (p *probe) request(id string) error {
	return p.send(&pb.RPC{Control: &pb.ControlMessage{Iwant: []*pb.ControlIWant{{MessageIDs: []string{id}}}}})
}

func (p *probe) offer(id, event string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.offered[id] = event
}

// idOf returns the member id of an event.
func idOf(event string) string {
	var ev struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(event), &ev)
	return ev.ID
}

func (p *probe) countLocked(id string) int {
	n := 0
	for _, m := range p.got {
		if idOf(m.data) == id {
			n++
		}
	}
	return n
}

// count returns how often the event arrived.
func (p *probe) count(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.countLocked(id)
}

// received returns the event as it arrived first.
func (p *probe) received(id string) (message, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.got {
		if idOf(m.data) == id {
			return m, true
		}
	}
	return message{}, false
}

func (p *probe) wasAsked(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.requested, id)
}

// learned reports whether the peer sent or announced the event.
func (p *probe) learned(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.countLocked(id) > 0 || slices.Contains(p.announced, id)
}

func (p *probe) onTopic() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out != nil && slices.Contains(p.topics, topicName)
}

// await waits until cond holds, which is asked again whenever something
// arrived.
func (p *probe) await(ctx context.Context, limit time.Duration, cond func() bool) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		p.mu.Lock()
		changed := p.changed
		p.mu.Unlock()
		if cond() {
			return true
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return cond()
		}
	}
}
