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

	// minVerdicts is the least store.max_indicators proposed, however small
	// the server is.
	minVerdicts = 5_000
	// verdictStep rounds proposals down to a figure people can remember.
	verdictStep = 1_000
)

// Limits are the settings that bound a node's memory.
type Limits struct {
	// MemoryLimit is node.memory_limit; 0 for none.
	MemoryLimit config.Size
	// MaxIndicators is store.max_indicators, MaxEntries enforce.max_entries.
	MaxIndicators, MaxEntries int
}

// Of returns the limits of cfg.
func Of(cfg *config.Config) Limits {
	return Limits{MemoryLimit: cfg.Node.MemoryLimit, MaxIndicators: cfg.Store.MaxIndicators, MaxEntries: cfg.Enforce.MaxEntries}
}

// least is the memory a node with l needs at the least once its store is
// full: below it, the runtime would do little else than collect garbage.
func (l Limits) least() config.Size {
	return outsideHeap + baseHeap + config.Size(l.MaxIndicators)*perVerdict
}

// Peak is the most memory a node with l uses.
func (l Limits) Peak() config.Size {
	if l.MemoryLimit == 0 {
		return roundUp(freeBase + config.Size(l.MaxIndicators)*freePerVerdict)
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
	return l.Peak() <= total/100*MaxPercent && (l.MemoryLimit == 0 || l.least() <= l.MemoryLimit)
}

// Propose returns limits for a server with total memory that keep the node
// within SharePercent of it, and never more than the defaults. On a server
// too small for that, they are the least a node can work with.
func Propose(total config.Size) Limits {
	limit := total / 100 * SharePercent / config.MiB * config.MiB
	return For(max(limit, Least))
}

// Least is the least memory limit For makes a working node of.
var Least = roundUp(Limits{MaxIndicators: minVerdicts}.least())

// For returns the limits for a node that may use limit, which is at least
// Least, with never more than the default verdicts and blocks.
func For(limit config.Size) Limits {
	d := config.Default()
	verdicts := int((limit - outsideHeap - baseHeap) / perVerdict / verdictStep * verdictStep)
	verdicts = min(max(verdicts, minVerdicts), d.Store.MaxIndicators)
	return Limits{MemoryLimit: limit, MaxIndicators: verdicts, MaxEntries: min(verdicts, d.Enforce.MaxEntries)}
}

// String names the settings of l, e.g. for a next step.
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
