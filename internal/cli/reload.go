package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// socketRecord is the file in the unit's runtime directory in which the node
// leaves the admin socket it serves, for the obiectl reload of ExecReload:
// the unit does not know admin.socket (ADR 0045).
const socketRecord = "admin-socket"

// recordSocket writes the record of a node that starts with cfg.
func recordSocket(cfg *config.Config, log *slog.Logger) {
	path := runtimePath(socketRecord)
	if path == "" {
		return
	}
	if err := os.WriteFile(path, []byte(cfg.Admin.Socket+"\n"), 0o600); err != nil {
		_ = os.Remove(path)
		log.Warn("cannot record admin.socket; systemctl reload only finds the node on the default socket", "error", err)
	}
}

// recordedSocket returns the admin socket of the node of this unit; empty
// without a record, or outside the unit.
func recordedSocket() string {
	path := runtimePath(socketRecord)
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- in the runtime directory systemd names.
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// runtimePath returns the path of name in the unit's runtime directory;
// empty when the process does not run in a systemd unit with a
// RuntimeDirectory=.
func runtimePath(name string) string {
	dir, _, _ := strings.Cut(os.Getenv("RUNTIME_DIRECTORY"), ":")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// runReload reloads the node's configuration and reports the outcome.
func runReload(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int {
	const program = "obiectl reload"
	fs := newFlagSet(program)
	asJSON := fs.Bool("json", false, "print the outcome as JSON, for scripts, also if the node rejects the configuration")
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}
	if socket := recordedSocket(); socket != "" && client.Socket() == config.Default().Admin.Socket {
		client = admin.NewClient(socket)
	}
	resp, err := client.Reload(ctx)
	if err != nil {
		var apiErr *admin.APIError
		var rejected *admin.RejectedReload
		switch {
		case errors.As(err, &rejected):
			if *asJSON {
				if err := writeJSON(stdout, rejected); err != nil {
					_, _ = fmt.Fprintf(stderr, "obiectl: writing the outcome: %v\n", err)
					return ExitIOError
				}
			}
			reloadRejectedProblem(rejected.Message).write(stderr, program)
		case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound:
			reloadUnknownProblem().write(stderr, program)
		default:
			reportClientError(ctx, stderr, program, client, err)
		}
		return ExitFailure
	}
	if *asJSON {
		err = writeJSON(stdout, resp)
	} else {
		err = writeReload(stdout, resp)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "obiectl: writing the outcome: %v\n", err)
		return ExitIOError
	}
	if resp.FirewallError != "" {
		reloadIncompleteProblem(ctlCommandLine(client.Socket()), resp.FirewallError).write(stderr, program)
		return ExitFailure
	}
	return ExitOK
}

// writeReload prints what a reload changed.
func writeReload(w io.Writer, resp *admin.ReloadResponse) error {
	text := "The node runs with the configuration as it is in the file now.\n"
	switch {
	case len(resp.Applied) > 0:
		text = "The new configuration applies. Changed: " + strings.Join(resp.Applied, ", ") + "\n"
	case len(resp.RestartRequired) > 0:
		text = "No setting changed that a reload applies.\n"
	}
	if len(resp.RestartRequired) > 0 {
		text += "Not applied before a restart (sudo systemctl restart obied): " + strings.Join(resp.RestartRequired, ", ") + "\n"
	}
	_, err := io.WriteString(w, text)
	return err
}

// reloadRejectedProblem explains that the node refused the configuration;
// msg lists the problems, one per line.
func reloadRejectedProblem(msg string) problem {
	var details []string
	for _, line := range strings.Split(msg, "\n") {
		if line = strings.TrimSpace(line); line != "" && line != "invalid configuration:" {
			details = append(details, line)
		}
	}
	return problem{id: "reload-rejected", what: "the node rejected the configuration and keeps the one it runs with", details: details,
		next: []string{"fix what is listed, check it with sudo obied --check-config, then reload again: sudo systemctl reload obied"}}
}

// reloadUnknownProblem explains that the running node has no reload call.
func reloadUnknownProblem() problem {
	return problem{id: "reload-unknown", what: "nothing was reloaded: the running node is older than obiectl and has no reload with an answer",
		why: "OBIE was updated, but the node was not restarted since",
		next: []string{"start the installed version, which reads the configuration as well: sudo systemctl restart obied",
			"or let the old one reload without an answer: sudo systemctl kill --signal=HUP obied"}}
}

// reloadIncompleteProblem explains that the configuration applies, but the
// firewall does not match it.
func reloadIncompleteProblem(ctl, reason string) problem {
	return problem{id: "reload-incomplete", what: "the firewall does not match the new configuration yet: " + reason,
		why: "the node applied the configuration and keeps trying, but its access to the firewall fails",
		next: []string{"see what is wrong with the firewall access: sudo obied self-check",
			"then see what the node blocks: " + ctl + " enforced"}}
}
