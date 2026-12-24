package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Applied says when a changed setting takes effect.
type Applied string

// When settings take effect.
const (
	// OnReload: a reload (SIGHUP) applies the setting at once.
	OnReload Applied = "reload"
	// OnRestart: only a restart of obied applies the setting.
	OnRestart Applied = "restart"
)

// Setting describes one key of the configuration for the operator; the web
// console lists them with their values (ADR 0024). The configuration
// reference (documentation/operations/configuration.md) explains them at
// length; a test keeps the two in step.
type Setting struct {
	// Key is the key path, e.g. "mesh.rate_limit.peer.burst".
	Key string
	// Summary explains the key in one line.
	Summary string
	Applied Applied
	// Secret is set for a key whose value must never be shown.
	Secret bool
}

// Section returns the section of the file the key is in, e.g. "mesh".
func (s Setting) Section() string {
	section, _, _ := strings.Cut(s.Key, ".")
	return section
}

// settings lists every key in the order of the configuration reference.
var settings = []Setting{
	{"node.state_dir", "Directory of the node's persistent state: its identity key, the event store and the format marker.", OnRestart, false},
	{"node.mode", "observe decides and shows blocks without applying them; enforce also applies them to the firewall.", OnReload, false},
	{"node.shutdown_timeout", "Longest a graceful shutdown may take before obied stops waiting for its parts.", OnRestart, false},
	{"node.retention", "The most time the node keeps an address, such as 62d; none is no limit.", OnRestart, false},
	{"node.memory_limit", "Memory the node should stay within, such as 290MiB; none is no limit.", OnRestart, false},

	{"admin.socket", "Unix socket of the local admin API that obiectl talks to.", OnRestart, false},
	{"admin.socket_group", "Group whose members may use obiectl and this console, besides root and obied's own user.", OnRestart, false},
	{"admin.read_only_group", "Group whose members may read with obiectl but change nothing and never see this console's token; empty is off.", OnRestart, false},

	{"mesh.listen", "Addresses the mesh listens on for other nodes, as libp2p multiaddrs.", OnRestart, false},
	{"mesh.bootstrap", "Peers the node connects to and keeps connected; the addresses named here are never blocked.", OnReload, false},
	{"mesh.membership", "open lets any node that reaches this one take part; closed only the peers listed here or in a roster file.", OnReload, false},
	{"mesh.rate_limit.publisher.events_per_second", "Events accepted per second, on average, signed by one publisher.", OnRestart, false},
	{"mesh.rate_limit.publisher.burst", "Events one publisher may send at once.", OnRestart, false},
	{"mesh.rate_limit.peer.events_per_second", "Events accepted per second, on average, forwarded by one connected peer.", OnRestart, false},
	{"mesh.rate_limit.peer.burst", "Events one connected peer may forward at once.", OnRestart, false},
	{"mesh.connections.low", "Peers the configuration does not name that stay connected when the node makes room; named ones always stay.", OnRestart, false},
	{"mesh.connections.high", "Connected peers at which the node makes room by disconnecting peers the configuration does not name.", OnRestart, false},
	{"mesh.connections.max_inbound", "Most connections other nodes may open to this one; 0 derives it from the server's memory.", OnRestart, false},
	{"mesh.connections.per_address", "Most connections from one IPv4 address or one IPv6 /56 network.", OnRestart, false},
	{"mesh.relay_peers", "Most peers every event is passed on to at once; a hub needs as many as it has servers.", OnRestart, false},
	{"mesh.publish", "Sends this node's own reports to its peers; false keeps them on this node, where they still block.", OnRestart, false},
	{"mesh.send_limit.events_per_second", "Events of this node sent per second, on average; more wait, withdrawals first.", OnRestart, false},
	{"mesh.send_limit.burst", "Events of this node sent at once.", OnRestart, false},
	{"mesh.trace_path", "File that gets a JSON line per copy of an event received or published, for simulations; empty is off.", OnRestart, false},

	{"external.listen", "Addresses the node listens on for its external peers; empty is no external group.", OnRestart, false},
	{"external.peers", "Nodes of others, kept apart from the mesh, that exchange with it only what external.export and external.import allow.", OnReload, false},
	{"external.export", "Whose events go to the external peers: none, opted_in for publishers listed with export: true, or all.", OnReload, false},
	{"external.import", "Takes in the events of the external peers and passes them on to the mesh.", OnReload, false},

	{"store.max_indicators", "Most verdicts the store holds; beyond it one that matters less makes room, but no block in place ends.", OnRestart, false},
	{"store.ended_retention", "How long revoked and expired verdicts are kept after their expiry, so that blocks can be traced back to them.", OnRestart, false},

	{"roster.files", "Files that list peers with their name, trust weight and addresses, read again on every reload.", OnReload, false},

	{"trust.publishers", "Publishers whose verdicts count, each with the trust weight you give it, from 0 to 1, and an optional group.", OnReload, false},
	{"trust.default_weight", "Weight of the publishers not listed in trust.publishers; keep it 0.", OnReload, false},
	{"trust.local_weight", "Weight of this node's own verdicts.", OnReload, false},

	{"decision.threshold", "Score at which an address is blocked: the sum of weight times confidence of its ban verdicts.", OnReload, false},
	{"decision.quorum", "Distinct publishers with a weight above 0 that must report an address before it is blocked; a group of them counts once.", OnReload, false},
	{"decision.local_autoblock", "Lets this node's own ban verdicts block at once, without threshold and quorum.", OnReload, false},
	{"decision.max_ttl", "Longest a block lasts from its decision; its cap on this node's own reports needs a restart.", OnReload, false},
	{"decision.default_ttl", "Lifetime of the verdicts this node reports without one.", OnRestart, false},

	{"allowlist.cidrs", "Networks never blocked, besides the built-in ranges and the node's own and its peers' addresses.", OnReload, false},
	{"allowlist.files", "Files of addresses and networks never blocked, one per line, read again on every reload.", OnReload, false},
	{"allowlist.hosts", "Host names, each with a name you give it, whose current addresses are never blocked.", OnReload, false},
	{"allowlist.sets", "Files with the networks of a provider, such as a CDN or a payment service, that are never blocked.", OnReload, false},
	{"allowlist.refresh_interval", "How often the host names are resolved and the provider sets read again.", OnReload, false},

	{"enforce.backend", "What applies the blocks in enforce mode: dryrun only logs them, nftables drops the traffic.", OnRestart, false},
	{"enforce.max_entries", "Most addresses and networks blocked at once; beyond it the lowest scores are left out.", OnRestart, false},
	{"enforce.reconcile_interval", "How often the firewall is compared with the decisions and corrected.", OnRestart, false},
	{"enforce.nftables.forward", "Also drops blocked sources in a forward chain, for routers and container hosts.", OnRestart, false},
	{"enforce.nftables.teardown_on_stop", "Removes the firewall table when the systemd unit stops, instead of letting blocks expire.", OnRestart, false},

	{"metrics.listen", "Address of the Prometheus metrics and the health endpoints.", OnRestart, false},

	{"console.enabled", "Serves this web console.", OnReload, false},
	{"console.listen", "Loopback address this web console listens on.", OnReload, false},
	{"console.actions", "Lets this web console allow, block, report and revoke after a confirmation; off, it is read-only.", OnReload, false},

	{"audit.path", "File of the JSON audit log of decisions, peers, reloads and modes, which the timeline reads; empty switches it off.", OnRestart, false},

	{"log.level", "Least level of the log lines obied writes: debug, info, warn or error.", OnRestart, false},
}

// Settings lists every key of the configuration in the order of the
// configuration reference.
func Settings() []Setting {
	return slices.Clone(settings)
}

// Lookup returns the setting key; ok is false if key names no setting.
func Lookup(key string) (s Setting, ok bool) {
	i := slices.IndexFunc(settings, func(s Setting) bool { return s.Key == key })
	if i < 0 {
		return Setting{}, false
	}
	return settings[i], true
}

// Reload returns the file a successful reload from f to next leaves
// running: the values of next, and whether it sets them, for the settings
// a reload applies; those of f for the others. Neither f nor next changes.
func (f *File) Reload(next *File) *File {
	cfg := *f.Config
	out := &File{Path: next.Path, Config: &cfg, set: lineMap{}}
	for _, s := range settings {
		from := f
		if s.Applied == OnReload {
			from = next
			to, _ := cfg.field(s.Key)
			value, _ := next.Config.field(s.Key)
			to.Set(value)
		}
		if line, ok := from.set[s.Key]; ok {
			out.set[s.Key] = line
		}
	}
	out.rosters = next.rosters
	return out
}

// Value is the value of a key as the configuration file spells it.
type Value struct {
	// List is set for a list, whose Items are its entries; Text is any
	// other value.
	List  bool
	Items []string
	Text  string
}

// Value returns the value of the setting key in c; ok is false if key names
// no setting.
func (c *Config) Value(key string) (v Value, ok bool) {
	field, ok := c.field(key)
	if !ok {
		return Value{}, false
	}
	if field.Kind() != reflect.Slice {
		return Value{Text: spell(field)}, true
	}
	v.List = true
	for i := range field.Len() {
		v.Items = append(v.Items, spell(field.Index(i)))
	}
	return v, true
}

// YAML returns the value of the setting key in c in YAML's flow style, on one
// line, to be written into a configuration file; "" if key names no setting.
func (c *Config) YAML(key string) string {
	field, ok := c.field(key)
	if !ok {
		return ""
	}
	return flow(field)
}

// flow is spell for a file: strings are quoted, and lists are allowed.
func flow(v reflect.Value) string {
	switch _, text := v.Interface().(fmt.Stringer); {
	case text, v.Kind() == reflect.String:
		var b strings.Builder
		enc := json.NewEncoder(&b) // JSON strings are YAML
		enc.SetEscapeHTML(false)
		value := v.Interface()
		if s, ok := value.(fmt.Stringer); ok {
			value = s.String()
		}
		_ = enc.Encode(value) // encoding a string cannot fail
		return strings.TrimSpace(b.String())
	case v.Kind() == reflect.Slice:
		items := make([]string, v.Len())
		for i := range items {
			items[i] = flow(v.Index(i))
		}
		return "[" + strings.Join(items, ", ") + "]"
	case v.Kind() == reflect.Struct:
		var fields []string
		for i := range v.NumField() {
			name, option, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
			if option == "omitempty" && v.Field(i).IsZero() {
				continue
			}
			fields = append(fields, name+": "+flow(v.Field(i)))
		}
		return "{" + strings.Join(fields, ", ") + "}"
	}
	return spell(v)
}

// field returns the field of c that holds the setting key: a value or a
// list, never a section.
func (c *Config) field(key string) (reflect.Value, bool) {
	v := reflect.ValueOf(c).Elem()
	for _, part := range strings.Split(key, ".") {
		if v.Kind() != reflect.Struct || isText(v) {
			return reflect.Value{}, false
		}
		f, ok := structFields(v.Type())[part]
		if !ok {
			return reflect.Value{}, false
		}
		v = v.Field(f.index)
	}
	if v.Kind() == reflect.Struct && !isText(v) {
		return reflect.Value{}, false // a section
	}
	return v, true
}

// isText reports whether v decodes from a string, like a Duration.
func isText(v reflect.Value) bool {
	return reflect.PointerTo(v.Type()).Implements(textUnmarshalerType)
}

// spell writes the value v as the configuration file would: a string as
// is ("" when empty), a list item that is a mapping in YAML flow style.
func spell(v reflect.Value) string {
	if s, ok := v.Interface().(fmt.Stringer); ok {
		return s.String()
	}
	switch v.Kind() {
	case reflect.String:
		if v.String() == "" {
			return `""`
		}
		return v.String()
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	case reflect.Int:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64)
	case reflect.Slice:
		items := make([]string, v.Len())
		for i := range items {
			items[i] = spell(v.Index(i))
		}
		return "[" + strings.Join(items, ", ") + "]"
	case reflect.Struct:
		var fields []string
		for i := range v.NumField() {
			name, option, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
			if option == "omitempty" && v.Field(i).IsZero() {
				continue // the file leaves it out
			}
			fields = append(fields, name+": "+spell(v.Field(i)))
		}
		return "{" + strings.Join(fields, ", ") + "}"
	default:
		panic(fmt.Sprintf("config: cannot spell a value of kind %s", v.Kind()))
	}
}

// Digest identifies what f says: the values of every setting and the peers
// of its roster files, in one spelling, so that comments and formatting do
// not count. more is what the caller adds from other files. It is the
// SHA-256 as "sha256:" and lowercase hex; two versions of obied may
// differ in it, because they know different settings.
func (f *File) Digest(more ...string) string {
	h := sha256.New()
	keys := make([]string, len(settings))
	for i, s := range settings {
		keys[i] = s.Key
	}
	slices.Sort(keys)
	for _, key := range keys {
		_, _ = fmt.Fprintf(h, "%s: %s\n", key, f.Config.YAML(key)) // a hash never fails
	}
	for _, r := range f.rosters {
		for _, p := range r.peers {
			_, _ = fmt.Fprintf(h, "roster: %s\n", flow(reflect.ValueOf(p)))
		}
	}
	for _, m := range more {
		_, _ = fmt.Fprintf(h, "more: %q\n", m)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Changed returns the keys whose values differ between a and b, in the
// order of Settings. An empty list and a missing one are the same.
func Changed(a, b *Config) []string {
	return changed(a, b, func(Setting) bool { return true })
}

// ChangedOnReload returns the keys that a reload applies whose values
// differ between a and b, in the order of Settings.
func ChangedOnReload(a, b *Config) []string {
	return changed(a, b, func(s Setting) bool { return s.Applied == OnReload })
}

// RosterChanged reports whether the peers the roster files list differ
// between f and next, which are both as read.
func (f *File) RosterChanged(next *File) bool {
	return !reflect.DeepEqual(f.rosters, next.rosters)
}

// ChangedOnReload returns the keys that a reload from f to next applies
// whose values differ, in the order of Settings: roster.files also when
// only the content of a roster file changed.
func (f *File) ChangedOnReload(next *File) []string {
	return f.withRoster(next, ChangedOnReload(f.Config, next.Config))
}

// Changed returns the keys whose values differ between f and next, in the
// order of Settings: roster.files also when only the content of a roster
// file changed.
func (f *File) Changed(next *File) []string {
	return f.withRoster(next, Changed(f.Config, next.Config))
}

// withRoster adds roster.files to the changed keys, in the order of
// Settings, if the content of a roster file changed.
func (f *File) withRoster(next *File, keys []string) []string {
	if slices.Contains(keys, rosterFilesKey) || !f.RosterChanged(next) {
		return keys
	}
	order := func(key string) int { return slices.IndexFunc(settings, func(s Setting) bool { return s.Key == key }) }
	at := slices.IndexFunc(keys, func(key string) bool { return order(key) > order(rosterFilesKey) })
	if at < 0 {
		at = len(keys)
	}
	return slices.Insert(keys, at, rosterFilesKey)
}

// ChangedOnRestart returns the keys that only a restart applies whose
// values differ between a and b, in the order of Settings.
func ChangedOnRestart(a, b *Config) []string {
	return changed(a, b, func(s Setting) bool { return s.Applied == OnRestart })
}

func changed(a, b *Config, among func(Setting) bool) []string {
	var keys []string
	for _, s := range settings {
		if !among(s) {
			continue
		}
		va, _ := a.Value(s.Key)
		vb, _ := b.Value(s.Key)
		if va.Text != vb.Text || !slices.Equal(va.Items, vb.Items) {
			keys = append(keys, s.Key)
		}
	}
	return keys
}
