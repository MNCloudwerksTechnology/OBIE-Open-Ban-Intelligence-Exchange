// Package memory relates the limits of a node to the memory of the server
// it runs on: what limits keep the node within a share that leaves room for
// the websites and databases beside it, and whether configured limits fit
// (ADR 0047). Its figures were measured with a real node; see
// documentation/operations/performance.md.
package memory

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

const (
	// SharePercent is the share of the server's memory that Propose keeps a
	// node within.
	SharePercent = 30
	// MaxPercent is the share above which a node does not fit: whatever
	// else the server runs needs the other half.
	MaxPercent = 50

	// outsideHeap is what a node uses besides the memory its Go runtime
	// manages: its program and the parts of the database it has mapped.
	outsideHeap = 80 * config.MiB
	// baseHeap is what the runtime needs before the node holds a verdict:
	// the database's caches and buffers, the network, and room to collect
	// garbage. perVerdict is what each verdict adds, with its decision.
	baseHeap   = 130 * config.MiB
	perVerdict = 3200 // bytes

	// Without a limit the runtime lets garbage pile up, so a node peaks
	// higher while it receives.
	freeBase       = 240 * config.MiB
	freePerVerdict = 3600 // bytes

	// perConnection is what each connection of a hub adds: 270 MiB with 1,000
	// servers less 82 MiB with 100 ("Capacity of a hub"). The default number
	// of connections is part of the figures above.
	perConnection = 214 << 10 // bytes

	// minVerdicts is the least store.max_indicators proposed, however small
	// the server is.
	minVerdicts = 5_000
	// verdictStep and connectionStep round proposals down to a figure people
	// can remember.
	verdictStep    = 1_000
	connectionStep = 100
)

// settingHigh is the key of the connections a node keeps.
const settingHigh = "mesh.connections.high"

// Limits are the settings that bound a node's memory.
type Limits struct {
	// MemoryLimit is node.memory_limit; 0 for none.
	MemoryLimit config.Size
	// MaxIndicators is store.max_indicators, MaxEntries enforce.max_entries.
	MaxIndicators, MaxEntries int
	// Connections is the number of connections the node is set up for, 0 if
	// that is no more than the default. Setting is the key that says so.
	Connections int
	Setting     string
}

// Of returns the limits of cfg.
func Of(cfg *config.Config) Limits {
	l := Limits{MemoryLimit: cfg.Node.MemoryLimit, MaxIndicators: cfg.Store.MaxIndicators, MaxEntries: cfg.Enforce.MaxEntries}
	// A node keeps up to high connections. If that was left as it is, only
	// max_inbound bounds those of the peers it knows, which it never trims.
	switch c := cfg.Mesh.Connections; {
	case c.High > config.DefaultConnectionsHigh:
		l.Connections, l.Setting = c.High, settingHigh
	case c.MaxInbound > config.DefaultConnectionsHigh:
		l.Connections, l.Setting = c.MaxInbound, "mesh.connections.max_inbound"
	}
	return l
}

// forConnections is the memory of n connections beyond the default number.
func forConnections(n int) config.Size {
	return config.Size(max(n-config.DefaultConnectionsHigh, 0)) * perConnection
}

// least is the memory a node with l needs at the least once its store is
// full and all its peers are connected: below it, the runtime would do little
// else than collect garbage.
func (l Limits) least() config.Size {
	return outsideHeap + baseHeap + config.Size(l.MaxIndicators)*perVerdict + forConnections(l.Connections)
}

// Peak is the most memory a node with l uses.
func (l Limits) Peak() config.Size {
	if l.MemoryLimit == 0 {
		return roundUp(freeBase + config.Size(l.MaxIndicators)*freePerVerdict + forConnections(l.Connections))
	}
	return roundUp(max(l.MemoryLimit, l.least()))
}

// Heap is the limit for the memory the Go runtime manages; 0 for none.
func (l Limits) Heap() config.Size {
	if l.MemoryLimit == 0 {
		return 0
	}
	return l.MemoryLimit - outsideHeap
}

// Fits reports whether a node with l leaves the other programs of a server
// with total memory enough, and can work within its own limit.
func (l Limits) Fits(total config.Size) bool {
	return l.Peak() <= total/100*MaxPercent && !l.TooSmall()
}

// TooSmall reports whether the memory limit of l is too small for the verdicts
// and connections l allows, whatever the server has.
func (l Limits) TooSmall() bool { return l.MemoryLimit != 0 && l.least() > l.MemoryLimit }

// Problem says why l does not fit a server with total memory.
func (l Limits) Problem(total config.Size) string {
	holds, need := fmt.Sprintf("store.max_indicators %d", l.MaxIndicators), "needs"
	if l.Connections > 0 {
		holds, need = fmt.Sprintf("%s and %d connections (%s)", holds, l.Connections, l.Setting), "together need"
	}
	if l.TooSmall() {
		return fmt.Sprintf("node.memory_limit %s is too little for %s, which %s up to %s", l.MemoryLimit, holds, need, l.Peak())
	}
	return fmt.Sprintf("the limits do not fit this server: with %s the node can use up to %s of its %s of memory", holds, l.Peak(), total)
}

// advice names settings that fit a server with total memory, 0 if that is not
// known, where l does not: as many verdicts as l if a higher memory limit is
// enough, else fewer, and fewer connections only if the server is too small
// for them with the fewest verdicts. more is what else would help, if anything.
func (l Limits) advice(total config.Size) (set, more string) {
	raised := l
	raised.MemoryLimit = roundUp(l.least())
	if total == 0 || l.TooSmall() && raised.MemoryLimit <= total/100*SharePercent {
		return raised.String(), ""
	}
	p := Propose(total, l.Connections)
	p.MaxIndicators, p.MaxEntries = min(p.MaxIndicators, l.MaxIndicators), min(p.MaxEntries, l.MaxEntries)
	// In whole MiB, as limits are written: rounded up, one would not fit.
	half := total / 100 * MaxPercent / config.MiB * config.MiB
	switch {
	case p.Peak() <= half:
		return p.String(), ""
	case l.Connections == 0 || Least(0) > half:
		return p.String(), "more memory would be better: a node needs at least " + Least(l.Connections).String()
	}
	fewer := config.DefaultConnectionsHigh + int((half-Least(0))/perConnection)
	if fewer > 2*connectionStep {
		fewer = fewer / connectionStep * connectionStep
	}
	p.MemoryLimit = Least(fewer)
	setting := fmt.Sprintf("%s: %d", l.Setting, fewer)
	if l.Setting == settingHigh {
		setting += " (and mesh.connections.low below it)"
	}
	return setting + ", " + p.String(), fmt.Sprintf("for %d connections, use a server with at least %s of memory",
		l.Connections, roundUp(Least(l.Connections)*100/MaxPercent))
}

// Next names, as a next step for the configuration file at path, settings that
// fit a server with total memory, 0 if that is not known.
func (l Limits) Next(path string, total config.Size) string {
	guide := "documentation/operations/setup.md#memory-on-a-small-server"
	if l.Connections > 0 {
		guide = "documentation/operations/federation.md#size-a-hub"
	}
	set, more := l.advice(total)
	if more != "" {
		more = "; " + more
	}
	return fmt.Sprintf("in %s set %s, then restart: sudo systemctl restart obied (%s)%s", path, set, guide, more)
}

// Propose returns limits for a server with total memory that keep a node with
// so many connections within SharePercent of it, and never more than the
// defaults. On a server too small for that, they are the least a node can work
// with.
func Propose(total config.Size, connections int) Limits {
	limit := total / 100 * SharePercent / config.MiB * config.MiB
	return For(max(limit, Least(connections)), connections)
}

// Least is the least memory limit For makes a working node with so many
// connections of.
func Least(connections int) config.Size {
	return roundUp(Limits{MaxIndicators: minVerdicts, Connections: connections}.least())
}

// For returns the limits for a node with so many connections that may use
// limit, which is at least Least, with never more than the default verdicts and
// blocks.
func For(limit config.Size, connections int) Limits {
	d := config.Default()
	verdicts := int((limit - outsideHeap - baseHeap - forConnections(connections)) / perVerdict / verdictStep * verdictStep)
	verdicts = min(max(verdicts, minVerdicts), d.Store.MaxIndicators)
	return Limits{MemoryLimit: limit, MaxIndicators: verdicts, MaxEntries: min(verdicts, d.Enforce.MaxEntries), Connections: connections}
}

// String names the settings of l but for the connections, e.g. for a next step.
func (l Limits) String() string {
	return fmt.Sprintf("node.memory_limit: %s, store.max_indicators: %d and enforce.max_entries: %d", l.MemoryLimit, l.MaxIndicators, l.MaxEntries)
}

// roundUp rounds s up to whole MiB, as a Size is written.
func roundUp(s config.Size) config.Size { return (s + config.MiB - 1) / config.MiB * config.MiB }

// Where the memory of the server is read.
const (
	meminfoPath = "/proc/meminfo"
	// cgroupPath limits a container: it exists only where the root of the
	// control groups is not the host's.
	cgroupPath = "/sys/fs/cgroup/memory.max"
)

// Total returns the memory of the server, or of the container this process
// runs in if that has less.
func Total() (config.Size, error) { return total(meminfoPath, cgroupPath) }

func total(meminfo, cgroup string) (config.Size, error) {
	f, err := os.Open(meminfo) // #nosec G304 -- a fixed path; tests name a file of their own.
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var host config.Size
	sc := bufio.NewScanner(f)
	for host == 0 && sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			kib, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(rest, "kB")), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("%s: %w", meminfo, err)
			}
			host = config.Size(kib) << 10
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if host <= 0 {
		return 0, errors.New(meminfo + " does not say how much memory there is")
	}
	if data, err := os.ReadFile(cgroup); err == nil { // #nosec G304 -- as above.
		if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil && n > 0 { // "max" is no limit
			host = min(host, config.Size(n))
		}
	}
	return host, nil
}
