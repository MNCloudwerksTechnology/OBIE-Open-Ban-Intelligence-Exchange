// Package daemon wires the subsystems of obied together and runs them for
// the lifetime of the process.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/console"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
	"github.com/MNCloudwerksTechnology/obie/internal/gossip"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/lifecycle"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/mesh"
	"github.com/MNCloudwerksTechnology/obie/internal/ops"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/statedir"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/tally"
	"github.com/MNCloudwerksTechnology/obie/internal/verdicts"
	"github.com/MNCloudwerksTechnology/obie/internal/version"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Logger names.
const (
	// Component is the logger name of the daemon itself.
	Component            = "obied"
	sovereigntyComponent = "allowlist"
	enforceComponent     = "enforce"
	reloadComponent      = "reload"
	blockingComponent    = "blocking"
)

// waitForShutdown blocks until ctx is canceled, reloading the configuration
// with rl whenever reload fires or calls has a request (the audit log is
// reopened first), and refreshing the hosts and provider sets of the
// allow-list in between.
func waitForShutdown(ctx context.Context, reload <-chan struct{}, calls *reloadCalls, rl *reloader) {
	defer close(calls.stopped)
	for {
		var refresh <-chan time.Time
		if wait, ok := rl.refreshAfter(); ok {
			refresh = time.After(wait)
		}
		select {
		case <-refresh:
			rl.refreshAllowlist(ctx)
		case <-ctx.Done():
			return
		case <-reload:
			_ = rl.reload(ctx) // a failure is logged and keeps the running configuration
		case outcome := <-calls.requests:
			resp, err := rl.apply(ctx)
			outcome <- reloadOutcome{resp, err}
		}
	}
}

// Options configures Run beyond the configuration file.
type Options struct {
	// Reload receives a value whenever the configuration is to be reloaded
	// (SIGHUP); nil never reloads.
	Reload <-chan struct{}
	// File is the configuration file cfg was read from (its Config is
	// cfg), with the keys it sets; without one, the console marks every
	// key as a default and reads no file.
	File *config.File
	// LoadConfig reads the configuration file again, for Reload and the
	// reload call of the admin API; without it that call is not available.
	// With an error it may return what it could decode, as config.CheckFile
	// does, so that a rejection names the problems of every file.
	LoadConfig func() (*config.File, error)
	// Env is how the allow-list learns the host's addresses; the zero
	// value uses the real host.
	Env sovereignty.Env
	// Testing holds the hooks of in-process multi-node tests; production
	// leaves it zero.
	Testing Testing
}

// Testing holds the hooks that let tests run several complete nodes in one
// process. None of them is reachable from the configuration file.
type Testing struct {
	// AllowDocumentationRanges lets documentation addresses (e.g.
	// 203.0.113.0/24) be reported, relayed, decided on and enforced, so
	// that tests never block a real host.
	AllowDocumentationRanges bool
	// MetricsListen replaces metrics.listen, e.g. with "127.0.0.1:0" for a
	// port chosen by the OS, which the configuration refuses.
	MetricsListen string
	// ConsoleListen replaces console.listen, at start and on every reload,
	// e.g. with "127.0.0.1:0".
	ConsoleListen string
	// AllowlistRefresh replaces allowlist.refresh_interval, whose least
	// value is too long for a test.
	AllowlistRefresh time.Duration
	// Console, if set, is called with the node's web console before it
	// starts, e.g. to read the address it listens on.
	Console func(*console.Console)
	// NFTablesNetNS is a file descriptor of the network namespace the
	// nftables backend programs; 0 for the process's own.
	NFTablesNetNS int
	// Started is called once every subsystem runs, with the addresses they
	// bound.
	Started func(Endpoints)
	// Store, if set, is called with the node's store before it opens, e.g.
	// to subscribe to its changes or to read its cache use.
	Store func(*store.DB)
}

// Endpoints are the addresses a running node bound.
type Endpoints struct {
	// Mesh are the multiaddrs the mesh listens on, with the bound ports
	// and without /p2p.
	Mesh []string
	// External are those the external peers connect to.
	External []string
	// Metrics is the host:port of the ops endpoints (/metrics).
	Metrics string
}

// Run checks the format of node.state_dir (ADR 0017), loads the node
// identity from it, generating it on the first start, builds the
// allow-list, then starts the subsystems configured by cfg and blocks
// until ctx is canceled, reloading the configuration
// whenever opts.Reload fires; then it shuts the subsystems down in reverse
// order within node.shutdown_timeout. It returns nil after a clean
// shutdown, also when ctx is canceled during startup, and an error when a
// subsystem fails to start or to stop in time, and when the state
// directory (e.g. one of a newer format), the identity or the allow-list
// cannot be loaded. A failed reload keeps the running
// configuration.
func Run(ctx context.Context, cfg *config.Config, logs *logging.Factory, opts Options) error {
	log := logs.Logger(Component)
	startedAt := time.Now()
	running := opts.File
	if running == nil || running.Config != cfg {
		var err error
		if running, err = config.NewFile(cfg); err != nil {
			return err
		}
	}
	// The roster files add peers to the configuration (ADR 0038).
	cfg = running.Effective()
	if n := rosterPeers(running); n > 0 {
		log.Info("roster loaded", "roster_peers", n, "roster_overruled", running.Overruled())
	}
	loads := newConfigLoads(running, startedAt, time.Now)

	if err := prepareStateDir(cfg.Node.StateDir, log); err != nil {
		return err
	}
	id, err := loadIdentity(cfg.Node.StateDir, log)
	if err != nil {
		return err
	}
	env := opts.Env
	env.OmitDocumentationRanges = env.OmitDocumentationRanges || opts.Testing.AllowDocumentationRanges
	env.Named = sovereignty.NewNamed(cfg.Node.StateDir, logs.Logger(sovereigntyComponent))
	allow, err := sovereignty.Build(ctx, cfg, env, logs.Logger(sovereigntyComponent))
	if err != nil {
		return fmt.Errorf("allow-list: %w", err)
	}
	log.Info("allow-list loaded", "entries", len(allow.Entries()))
	loads.rec.Digest = configDigest(running, allow) // nothing reads it before the start
	saveLearned(cfg.Node.StateDir, allow, log)

	db := nodeStore(cfg, id.PeerID(), logs)
	if opts.Testing.Store != nil {
		opts.Testing.Store(db)
	}
	// The gate is set below, before anything starts. The audit trail
	// records the mode it reads, and what the mesh, the engine, the admin
	// API and the reloader report; it keeps the last records in memory
	// even without audit.path, for the console (ADR 0025).
	var gate *enforce.Gate
	auditLog := newAuditLog(cfg.Audit.Path, cfg.Node.Retention.Std(), func() config.Mode { return gate.Mode() }, logs.Logger(audit.Name))
	// go-libp2p's own logs join ours; below warn they are too chatty.
	mesh.UseLogHandler(logs.Logger("libp2p").Handler(), slog.LevelWarn)
	peering := peeringOf(cfg)
	meshOptions := mesh.Options{
		Listen:      cfg.Mesh.Listen,
		Bootstrap:   peering.Bootstrap,
		Trust:       peering.Trust,
		Membership:  peering.Membership,
		Excluded:    peering.Excluded,
		UserAgent:   "obied/" + version.Version,
		Store:       db,
		RateLimit:   cfg.Mesh.RateLimit,
		Limits:      cfg.Mesh.Connections,
		RelayPeers:  cfg.Mesh.RelayPeers,
		SendLimit:   cfg.Mesh.SendLimit,
		TracePath:   cfg.Mesh.TracePath,
		Connections: auditConnections(auditLog),
		Silent:      !cfg.Mesh.Publish,

		AllowDocumentationRanges: opts.Testing.AllowDocumentationRanges,
	}
	// The external peers get a host of their own, and nothing but what the
	// exchange hands over (ADR 0056).
	others, err := newExternalGroup(cfg, id, db, meshOptions, logs)
	if err != nil {
		return err
	}
	if others != nil {
		meshOptions.Stored, meshOptions.AdmitsEvent = others.exchange.FromMesh, others.exchange.WithdrawsExported
	}
	m, err := mesh.New(id, meshOptions, logs.Logger(mesh.Name))
	if err != nil {
		return fmt.Errorf("mesh: %w", err)
	}
	if others != nil {
		others.exchange.Connect(m, others.mesh)
	}

	mgr := lifecycle.New(logs.Logger("lifecycle"), lifecycle.Options{StopTimeout: cfg.Node.ShutdownTimeout.Std()})
	// The web console starts first and stops last, so that it can show the
	// node starting and shutting down; it never fails to start (ADR 0019).
	// The console's facts, peers, decisions, verdicts and rules are set
	// below, before anything starts.
	var facts *consoleFacts
	var peers *consolePeers
	decisions := &consoleDecisions{enforce: cfg.Enforce}
	verdictSource := &consoleVerdicts{store: db, now: time.Now}
	rules := &consoleRules{store: db, loads: loads, now: time.Now, loadFile: config.LoadFile, checkFile: sovereignty.CheckFile}
	// The console's actions go through the admin API's services, set
	// below with the reporter (ADR 0026).
	actions := &consoleActions{store: db, self: id.PeerID(), now: time.Now, mode: func() string { return string(gate.Mode()) }}
	con := console.New(consoleConfig(cfg.Console, opts.Testing), console.Options{
		Group: cfg.Admin.SocketGroup,
		Node: console.Node{Version: version.Version, PeerID: id.PeerID(), Fingerprint: identity.Fingerprint(id.PublicKey()),
			StartedAt: startedAt, Status: mgr.Status, Mode: func() string { return string(gate.Mode()) },
			Facts: func() console.Facts { return facts.read() },
			Peers: func() console.PeerSet { return peers.read() },
			PeerVerdicts: func(id, after string, limit int) (console.VerdictPage, error) {
				return peers.verdicts(id, after, limit)
			},
			Decisions: decisions, Verdicts: verdictSource, Rules: rules, Activity: consoleActivity{log: auditLog},
			Actions: actions},
	}, logs.Logger(console.Name))
	if opts.Testing.Console != nil {
		opts.Testing.Console(con)
	}
	mgr.Register(con)
	// The store starts next and stops before it: every other subsystem may
	// use it.
	mgr.Register(db)
	engine := decision.New(db, decision.NewPolicy(id.PeerID(), cfg.Trust, cfg.Decision), logs.Logger(decision.Name),
		decision.Options{Allowlist: allow, MaxAge: cfg.Node.Retention.Std()})
	// The gate is the only path to enforcement; it subscribes before the
	// engine starts, so it sees the initial blocks. The reconciler applies
	// them; it only notifies it once the engine runs.
	backend, err := newEnforcer(cfg.Enforce, opts.Testing.NFTablesNetNS, logs.Logger(enforceComponent))
	if err != nil {
		return err
	}
	// What the blocks drop is counted where the backend counts (ADR 0044).
	counts := &blockCounts{tally: newTally(backend, db, cfg, logs)}
	var tallySink enforce.Tally
	if counts.tally != nil {
		tallySink = counts.tally
	}
	var reconciler *enforce.Reconciler
	// The blocking switch stands above node.mode (ADR 0040): it decides the
	// mode of the gate, from the start on.
	control := blocking.New(blocking.Options{
		Dir:        cfg.Node.StateDir,
		Configured: cfg.Node.Mode,
		Apply:      func(mode config.Mode, until time.Time) { gate.SetModeUntil(mode, until) },
		Withdraw:   func(ctx context.Context) error { return reconciler.Withdraw(ctx) },
		Audit:      auditLog.Write,
	}, logs.Logger(blockingComponent))
	gate = enforce.NewGate(control.Mode(), func() { reconciler.Trigger() }, logs.Logger(enforceComponent))
	reconciler = enforce.NewReconciler(gate, backend, enforce.Options{
		Backend:    string(cfg.Enforce.Backend),
		MaxEntries: cfg.Enforce.MaxEntries,
		Interval:   cfg.Enforce.ReconcileInterval.Std(),
		Allowlist:  engine.Allowlist,
		Tally:      tallySink,
	}, logs.Logger(enforceComponent))
	counts.reconciler = reconciler
	engine.Subscribe(gate.Handle)
	facts = &consoleFacts{mesh: m, engine: engine, reconciler: reconciler, store: db, loads: loads, enforce: cfg.Enforce,
		blocking: control, now: time.Now}
	peers = &consolePeers{mesh: m, external: others, engine: engine, store: db, now: time.Now}
	decisions.engine, decisions.reconciler, decisions.counts, decisions.blocking = engine, reconciler, counts, control
	verdictSource.engine, rules.engine = engine, engine
	// The audit log opens before the engine starts and closes after
	// everything that writes to it has stopped.
	if cfg.Audit.Path != "" {
		mgr.Register(auditLog)
	}
	subscribeAudit(engine, auditLog)
	mgr.Register(engine)
	// The reconciler reads the last counts when it stops.
	if counts.tally != nil {
		mgr.Register(counts.tally)
	} else if limit := cfg.Node.Retention.Std(); limit > 0 {
		mgr.Register(newLeftoverCounts(db, limit, logs.Logger(tally.Name)))
	}
	mgr.Register(reconciler)
	metricsListen := cfg.Metrics.Listen
	if opts.Testing.MetricsListen != "" {
		metricsListen = opts.Testing.MetricsListen
	}
	opsServer := ops.New(metricsListen, mgr.Status, logs.Logger(ops.Name))
	mgr.Register(opsServer)
	// The exchange reads what waits before the meshes hand it more, and stops
	// after them.
	if others != nil {
		mgr.Register(others.exchange)
	}
	mgr.Register(m)
	if others != nil {
		mgr.Register(others.mesh)
	}
	reporter := verdicts.New(verdicts.Options{
		Store:     db,
		Publisher: m,
		Signer:    id,
		// The node can withdraw a verdict only while it has it, so none
		// outlives node.retention at the peers.
		DefaultTTL: cfg.Node.Retention.Limit(cfg.Decision.DefaultTTL.Std()),
		MaxTTL:     cfg.Node.Retention.Limit(cfg.Decision.MaxTTL.Std()),
		Allowlist:  engine.Allowlist,
		Local:      !cfg.Mesh.Publish,

		AllowDocumentationRanges: opts.Testing.AllowDocumentationRanges,
	}, logs.Logger(verdicts.Name))
	// The admin API and the console act through the same services, which
	// record every change in the audit trail with its origin (ADR 0026).
	overrides := storeOverrides{store: db, now: time.Now, audit: auditLog}
	audited := auditedVerdicts{VerdictService: reporter, audit: auditLog}
	actions.overrides, actions.verdicts, actions.checker, actions.engine, actions.mesh = overrides, audited, reporter, engine, m
	calls := newReloadCalls(reconciler.Settle)
	reload := calls.Reload
	if opts.LoadConfig == nil {
		reload = nil
	}
	mgr.Register(admin.New(cfg.Admin.Socket, cfg.Admin.SocketGroup, admin.Info{
		Version:   version.Version,
		Mode:      func() string { return string(gate.Mode()) },
		StartedAt: startedAt,
		Identity:  admin.NewIdentityResponse(id),
		Status:    mgr.Status,
		Peers:     func() []admin.PeerResponse { return append(peerResponses(m.Peers()), others.peerResponses()...) },
		Refused:   func() *admin.RefusedResponse { return refusedResponse(m.Refused(), others.refused()) },
		Explain: func(ind obieproto.Indicator) (admin.DecisionResponse, error) {
			d, err := engine.Explain(ind)
			if err != nil {
				return admin.DecisionResponse{}, err
			}
			resp := explanationResponse(d)
			counts.explain(&d, &resp)
			return resp, nil
		},
		Decisions: func(state string) []admin.DecisionResponse {
			ds := engine.Decisions(decision.State(state))
			out := make([]admin.DecisionResponse, len(ds))
			for i := range ds {
				out[i] = decisionResponse(&ds[i])
			}
			return out
		},
		Overrides: overrides,
		Blocking:  control,
		Enforced:  counts.enforced,
		Summary:   counts.summarize(),
		Verdicts:  audited,
		Console:   consoleService{console: con},
		Reload:    reload,

		EnforceBackend: string(cfg.Enforce.Backend),
		Configuration:  loads.status,
		Outgoing:       outgoing{store: db, mesh: m},
		Eraser: &eraser{verdicts: reporter, store: db, engine: engine, settle: reconciler.Settle, tally: counts.tally,
			audit: auditLog, log: logs.Logger(eraserComponent)},
		ReadOnlyGroup: cfg.Admin.ReadOnlyGroup,
	}, logs.Logger(admin.Name)))

	control.Start()
	closeControl := sync.OnceFunc(control.Close)
	defer closeControl()
	if err := mgr.Start(ctx); err != nil {
		var startErr *lifecycle.StartError
		if ctx.Err() != nil && errors.As(err, &startErr) && errors.Is(startErr.Err, context.Canceled) {
			log.Info("shutdown requested during startup")
			if startErr.Rollback != nil {
				return fmt.Errorf("shutdown: %w", startErr.Rollback)
			}
			return nil
		}
		return fmt.Errorf("startup failed: %w", err)
	}
	control.AuditReady()
	log.Info("obied started", "version", version.Version, "mode", gate.Mode(), "peer_id", id.PeerID(),
		"admin_socket", cfg.Admin.Socket, "metrics_listen", opsServer.Addr().String(), "audit_path", cfg.Audit.Path,
		"console", con.Detail())

	if opts.Testing.Started != nil {
		opts.Testing.Started(Endpoints{Mesh: multiaddrStrings(m.ListenAddrs()), External: others.listenAddrs(), Metrics: opsServer.Addr().String()})
	}

	rl := &reloader{running: running, refreshEvery: opts.Testing.AllowlistRefresh, self: id.PeerID(), load: opts.LoadConfig, env: env,
		engine: engine, blocking: control, mesh: m, external: others, store: db, audit: auditLog, loads: loads, log: logs.Logger(reloadComponent),
		learned: func(allow *sovereignty.Allowlist) { saveLearned(cfg.Node.StateDir, allow, log) },
		console: func(c config.Console) { con.Apply(consoleConfig(c, opts.Testing)) }}
	rl.keepAllowlist(allow, cfg.Allowlist)
	tellServiceManager(notifyReady, log)
	waitForShutdown(ctx, opts.Reload, calls, rl)
	tellServiceManager(notifyStopping, log)
	log.Info("shutdown requested", "timeout", cfg.Node.ShutdownTimeout.String())
	closeControl()
	if err := mgr.Stop(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	log.Info("shutdown complete")
	return nil
}

// prepareStateDir checks the format of stateDir, stamping a new or legacy
// directory, and refuses one written by a newer obied (ADR 0017).
func prepareStateDir(stateDir string, log *slog.Logger) error {
	previous, err := statedir.Prepare(stateDir, version.Version)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	if previous == 0 {
		log.Info("state directory format recorded", "state_dir", stateDir, "format", statedir.Version)
	}
	return nil
}

// loadIdentity loads the node key from stateDir, or generates it on the
// first start.
func loadIdentity(stateDir string, log *slog.Logger) (identity.Identity, error) {
	key, created, err := identity.LoadOrCreate(stateDir)
	if err != nil {
		return nil, fmt.Errorf("node identity: %w", err)
	}
	msg := "node identity loaded"
	if created {
		msg = "node identity generated"
	}
	log.Info(msg, "peer_id", key.PeerID(), "fingerprint", identity.Fingerprint(key.PublicKey()),
		"key_file", identity.Path(stateDir))
	return key, nil
}

// newEnforcer returns the enforcement backend configured in
// enforce.backend.
func newEnforcer(cfg config.Enforce, netns int, log *slog.Logger) (enforce.Enforcer, error) {
	switch cfg.Backend {
	case config.BackendDryRun:
		return enforce.NewDryRun(log), nil
	case config.BackendNFTables:
		return nft.New(nft.Options{Forward: cfg.NFTables.Forward, NetNS: netns}, log), nil
	default:
		return nil, fmt.Errorf("enforce.backend %q is not available in this build; use %q", cfg.Backend, config.BackendDryRun)
	}
}

// multiaddrStrings returns the text form of addrs.
func multiaddrStrings(addrs []ma.Multiaddr) []string {
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out
}

// refusedResponse adds up what the mesh and the external group refused; nil
// if neither refused anything.
func refusedResponse(groups ...mesh.Refused) *admin.RefusedResponse {
	var out *admin.RefusedResponse
	for _, r := range groups {
		if r.Count == 0 {
			continue
		}
		if out == nil {
			out = &admin.RefusedResponse{}
		}
		out.Count += r.Count
		if r.LastAt.After(out.LastAt) {
			out.LastAt, out.LastReason = r.LastAt.UTC(), r.LastReason
		}
	}
	return out
}

// peerResponses converts the mesh's peer view into admin API wire types,
// keeping the admin package free of go-libp2p types.
func peerResponses(peers []mesh.Peer) []admin.PeerResponse {
	out := make([]admin.PeerResponse, len(peers))
	for i, p := range peers {
		out[i] = admin.PeerResponse{
			PeerID:         p.ID,
			Name:           p.Name,
			Addresses:      p.Addrs,
			ConnectedSince: p.ConnectedSince.UTC(),
			LatencySeconds: p.Latency.Seconds(),
			TrustWeight:    p.TrustWeight,
			Bootstrap:      p.Bootstrap,
			GossipScore:    gossipScoreResponse(p.GossipScore),
		}
	}
	return out
}

// gossipScoreResponse converts a peer's GossipSub score; nil for none.
func gossipScoreResponse(s *gossip.PeerScore) *admin.GossipScoreResponse {
	if s == nil {
		return nil
	}
	return &admin.GossipScoreResponse{
		Score:                    s.Score,
		Below:                    append([]string{}, s.Below()...),
		TimeInMeshSeconds:        s.TimeInMesh.Seconds(),
		FirstMessageDeliveries:   s.FirstMessageDeliveries,
		InvalidMessageDeliveries: s.InvalidMessageDeliveries,
		IPColocationFactor:       s.IPColocationFactor,
		BehaviourPenalty:         s.BehaviourPenalty,
		AppSpecificScore:         s.AppSpecificScore,
		ReadAt:                   s.ReadAt.UTC(),
	}
}

// decisionResponse converts a decision into its admin API summary.
func decisionResponse(d *decision.Decision) admin.DecisionResponse {
	resp := admin.DecisionResponse{
		Indicator:      d.Indicator,
		State:          string(d.State),
		Score:          d.Score,
		Threshold:      d.Threshold,
		Contributors:   d.Contributors,
		Quorum:         d.Quorum,
		LocalAutoblock: d.Autoblock,
		Reason:         d.Reason,
		EvaluatedAt:    d.EvaluatedAt.UTC(),

		GroupsPreventedBlock: d.GroupsPrevented,
		FirstReport:          firstReportResponse(d.First),
	}
	if !d.ExpiresAt.IsZero() {
		expires := d.ExpiresAt.UTC()
		resp.ExpiresAt = &expires
	}
	return resp
}

// explanationResponse converts a decision into its admin API explanation
// with every publisher's contribution.
func explanationResponse(d decision.Decision) admin.DecisionResponse {
	resp := decisionResponse(&d)
	resp.Publishers = make([]admin.ContributionResponse, len(d.Publishers))
	for i, c := range d.Publishers {
		resp.Publishers[i] = admin.ContributionResponse{
			PeerID:      c.PeerID,
			Name:        c.Name,
			Group:       c.Group,
			Local:       c.Local,
			EventID:     c.EventID,
			Action:      c.Action,
			Reason:      c.Reason,
			Protocol:    c.Protocol,
			Weight:      c.Weight,
			Confidence:  c.Confidence,
			Score:       c.Score,
			Contributes: c.Contributes,
			IssuedAt:    c.IssuedAt.UTC(),
			ExpiresAt:   c.ExpiresAt.UTC(),
		}
	}
	for _, g := range d.Groups {
		resp.Groups = append(resp.Groups, admin.GroupResponse{Group: g.Group, Publishers: g.Publishers, Score: g.Score})
	}
	resp.Sovereignty = sovereigntyResponse(&d)
	return resp
}
