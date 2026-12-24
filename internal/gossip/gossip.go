// Package gossip spreads obie/0.1 events over the libp2p mesh with
// GossipSub on the topic obieproto.Topic. Every message is checked before
// it is stored or relayed: invalid events are rejected (and their
// forwarder penalized through GossipSub peer scoring), duplicates and
// events beyond the per-publisher and per-peer rate limits are ignored
// (ADR 0009).
package gossip

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"golang.org/x/time/rate"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/eventtrace"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// ErrNotLocal is returned by Publish for an event that another node
// published: a node only publishes its own events.
var ErrNotLocal = errors.New("event was not published by this node")

// validateQueueBursts is how many full peer bursts (mesh.rate_limit.peer)
// the GossipSub validation queue holds. Messages waiting in the queue are
// not yet charged to any rate limit, and a full queue drops every peer's
// messages alike: GossipSub's default of 32 would let a single flooding
// neighbor crowd out the events of honest ones before the limits see it.
const validateQueueBursts = 4

// defaultOutboundQueue is GossipSub's own bound of the RPCs that wait to be
// sent to a peer. What exceeds it is dropped and, for a peer in the mesh,
// never offered again.
const defaultOutboundQueue = 32

// outboundQueueSize returns how many RPCs may wait for a peer. A node that
// passes events on to more peers than the default is the only neighbor of
// many, and needs longer to send a burst to all of them than the burst takes
// to arrive: its queues hold as many bursts as the validation queue they
// come from (ADR 0055).
func outboundQueueSize(o Options) int {
	if o.RelayPeers <= config.DefaultRelayPeers {
		return defaultOutboundQueue
	}
	return max(defaultOutboundQueue, validateQueueBursts*o.PeerLimit.Burst)
}

// sendMargin is how long an event that waited must still live to be sent;
// one about to expire is not worth a peer's validation.
const sendMargin = time.Minute

// retryInterval is when sending is tried again while events wait for a peer
// or after a failure, should no peer join before.
const retryInterval = 2 * time.Second

// MaxRPCSize bounds a GossipSub RPC, which bundles messages and control
// data, in both directions: a peer sending a larger one has its stream
// reset before anything in it is parsed, and outgoing RPCs are split to
// fit. It holds 16 events of obieproto.MaxEventSize, against GossipSub's
// default of 1 MiB (ADR 0017).
const MaxRPCSize = 16 * obieproto.MaxEventSize

// Options configures a Gossip.
type Options struct {
	// Store receives every accepted event and answers the duplicate check.
	Store store.Store
	// PublisherLimit and PeerLimit bound the events accepted per publisher
	// and per forwarding peer (mesh.rate_limit); unusable (e.g. zero)
	// buckets take the defaults of config.Default.
	PublisherLimit, PeerLimit config.TokenBucket
	// RelayPeers is the most peers an event is passed on to at once
	// (mesh.relay_peers); up to the default of 12, GossipSub's own mesh
	// parameters apply.
	RelayPeers int
	// PerAddress is how many peers may share one IP address
	// (mesh.connections.per_address); more than that are penalized.
	PerAddress int
	// SendLimit paces the node's own events (mesh.send_limit); an unusable
	// bucket takes the default. See SendLimit.
	SendLimit config.TokenBucket
	// Admits reports whether events signed by publisher, a peer ID, are
	// stored and relayed; nil admits every publisher. It is called
	// concurrently on the validation path and must be fast.
	Admits func(publisher string) bool
	// AdmitsEvent, if set, decides on a valid event of a publisher that Admits
	// turned away; such an event is accepted if it returns true.
	AdmitsEvent func(ev *obieproto.Event) bool
	// Stored, if set, is called with every event that the node accepted: its
	// own, unless they stay here, and those of others. For a verdict it is
	// called only if the store took it. It runs on the validation path,
	// concurrently, before the event is passed on.
	Stored func(ev *obieproto.Event)
	// Silent keeps the node's own verdicts on this node: they are stored but
	// not sent (mesh.publish). Withdrawals of verdicts that peers have are
	// sent all the same.
	Silent bool
	// OnlyPass is set for a second Gossip on the same Store: what waits there
	// to be sent is the first one's, and this one sends only what Pass hands
	// it. Publish fails.
	OnlyPass bool
	// Metrics observes the outcome of every received message besides the
	// Prometheus metrics; nil for none.
	Metrics Metrics
	// Now is the clock events are checked against; nil for time.Now.
	Now func() time.Time
	// ScoreInspectInterval is how often the peer scores are read; zero
	// for ScoreInspectInterval.
	ScoreInspectInterval time.Duration
	// Trace records every copy of an event received and every event
	// published (mesh.trace_path); nil for none (ADR 0032).
	Trace *eventtrace.Writer
	// AllowDocumentationRanges accepts indicators in the documentation
	// ranges (obieproto.ReceiveDocumentationRanges). Only for multi-node
	// tests; production nodes never set it.
	AllowDocumentationRanges bool
	// Testing holds the hooks of the routing simulation (ADR 0035);
	// production leaves it zero.
	Testing Testing
}

// Testing holds the hooks of the routing simulation (test/sim, ADR 0035).
// None of them is reachable from the configuration file.
type Testing struct {
	// Router, if set, replaces the GossipSub mesh parameters, peer scoring
	// and flood publishing of v0.1.
	Router *Router
	// Tracer, if set, receives every GossipSub event of the node.
	Tracer pubsub.RawTracer
	// Observe, if set, is called with the message ID, the forwarding peer
	// and the outcome of every message from a peer that the validator
	// checked, before the validator returns.
	Observe func(id string, from peer.ID, outcome Outcome)
}

// Router holds GossipSub settings that differ from v0.1's, for the
// simulation's validation variants (ADR 0035).
type Router struct {
	// Params are the mesh parameters; v0.1 uses
	// pubsub.DefaultGossipSubParams.
	Params pubsub.GossipSubParams
	// Score and Thresholds are the peer scoring; a nil Score switches peer
	// scoring off.
	Score      *pubsub.PeerScoreParams
	Thresholds *pubsub.PeerScoreThresholds
	// FloodPublish sends the node's own events to every topic peer, as v0.1
	// does.
	FloodPublish bool
	// OutboundQueueSize bounds the RPCs queued for a peer; 0 keeps
	// GossipSub's default of 32.
	OutboundQueueSize int
}

// Gossip is the node's participation in the GossipSub topic.
type Gossip struct {
	topic *pubsub.Topic
	self  peer.ID
	store store.Store
	now   func() time.Time
	log   *slog.Logger
	// receive are the obieproto.Receive options besides the clock.
	receive []obieproto.Option
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	// tracer counts what GossipSub does in the obie_gossip_* metrics;
	// scores keeps and exports the peer scores.
	tracer *tracer
	scores *scoreBoard
	// trace records the node's publications; nil for none.
	trace *eventtrace.Writer
	// silent and stored are Options.Silent and Options.Stored.
	silent   bool
	onlyPass bool
	stored   func(ev *obieproto.Event)

	// pubMu serializes the node's publications, so that they go out in
	// order, and guards the fields below.
	pubMu sync.Mutex
	// limiter paces them. sent and expired count what became of the events
	// that had to wait since none did.
	limiter       *rate.Limiter
	sent, expired int
	// wake starts sending waiting events at once.
	wake chan struct{}
}

// New joins the topic on h, which must be listening, and starts relaying.
// Close leaves it again; closing h is the caller's job.
func New(h host.Host, opts Options, log *slog.Logger) (*Gossip, error) {
	if opts.Store == nil {
		return nil, errors.New("gossip: no store")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Metrics == nil {
		opts.Metrics = nopMetrics{}
	}
	if opts.ScoreInspectInterval <= 0 {
		opts.ScoreInspectInterval = ScoreInspectInterval
	}
	var receive []obieproto.Option
	if opts.AllowDocumentationRanges {
		receive = append(receive, obieproto.ReceiveDocumentationRanges())
	}
	defaults := config.Default().Mesh.RateLimit
	opts.PublisherLimit = bucketOrDefault(opts.PublisherLimit, defaults.Publisher)
	opts.PeerLimit = bucketOrDefault(opts.PeerLimit, defaults.Peer)
	pace := SendLimit(bucketOrDefault(opts.SendLimit, config.Default().Mesh.SendLimit), opts.PublisherLimit)
	if opts.Admits == nil {
		opts.Admits = func(string) bool { return true }
	}
	v := &validator{
		self:       h.ID(),
		store:      opts.Store,
		metrics:    opts.Metrics,
		trace:      opts.Trace,
		log:        log,
		now:        opts.Now,
		receive:    receive,
		publishers: newLimiter(opts.PublisherLimit.EventsPerSecond, opts.PublisherLimit.Burst),
		peers:      newLimiter(opts.PeerLimit.EventsPerSecond, opts.PeerLimit.Burst),
		admits:     opts.Admits,
		admitsToo:  opts.AdmitsEvent,
		stored:     opts.Stored,
		observe:    opts.Testing.Observe,
	}

	ctx, cancel := context.WithCancel(context.Background())
	tr, scores := newTracer(h.ID(), opts.Trace, opts.Now), newScoreBoard(opts.Now)
	topic, sub, err := join(ctx, h, v, validateQueueBursts*opts.PeerLimit.Burst,
		append(routerOptions(opts), instruments(tr, scores, opts)...)...)
	if err != nil {
		cancel()
		tr.close()
		scores.close()
		return nil, err
	}
	peers, err := topic.EventHandler()
	if err != nil {
		cancel()
		tr.close()
		scores.close()
		return nil, fmt.Errorf("watch the peers of %s: %w", obieproto.Topic, err)
	}
	g := &Gossip{topic: topic, self: h.ID(), store: opts.Store, now: opts.Now, log: log, receive: receive, cancel: cancel,
		tracer: tr, scores: scores, trace: opts.Trace, limiter: rate.NewLimiter(rate.Limit(pace.EventsPerSecond), pace.Burst),
		wake: make(chan struct{}, 1), silent: opts.Silent, onlyPass: opts.OnlyPass, stored: opts.Stored}
	// Subscribing makes the node a member of the topic's mesh. Accepted
	// events are stored by the validator, so deliveries are discarded.
	g.wg.Go(func() {
		for {
			if _, err := sub.Next(ctx); err != nil {
				return
			}
		}
	})
	// A peer joining the topic starts sending what waited for one.
	g.wg.Go(func() {
		defer peers.Cancel()
		for {
			ev, err := peers.NextPeerEvent(ctx)
			if err != nil {
				return
			}
			if ev.Type == pubsub.PeerJoin {
				g.wakeUp()
			}
		}
	})
	if !opts.OnlyPass {
		g.wg.Go(func() { g.sendWaiting(ctx) })
	}
	return g, nil
}

// SendLimit returns the pace of a node's own events: limit, but at most 80 %
// of accept, what the node itself accepts from one publisher, and half its
// burst. Peers ignore for good what exceeds their mesh.rate_limit.publisher,
// which is usually the same as the node's own (ADR 0050).
func SendLimit(limit, accept config.TokenBucket) config.TokenBucket {
	return config.TokenBucket{
		EventsPerSecond: min(limit.EventsPerSecond, 0.8*accept.EventsPerSecond),
		Burst:           min(limit.Burst, max(accept.Burst/2, 1)),
	}
}

// bucketOrDefault returns b, or def if b is not a usable rate limit.
func bucketOrDefault(b, def config.TokenBucket) config.TokenBucket {
	if !(b.EventsPerSecond > 0) || b.Burst < 1 {
		return def
	}
	return b
}

// join starts GossipSub on h with the options of its router and the
// instruments that trace it, and subscribes to the topic with v as its
// validator, which up to queueSize received messages wait for.
func join(ctx context.Context, h host.Host, v *validator, queueSize int, options ...pubsub.Option) (*pubsub.Topic,
	*pubsub.Subscription, error) {
	ps, err := pubsub.NewGossipSub(ctx, h, append([]pubsub.Option{
		// Events carry their own signature: messages have no author,
		// sequence number or pubsub signature, and are rejected if they do.
		pubsub.WithMessageSignaturePolicy(pubsub.StrictNoSign),
		pubsub.WithNoAuthor(),
		pubsub.WithMessageIdFn(messageID),
		pubsub.WithValidateQueueSize(queueSize),
		pubsub.WithMaxMessageSize(MaxRPCSize),
		pubsub.WithMaxControlMessageSize(MaxRPCSize),
	}, options...)...)
	if err != nil {
		return nil, nil, fmt.Errorf("start gossipsub: %w", err)
	}
	if err := ps.RegisterTopicValidator(obieproto.Topic, v.validate); err != nil {
		return nil, nil, fmt.Errorf("register validator: %w", err)
	}
	topic, err := ps.Join(obieproto.Topic)
	if err != nil {
		return nil, nil, fmt.Errorf("join %s: %w", obieproto.Topic, err)
	}
	sub, err := topic.Subscribe()
	if err != nil {
		return nil, nil, fmt.Errorf("subscribe to %s: %w", obieproto.Topic, err)
	}
	return topic, sub, nil
}

// routerOptions returns the GossipSub options of the node's router, or of
// opts.Testing.Router if set.
func routerOptions(o Options) []pubsub.Option {
	r := o.Testing.Router
	if r == nil {
		return []pubsub.Option{
			pubsub.WithPeerOutboundQueueSize(outboundQueueSize(o)),
			pubsub.WithGossipSubParams(meshParams(o.RelayPeers)),
			pubsub.WithPeerScore(peerScoreParams(o.PerAddress), peerScoreThresholds()),
			// The node's own events go to every topic peer above the
			// publish threshold, not only to its mesh peers (GossipSub v1.1
			// flood publishing): one peer dropping them does not lose them.
			pubsub.WithFloodPublish(true),
		}
	}
	opts := []pubsub.Option{pubsub.WithGossipSubParams(r.Params), pubsub.WithFloodPublish(r.FloodPublish)}
	if r.Score != nil {
		opts = append(opts, pubsub.WithPeerScore(r.Score, r.Thresholds))
	}
	if r.OutboundQueueSize > 0 {
		opts = append(opts, pubsub.WithPeerOutboundQueueSize(r.OutboundQueueSize))
	}
	return opts
}

// instruments returns the GossipSub options that trace the node's router:
// tr, scores, which reads the peer scores every opts.ScoreInspectInterval
// unless opts.Testing.Router switches scoring off, and
// opts.Testing.Tracer if set.
func instruments(tr *tracer, scores *scoreBoard, opts Options) []pubsub.Option {
	out := []pubsub.Option{pubsub.WithRawTracer(tr)}
	if r := opts.Testing.Router; r == nil || r.Score != nil {
		out = append(out, pubsub.WithPeerScoreInspect(pubsub.ExtendedPeerScoreInspectFn(scores.inspect),
			opts.ScoreInspectInterval))
	}
	if opts.Testing.Tracer != nil {
		out = append(out, pubsub.WithRawTracer(opts.Testing.Tracer))
	}
	return out
}

// messageID is the GossipSub message ID: the event ID ([TRN-3]). Data
// without one cannot be a valid event; its hash keeps such messages apart.
func messageID(msg *pb.Message) string {
	data := msg.GetData()
	if len(data) <= obieproto.MaxEventSize {
		var ev struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data, &ev) == nil && ev.ID != "" {
			return ev.ID
		}
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Publish sends ev, an event signed by this node, to the mesh. The event is
// checked like a received one and stored locally first, so it takes effect
// on this node even without peers. It is sent at once if a peer is on the
// topic and the pace allows (Options.SendLimit). Otherwise it waits in the
// store, also across a restart, withdrawals before reports (ADR 0050). A
// silent node only stores its verdicts (ADR 0056).
func (g *Gossip) Publish(ctx context.Context, ev *obieproto.Event) error {
	if ev.Publisher.PeerID != g.self.String() {
		return fmt.Errorf("publish event %s by %s: %w", ev.ID, ev.Publisher.PeerID, ErrNotLocal)
	}
	if g.onlyPass {
		return fmt.Errorf("publish event %s: this topic only passes events on", ev.ID)
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("publish event %s: %w", ev.ID, err)
	}
	checked, err := obieproto.Receive(data, append(slices.Clip(g.receive), obieproto.WithClock(g.now))...)
	if err != nil {
		return fmt.Errorf("publish event %s: %w", ev.ID, err)
	}
	if g.silent && checked.Type == obieproto.TypeVerdict {
		if _, err := g.store.PutLocal(checked); err != nil {
			return fmt.Errorf("store event %s: %w", ev.ID, err)
		}
		return nil
	}
	stored, err := g.store.PutOutgoing(checked)
	if stored {
		if g.stored != nil {
			g.stored(checked)
		}
		// Also if only syncing it failed: it took effect here, so peers must
		// learn of it.
		g.trace.Write(ev.ID, g.self.String(), g.now(), eventtrace.Published)
		g.flush(context.WithoutCancel(ctx))
		if g.store.Waiting(ev.ID) {
			if g.TopicPeers() == 0 {
				g.log.Info("no peer is on the topic; the event is sent when one joins", "event", ev.ID,
					"indicator", ev.Key(), "waiting", g.store.Outgoing().Total())
			}
			g.wakeUp()
		}
	}
	if err != nil {
		return fmt.Errorf("publish event %s: %w", ev.ID, err)
	}
	return nil
}

// wakeUp starts sending waiting events at once.
func (g *Gossip) wakeUp() {
	select {
	case g.wake <- struct{}{}:
	default: // a wake-up is pending
	}
}

// sendWaiting sends the waiting events as fast as the pace allows, until ctx
// ends. With none waiting it only waits to be woken.
func (g *Gossip) sendWaiting(ctx context.Context) {
	for {
		var tick <-chan time.Time
		var timer *time.Timer
		if wait, waiting := g.flush(ctx); waiting {
			timer = time.NewTimer(wait)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
		case <-g.wake:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// flush sends the waiting events the pace allows now, if a peer is on the
// topic. It reports whether any still wait and when to try again. Events
// that waited until they are about to expire are dropped.
func (g *Gossip) flush(ctx context.Context) (next time.Duration, waiting bool) {
	g.pubMu.Lock()
	defer g.pubMu.Unlock()
	for g.waiting() {
		if len(g.topic.ListPeers()) == 0 {
			return retryInterval, true
		}
		if missing := 1 - g.limiter.Tokens(); missing > 0 {
			return time.Duration(missing/float64(g.limiter.Limit())*float64(time.Second)) + time.Millisecond, true
		}
		ev, err := g.store.NextOutgoing()
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			g.log.Warn("reading the events waiting to be sent failed; they are tried again", "error", err)
			return retryInterval, true
		}
		if now := g.now(); ev.Expired(now.Add(sendMargin)) && now.Sub(ev.IssuedAt.Time) >= sendMargin {
			g.expired++
		} else if err := g.publish(ctx, ev); err != nil {
			g.log.Warn("sending an event failed; it is tried again", "event", ev.ID, "error", err)
			return retryInterval, true
		}
		if err := g.store.Sent(ev.ID); err != nil {
			g.log.Warn("cannot record that an event was sent; it is sent again after a restart", "event", ev.ID, "error", err)
		}
	}
	if g.sent+g.expired > 1 {
		g.log.Debug("no more events wait to be sent", "sent", g.sent, "expired", g.expired)
	}
	g.sent, g.expired = 0, 0
	return 0, false
}

// waiting reports whether an event is to be sent. On a silent node those are
// the withdrawals, which come first, and what peers need before one; reports
// from before it was silent stay where they are.
func (g *Gossip) waiting() bool {
	n := g.store.Outgoing()
	return n.Withdrawals > 0 || (!g.silent && n.Reports > 0)
}

// Pass sends ev, a valid event of any publisher that this node stored, to
// the peers on the topic as it is. Unlike Publish it neither stores nor
// paces: that is up to the caller. It fails if no peer is on the topic.
func (g *Gossip) Pass(ctx context.Context, ev *obieproto.Event) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if g.TopicPeers() == 0 {
		return errors.New("no peer is on the topic")
	}
	return g.topic.Publish(ctx, data)
}

// publish sends ev to the peers. The caller holds pubMu.
func (g *Gossip) publish(ctx context.Context, ev *obieproto.Event) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if err := g.topic.Publish(ctx, data); err != nil {
		return err
	}
	g.limiter.Allow()
	g.sent++
	publishedTotal.WithLabelValues(typeLabel(ev.Type)).Inc()
	return nil
}

// Held reports whether the event with the ID id waits to be sent: for a peer
// to join the topic, or for its turn.
func (g *Gossip) Held(id string) bool { return g.store.Waiting(id) }

// Backlog counts the waiting events, or only the withdrawals, which go
// first, and estimates how long sending them takes once a peer is on the
// topic.
func (g *Gossip) Backlog(withdrawals bool) (events int, wait time.Duration) {
	waiting := g.store.Outgoing()
	events = waiting.Total()
	if withdrawals {
		events = waiting.Withdrawals
	}
	if missing := float64(events) - max(g.limiter.Tokens(), 0); missing > 0 {
		wait = time.Duration(missing / float64(g.limiter.Limit()) * float64(time.Second))
	}
	return events, wait
}

// TopicPeers counts the peers on the topic: those the node's events are
// sent to.
func (g *Gossip) TopicPeers() int { return len(g.topic.ListPeers()) }

// Close stops GossipSub and waits for the subscription reader, withdraws
// this node's share of the mesh and score gauges and keeps no more peer
// scores. Validations already running finish on their own; stop the store
// after the host.
func (g *Gossip) Close() {
	g.cancel()
	g.wg.Wait()
	g.tracer.close()
	g.scores.close()
}

// PeerScore returns the GossipSub score of peer id as it was last read;
// false if it had none: no reading since it opened a GossipSub stream to
// this node (readings come every ScoreInspectInterval), none at all, or it
// left more than an hour ago (ADR 0032).
func (g *Gossip) PeerScore(id peer.ID) (PeerScore, bool) { return g.scores.get(id) }
