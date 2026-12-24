// Package published finds the ports of this host that lead to another
// machine: ports a container runtime such as Docker publishes with a
// destination NAT rule. Their traffic passes the forward hook and never the
// input hook, so the nftables backend drops blocked sources there only with
// enforce.nftables.forward (ADR 0039). It reads the firewall as root and
// changes nothing; it never talks to the container runtime.
package published

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// Port is a port of this host whose traffic is sent on to another address.
type Port struct {
	// Protocol is tcp, udp or sctp; empty if the rule names none.
	Protocol string
	// Port is the port as the rule writes it, "80" or a range such as
	// "8000:8010"; empty if the rule names none.
	Port string
}

// String writes p like Docker does, e.g. 80/tcp.
func (p Port) String() string {
	port := p.Port
	if port == "" {
		port = "any port"
	}
	if p.Protocol == "" {
		return port
	}
	return port + "/" + p.Protocol
}

// maxNamed bounds the ports List names.
const maxNamed = 5

// List names ports for people: "80/tcp, 443/tcp" and how many more.
func List(ports []Port) string {
	names := make([]string, 0, maxNamed)
	for _, p := range ports[:min(len(ports), maxNamed)] {
		names = append(names, p.String())
	}
	out := strings.Join(names, ", ")
	if more := len(ports) - maxNamed; more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// Env is how Ports sees the host; the zero value is the real one.
type Env struct {
	// Command runs a program and returns its standard output.
	Command func(ctx context.Context, name string, args ...string) ([]byte, error)
	// NAT reads the destination NAT rules written natively in nftables.
	NAT func(ctx context.Context) ([]Port, error)
}

// Ports returns the published ports other hosts can reach, ordered by
// number, each once. It reads the NAT rules of iptables, in both its
// variants, and of nftables. Without root it fails with an error wrapping
// fs.ErrPermission.
func Ports(ctx context.Context, env Env) ([]Port, error) {
	if env.Command == nil {
		env.Command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output() // #nosec G204 -- the fixed programs below.
		}
	}
	if env.NAT == nil {
		env.NAT = nftPorts
	}
	ports, err := env.NAT(ctx)
	if errors.Is(err, fs.ErrPermission) {
		return nil, err
	}
	// A host without iptables has no iptables rules; iptables-save prints
	// the rules of whichever variant the host uses.
	for _, program := range []string{"iptables-save", "ip6tables-save"} {
		out, cmdErr := env.Command(ctx, program, "-t", "nat")
		if cmdErr == nil {
			ports = append(ports, parseSave(out)...)
		} else if !errors.Is(cmdErr, exec.ErrNotFound) {
			err = errors.Join(err, fmt.Errorf("%s: %w", program, cmdErr))
		}
	}
	if len(ports) > 0 {
		err = nil // enough to act on
	}
	slices.SortFunc(ports, func(a, b Port) int {
		return cmp.Or(cmp.Compare(number(a.Port), number(b.Port)), cmp.Compare(a.Port, b.Port), cmp.Compare(a.Protocol, b.Protocol))
	})
	return slices.Compact(ports), err
}

// number is the first port of p for ordering.
func number(p string) int {
	first, _, _ := strings.Cut(p, ":")
	n, _ := strconv.Atoi(first)
	return n
}

// parseSave returns the ports of the DNAT rules in the output of
// iptables-save. Rules for a loopback destination publish nothing to other
// hosts and are left out.
func parseSave(out []byte) []Port {
	var ports []Port
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 || fields[0] != "-A" {
			continue
		}
		var p Port
		dnat, local := false, false
		for i := 1; i < len(fields)-1; i++ {
			value := fields[i+1]
			switch fields[i] {
			case "-j":
				dnat = value == "DNAT"
			case "-p":
				p.Protocol = value
			case "--dport", "--dports":
				p.Port = value
			case "-d":
				local = loopback(value) && fields[i-1] != "!"
			}
		}
		if dnat && !local {
			ports = append(ports, p)
		}
	}
	return ports
}

// loopback reports whether the address or network s is the host's own
// loopback.
func loopback(s string) bool {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr().IsLoopback()
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.IsLoopback()
}

// Forwarding reports whether the kernel forwards packets between
// interfaces, without which no published port works. Every user may ask.
func Forwarding() bool {
	for _, path := range []string{"/proc/sys/net/ipv4/ip_forward", "/proc/sys/net/ipv6/conf/all/forwarding"} {
		if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) == "1" { // #nosec G304 -- the two fixed paths above.
			return true
		}
	}
	return false
}
