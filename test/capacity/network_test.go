//go:build capacity && linux

package capacity

import (
	"bufio"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// netnsEnv marks the re-executed test binary running in its own namespaces.
const netnsEnv = "OBIE_CAPACITY_NETNS"

// TestMain runs the test binary again in user, network and mount
// namespaces of its own, where it may create interfaces and addresses
// without touching the host.
func TestMain(m *testing.M) {
	if os.Getenv(netnsEnv) == "1" {
		os.Exit(m.Run())
	}
	cmd := exec.Command("unshare", append([]string{"-rnm", "--"}, os.Args...)...) // #nosec G204 G702 -- re-executes this test binary.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), netnsEnv+"=1")
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		os.Exit(exit.ExitCode())
	case err != nil:
		fmt.Fprintf(os.Stderr, "unshare -rnm (this test needs unprivileged user namespaces, see CONTRIBUTING.md): %v\n", err)
		os.Exit(1)
	}
}

// clientBase is the first client's address less one; the clients share one
// interface, and hub i is reached over a link of its own at 10.78.i.1.
var clientBase = netip.MustParseAddr("10.77.0.0")

func clientAddr(i int) netip.Addr {
	a := clientBase
	b := a.As4()
	n := i + 1
	b[2], b[3] = byte(n/250), byte(n%250+1) // #nosec G115 -- both are below 256.
	return netip.AddrFrom4(b)
}

func hubAddr(i int) string { return fmt.Sprintf("10.78.%d.1", i+1) }

func hubLink(i int) string { return fmt.Sprintf("hub%d", i+1) }

// buildNetwork creates the addresses of the clients and a namespace per
// hub, connected by a link that delays every packet by delay in each
// direction.
func buildNetwork(t *testing.T, clients, hubs int, delay time.Duration) {
	t.Helper()
	run(t, "mount", "-t", "tmpfs", "tmpfs", "/run")
	run(t, "ip", "link", "set", "lo", "up")
	run(t, "ip", "link", "add", "clients", "type", "dummy")
	run(t, "ip", "link", "set", "clients", "up")
	var batch strings.Builder
	for i := range clients {
		fmt.Fprintf(&batch, "addr add %s/16 dev clients\n", clientAddr(i))
	}
	ip := exec.Command("ip", "-batch", "-")
	ip.Stdin = strings.NewReader(batch.String())
	if out, err := ip.CombinedOutput(); err != nil {
		t.Fatalf("adding the clients' addresses: %v\n%s", err, out)
	}
	for i := range hubs {
		ns, link, gateway := hubLink(i), hubLink(i), fmt.Sprintf("10.78.%d.2", i+1)
		run(t, "ip", "netns", "add", ns)
		run(t, "ip", "link", "add", link, "type", "veth", "peer", "name", "eth0", "netns", ns)
		run(t, "ip", "addr", "add", gateway+"/30", "dev", link)
		run(t, "ip", "link", "set", link, "up")
		in := []string{"netns", "exec", ns}
		run(t, "ip", append(in, "ip", "link", "set", "lo", "up")...)
		run(t, "ip", append(in, "ip", "addr", "add", hubAddr(i)+"/30", "dev", "eth0")...)
		run(t, "ip", append(in, "ip", "link", "set", "eth0", "up")...)
		run(t, "ip", append(in, "ip", "route", "add", "default", "via", gateway)...)
		if delay > 0 {
			// The limit is far above what is in flight: netem must not drop.
			netem := []string{"root", "netem", "delay", delay.String(), "limit", "1000000"}
			run(t, "tc", append([]string{"qdisc", "add", "dev", link}, netem...)...)
			run(t, "ip", append(append(in, "tc", "qdisc", "add", "dev", "eth0"), netem...)...)
		}
	}
	// The hubs reach each other through the clients' namespace.
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil { // #nosec G204 -- arguments of this file.
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
}

// traffic returns the bytes that hub i received and sent, headers included.
func traffic(i int) (received, sent uint64, err error) {
	f, err := os.Open("/proc/self/net/dev")
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, counters, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		if !ok || name != hubLink(i) {
			continue
		}
		fields := strings.Fields(counters)
		// This side of the link receives what the hub sends.
		if sent, err = strconv.ParseUint(fields[0], 10, 64); err != nil {
			return 0, 0, err
		}
		received, err = strconv.ParseUint(fields[8], 10, 64)
		return received, sent, err
	}
	return 0, 0, fmt.Errorf("no counters of %s: %w", hubLink(i), sc.Err())
}
