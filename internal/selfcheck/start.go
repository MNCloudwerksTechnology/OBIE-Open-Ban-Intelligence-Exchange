package selfcheck

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"syscall"

	ma "github.com/multiformats/go-multiaddr"

	"github.com/MNCloudwerksTechnology/obie/internal/statedir"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// startFailures are what keeps a node that does not run from starting, as
// far as it can be told from outside: the causes the error of a failed start
// sends the operator here for.
func (r *run) startFailures() []finding {
	if r.cfg == nil {
		return nil
	}
	var out []finding
	if err := statedir.Check(r.cfg.Node.StateDir, r.env.Version); errors.Is(err, statedir.ErrNewerFormat) {
		what, next, _ := strings.Cut(err.Error(), "; ")
		out = append(out, problem(cannotStart+what, next))
	}
	var space *store.SpaceError
	if err := store.CheckDir(r.storeDir()); errors.As(err, &space) {
		what, next, _ := strings.Cut(space.Error(), "; ")
		out = append(out, problem(cannotStart+what, next+"; the node then starts by itself, or start it: sudo systemctl start obied"))
	}
	out = append(out, r.portFindings()...)
	if f, wrong := r.socketGroupFinding(); wrong {
		f.text = cannotStart + f.text
		out = append(out, f)
	}
	return out
}

// cannotStart begins every finding of startFailures.
const cannotStart = "the node is not running and cannot start: "

// portFindings name the addresses the node must listen on and another
// process has taken. The node runs as long as it can listen on one address
// of mesh.listen and one of external.listen, so those count only if none is left.
func (r *run) portFindings() []finding {
	var out []finding
	taken := func(network, address, key string) finding {
		_, port, _ := net.SplitHostPort(address)
		flags := "-ltnp"
		if strings.HasPrefix(network, "udp") {
			flags = "-lunp"
		}
		return problem(fmt.Sprintf("%sanother process uses %s port %s (%s: %s)", cannotStart, strings.ToUpper(network[:3]), port, key, address),
			fmt.Sprintf("see which one: sudo ss %s 'sport = :%s'; stop it, or change %s in %s, then start the node: sudo systemctl start obied",
				flags, port, key, r.env.ConfigPath))
	}
	if address := r.cfg.Metrics.Listen; address != "" {
		if err := r.env.Listen("tcp", address); errors.Is(err, syscall.EADDRINUSE) {
			out = append(out, taken("tcp", address, "metrics.listen"))
		}
	}
	allTaken := func(key string, addrs []string) []finding {
		var found []finding
		for _, addr := range addrs {
			network, address, ok := listenAddress(addr)
			if !ok {
				return nil
			}
			switch err := r.env.Listen(network, address); {
			case err == nil:
				return nil
			case errors.Is(err, syscall.EADDRINUSE):
				found = append(found, taken(network, address, key))
			}
		}
		return found
	}
	out = append(out, allTaken("mesh.listen", r.cfg.Mesh.Listen)...)
	return append(out, allTaken("external.listen", r.cfg.External.Listen)...)
}

// listenAddress returns the network and address a multiaddr of mesh.listen
// names; ok is false for one without a fixed port.
func listenAddress(addr string) (network, address string, ok bool) {
	m, err := ma.NewMultiaddr(addr)
	if err != nil {
		return "", "", false
	}
	var host, version, port string
	for _, c := range m {
		switch c.Code() {
		case ma.P_IP4:
			host, version = c.Value(), "4"
		case ma.P_IP6:
			host, version = c.Value(), "6"
		case ma.P_TCP:
			network, port = "tcp"+version, c.Value()
		case ma.P_UDP:
			network, port = "udp"+version, c.Value()
		}
	}
	return network, net.JoinHostPort(host, port), host != "" && port != "" && port != "0"
}

// socketGroupFinding says whether the service can give the admin socket to
// admin.socket_group. The socket gets the group the service runs in; the
// shipped unit allows no other, because its system call filter leaves out
// chown. The unit decides, or without systemd the groups of the service user.
func (r *run) socketGroupFinding() (f finding, wrong bool) {
	group := r.cfg.Admin.SocketGroup
	g, err := r.env.LookupGroup(group)
	if err != nil || r.env.ServiceUser == "root" {
		return f, false // the node keeps the group it runs in; root may give any
	}
	runsIn := ""
	unit := r.unitProperties("LoadState", "Group", "SupplementaryGroups", "SystemCallFilter")
	named := func(groups string) bool {
		return slices.ContainsFunc(strings.Fields(groups), func(s string) bool { return s == group || s == g.Gid })
	}
	if unit["LoadState"] == "loaded" {
		filter := unit["SystemCallFilter"]
		mayChown := filter == "" || strings.HasPrefix(filter, "~") != slices.Contains(strings.Fields(strings.TrimPrefix(filter, "~")), "chown")
		runsIn = unit["Group"]
		if named(runsIn) || mayChown && named(unit["SupplementaryGroups"]) {
			return f, false
		}
		if runsIn != "" && !mayChown {
			return r.wrongSocketGroup(group, runsIn), true
		}
	}
	u, err := r.env.LookupUser(r.env.ServiceUser)
	if err != nil || runsIn == "" && u.Gid == g.Gid {
		return f, false
	}
	if member, err := r.env.InGroup(r.env.ServiceUser, g.Gid); err != nil || member {
		return f, false
	}
	return r.wrongSocketGroup(group, runsIn), true
}

// wrongSocketGroup is the finding of a service that runs in the group runsIn,
// or an unknown one, and cannot give the admin socket to group.
func (r *run) wrongSocketGroup(group, runsIn string) finding {
	text := fmt.Sprintf("the service may not give the admin socket to the group %s (admin.socket_group)", group)
	to, join := "the group it runs in", "<group>"
	if runsIn != "" {
		text += ", because it runs in the group " + runsIn
		to, join = runsIn, runsIn
	}
	return problem(text, fmt.Sprintf("set admin.socket_group to %s in %s, then start the node: sudo systemctl start obied; "+
		"to let somebody use obiectl without sudo, add them to that group: sudo usermod -aG %s <user>", to, r.env.ConfigPath, join))
}

// unitProperties returns what systemd says about the unit obied.service;
// nothing without systemd.
func (r *run) unitProperties(names ...string) map[string]string {
	out, err := r.command("systemctl", "show", "obied.service", "--property="+strings.Join(names, ","))
	if err != nil {
		return nil
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	return props
}
