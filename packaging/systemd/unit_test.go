// Package systemd_test checks that the systemd units keep the sandbox and the
// order at boot the release promises (ADR 0017, ADR 0042). `make check-unit`
// additionally runs systemd-analyze on them.
package systemd_test

import (
	"bufio"
	"os"
	"slices"
	"strings"
	"testing"
)

// readUnit returns the settings of a section of the unit file, each key with
// its values in order.
func readUnit(t *testing.T, name, wanted string) map[string][]string {
	t.Helper()
	f, err := os.Open(name) // #nosec G304 -- unit file of this directory
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	settings := map[string][]string{}
	section := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "["):
			section = line
		case section == wanted:
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				t.Fatalf("malformed line %q", line)
			}
			settings[key] = append(settings[key], value)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestUnitSandbox(t *testing.T) {
	settings := readUnit(t, "obied.service", "[Service]")
	for key, want := range map[string]string{
		"User":                    "obie",
		"Group":                   "obie",
		"StateDirectory":          "obie",
		"StateDirectoryMode":      "0700",
		"RuntimeDirectory":        "obie",
		"ConfigurationDirectory":  "obie",
		"AmbientCapabilities":     "CAP_NET_ADMIN",
		"CapabilityBoundingSet":   "CAP_NET_ADMIN",
		"NoNewPrivileges":         "yes",
		"ProtectSystem":           "strict",
		"ProtectHome":             "yes",
		"PrivateTmp":              "yes",
		"OOMScoreAdjust":          "500",
		"MemoryMax":               "80%",
		"ProtectKernelTunables":   "yes",
		"ProtectKernelModules":    "yes",
		"ProtectKernelLogs":       "yes",
		"RestrictAddressFamilies": "AF_UNIX AF_INET AF_INET6 AF_NETLINK",
		"Restart":                 "on-failure",
		"ExecReload":              "/usr/local/bin/obiectl --timeout 60s reload",
		"Type":                    "notify",
		"ExecStart":               "/usr/local/bin/obied --config /etc/obie/obie.yaml",
	} {
		if got := settings[key]; !slices.Equal(got, []string{want}) {
			t.Errorf("%s = %q, want exactly %q", key, got, want)
		}
	}
	if got := settings["SystemCallFilter"]; len(got) == 0 || got[0] != "@system-service" {
		t.Errorf("SystemCallFilter = %q, want @system-service first", got)
	}
	for _, key := range []string{"PrivateUsers", "PrivateNetwork", "ReadWritePaths"} {
		if got, ok := settings[key]; ok {
			t.Errorf("%s = %q is set; PrivateUsers and PrivateNetwork break CAP_NET_ADMIN on the host, "+
				"and ProtectSystem=strict must not be widened", key, got)
		}
	}
}

// TestRestoreUnitRunsBeforeTheNetwork: the stored blocks are in the
// firewall before an interface has an address, and nothing the unit asks for
// makes it wait for the network (WP-4114).
func TestRestoreUnitRunsBeforeTheNetwork(t *testing.T) {
	unit := readUnit(t, "obied-restore.service", "[Unit]")
	for key, want := range map[string]string{
		"DefaultDependencies": "no",
		"Before":              "network-pre.target shutdown.target",
		"Wants":               "network-pre.target",
		"After":               "local-fs.target systemd-sysusers.service nftables.service",
	} {
		if got := unit[key]; !slices.Equal(got, []string{want}) {
			t.Errorf("%s = %q, want exactly %q", key, got, want)
		}
	}
	service := readUnit(t, "obied-restore.service", "[Service]")
	for _, key := range []string{"StateDirectory", "LogsDirectory", "CacheDirectory", "PrivateTmp", "WorkingDirectory"} {
		if got, ok := service[key]; ok {
			t.Errorf("%s = %q orders the unit after the mount of /var, which may need the network", key, got)
		}
	}
	for _, key := range []string{"TimeoutStartSec", "TimeoutStopSec"} {
		if len(service[key]) != 1 {
			t.Errorf("no %s: a stuck restore would keep the server off the network", key)
		}
	}

	node := readUnit(t, "obied.service", "[Unit]")
	if after := strings.Fields(strings.Join(node["After"], " ")); !slices.Contains(after, "obied-restore.service") {
		t.Errorf("obied.service: After = %q lacks obied-restore.service; both need the store", after)
	}
	if also := readUnit(t, "obied.service", "[Install]")["Also"]; !slices.Equal(also, []string{"obied-restore.service"}) {
		t.Errorf("obied.service: Also = %q, want obied-restore.service enabled with it", also)
	}
}

// TestRestoreUnitSandbox: the boot step gets no more rights than the node.
func TestRestoreUnitSandbox(t *testing.T) {
	node := readUnit(t, "obied.service", "[Service]")
	restore := readUnit(t, "obied-restore.service", "[Service]")
	differs := map[string]string{
		"RestrictAddressFamilies": "AF_UNIX AF_NETLINK", // it needs no network
		"PrivateTmp":              "",                   // see above; InaccessiblePaths instead
	}
	for key, want := range node {
		sandbox := strings.HasPrefix(key, "Protect") || strings.HasPrefix(key, "Private") || strings.HasPrefix(key, "Restrict") ||
			strings.HasPrefix(key, "SystemCall") || slices.Contains([]string{"User", "Group", "UMask", "AmbientCapabilities",
			"CapabilityBoundingSet", "NoNewPrivileges", "DevicePolicy", "ProcSubset", "KeyringMode", "RemoveIPC",
			"LockPersonality", "MemoryDenyWriteExecute"}, key)
		if !sandbox {
			continue
		}
		if d, ok := differs[key]; ok {
			want = nil
			if d != "" {
				want = []string{d}
			}
		}
		if got := restore[key]; !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got := restore["InaccessiblePaths"]; !slices.Equal(got, []string{"-/tmp -/var/tmp"}) {
		t.Errorf("InaccessiblePaths = %q", got)
	}
}
