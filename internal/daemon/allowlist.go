package daemon

import (
	"context"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
)

// allowRetry is how soon a host name that does not resolve, or a provider
// set that cannot be read, is tried again: at boot the name server is often
// not there yet.
const allowRetry = config.MinRefreshInterval

// refreshAfter returns how long to wait before the next refreshAllowlist;
// ok is false if the running configuration names no host and no set, and the
// name of every bootstrap peer resolves.
func (r *reloader) refreshAfter() (wait time.Duration, ok bool) {
	cfg := r.running.Config.Allowlist
	peers := r.engine.Allowlist().PeersPending()
	if len(cfg.Hosts)+len(cfg.Sets) == 0 && !peers {
		return 0, false
	}
	if r.refreshEvery > 0 {
		return r.refreshEvery, true
	}
	wait = cfg.RefreshInterval.Std()
	if peers || (r.env.Named != nil && r.env.Named.Pending(cfg)) {
		wait = min(wait, allowRetry.Std())
	}
	return wait, true
}

// refreshAllowlist resolves allowlist.hosts, and the names of bootstrap peers
// that did not resolve, and reads allowlist.sets again and applies what
// changed. It runs in the same goroutine as reload.
func (r *reloader) refreshAllowlist(ctx context.Context) {
	cfg := r.running.Config.Allowlist
	before := r.engine.Allowlist()
	allow, changed := sovereignty.Refresh(ctx, before, cfg, r.env)
	if ctx.Err() != nil {
		return // shutting down: the lookups were cut short
	}
	r.engine.SetAllowlist(allow, changed)
	if before.PeersPending() && r.learned != nil {
		r.learned(allow)
	}
	r.keepAllowlist(allow, cfg)
	if len(changed) > 0 {
		r.log.Info("allow-list refreshed", "changed_ranges", len(changed), "allowlist_entries", len(allow.Entries()))
	}
}

// keepAllowlist saves what a restart needs to know of allow, the allow-list
// in effect for cfg, and publishes the state of its hosts and sets.
func (r *reloader) keepAllowlist(allow *sovereignty.Allowlist, cfg config.Allowlist) {
	if r.env.Named != nil {
		r.env.Named.Save(cfg)
	}
	allow.PublishMetrics(time.Now())
}
