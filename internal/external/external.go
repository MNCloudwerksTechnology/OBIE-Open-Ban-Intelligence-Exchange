// Package external passes events between a node's mesh and its external
// peers: nodes of somebody else, which are connected to a libp2p host of
// their own and learn of nothing that this package does not hand over
// (ADR 0056).
//
// An event passes only once the node stored it, and only if the policy lets
// its publisher's events pass, which is checked again at the moment it is
// sent. The withdrawal of a verdict passes if and only if the verdict did,
// whatever the policy says by then.
package external

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/gossip"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Name is the subsystem name.
const Name = "exchange"

// Ledger records what passes; *store.DB implements it.
type Ledger interface {
	SaveCrossing(way store.Way, ev *obieproto.Event, waiting, tried bool) error
	Crossing(way store.Way, id string) (store.Crossing, error)
	DropCrossing(way store.Way, id string) error
	WaitingCrossings(way store.Way) ([]store.Crossing, error)
	ActiveVerdicts(indicatorKey string, now time.Time) ([]*obieproto.Event, error)
}

// Side is one of the two groups of peers; *mesh.Mesh implements it.
type Side interface {
	// Pass sends an event to the peers on the topic, or fails.
	Pass(ctx context.Context, ev *obieproto.Event) error
	// TopicPeers counts them.
	TopicPeers() int
}

// Policy says whose events pass.
type Policy struct {
	// Export is external.export.
	Export config.ExportPolicy
	// OptedIn are the publishers listed with export: true.
	OptedIn map[string]bool
	// Peers are the external peers. Their events never go out.
	Peers map[string]bool
	// Others are the publishers listed with external: true, which belong to
	// somebody else as well. Their events do not go out either.
	Others map[string]bool
	// Import is external.import.
	Import bool
}

// PolicyOf returns the policy of cfg, a configuration in effect
// (config.File.Effective).
func PolicyOf(cfg *config.Config) Policy {
	p := Policy{Export: cfg.External.Export, Import: cfg.External.Import, OptedIn: map[string]bool{},
		Peers: map[string]bool{}, Others: map[string]bool{}}
	for _, pub := range cfg.Trust.Publishers {
		// Events write the canonical form of a peer ID, the configuration may
		// hold another.
		if id, err := peer.Decode(pub.PeerID); err == nil && pub.External {
			p.Others[id.String()] = true
		} else if err == nil && pub.Export {
			p.OptedIn[id.String()] = true
		}
	}
	for _, id := range cfg.External.PeerIDs() {
		p.Peers[id] = true
	}
	return p
}

// exports reports whether the verdicts of publisher go out.
func (p *Policy) exports(publisher string) bool {
	switch {
	case p.Peers[publisher] || p.Others[publisher]:
		return false
	case p.Export == config.ExportAll:
		return true
	default:
		return p.Export == config.ExportOptedIn && p.OptedIn[publisher]
	}
}

// imports reports whether the verdicts of publisher come in.
func (p *Policy) imports(publisher string) bool { return p.Import && p.Peers[publisher] }

// Options configures an Exchange.
type Options struct {
	Ledger Ledger
	Policy Policy
	// RateLimit is what peers accept (mesh.rate_limit) and SendLimit the pace
	// of one publisher (mesh.send_limit).
	RateLimit config.RateLimit
	SendLimit config.TokenBucket
	// Now is the clock; nil for time.Now.
	Now func() time.Time
}

// Exchange passes events between the two sides. It implements
// lifecycle.Subsystem and lifecycle.DetailReporter.
type Exchange struct {
	log *slog.Logger

	// policyMu is held for reading from the check of the policy until the
	// event was handed over: once SetPolicy returns, nothing passes that the
	// new policy holds back.
	policyMu sync.RWMutex
	policy   Policy

	out, in *lane
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New returns the Exchange; Connect it before the start.
func New(opts Options, log *slog.Logger) *Exchange {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	x := &Exchange{log: log, policy: opts.Policy}
	overall := config.TokenBucket{EventsPerSecond: opts.RateLimit.Peer.EventsPerSecond / 2, Burst: max(opts.RateLimit.Peer.Burst/2, 1)}
	perPublisher := gossip.SendLimit(opts.SendLimit, opts.RateLimit.Publisher)
	x.out = newLane(store.WayOut, opts, overall, perPublisher, x.exports, log)
	x.in = newLane(store.WayIn, opts, overall, perPublisher, x.imports, log)
	return x
}

// Connect names the two sides.
func (x *Exchange) Connect(mesh, peers Side) { x.out.to, x.in.to = peers, mesh }

// SetPolicy replaces the policy. Verdicts that wait and may not pass any
// more are dropped when their turn comes.
func (x *Exchange) SetPolicy(p Policy) {
	x.policyMu.Lock()
	x.policy = p
	x.policyMu.Unlock()
	x.out.wakeUp()
	x.in.wakeUp()
}

func (x *Exchange) exports(publisher string) bool { return x.policy.exports(publisher) }
func (x *Exchange) imports(publisher string) bool { return x.policy.imports(publisher) }

// Imports reports whether events of the external peers are taken in.
func (x *Exchange) Imports() bool {
	x.policyMu.RLock()
	defer x.policyMu.RUnlock()
	return x.policy.Import
}

// FromMesh takes an event of the mesh, or of this node, that was stored.
func (x *Exchange) FromMesh(ev *obieproto.Event) { x.take(x.out, ev) }

// FromPeers takes an event of the external peers that was stored.
func (x *Exchange) FromPeers(ev *obieproto.Event) { x.take(x.in, ev) }

func (x *Exchange) take(l *lane, ev *obieproto.Event) {
	x.policyMu.RLock()
	defer x.policyMu.RUnlock()
	l.take(ev)
}

// WithdrawsExported reports whether ev withdraws a verdict that goes or went out:
// the mesh takes it in even from a publisher it no longer lists.
func (x *Exchange) WithdrawsExported(ev *obieproto.Event) bool { return x.out.withdraws(ev) }

// WithdrawsImported reports whether ev withdraws a verdict that came in. It
// is taken in even if nothing else is.
func (x *Exchange) WithdrawsImported(ev *obieproto.Event) bool { return x.in.withdraws(ev) }

// Name returns the subsystem name.
func (x *Exchange) Name() string { return Name }

// Start goes on with what an earlier run left waiting. The store must be
// started before, the two sides after.
func (x *Exchange) Start(context.Context) error {
	ctx, cancel := context.WithCancel(context.Background())
	for _, l := range []*lane{x.out, x.in} {
		if err := l.load(); err != nil {
			cancel()
			return fmt.Errorf("read what waits to pass %s: %w", l.way, err)
		}
	}
	x.cancel = cancel
	x.wg.Go(func() { x.run(ctx, x.out) })
	x.wg.Go(func() { x.run(ctx, x.in) })
	return nil
}

// Stop ends it; what waits is on disk.
func (x *Exchange) Stop(ctx context.Context) error {
	if x.cancel == nil {
		return nil
	}
	x.cancel()
	done := make(chan struct{})
	go func() {
		x.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for the exchange with the external peers: %w", ctx.Err())
	}
}

// Detail says what passes now.
func (x *Exchange) Detail() string {
	x.policyMu.RLock()
	defer x.policyMu.RUnlock()
	taken := "off"
	if x.policy.Import {
		taken = "on"
	}
	return fmt.Sprintf("export %s (%d waiting), import %s (%d waiting)", x.policy.Export, x.out.waiting(), taken, x.in.waiting())
}

// retryInterval is when sending is tried again while no peer is on the topic
// or after a failure.
const retryInterval = 2 * time.Second

// run sends what waits in l until ctx ends.
func (x *Exchange) run(ctx context.Context, l *lane) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-timer.C:
		}
		for ctx.Err() == nil {
			it, wait := l.next()
			if it == nil {
				if wait > 0 {
					timer.Reset(wait)
				}
				break
			}
			x.policyMu.RLock()
			err := l.send(ctx, it)
			x.policyMu.RUnlock()
			if err != nil {
				if !errors.Is(err, errNoPeer) {
					x.log.Warn("passing an event on failed; it is tried again", "way", string(l.way), "event", it.id, "error", err)
				}
				timer.Reset(retryInterval)
				break
			}
			l.done(it)
		}
	}
}
