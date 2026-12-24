package memory

import (
	"os"
	"path/filepath"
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
		l := Propose(tt.total)
		if l.MemoryLimit != tt.limit || l.MaxIndicators != tt.verdicts || l.MaxEntries != min(tt.verdicts, 100_000) {
			t.Errorf("Propose(%s) = %s", tt.total, l)
		}
	}
	for total := 256 * mib; total <= 64*1024*mib; total += 97 * mib {
		l := Propose(total)
		if l.MaxIndicators < minVerdicts || l.MemoryLimit < config.MinMemoryLimit || l.least() > l.MemoryLimit || l.Heap() <= 0 {
			t.Fatalf("Propose(%s) = %s: the node cannot work with it", total, l)
		}
		if total >= 2*Least && !l.Fits(total) {
			t.Fatalf("Propose(%s) = %s does not fit", total, l)
		}
		if total*SharePercent/100 >= Least && l.Peak() > total*SharePercent/100 {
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
