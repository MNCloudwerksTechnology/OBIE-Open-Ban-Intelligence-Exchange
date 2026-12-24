package selfcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/memory"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/statedir"
)

// checkConfig: the configuration file exists, can be read and is valid,
// with its allow-list files.
func (r *run) checkConfig() Check {
	const id, name = "config", "Configuration"
	path := r.env.ConfigPath
	recheck := fmt.Sprintf("fix it, then check the file: sudo obied --config %s --check-config", path)
	var cfgErr *config.Error
	var rosterErr *config.RosterError
	switch err := r.cfgErr; {
	case errors.As(err, &rosterErr) && r.cfgDenied():
		return newCheck(id, name, warn(fmt.Sprintf("the roster files of %s cannot be read as user %s: %v", path, r.me(), err), r.asRoot()))
	case errors.As(err, &rosterErr):
		return newCheck(id, name, problem(fmt.Sprintf("%s: %v", path, err), recheck))
	case err == nil:
		findings := []finding{ok(fmt.Sprintf("%s is valid; the node runs in %s mode", path, r.cfg.Node.Mode))}
		return newCheck(id, name, append(append(findings, r.memoryFindings()...), r.namedFindings()...)...)
	case errors.Is(err, fs.ErrNotExist) && r.cfg == nil:
		return newCheck(id, name, problem(fmt.Sprintf("there is no configuration file at %s", path),
			"create one: sudo obied setup"))
	case r.cfgDenied() && r.cfg == nil:
		// install.sh makes the file root:obie 0640: closed to others by design.
		return newCheck(id, name, warn(fmt.Sprintf("cannot read %s as user %s", path, r.me()), r.asRoot()))
	case r.cfgDenied():
		return newCheck(id, name, warn(fmt.Sprintf("%s is valid, but its allow-list files cannot be read as user %s: %v",
			path, r.me(), err), r.asRoot()))
	case errors.As(err, &cfgErr):
		c := newCheck(id, name, problem(fmt.Sprintf("%s is invalid: %s", path, plural(len(cfgErr.Problems), "problem")),
			fmt.Sprintf("fix the keys named here, then check the file: sudo obied --config %s --check-config", path)))
		for _, p := range cfgErr.Problems {
			c.Details = append(c.Details, p.String())
		}
		return c
	default:
		return newCheck(id, name, problem(fmt.Sprintf("%s: %v", path, err), recheck))
	}
}

// memoryFindings warn if the node may need more memory than this server can
// spare, or than its own limit.
func (r *run) memoryFindings() []finding {
	if r.env.Memory == nil {
		return nil
	}
	total, err := r.env.Memory()
	limits := memory.Of(r.cfg)
	if err != nil || limits.Fits(total) {
		return nil
	}
	text := fmt.Sprintf("the limits do not fit this server: with store.max_indicators %d the node can use up to %s of its %s of memory",
		limits.MaxIndicators, limits.Peak(), total)
	if limits.MemoryLimit != 0 && limits.Peak() > limits.MemoryLimit {
		text = fmt.Sprintf("node.memory_limit %s is too little for store.max_indicators %d, which needs up to %s",
			limits.MemoryLimit, limits.MaxIndicators, limits.Peak())
	}
	next := fmt.Sprintf("in %s set %s, then restart: sudo systemctl restart obied (documentation/operations/setup.md#memory-on-a-small-server)",
		r.env.ConfigPath, memory.Propose(total))
	if total < memory.Least*100/memory.MaxPercent {
		return []finding{warn(text, next+"; more memory would be better: a node needs at least "+memory.Least.String())}
	}
	return []finding{warn(text, next)}
}

// namedFindings warn about host names of the allow-list that do not resolve
// and provider sets that are stale or cannot be used.
func (r *run) namedFindings() []finding {
	allow := sovereignty.CheckNamed(r.ctx, r.cfg.Allowlist, r.env.Allowlist)
	var out []finding
	for _, h := range allow.Hosts() {
		if h.Err != nil {
			out = append(out, warn(fmt.Sprintf("allowlist.hosts: %s (%s) does not resolve: %v", h.Name, h.Host, h.Err),
				"check the name: getent hosts "+h.Host+"; the node keeps protecting the last known addresses, if any"))
		}
	}
	for _, s := range allow.Sets() {
		switch {
		case errors.Is(s.Err, fs.ErrPermission) && r.env.Euid() != 0:
			out = append(out, warn(fmt.Sprintf("allowlist.sets: cannot read %s as user %s", s.Path, r.me()), r.asRoot()))
		case s.Err != nil:
			out = append(out, warn(fmt.Sprintf("allowlist.sets: %s cannot be used: %s", s.Path, strings.Join(strings.Fields(s.Err.Error()), " ")),
				"put a complete file in its place; the node keeps protecting the networks it last read from it, if any"))
		case s.Stale(r.env.Now()):
			out = append(out, warn(fmt.Sprintf("allowlist.sets: %s (%s) was updated %s, longer ago than its max_age of %s, or its date is wrong",
				s.Path, s.Name, s.UpdatedAt.Format(time.DateOnly), config.Duration(s.MaxAge)),
				"compare it with its source, "+s.Source+", and write today's date as updated"))
		}
	}
	return out
}

// plural returns "1 problem" or "n problems".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// started reports whether the node has run on its state directory: obied
// stamps the directory's FORMAT file at its first start. known is false
// when the directory cannot be looked into.
func (r *run) started() (started, known bool) {
	_, err := os.Stat(statedir.Path(r.cfg.Node.StateDir))
	switch {
	case err == nil:
		return true, true
	case errors.Is(err, fs.ErrNotExist):
		return false, true
	default:
		return false, false
	}
}

// serviceUID returns the user ID of the service user.
func (r *run) serviceUID() (int, error) {
	u, err := r.env.LookupUser(r.env.ServiceUser)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}

// checkIdentity: the node key exists, belongs to the service user and
// nobody else can read it.
func (r *run) checkIdentity() Check {
	const id, name = "identity", "Identity"
	if r.cfg == nil {
		return r.notChecked(id, name)
	}
	svc := r.env.ServiceUser
	uid, err := r.serviceUID()
	if err != nil {
		return newCheck(id, name, problem(fmt.Sprintf("the service user %s does not exist", svc),
			"run install.sh from the release, which creates it, or name the user obied runs as: obied self-check --service-user <user>"))
	}
	stateDir := r.cfg.Node.StateDir
	path := identity.Path(stateDir)
	key, err := identity.Verify(stateDir, uid)
	switch {
	case err == nil:
		r.keyPeerID = key.PeerID()
		return newCheck(id, name, ok(fmt.Sprintf("%s exists and only %s can read it; the node's peer ID is %s", path, svc, key.PeerID())))
	case errors.Is(err, fs.ErrPermission):
		return newCheck(id, name, warn(fmt.Sprintf("cannot look into %s as user %s", stateDir, r.me()), r.asRoot()))
	case errors.Is(err, fs.ErrNotExist):
		started, known := r.started()
		if known && !started {
			return newCheck(id, name, warn(fmt.Sprintf("there is no identity yet: obied creates %s at its first start", path),
				"start the node: sudo systemctl enable --now obied"))
		}
		return newCheck(id, name, problem(
			fmt.Sprintf("%s is missing: the next start creates a new identity, which the node's peers do not know", path),
			fmt.Sprintf("restore node.key from your backup to %s (owned by %s, mode 0600), or tell your peers the new peer ID after the start", stateDir, svc)))
	case errors.Is(err, identity.ErrCorrupt):
		return newCheck(id, name, problem(err.Error(),
			fmt.Sprintf("restore node.key from your backup, or create a new identity (a new peer ID): sudo -u %s obied keygen --force", svc)))
	default:
		return newCheck(id, name, problem(err.Error(), fmt.Sprintf(
			"give the key to %s and nobody else: sudo chown %s %s; sudo chmod 600 %s; sudo chmod 700 %s",
			svc, svc, path, path, stateDir)))
	}
}

// checkAdmin: the admin socket's group exists, and the socket, once the
// node created it, is open to root, the service user and that group only.
func (r *run) checkAdmin() Check {
	const id, name = "admin", "Admin access"
	if r.cfg == nil {
		return r.notChecked(id, name)
	}
	socket, group := r.cfg.Admin.Socket, r.cfg.Admin.SocketGroup
	g, err := r.env.LookupGroup(group)
	if err != nil {
		return newCheck(id, name, problem(
			fmt.Sprintf("the group %s (admin.socket_group) does not exist, so only root and %s can use obiectl", group, r.env.ServiceUser),
			fmt.Sprintf("create it: sudo groupadd --system %s (install.sh does), or set admin.socket_group to the group obied runs in", group)))
	}
	socketFinding := r.socketFinding(socket, g.Gid, group)
	if errors.Is(r.statusErr, admin.ErrDaemonNotRunning) && socketFinding.status == OK {
		if f, wrong := r.socketGroupFinding(); wrong {
			socketFinding = f
		}
	}
	findings := []finding{socketFinding, r.operatorFinding(g.Gid, group)}
	if readers := r.cfg.Admin.ReadOnlyGroup; readers != "" {
		findings = append(findings, r.readersFinding(readers))
	}
	return newCheck(id, name, findings...)
}

// readersFinding checks that the group admin.read_only_group exists.
func (r *run) readersFinding(group string) finding {
	if _, err := r.env.LookupGroup(group); err != nil {
		return warn(fmt.Sprintf("the group %s (admin.read_only_group) does not exist, so nobody has read-only access", group),
			fmt.Sprintf("create it: sudo groupadd --system %s, or set admin.read_only_group to an existing one; then restart the node: "+
				"sudo systemctl restart obied", group))
	}
	return ok(fmt.Sprintf("members of the group %s may use obiectl to look, but change nothing", group))
}

// socketFinding checks the admin socket's type, mode and group.
func (r *run) socketFinding(socket, gid, group string) finding {
	info, err := os.Lstat(socket)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ok(fmt.Sprintf("the admin socket %s appears when the node runs; only %s may use it", socket, r.audience(group)))
	case errors.Is(err, fs.ErrPermission):
		return warn(fmt.Sprintf("cannot look at the admin socket %s as user %s", socket, r.me()), r.asRoot())
	case err != nil:
		return warn(fmt.Sprintf("cannot look at the admin socket %s: %v", socket, err), r.asRoot())
	case info.Mode().Type() != fs.ModeSocket:
		return problem(fmt.Sprintf("%s is not a socket, so obied cannot start its admin interface", socket),
			fmt.Sprintf("remove it: obied creates the socket at its start; check admin.socket in %s", r.env.ConfigPath))
	}
	perm := info.Mode().Perm()
	if perm&0o007 != 0 {
		return problem(fmt.Sprintf("the admin socket %s has mode %04o: every user of this server can control the node", socket, perm),
			"restart the node, which makes it 0660: sudo systemctl restart obied")
	}
	if st, isStat := info.Sys().(*syscall.Stat_t); isStat && strconv.FormatUint(uint64(st.Gid), 10) != gid {
		return problem(fmt.Sprintf("the admin socket %s does not belong to the group %s, so its members cannot use obiectl", socket, group),
			"make admin.socket_group the group obied runs in (the unit's Group=), then restart: sudo systemctl restart obied")
	}
	return ok(fmt.Sprintf("the admin socket %s is open to %s only (mode %04o)", socket, r.audience(group), perm))
}

// audience says who may use the admin socket: the members of group and, to
// look, those of admin.read_only_group.
func (r *run) audience(group string) string {
	if readers := r.cfg.Admin.ReadOnlyGroup; readers != "" {
		return fmt.Sprintf("root, %s, the group %s and, to look but not change, the group %s", r.env.ServiceUser, group, readers)
	}
	return fmt.Sprintf("root, %s and the group %s", r.env.ServiceUser, group)
}

// operatorFinding says whether the operator may use obiectl without sudo.
func (r *run) operatorFinding(gid, group string) finding {
	op := r.env.Operator()
	if op == "root" {
		return ok("you work as root and may use obiectl")
	}
	member, err := r.env.InGroup(op, gid)
	switch {
	case err != nil:
		return ok(fmt.Sprintf("members of the group %s may use obiectl; whether %s is one could not be determined: %v", group, op, err))
	case member:
		return ok(fmt.Sprintf("%s is in the group %s and may use obiectl without sudo", op, group))
	}
	return ok(fmt.Sprintf("%s is not in the group %s: use %s, or join the group with sudo usermod -aG %s %s and log in again",
		op, group, r.obiectl(), group, op))
}
