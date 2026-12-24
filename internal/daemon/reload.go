package daemon

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/mesh"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// peerSetter is the mesh's part in a reload.
type peerSetter interface {
	SetPeers(mesh.Peering) error
}

// peeringOf returns what cfg says about the node's peers.
func peeringOf(cfg *config.Config) mesh.Peering {
	return mesh.Peering{Bootstrap: cfg.Mesh.Bootstrap, Trust: cfg.Trust, Membership: cfg.Mesh.Membership,
		Excluded: cfg.External.PeerIDs()}
}

// reloader applies a new configuration to the running node: the peers with
// their addresses and trust weights, the decision settings, the
// allow-list, the mode and the web console, exactly the settings config.Settings marks reload. Everything
// else needs a restart.
type reloader struct {
	// running is the configuration in effect, with the keys its file set
	// and its roster files as they were read;
	// only reload replaces it, never changing the one it replaces.
	running *config.File
	self    string
	// load is Options.LoadConfig.
	load     func() (*config.File, error)
	env      sovereignty.Env
	engine   *decision.Engine
	blocking *blocking.Control
	mesh     peerSetter
	// external are the external peers; nil without them.
	external *externalGroup
	// store is told whom the operator trusts and what they must agree on; nil without store.
	store interface {
		SetTrusted(peerIDs []string, agree store.Agreement)
	}
	// audit is reopened on every reload and records reloads and mode
	// changes; nil records nothing.
	audit *audit.Log
	// console applies the console settings; nil without console.
	console func(config.Console)
	// learned keeps what building an allow-list found out; nil keeps
	// nothing.
	learned func(*sovereignty.Allowlist)
	// loads records the outcome of every reload; nil records nothing.
	loads *configLoads
	// refreshEvery replaces allowlist.refresh_interval in tests.
	refreshEvery time.Duration
	log          *slog.Logger
}

// reload reopens the audit log, then reads the configuration with
// its roster files, applies it and records it in the audit log. If the
// configuration, a roster file or an allow-list file is invalid, it logs why and changes nothing.
func (r *reloader) reload(ctx context.Context) error {
	_, err := r.apply(ctx)
	return err
}

// apply is reload, and says what it did; its error is an
// admin.ErrReloadRejected.
func (r *reloader) apply(ctx context.Context) (admin.ReloadResponse, error) {
	_ = r.audit.Reopen() // a failure is logged and keeps the open file
	r.log.Info("reloading the configuration")
	file, err := r.load()
	if err != nil {
		return admin.ReloadResponse{}, r.reject(sovereignty.AddFileProblems(err, file))
	}
	next := file.Effective()
	// The mesh keeps its listen addresses until a restart, so the
	// allow-list protects those, not the new ones.
	allowCfg := *next
	allowCfg.Mesh.Listen = r.running.Config.Mesh.Listen
	allowCfg.External.Listen = r.running.Config.External.Listen
	allow, err := sovereignty.Build(ctx, &allowCfg, r.env, r.log)
	if err != nil {
		all := sovereignty.FileProblems(next.Allowlist.Files)
		if len(all) > 1 {
			return admin.ReloadResponse{}, r.reject(&config.Error{Problems: all})
		}
		return admin.ReloadResponse{}, r.reject(allowlistError{fmt.Errorf("allow-list: %w", err), all})
	}
	// SetPeers is the only step that can fail; it comes first, and it fails
	// for both groups of peers or for none: the configuration was checked.
	// What must not reach the external peers any more is held back before
	// anybody may join the mesh.
	r.external.setPolicy(next)
	if err := r.mesh.SetPeers(peeringOf(next)); err != nil {
		r.external.setPolicy(r.running.Effective())
		return admin.ReloadResponse{}, r.reject(err)
	}
	if err := r.external.setPeers(next); err != nil {
		return admin.ReloadResponse{}, r.reject(err)
	}
	if r.store != nil {
		r.store.SetTrusted(next.Trust.Trusted(), decision.NewPolicy(r.self, next.Trust, next.Decision).Agree)
	}
	if r.learned != nil {
		r.learned(allow)
	}
	r.engine.Reload(decision.NewPolicy(r.self, next.Trust, next.Decision), allow)
	if mode := r.blocking.Configured(); mode != next.Node.Mode {
		r.blocking.SetConfigured(next.Node.Mode)
		record := audit.ModeChanged
		if r.blocking.Status().State == blocking.StateStopped {
			record = audit.ModeChangedWhileStopped
		}
		r.audit.Write(record(string(mode), string(next.Node.Mode)))
	}
	r.keepAllowlist(allow, next.Allowlist)
	// The console never fails a reload: it logs why it cannot serve.
	if r.console != nil {
		r.console(next.Console)
	}

	keys := config.ChangedOnRestart(r.running.Config, file.Config)
	if len(keys) > 0 {
		r.log.Warn("configuration changes that need a restart were not applied", "keys", keys,
			"next", "restart the node to apply them: sudo systemctl restart obied")
	}
	applied := r.running.ChangedOnReload(file)
	r.running = r.running.Reload(file)
	r.loads.reloaded(r.running, configDigest(r.running, allow), keys)
	r.audit.Write(audit.ConfigReloaded(file.Path, applied, keys))
	r.log.Info("configuration reloaded", "mode", next.Node.Mode, "allowlist_entries", len(allow.Entries()),
		"publishers", len(next.Trust.Publishers), "roster_peers", rosterPeers(file), "roster_overruled", file.Overruled(),
		"membership", next.Mesh.Membership, "console_enabled", next.Console.Enabled)
	rec := r.loads.record()
	return admin.ReloadResponse{Applied: orEmpty(applied), RestartRequired: orEmpty(keys), Digest: rec.Digest, LoadedAt: rec.LoadedAt.UTC()}, nil
}

// configDigest identifies the running configuration: file with its roster
// files, and the content of the allow-list files allow was built from. What
// allowlist.hosts and allowlist.sets hold is left out: it changes without a
// reload.
func configDigest(file *config.File, allow *sovereignty.Allowlist) string {
	var lists []string
	for _, f := range allow.Files() {
		lists = append(lists, "allow-list "+hex.EncodeToString(f.Digest[:]))
	}
	return file.Digest(lists...)
}

// orEmpty returns s, or an empty slice for nil, which JSON has as null.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// settleTimeout is how long a reload call waits for the firewall to match
// the configuration it applied.
const settleTimeout = 30 * time.Second

// errStopping refuses a reload call.
var errStopping = errors.New("the node is shutting down")

// reloadCalls hands the reload calls of the admin API to the loop that also
// serves SIGHUP, so that one reload runs at a time.
type reloadCalls struct {
	requests chan chan<- reloadOutcome
	// stopped is closed when the loop has ended.
	stopped chan struct{}
	// settle makes the firewall match the decisions and the mode.
	settle func(context.Context) error
}

// reloadOutcome is what reloader.apply returned.
type reloadOutcome struct {
	resp admin.ReloadResponse
	err  error
}

func newReloadCalls(settle func(context.Context) error) *reloadCalls {
	return &reloadCalls{requests: make(chan chan<- reloadOutcome), stopped: make(chan struct{}), settle: settle}
}

// Reload reloads the configuration and returns once it applies, also in the
// firewall. During startup it waits for the node. A reload that has begun
// goes on if ctx ends.
func (c *reloadCalls) Reload(ctx context.Context) (admin.ReloadResponse, error) {
	outcome := make(chan reloadOutcome, 1)
	select {
	case c.requests <- outcome:
	case <-c.stopped:
		return admin.ReloadResponse{}, errStopping
	case <-ctx.Done():
		return admin.ReloadResponse{}, ctx.Err()
	}
	var out reloadOutcome
	select {
	case out = <-outcome:
	case <-ctx.Done():
		return admin.ReloadResponse{}, ctx.Err()
	}
	if out.err != nil {
		return admin.ReloadResponse{}, out.err
	}
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	if err := c.settle(ctx); err != nil {
		out.resp.FirewallError = err.Error()
	}
	return out.resp, nil
}

// rosterPeers counts the peers the roster files of file list.
func rosterPeers(file *config.File) int {
	n := 0
	for _, r := range file.Rosters() {
		n += r.Peers
	}
	return n
}

func (r *reloader) reject(err error) error {
	r.log.Error("configuration reload rejected; the running configuration is kept", "error", err,
		"next", "sudo obied --check-config names every problem; fix them, then reload again: sudo systemctl reload obied")
	r.loads.rejected(err)
	return rejection{err}
}

// allowlistError is why the allow-list files cannot be loaded, with the file
// and line if known.
type allowlistError struct {
	error
	problems []config.Problem
}

func (e allowlistError) Unwrap() error { return e.error }

// rejection is an error for which a reload changed nothing.
type rejection struct{ error }

// Unwrap also returns the *admin.RejectedReload the admin API answers with.
func (r rejection) Unwrap() []error { return []error{rejectedReload(r.error), r.error} }

// rejectedReload describes the rejection of a reload with err.
func rejectedReload(err error) *admin.RejectedReload {
	out := &admin.RejectedReload{Message: err.Error(), Problems: []admin.ConfigProblem{}}
	problems := config.ProblemsOf(err)
	var allow allowlistError
	if errors.As(err, &allow) && len(allow.problems) > 0 {
		problems = allow.problems
	}
	for _, p := range problems {
		out.Problems = append(out.Problems, admin.ConfigProblem{File: p.File, Key: p.Path, Line: p.Line, Message: p.Message})
	}
	return out
}

// Metrics of the last reload; the start counts as the first.
var (
	reloadSuccess = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "config_last_reload_success",
		Help:      "1 if the node accepted the configuration at the last reload, or was not reloaded since its start; 0 if it rejected it.",
	})
	reloadTime = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "config_last_reload_timestamp_seconds",
		Help:      "When the last reload was tried, accepted or not; the start of the node before the first.",
	})
)

func init() {
	prometheus.MustRegister(reloadSuccess, reloadTime)
}

// countReload sets the metrics to a reload at at.
func countReload(at time.Time, success bool) {
	value := 0.0
	if success {
		value = 1
	}
	reloadSuccess.Set(value)
	reloadTime.Set(float64(at.UnixMilli()) / 1000)
}

// configLoads records the running configuration, when it was loaded and
// how the last reload went, for the web console, the admin API and the
// metrics; a nil *configLoads records nothing. Reloads and requests run
// concurrently.
type configLoads struct {
	now func() time.Time
	mu  sync.Mutex
	rec loadRecord
}

// loadRecord is what configLoads recorded.
type loadRecord struct {
	// File is the running configuration, with the keys its file set and
	// the file's path (ADR 0024); nil for a nil *configLoads. It never
	// changes.
	File *config.File
	// Digest identifies the running configuration (configDigest).
	Digest string
	// LoadedAt is when the running configuration was loaded: at start,
	// or by the last successful reload if Reloaded.
	LoadedAt time.Time
	Reloaded bool
	// RejectedAt and Rejected are the time and the error of the last
	// rejected reload; zero once a later reload succeeds.
	RejectedAt time.Time
	Rejected   error
	// LastRejectedAt and LastRejected are the same, but stay when a later
	// reload succeeds.
	LastRejectedAt time.Time
	LastRejected   error
	// RestartKeys name the settings in which the configuration file, as
	// of the last successful reload, differs from the running
	// configuration and which only a restart applies.
	RestartKeys []string
}

// newConfigLoads records the configuration file loaded at start, at
// loadedAt.
func newConfigLoads(file *config.File, loadedAt time.Time, now func() time.Time) *configLoads {
	countReload(loadedAt, true)
	return &configLoads{now: now, rec: loadRecord{File: file, LoadedAt: loadedAt}}
}

// reloaded records a successful reload that left running, identified by
// digest, in effect and restartKeys unapplied.
func (l *configLoads) reloaded(running *config.File, digest string, restartKeys []string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rec = loadRecord{File: running, Digest: digest, LoadedAt: now, Reloaded: true, RestartKeys: slices.Clone(restartKeys),
		LastRejectedAt: l.rec.LastRejectedAt, LastRejected: l.rec.LastRejected}
	countReload(now, true)
}

// rejected records a reload rejected with err; the running configuration
// and its restart keys stay.
func (l *configLoads) rejected(err error) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rec.RejectedAt, l.rec.Rejected = now, err
	l.rec.LastRejectedAt, l.rec.LastRejected = now, err
	countReload(now, false)
}

// status describes the record for the admin API.
func (l *configLoads) status() admin.ConfigurationStatus {
	rec := l.record()
	out := admin.ConfigurationStatus{Digest: rec.Digest, LoadedAt: rec.LoadedAt.UTC(), RestartRequired: orEmpty(rec.RestartKeys)}
	switch {
	case rec.Rejected != nil:
		out.LastReload = &admin.ReloadStatus{At: rec.RejectedAt.UTC()}
	case rec.Reloaded:
		out.LastReload = &admin.ReloadStatus{At: rec.LoadedAt.UTC(), Success: true}
	}
	if rec.LastRejected != nil {
		out.LastRejected = &admin.RejectedStatus{At: rec.LastRejectedAt.UTC(), RejectedReload: *rejectedReload(rec.LastRejected)}
	}
	return out
}

// record returns what was recorded; nothing for a nil *configLoads.
func (l *configLoads) record() loadRecord {
	if l == nil {
		return loadRecord{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec := l.rec
	rec.RestartKeys = slices.Clone(rec.RestartKeys)
	return rec
}
