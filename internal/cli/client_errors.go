package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// invocation is how obiectl was run, for next steps that repeat it: the
// command with its arguments, as given after the global flags, --timeout,
// and whether the command read its input from standard input.
type invocation struct {
	args    []string
	timeout time.Duration
	stdin   bool
}

// invocationKey is the context key of the invocation.
type invocationKey struct{}

// withInvocation returns ctx carrying inv.
func withInvocation(ctx context.Context, inv invocation) context.Context {
	return context.WithValue(ctx, invocationKey{}, inv)
}

// readingStdin returns ctx whose invocation, of program, read its input from
// standard input, which a repeat of it needs again.
func readingStdin(ctx context.Context, program string) context.Context {
	inv := invocationOf(ctx, program)
	inv.stdin = true
	return withInvocation(ctx, inv)
}

// invocationOf returns the invocation ctx carries, or else one of the
// command of program with the default --timeout.
func invocationOf(ctx context.Context, program string) invocation {
	if inv, ok := ctx.Value(invocationKey{}).(invocation); ok && len(inv.args) > 0 {
		return inv
	}
	return invocation{args: []string{commandOf(program)}, timeout: requestTimeout}
}

// retry is the command that runs inv again against the node with more
// time, at least 30s and twice what it had: ctl, the longer --timeout and
// the command with its arguments as shell words. Log lines read from
// standard input must be piped in again.
func (inv invocation) retry(ctl string) string {
	words := make([]string, len(inv.args))
	for i, arg := range inv.args {
		words[i] = config.QuotePath(arg)
	}
	longer := max(30*time.Second, 2*inv.timeout)
	command := ctl + " --timeout " + durationFlag(longer) + " " + strings.Join(words, " ")
	if inv.stdin {
		command = "<the command that printed the log lines> | " + command
	}
	return command
}

// durationFlag writes d as a value of a duration flag, without zero
// minutes and seconds: 30s, 2m, 1m30s, 1h.
func durationFlag(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// reportClientError explains on stderr why program could not do what it
// was asked through client within ctx.
func reportClientError(ctx context.Context, stderr io.Writer, program string, client *admin.Client, err error) {
	clientProblem(program, client.Socket(), invocationOf(ctx, program), err).write(stderr, program)
}

// clientProblem explains a failed call of program to the node's admin
// socket: what went wrong, why and what to do next. inv is how obiectl was
// run, for a next step that repeats it.
func clientProblem(program, socket string, inv invocation, err error) problem {
	ctl := ctlCommandLine(socket)
	var apiErr *admin.APIError
	switch {
	case errors.Is(err, admin.ErrDaemonNotRunning):
		return notRunningProblem(program, socket)
	case errors.Is(err, fs.ErrPermission):
		return permissionProblem(socket)
	case errors.Is(err, context.DeadlineExceeded):
		return problem{id: "node-timeout", what: "obied did not answer in time (--timeout)",
			why: "the node is busy, still starting, or stuck",
			next: []string{"try again with more time: " + inv.retry(ctl),
				"see whether the node is ready and what it logs: " + ctl + " --timeout 30s status; sudo journalctl -u obied -n 50"}}
	case errors.Is(err, admin.ErrNoOverride):
		return problem{id: "no-override", what: err.Error(), next: []string{"see which overrides there are: " + ctl + " overrides"}}
	case errors.As(err, &apiErr):
		return apiProblem(program, socket, apiErr)
	}
	return problem{id: "node-unreachable", what: fmt.Sprintf("cannot talk to obied: %v", err),
		next: []string{"check the node and its admin socket: sudo obied self-check"}}
}

// ctlCommandLine is how a next step runs obiectl against socket: with
// --socket unless it is the default.
func ctlCommandLine(socket string) string {
	if socket == config.Default().Admin.Socket {
		return "sudo obiectl"
	}
	return "sudo obiectl --socket " + config.QuotePath(socket)
}

// notRunningProblem explains that nothing answers on socket.
func notRunningProblem(program, socket string) problem {
	p := problem{id: "node-not-running",
		what: "obied is not running: nothing answers on the admin socket " + socket,
		why:  "the node has stopped, or is just starting or stopping",
		next: []string{"start it: sudo systemctl start obied",
			"if it does not stay up, see why: sudo journalctl -u obied -n 20, or sudo obied self-check",
			"if it listens on another socket (admin.socket), name that: obiectl --socket <path> " + commandOf(program)}}
	if _, err := os.Stat(socket); errors.Is(err, fs.ErrNotExist) {
		p.what = "obied is not running: there is no admin socket " + socket
		p.why = "the node was not started, has stopped, or uses another socket"
	}
	return p
}

// permissionProblem explains that this user may not use socket.
func permissionProblem(socket string) problem {
	me, group := currentUserName(), socketGroup(socket)
	join := "or join the group that owns " + socket + " and log in again"
	if group != "" {
		join = fmt.Sprintf("or join the group: sudo usermod -aG %s %s, then log out and in again", group, me)
	} else {
		group = "that owns the socket"
	}
	return problem{id: "admin-permission-denied",
		what: fmt.Sprintf("permission denied: user %s may not use the admin socket %s", me, socket),
		why:  "only root and members of the group " + group + " may control the node",
		next: []string{"run the command as root, with sudo in front of it", join}}
}

// readOnlyProblem explains that this user may read, but not run program.
func readOnlyProblem(program string) problem {
	return problem{id: "admin-read-only",
		what: fmt.Sprintf("permission denied: user %s has read-only access to the node, and %s needs more", currentUserName(), program),
		why:  "members of admin.read_only_group may look at everything but change nothing, and not see the token of the web console",
		next: []string{"run the command as root, with sudo in front of it"}}
}

// apiProblem explains a refusal of the admin API.
func apiProblem(program, socket string, e *admin.APIError) problem {
	msg, ctl := e.Message, ctlCommandLine(socket)
	switch e.StatusCode {
	case http.StatusForbidden:
		if strings.HasPrefix(msg, admin.ReadOnlyRefusal) {
			return readOnlyProblem(program)
		}
		return permissionProblem(socket)
	case http.StatusUnprocessableEntity:
		return protectedProblem(ctl, strings.TrimPrefix(msg, "refused: "))
	case http.StatusNotFound:
		p := problem{id: "not-found", what: strings.TrimPrefix(msg, "not found: ")}
		if commandOf(program) == "revoke" {
			p.next = []string{"see what this node has reported: " + ctl + " indicators --mine"}
		} else {
			p.next = []string{"check the address or ID; " + ctl + " decisions lists what the node knows"}
		}
		return p
	case http.StatusConflict:
		p := problem{id: "request-conflict", what: "the node refused: " + strings.TrimPrefix(msg, "not possible now: "),
			next: []string{"see what the node does now: " + ctl + " status"}}
		if strings.Contains(msg, "node.mode") {
			p.next = []string{"set node.mode: enforce in the configuration, reload it with sudo systemctl reload obied, and confirm again: " +
				ctl + " confirm-blocking"}
		}
		return p
	case http.StatusBadRequest:
		return problem{id: "request-invalid", what: "the node refused the request: " + strings.TrimPrefix(msg, "invalid request: "),
			next: []string{"check the arguments: " + program + " --help"}}
	case http.StatusServiceUnavailable:
		return problem{id: "node-unavailable", what: msg, why: "the node is still starting, or one of its parts failed",
			next: []string{"see which part is not ready and why: " + ctl + " status; sudo journalctl -u obied -n 50"}}
	case http.StatusInsufficientStorage:
		if log, ok := strings.CutPrefix(msg, admin.AuditNotErased); ok {
			what, next, _ := strings.Cut(log, "; ")
			return problem{id: "erasure-disk-full", what: admin.AuditNotErased + what,
				why: "the node writes a copy of a log without the address before it replaces the log; the address was erased " +
					"everywhere else",
				next: []string{next, "then erase it again: " + ctl + " erase <address>"}}
		}
		what, next, _ := strings.Cut(msg, "; ")
		return problem{id: "node-disk-full", what: "the node cannot store the change: " + what,
			why: "the node keeps its blocks and goes on by itself once its disk takes writes again; " +
				"obiectl allow and block work on a full disk, reports and withdrawals do not",
			next: []string{next, "see where the node keeps its data (node.state_dir) and how full that is: sudo df -h /var/lib/obie",
				"then check the node: " + ctl + " status"}}
	case http.StatusInternalServerError:
		return problem{id: "node-failed", what: msg, next: []string{"see why in the node's log: sudo journalctl -u obied -n 50"}}
	}
	return problem{id: "node-error", what: fmt.Sprintf("the node answered %s: %s", e.Status, msg),
		next: []string{"see the node's log: sudo journalctl -u obied -n 50"}}
}

// protectedProblem explains that the node refused to report an address
// because it is protected or allow-listed. msg is the node's refusal, the
// address and the rule, then after "; " why it refuses, which the problem
// says itself. ctl is how the next steps run obiectl.
func protectedProblem(ctl, msg string) problem {
	what, _, _ := strings.Cut(msg, "; ")
	p := problem{id: "address-protected", what: "nothing was reported: " + what,
		why: "OBIE never reports private, loopback, link-local and other special-purpose addresses, " +
			"nor this node's own and its bootstrap peers' addresses, nor the networks on your allow-list, so that no node " +
			"blocks them because of you",
		next: []string{"nothing needs to be done if this is right; " + ctl + " explain <address> shows the rule that protects it"}}
	if strings.Contains(msg, "allow-listed") {
		p.next = append(p.next, "if the address should not be protected, remove it from allowlist.cidrs, or from the file, host or set named above, and reload: sudo systemctl reload obied")
	}
	for _, r := range documentationRanges {
		if strings.Contains(msg, "special-purpose range "+r) {
			p.next = []string{"this address is reserved for examples, like those in the help; report the attacking address from your log instead"}
		}
	}
	return p
}

// documentationRanges are reserved for examples (RFC 5737, RFC 3849): an
// address in them was most likely copied from an example.
var documentationRanges = []string{"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "2001:db8::/32"}

// commandOf returns the command of program, e.g. "status" for "obiectl
// status".
func commandOf(program string) string {
	_, name, _ := strings.Cut(program, " ")
	return name
}

// currentUserName returns the name of the user running the program.
func currentUserName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return strconv.Itoa(os.Getuid())
}
