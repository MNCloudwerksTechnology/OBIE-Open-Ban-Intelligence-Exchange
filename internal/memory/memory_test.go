package memory

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

const mib = config.MiB

// TestPropose: on servers of every size the proposal stays within its share
// where a node can, fits, and is accepted by the configuration.
func TestPropose(t *testing.T) {
	for _, tt := range []struct {
		total    config.Size
		limit    config.Size
		verdicts int
	}{
		{512 * mib, 226 * mib, 5_000}, // no share left for a working node
		{967 * mib, 290 * mib, 26_000},
		{1968 * mib, 590 * mib, 124_000},
		{3900 * mib, 1170 * mib, 314_000},
	} {
		l := Propose(tt.total, 0)
		if l.MemoryLimit != tt.limit || l.MaxIndicators != tt.verdicts || l.MaxEntries != min(tt.verdicts, 100_000) {
			t.Errorf("Propose(%s) = %s", tt.total, l)
		}
	}
	for total := 256 * mib; total <= 64*1024*mib; total += 97 * mib {
		l := Propose(total, 0)
		if l.MaxIndicators < minVerdicts || l.MemoryLimit < config.MinMemoryLimit || l.least() > l.MemoryLimit || l.Heap() <= 0 {
			t.Fatalf("Propose(%s) = %s: the node cannot work with it", total, l)
		}
		if total >= 2*Least(0) && !l.Fits(total) {
			t.Fatalf("Propose(%s) = %s does not fit", total, l)
		}
		if total*SharePercent/100 >= Least(0) && l.Peak() > total*SharePercent/100 {
			t.Fatalf("Propose(%s) = %s is above its share", total, l)
		}
	}
}

func TestFits(t *testing.T) {
	d := config.Default()
	defaults := Of(&d)
	for _, tt := range []struct {
		name  string
		total config.Size
		l     Limits
		want  bool
	}{
		{"defaults on 1 GB", 967 * mib, defaults, false},
		{"defaults on 4 GB", 3900 * mib, defaults, false},
		{"defaults on 8 GB", 7900 * mib, defaults, true},
		{"few verdicts without a limit on 1 GB", 967 * mib, Limits{MaxIndicators: 50_000}, true},
		{"a limit above half the memory", 967 * mib, Limits{MemoryLimit: 600 * mib, MaxIndicators: 25_000}, false},
		{"no more connections than the default", 967 * mib, Limits{MemoryLimit: 290 * mib, MaxIndicators: 26_000, Connections: 128}, true},
		{"a limit too small for the connections", 967 * mib, Limits{MemoryLimit: 290 * mib, MaxIndicators: 26_000, Connections: 1500}, false},
		{"a limit with room for the connections", 1968 * mib, Limits{MemoryLimit: 577 * mib, MaxIndicators: 26_000, Connections: 1500}, true},
		{"many connections without a limit", 967 * mib, Limits{MaxIndicators: 50_000, Connections: 1500}, false},
		{"a limit too small for the verdicts", 16 * 1024 * mib, Limits{MemoryLimit: 290 * mib, MaxIndicators: 1_000_000}, false},
	} {
		if got := tt.l.Fits(tt.total); got != tt.want {
			t.Errorf("%s: Fits = %v, peak %s of %s", tt.name, got, tt.l.Peak(), tt.total)
		}
	}
}

func TestTotal(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	meminfo := write("meminfo", "MemTotal:         990208 kB\nMemFree: 1 kB\n")
	for _, tt := range []struct {
		name, meminfo, cgroup string
		want                  config.Size
	}{
		{"no cgroup limit", meminfo, filepath.Join(dir, "none"), 967 * mib},
		{"container", meminfo, write("limit", "536870912\n"), 512 * mib},
		{"container without a limit", meminfo, write("max", "max\n"), 967 * mib},
		{"no total", write("broken", "MemFree: 1 kB\n"), filepath.Join(dir, "none"), 0},
		{"no number", write("text", "MemTotal: many kB\n"), filepath.Join(dir, "none"), 0},
		{"no file", filepath.Join(dir, "none"), filepath.Join(dir, "none"), 0},
	} {
		got, err := total(tt.meminfo, tt.cgroup)
		if got != tt.want || (err == nil) != (tt.want > 0) {
			t.Errorf("%s: %d, %v; want %d", tt.name, got, err, tt.want)
		}
	}
	if n, err := Total(); err != nil || n < 64*mib {
		t.Errorf("Total = %s, %v", n, err)
	}
}

// TestOfConnections: the connections a hub is set up for are those it keeps, or
// those it admits if only that number was raised.
func TestOfConnections(t *testing.T) {
	for _, tt := range []struct {
		high, inbound, want int
		setting             string
	}{
		{128, 0, 0, ""},
		{64, 100, 0, ""},
		{1500, 0, 1500, "mesh.connections.high"},
		{1500, 2000, 1500, "mesh.connections.high"},
		{128, 2000, 2000, "mesh.connections.max_inbound"},
	} {
		cfg := config.Default()
		cfg.Mesh.Connections.High, cfg.Mesh.Connections.MaxInbound = tt.high, tt.inbound
		if l := Of(&cfg); l.Connections != tt.want || l.Setting != tt.setting {
			t.Errorf("high %d, max_inbound %d: %d connections of %q, want %d of %q", tt.high, tt.inbound, l.Connections, l.Setting, tt.want, tt.setting)
		}
	}
}

// TestAdvice: what the node advises fits, on servers of every size.
func TestAdvice(t *testing.T) {
	hub := func(limit config.Size, verdicts, connections int) Limits {
		return Limits{MemoryLimit: limit, MaxIndicators: verdicts, MaxEntries: min(verdicts, 100_000), Connections: connections, Setting: "mesh.connections.high"}
	}
	for _, tt := range []struct {
		name      string
		l         Limits
		total     config.Size
		set, more string
	}{
		{"a higher limit is enough", hub(290*mib, 26_000, 1500), 1968 * mib,
			"node.memory_limit: 577MiB, store.max_indicators: 26000 and enforce.max_entries: 26000", ""},
		{"fewer verdicts, too", hub(590*mib, 124_000, 1500), 1968 * mib,
			"node.memory_limit: 590MiB, store.max_indicators: 30000 and enforce.max_entries: 30000", ""},
		{"a large hub without a limit", hub(0, 1_000_000, 10_000), 7900 * mib,
			"node.memory_limit: 2370MiB, store.max_indicators: 31000 and enforce.max_entries: 31000", ""},
		{"too many connections for the server", hub(290*mib, 26_000, 1500), 967 * mib,
			"mesh.connections.high: 1300 (and mesh.connections.low below it), node.memory_limit: 471MiB, store.max_indicators: 5000 and enforce.max_entries: 5000",
			"for 1500 connections, use a server with at least 1GiB of memory"},
		{"unknown memory", hub(290*mib, 26_000, 1500), 0,
			"node.memory_limit: 577MiB, store.max_indicators: 26000 and enforce.max_entries: 26000", ""},
	} {
		if set, more := tt.l.advice(tt.total); set != tt.set || more != tt.more {
			t.Errorf("%s: advice = %q, %q\nwant %q, %q", tt.name, set, more, tt.set, tt.more)
		}
	}

	// Whoever follows the advice is not warned again.
	settings := regexp.MustCompile(`^(?:mesh\.connections\.high: (\d+) .*)?node\.memory_limit: (\S+), store\.max_indicators: (\d+) and`)
	for total := 460 * mib; total < 9000*mib; total += 13*mib + 123_457 {
		for _, connections := range []int{0, 150, 500, 1500, 10_000} {
			for _, limit := range []config.Size{0, 210 * mib, 290 * mib, 1500 * mib} {
				l := hub(limit, 26_000, connections)
				if l.Fits(total) {
					continue
				}
				set, _ := l.advice(total)
				m := settings.FindStringSubmatch(set)
				if m == nil {
					t.Fatalf("advice = %q", set)
				}
				if m[1] != "" {
					l.Connections, _ = strconv.Atoi(m[1])
				}
				if err := l.MemoryLimit.UnmarshalText([]byte(m[2])); err != nil {
					t.Fatal(err)
				}
				if l.MaxIndicators, _ = strconv.Atoi(m[3]); !l.Fits(total) {
					t.Fatalf("%d connections, limit %s: the advice for a server with %d bytes does not fit it: %s", connections, limit, total, set)
				}
			}
		}
	}
}

// TestConnectionsAreMeasured: the memory per connection is the one of the
// published measurement, and a hub needed no more than its limits say.
func TestConnectionsAreMeasured(t *testing.T) {
	data, err := os.ReadFile("../../documentation/operations/performance.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	_, table, ok := strings.Cut(doc, "One hub of two, over 3 minutes:")
	table, _, ended := strings.Cut(table, "The first hub is then killed")
	if !ok || !ended {
		t.Fatal("the table is gone")
	}
	rss := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^\| ([0-9,]+) \| (\d+) MiB \|`).FindAllStringSubmatch(table, -1) {
		if rss[m[1]], err = strconv.Atoi(m[2]); err != nil {
			t.Fatal(err)
		}
	}
	few, many := rss["100"], rss["1,000"]
	if few == 0 || many == 0 {
		t.Fatalf("read %v", rss)
	}
	if measured := config.Size(many-few) * mib / 900; perConnection < measured*98/100 || perConnection > measured*102/100 {
		t.Errorf("perConnection is %d bytes, measured were %d", perConnection, measured)
	}
	hour := regexp.MustCompile(`holding 27,000 verdicts \| (\d+) MiB \| (\d+) MiB \| (\d+) MiB`).FindStringSubmatch(doc)
	if hour == nil {
		t.Fatal("the measurement of an hour is gone")
	}
	for _, m := range hour[1:] {
		if n, _ := strconv.Atoi(m); config.Size(n)*mib > (Limits{MaxIndicators: 27_000, Connections: 1000}).Peak() {
			t.Errorf("a hub took %s MiB, more than the limits say", m)
		}
	}
}
