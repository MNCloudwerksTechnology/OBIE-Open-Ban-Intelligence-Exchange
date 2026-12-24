package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"

	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/statedir"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/version"
)

// ErrUnknownAddresses means that the addresses the node must not block
// cannot all be told before the network is up, so no block was restored.
var ErrUnknownAddresses = errors.New("not every protected address is known yet")

// ErrStopped means that the operator stopped blocking, or that a trial ended
// with the restart (ADR 0040), so there is nothing to restore.
var ErrStopped = errors.New("blocking is stopped")

// ErrNotOwner means that the store belongs to another user, whom the files
// it writes when it opens would lock out.
var ErrNotOwner = errors.New("the store belongs to another user")

// saveLearned keeps what building allow found out about the host and the
// bootstrap peers for RestoreFirewall at the next boot.
func saveLearned(stateDir string, allow *sovereignty.Allowlist, log *slog.Logger) {
	if err := sovereignty.SaveLearned(stateDir, allow.Learned()); err != nil {
		log.Warn("cannot record the protected addresses; blocks may not be restored at the next boot until the node has started",
			"error", err)
	}
}

// RestoreFirewall applies the blocks the stopped node has stored, once,
// and returns how many entries the firewall then holds. It decides like the
// node does, with the operator's overrides and allow-list, but asks no
// network: for the addresses of this host and of peers and hosts given by name it
// uses what the node recorded, and restores nothing if one is missing
// (ADR 0042). It is meant to run before the network starts. Without a
// stored block to restore, in observe mode and with a backend that does
// not outlive the process it does nothing.
func RestoreFirewall(ctx context.Context, cfg *config.Config, logs *logging.Factory, testing Testing) (applied int, err error) {
	if cfg.Node.Mode != config.ModeEnforce || cfg.Enforce.Backend != config.BackendNFTables {
		return 0, nil
	}
	dir := filepath.Join(cfg.Node.StateDir, store.DirName)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return 0, nil // the node never ran
	}
	if err := checkOwner(dir, os.Geteuid()); err != nil {
		return 0, err
	}
	backend, err := newEnforcer(cfg.Enforce, testing.NFTablesNetNS, logs.Logger(enforceComponent))
	if err != nil {
		return 0, err
	}
	return restore(ctx, cfg, logs, testing, backend)
}

// checkOwner returns ErrNotOwner unless the user uid owns dir: root could
// open the node's store, too, but the node not the files root adds to it.
func checkOwner(dir string, uid int) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int64(st.Uid) != int64(uid) {
		return fmt.Errorf("%w: %s belongs to user ID %d, and this runs as %d", ErrNotOwner, dir, st.Uid, uid)
	}
	return nil
}

func restore(ctx context.Context, cfg *config.Config, logs *logging.Factory, testing Testing, backend enforce.Enforcer) (applied int, err error) {
	if err := statedir.Check(cfg.Node.StateDir, version.Version); err != nil {
		return 0, fmt.Errorf("state directory: %w", err)
	}
	// The switch above node.mode, as the node will find it when it starts;
	// it changes nothing before its Start.
	mode := blocking.New(blocking.Options{Dir: cfg.Node.StateDir, Configured: cfg.Node.Mode}, logs.Logger(blockingComponent)).Mode()
	if mode != config.ModeEnforce {
		return 0, ErrStopped
	}
	id, err := identity.Load(cfg.Node.StateDir)
	if err != nil {
		return 0, fmt.Errorf("node identity: %w", err)
	}
	allow, err := knownAllowlist(ctx, cfg, testing)
	if err != nil {
		return 0, err
	}
	db := nodeStore(cfg, id.PeerID(), logs)
	if err := db.Start(ctx); err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}
	defer func() {
		if stopErr := db.Stop(context.WithoutCancel(ctx)); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("store: %w", stopErr))
		}
	}()
	engine := decision.New(db, decision.NewPolicy(id.PeerID(), cfg.Trust, cfg.Decision), logs.Logger(decision.Name),
		decision.Options{Allowlist: allow, MaxAge: cfg.Node.Retention.Std()})
	gate := enforce.NewGate(mode, func() {}, logs.Logger(enforceComponent))
	engine.Subscribe(gate.Handle)
	if err := engine.Start(ctx); err != nil {
		return 0, fmt.Errorf("decision engine: %w", err)
	}
	defer func() { err = errors.Join(err, engine.Stop(context.WithoutCancel(ctx))) }()
	// The table made here is the one the node finds and goes on counting
	// with, so the counts begin anew here and not there (ADR 0044). The
	// blocks matter more than the counts.
	var tallySink enforce.Tally
	if t := newTally(backend, db, cfg, logs); t != nil {
		log := logs.Logger(enforceComponent)
		if err := t.Start(ctx); err != nil {
			log.Warn("the counts of blocks are not kept for this step", "error", err)
		} else {
			tallySink = t
			defer func() {
				if err := t.Stop(context.WithoutCancel(ctx)); err != nil {
					log.Warn("the counts of blocks were not saved", "error", err)
				}
			}()
		}
	}
	reconciler := enforce.NewReconciler(gate, backend, enforce.Options{
		Backend:    string(cfg.Enforce.Backend),
		MaxEntries: cfg.Enforce.MaxEntries,
		Interval:   cfg.Enforce.ReconcileInterval.Std(),
		Allowlist:  engine.Allowlist,
		Tally:      tallySink,
	}, logs.Logger(enforceComponent))
	ctx, cancel := context.WithTimeout(ctx, enforce.PassTimeout)
	defer cancel()
	if err := reconciler.Reconcile(ctx); err != nil {
		return 0, err
	}
	return reconciler.Status().Applied, nil
}

// knownAllowlist builds the allow-list from the configuration and what the
// node recorded, without the network.
func knownAllowlist(ctx context.Context, cfg *config.Config, testing Testing) (*sovereignty.Allowlist, error) {
	learned, err := sovereignty.LoadLearned(cfg.Node.StateDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnknownAddresses, err)
	}
	env := learned.Env()
	env.Named = sovereignty.NewNamed(cfg.Node.StateDir, slog.New(slog.DiscardHandler))
	env.OmitDocumentationRanges = testing.AllowDocumentationRanges
	allow, err := sovereignty.Build(ctx, cfg, env, slog.New(slog.DiscardHandler))
	if err != nil {
		return nil, fmt.Errorf("allow-list: %w", err)
	}
	var unknown []error
	for _, w := range allow.Warnings() {
		what := "the bootstrap peer " + w.Subject
		switch w.Source {
		case sovereignty.SourceSelf:
			what = "this server's interface addresses"
		case sovereignty.SourceHost:
			what = "the allow-listed host " + w.Subject
		case sovereignty.SourceSet:
			what = "the provider set " + w.Subject
		}
		unknown = append(unknown, fmt.Errorf("%w: %s: %w", ErrUnknownAddresses, what, w.Err))
	}
	if len(unknown) > 0 {
		return nil, unknown[0] // one is enough to say what to do
	}
	return allow, nil
}

// nodeStore returns the node's store as cfg configures it, for the node with
// peer ID self.
func nodeStore(cfg *config.Config, self string, logs *logging.Factory) *store.DB {
	return store.New(filepath.Join(cfg.Node.StateDir, store.DirName), logs.Logger(store.Name), store.Options{
		MaxIndicators:  cfg.Store.MaxIndicators,
		EndedRetention: cfg.Store.EndedRetention.Std(),
		MaxAge:         cfg.Node.Retention.Std(),
		Self:           self,
		Trusted:        cfg.Trust.Trusted(),
		Agreement:      decision.NewPolicy(self, cfg.Trust, cfg.Decision).Agree,
	})
}
