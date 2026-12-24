package setup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/memory"
)

// ReferenceURL is the configuration reference, which describes every key.
const ReferenceURL = "https://github.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange/blob/main/documentation/operations/configuration.md"

// Render returns the configuration file for a, to be written at path: the
// answered keys with comments that explain them, every other key left to
// its default. The same answers always render the same bytes. The result
// is checked with config.Parse, so it is a configuration obied accepts.
func Render(a Answers, path string) ([]byte, error) {
	// The mode is written unquoted, as the example writes it, so it must be
	// one of the modes; the path appears in comments, so it must not end
	// them.
	if a.Mode != config.ModeObserve && a.Mode != config.ModeEnforce {
		return nil, fmt.Errorf("the answers do not make a valid configuration: node.mode must be %s or %s, got %q",
			config.ModeObserve, config.ModeEnforce, a.Mode)
	}
	if err := checkPathText(path); err != nil {
		return nil, err
	}
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# OBIE node configuration, written by `obied setup`: %s\n", path)
	w("#\n")
	if len(a.Kept) > 0 {
		w("# It sets what the setup assistant asked about and what the file it replaced\n")
		w("# set besides (marked as kept); every other key keeps\n")
	} else {
		w("# It sets only what the setup assistant asked about; every other key keeps\n")
	}
	w("# its default. /etc/obie/obie.yaml.example and the configuration reference\n")
	w("# describe every key:\n")
	w("# %s\n", ReferenceURL)
	w("#\n")
	w("# After a change, check the file, restart the node and check the node:\n")
	w("#\n")
	w("#   sudo obied --config %s --check-config\n", config.QuotePath(path))
	w("#   sudo systemctl restart obied\n")
	w("#   sudo obied self-check%s\n", config.PathFlag(path))

	w("\nnode:\n")
	w("  # The node's identity key (its name on the network: back it up) and its\n")
	w("  # database of verdicts live here.\n")
	w("  state_dir: %s\n", quote(a.StateDir))
	if a.Mode == config.ModeEnforce {
		w("  # enforce: block what the node decides, through its own nftables table.\n")
		w("  # observe (recommended to start with) only shows what it would block.\n")
	} else {
		w("  # observe: decide and show what would be blocked, but block nothing.\n")
		w("  # To block, set enforce here and enforce.backend: nftables, then restart.\n")
	}
	w("  mode: %s\n", a.Mode)
	limited := a.Limits != memory.Limits{}
	if limited {
		w("  # The memory the node stays within, so that the other programs of this\n")
		w("  # server keep enough. store.max_indicators and enforce.max_entries below\n")
		w("  # are chosen to match: change them together.\n")
		w("  memory_limit: %s\n", a.Limits.MemoryLimit)
	}
	w("%s", a.keptLines("node.", "  "))

	w("\nmesh:\n")
	w("  # Peers the node connects to at start; each address ends in the peer's ID.\n")
	var addrs []string
	var trusted []Peer
	for _, p := range a.Peers {
		addrs = append(addrs, p.Addresses()...)
		if !p.Untrusted {
			trusted = append(trusted, p)
		}
	}
	if len(addrs) == 0 {
		if len(a.Peers) == 0 {
			w("  # None: the node works on its own and acts only on what this server detects.\n")
		}
		w("  bootstrap: []\n")
	} else {
		w("  bootstrap:\n")
		for _, addr := range addrs {
			w("    - %s\n", quote(addr))
		}
	}
	w("%s", a.keptLines("mesh.", "  "))
	w("%s", a.keptSection("external"))
	w("%s", a.keptSection("roster"))

	w("\ntrust:\n")
	w("  # How much the node trusts each peer's verdicts, from 0 (not at all) to 1\n")
	w("  # (fully). With the default threshold (1.8) and quorum (2), a peer alone never\n")
	w("  # gets an address blocked; see documentation/operations/federation.md.\n")
	if len(trusted) == 0 {
		w("  publishers: []\n")
	} else {
		w("  publishers:\n")
		for _, p := range trusted {
			w("    - peer_id: %s\n", quote(p.PeerID))
			w("      name: %s\n", quote(p.Name))
			w("      weight: %s\n", strconv.FormatFloat(p.Weight, 'f', -1, 64))
			if p.Group != "" {
				w("      group: %s\n", quote(p.Group))
			}
			if p.Export {
				w("      export: true\n")
			}
			if p.External {
				w("      external: true\n")
			}
		}
	}
	w("%s", a.keptLines("trust.", "  "))
	w("%s", a.keptSection("decision"))

	w("\nallowlist:\n")
	w("  # Networks that are never blocked, besides the private ranges, this server's\n")
	w("  # own addresses and the peer addresses above, which are always protected.\n")
	w("  # Keep the networks you administer this server from here, so that OBIE cannot\n")
	w("  # lock you out.\n")
	if len(a.Allow) == 0 {
		w("  cidrs: []\n")
	} else {
		w("  cidrs:\n")
		for _, p := range a.Allow {
			w("    - %s\n", quote(p.String()))
		}
	}
	w("%s", a.keptLines("allowlist.", "  "))

	backend := a.Backend
	if backend == "" {
		backend = config.BackendNFTables
	}
	keptEnforce, keptNFTables := a.keptLines("enforce.", "  "), a.keptLines("enforce.nftables.", "    ")
	// The section always names the backend: with other settings only, it looks
	// complete, but the default backend blocks nothing in enforce mode either.
	if a.Mode == config.ModeEnforce || a.Forward || a.Backend != "" || limited || keptEnforce+keptNFTables != "" {
		w("\nenforce:\n")
		if a.Mode == config.ModeObserve {
			w("  # Used once node.mode is enforce; in observe mode nothing is blocked.\n")
		}
		if backend == config.BackendNFTables {
			w("  # Block through the nftables table inet obie, and nothing else; the\n")
			w("  # shipped service grants the one capability it needs (CAP_NET_ADMIN).\n")
		} else {
			w("  # dryrun only logs what it would block; nftables blocks it.\n")
		}
		w("  backend: %s\n", backend)
	}
	if limited {
		w("  # Most addresses and networks blocked at once; the lowest scores are left out.\n")
		w("  max_entries: %d\n", a.Limits.MaxEntries)
	}
	w("%s", keptEnforce)
	if a.Forward || keptNFTables != "" {
		w("  nftables:\n")
	}
	if a.Forward {
		w("    # Block the traffic this server passes on too: that is how requests reach\n")
		w("    # the ports containers publish. A container then gets no answer from a\n")
		w("    # blocked address either.\n")
		w("    forward: true\n")
	}
	w("%s", keptNFTables)

	w("\naudit:\n")
	w("  # Every decision, override and report as one JSON line, for you or your\n")
	w("  # SIEM; empty: no audit log. The node's own log goes to the journal:\n")
	w("  # journalctl -u obied\n")
	w("  path: %s\n", quote(a.AuditLog))
	w("%s", a.keptSection("admin"))
	if limited {
		w("\nstore:\n")
		w("  # Most verdicts the node holds, about 3 KiB of memory each. When it is full,\n")
		w("  # one that matters less makes room.\n")
		w("  max_indicators: %d\n", a.Limits.MaxIndicators)
		w("%s", a.keptLines("store.", "  "))
	} else {
		w("%s", a.keptSection("store"))
	}
	for _, section := range []string{"metrics", "console", "log"} {
		w("%s", a.keptSection(section))
	}

	data := []byte(b.String())
	cfg, err := config.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("the answers do not make a valid configuration: %w", err)
	}
	for _, k := range a.Kept {
		if got := cfg.YAML(k.Key); got != k.YAML {
			return nil, fmt.Errorf("cannot keep %s: %s would become %s", k.Key, k.YAML, got)
		}
	}
	return data, nil
}

// keptLines are the lines of the kept settings below prefix, a section such
// as "mesh." or "enforce.nftables.", each indented by indent; the settings of
// enforce.nftables are not among those of enforce.
func (a Answers) keptLines(prefix, indent string) string {
	var b strings.Builder
	var open []string // the mappings the last line is in
	for _, k := range a.Kept {
		rest, ok := strings.CutPrefix(k.Key, prefix)
		if !ok || prefix == "enforce." && strings.HasPrefix(rest, "nftables.") {
			continue
		}
		if b.Len() == 0 {
			b.WriteString(indent + "# Kept from the file this one replaced.\n")
		}
		path := strings.Split(rest, ".")
		parents := path[:len(path)-1]
		same := 0
		for same < len(parents) && same < len(open) && parents[same] == open[same] {
			same++
		}
		for i := same; i < len(parents); i++ {
			b.WriteString(indent + strings.Repeat("  ", i) + parents[i] + ":\n")
		}
		open = parents
		b.WriteString(indent + strings.Repeat("  ", len(parents)) + path[len(path)-1] + ": " + k.YAML + "\n")
	}
	return b.String()
}

// keptSection is a section that holds only kept settings; empty if there are
// none.
func (a Answers) keptSection(section string) string {
	lines := a.keptLines(section+".", "  ")
	if lines == "" {
		return ""
	}
	return "\n" + section + ":\n" + lines
}

// checkPathText refuses a configuration path with a control character or
// a YAML line break, which would end the comments that name it.
func checkPathText(path string) error {
	if strings.ContainsFunc(path, func(r rune) bool { return r < ' ' || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 }) {
		return fmt.Errorf("the configuration path %q holds a line break or another control character", path)
	}
	return nil
}

// quote writes s as a YAML double-quoted scalar: JSON strings are valid
// YAML, so no answer can break out of its value.
func quote(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // Encoding a string cannot fail.
	return strings.TrimSuffix(buf.String(), "\n")
}
