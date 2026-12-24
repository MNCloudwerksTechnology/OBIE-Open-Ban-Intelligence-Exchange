package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/daemon"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/memory"
)

// teardownFirewall removes the nftables table inet obie; tests replace it.
var teardownFirewall = func(ctx context.Context) error {
	return nft.New(nft.Options{}, slog.New(slog.DiscardHandler)).Teardown(ctx)
}

// restoreFirewall applies the stopped node's blocks; tests replace it.
var restoreFirewall = func(ctx context.Context, cfg *config.Config, logs *logging.Factory) (int, error) {
	return daemon.RestoreFirewall(ctx, cfg, logs, daemon.Testing{})
}

// teardownRecord is the file in the unit's runtime directory in which the
// node leaves whether stopping it removes the firewall table: the setting it
// runs with, whatever obie.yaml says when it stops (ADR 0015). systemd
// removes the directory after ExecStopPost, so every start writes it anew.
const teardownRecord = "teardown-on-stop"

// teardownRecordPath returns the path of the record; empty when the process
// does not run in a systemd unit with a RuntimeDirectory=.
func teardownRecordPath() string {
	dir, _, _ := strings.Cut(os.Getenv("RUNTIME_DIRECTORY"), ":")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, teardownRecord)
}

// teardownOnStop reports whether a node running cfg wants its table removed
// when it stops.
func teardownOnStop(cfg *config.Config) bool {
	return cfg.Enforce.Backend == config.BackendNFTables && cfg.Enforce.NFTables.TeardownOnStop
}

// recordTeardown writes the record of a node that starts with cfg.
func recordTeardown(cfg *config.Config, log *slog.Logger) {
	path := teardownRecordPath()
	if path == "" {
		return
	}
	if err := os.WriteFile(path, fmt.Appendln(nil, teardownOnStop(cfg)), 0o600); err != nil {
		_ = os.Remove(path) // half a record is none
		log.Warn("cannot record enforce.nftables.teardown_on_stop; the configuration file decides when the node stops",
			"error", err)
	}
}

// recordedTeardown returns what the node that ran last recorded; ok is false
// if there is no record.
func recordedTeardown() (teardown, ok bool) {
	path := teardownRecordPath()
	if path == "" {
		return false, false
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- in the runtime directory systemd names.
	if err != nil {
		return false, false
	}
	switch strings.TrimSpace(string(data)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// runTeardownFirewall removes the table inet obie with every block. With
// --on-stop, as the systemd unit's ExecStopPost, it only does so when the
// node that stopped ran with the nftables backend and
// enforce.nftables.teardown_on_stop; otherwise the blocks stay until their
// timeout. Without a record of that, the configuration file decides.
func runTeardownFirewall(args []string, stdout, stderr io.Writer) int {
	const program = "obied teardown-firewall"
	fs := newFlagSet(program)
	configPath := fs.String("config", config.DefaultPath, "path to the YAML configuration `file`, read with --on-stop if the node left no record of its setting")
	onStop := fs.Bool("on-stop", false, "only remove the table if enforce.nftables.teardown_on_stop is true (for ExecStopPost)")
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}
	if *onStop {
		teardown, recorded := recordedTeardown()
		if !recorded {
			cfg, err := config.Load(*configPath)
			if err != nil {
				configProblem(*configPath, err).write(stderr, program)
				return ExitInvalidConfig
			}
			teardown = teardownOnStop(cfg)
		}
		if !teardown {
			_, _ = fmt.Fprintf(stderr, "%s: keeping table inet %s: enforce.nftables.teardown_on_stop is not set\n", program, nft.Table)
			return ExitOK
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), enforce.PassTimeout)
	defer cancel()
	if err := teardownFirewall(ctx); err != nil {
		teardownProblem(err).write(stderr, program)
		return ExitFailure
	}
	_, _ = fmt.Fprintf(stderr, "%s: table inet %s removed; nothing is blocked by OBIE anymore\n", program, nft.Table)
	return ExitOK
}

// runRestoreFirewall puts the blocks the stopped node has stored into the
// table inet obie, as the unit obied-restore.service does before the network
// starts (ADR 0042). SIGTERM, delivered as ctx, ends it.
func runRestoreFirewall(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	const program = "obied restore-firewall"
	fs := newFlagSet(program)
	configPath := fs.String("config", config.DefaultPath, "path to the YAML configuration `file`")
	if code, done := parseNoArgs(fs, args, stdout, stderr); done {
		return code
	}
	// With the roster files: their peers count and are protected, too.
	file, err := config.LoadFile(*configPath)
	if err != nil {
		configProblem(*configPath, err).write(stderr, program)
		return ExitInvalidConfig
	}
	cfg := file.Effective()
	if cfg.Node.Mode != config.ModeEnforce || cfg.Enforce.Backend != config.BackendNFTables {
		_, _ = fmt.Fprintf(stderr, "%s: nothing to restore: the node does not block through nftables\n", program)
		return ExitOK
	}
	// What goes well is one line, not one per block.
	level, _ := logging.ParseLevel(cfg.Log.Level)
	if heap := memory.Of(cfg).Heap(); heap > 0 {
		debug.SetMemoryLimit(int64(heap))
	}
	n, err := restoreFirewall(ctx, cfg, logging.New(stderr, max(level, slog.LevelWarn)))
	if errors.Is(err, daemon.ErrStopped) {
		_, _ = fmt.Fprintf(stderr, "%s: nothing to restore: blocking is stopped until you release it: sudo obiectl release-blocking\n", program)
		return ExitOK
	}
	if err != nil {
		restoreProblem(err).write(stderr, program)
		return ExitFailure
	}
	_, _ = fmt.Fprintf(stderr, "%s: table inet %s holds %d stored blocks\n", program, nft.Table, n)
	return ExitOK
}
