package audit

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testClock is a clock tests set.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// startLimited starts a Log with maxAge at path; its own checks do nothing
// new as long as the clock stands.
func startLimited(t *testing.T, path string, maxAge time.Duration, c *testClock) *Log {
	t.Helper()
	l := New(path, Options{Mode: func() string { return "enforce" }, Now: c.now, MaxAge: maxAge}, slog.New(slog.DiscardHandler))
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Stop(context.Background()) })
	return l
}

// allRecords returns every record in the directory of path, by file.
func allRecords(t *testing.T, path string) map[string][]*Entry {
	t.Helper()
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]*Entry{}
	for _, f := range files {
		name := filepath.Join(filepath.Dir(path), f.Name())
		out[f.Name()] = nil
		err := eachLine(name, func(line []byte) error {
			if e, ok := parseEntry(line); ok {
				out[f.Name()] = append(out[f.Name()], &e)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func about(addr string) Record {
	return Record{Action: ActionLocalReport, Indicator: ipv4(addr), Reason: "r"}
}

// line is an audit line at at, as an earlier run wrote it.
func line(at time.Time, addr string) string {
	return fmt.Sprintf(`{"@timestamp":%q,"event":{"kind":"event","module":"obie","dataset":"obie.audit","action":"local-report"},"source":{"ip":%q},"obie":{"indicator":"ipv4:%s","mode":"enforce"}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), addr, addr)
}

func writeFile(t *testing.T, path, text string, mod time.Time) {
	t.Helper()
	data := []byte(text)
	if filepath.Ext(path) == ".gz" {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write(data)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		data = b.Bytes()
	}
	if err := os.WriteFile(path, data, 0o640); err != nil { // #nosec G306 -- the mode the check keeps.
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

// TestMaxAgeRotates: the node keeps a record for most of the limit and never
// longer, in however many files, and in memory.
func TestMaxAgeRotates(t *testing.T) {
	const limit = 30 * 24 * time.Hour
	c := &testClock{t: t0}
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l := startLimited(t, path, limit, c)
	for range 2 * 90 {
		l.Write(about("203.0.113.7"))
		c.advance(12 * time.Hour)
		if err := l.applyMaxAge(context.Background(), c.now()); err != nil {
			t.Fatal(err)
		}
		oldest, files := c.now(), allRecords(t, path)
		for name, records := range files {
			for _, e := range records {
				if e.Time().Before(oldest) {
					oldest = e.Time()
				}
				if age := c.now().Sub(e.Time()); age >= limit {
					t.Fatalf("%s has a record of %s ago", name, age)
				}
			}
		}
		if age := c.now().Sub(oldest); c.now().Sub(t0) > limit && age < limit*7/8-24*time.Hour {
			t.Fatalf("the oldest record is of %s ago only", age)
		}
		if len(files) > segments+2 {
			t.Fatalf("%d files", len(files))
		}
	}
	for _, e := range l.tail {
		if e != nil && c.now().Sub(e.Time()) >= limit {
			t.Errorf("memory has a record from %s", e.Time())
		}
	}
}

// TestMaxAgeCleansOtherFiles: what logrotate moved away, or an earlier run
// left, is cleaned too, and other files are not touched.
func TestMaxAgeCleansOtherFiles(t *testing.T) {
	const limit = 10 * 24 * time.Hour
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	c := &testClock{t: t0}
	old, young := t0.Add(-limit), t0.Add(-limit/2)
	mixed := line(old, "203.0.113.1") + "not a record\n" + line(young, "203.0.113.2")
	for name, text := range map[string]string{
		"audit.jsonl.1":             mixed,
		"audit.jsonl.2.gz":          mixed,
		"audit.jsonl-20260901":      line(old, "203.0.113.1"),
		"audit-20260902.jsonl":      line(old, "203.0.113.1"),
		"audit.jsonl.3.gz":          line(young, "203.0.113.2"),
		"audit.jsonl":               mixed,
		"other.jsonl.1":             line(old, "203.0.113.1"),
		"audit.jsonl.bak":           line(old, "203.0.113.1"),
		"audit.jsonl.1" + tmpSuffix: line(old, "203.0.113.1"),
	} {
		writeFile(t, filepath.Join(dir, name), text, young)
	}
	writeFile(t, filepath.Join(dir, "audit.jsonl.4.xz"), "compressed", old)
	writeFile(t, filepath.Join(dir, "audit.jsonl.5.xz"), "compressed", young)
	l := startLimited(t, path, limit, c)
	if err := l.applyMaxAge(context.Background(), c.now()); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, records := range allRecords(t, path) {
		names = append(names, name)
		if name == "other.jsonl.1" || name == "audit.jsonl.bak" {
			continue
		}
		for _, e := range records {
			if !e.Time().Equal(young) {
				t.Errorf("%s still has a record from %s", name, e.Time())
			}
		}
	}
	slices.Sort(names)
	want := []string{"audit.jsonl", "audit.jsonl.1", "audit.jsonl.2.gz", "audit.jsonl.20260928T120000Z", "audit.jsonl.3.gz",
		"audit.jsonl.5.xz", "audit.jsonl.bak", "other.jsonl.1"}
	if !slices.Equal(names, want) {
		t.Errorf("files = %q, want %q", names, want)
	}
	if text := readFile(t, filepath.Join(dir, "audit.jsonl.1")); strings.Contains(text, "not a record") {
		t.Errorf("a line that belongs to a removed record is left:\n%s", text)
	}
	if info, err := os.Stat(filepath.Join(dir, "audit.jsonl.1")); err != nil || info.Mode().Perm() != 0o640 || !info.ModTime().Equal(young) {
		t.Errorf("rewritten file: %v, %v", info, err)
	}
	l.Write(about("203.0.113.9"))
	if got := allRecords(t, path)["audit.jsonl"]; len(got) != 1 {
		t.Errorf("records in the new file = %d, want 1", len(got))
	}
}

// TestNoMaxAge: without a limit the node leaves every file alone.
func TestNoMaxAge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	text := line(t0.Add(-10000*time.Hour), "203.0.113.1")
	writeFile(t, path, text, t0)
	writeFile(t, path+".1", text, t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	if err := l.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readFile(t, path) != text || readFile(t, path+".1") != text {
		t.Error("a file changed")
	}
}

// TestErase: the records about an address are gone from every file and from
// memory, all others stay, and the log goes on.
func TestErase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	c := &testClock{t: t0}
	old := t0.Add(-time.Hour)
	writeFile(t, path+".1", line(old, "203.0.113.7")+line(old, "203.0.113.70"), old)
	writeFile(t, path+".2.gz", line(old, "203.0.113.7")+line(old, "13.203.0.113"), old)
	writeFile(t, path+".3.gz", line(old, "203.0.113.7"), old)
	writeFile(t, path+".4.zst", "compressed", old)
	l := startLimited(t, path, 0, c)
	l.Write(about("203.0.113.7"))
	l.Write(about("203.0.113.70"))
	noted := about("198.51.100.1")
	noted.Note = "same as 203.0.113.7, see the ticket"
	l.Write(noted)
	l.Write(Record{Action: ActionOverrideSet, Indicator: cidr("203.0.113.0/24"), Reason: "r"})

	got, err := l.Erase(netip.MustParsePrefix("203.0.113.7/32"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Records != 5 || len(got.Unread) != 1 || !strings.Contains(got.Unread[0], ".4.zst") {
		t.Errorf("Erase = %+v", got)
	}
	l.Write(about("203.0.113.71"))
	files := allRecords(t, path)
	for name, records := range files {
		for _, e := range records {
			if e.Obie.Indicator == "ipv4:203.0.113.7" || strings.Contains(e.Obie.Note, "203.0.113.7") {
				t.Errorf("%s still has %+v", name, e)
			}
		}
	}
	if len(files["audit.jsonl"]) != 3 || len(files["audit.jsonl.1"]) != 1 || len(files["audit.jsonl.2.gz"]) != 1 {
		t.Errorf("other records are missing: %v", files)
	}
	if _, ok := files["audit.jsonl.3.gz"]; ok {
		t.Error("the file without a record left is still there")
	}
	if page := l.History(l.Mark(), nil, 100, all); page.Memory || len(page.Entries) != 3 {
		t.Errorf("history = %+v; want the 3 records left in the file", page)
	}
	for _, e := range l.tail {
		if e != nil && mentions([]byte(e.Obie.Indicator+" "+e.Obie.Note), netip.MustParsePrefix("203.0.113.7/32")) {
			t.Errorf("memory has %+v", e)
		}
	}
	if recent := l.Since(0, 100, all); len(recent.Entries) != 3 {
		t.Errorf("records left in memory = %d, want 3", len(recent.Entries))
	}
}

func TestMentions(t *testing.T) {
	for _, tc := range []struct {
		text, prefix string
		want         bool
	}{
		{"from 203.0.113.7", "203.0.113.7/32", true},
		{"203.0.113.7: failed", "203.0.113.7/32", true},
		{"203.0.113.7:22", "203.0.113.7/32", true},
		{"(203.0.113.7).", "203.0.113.7/32", true},
		{"ends with 203.0.113.7.", "203.0.113.7/32", true},
		{"203.0.113.70", "203.0.113.7/32", false},
		{"1203.0.113.7", "203.0.113.7/32", false},
		{"in 203.0.113.0/24", "203.0.113.7/32", false},
		{"in 203.0.113.0/24", "203.0.113.0/24", true},
		{"203.0.113.7", "203.0.113.0/24", true},
		{"ipv6:2001:db8::1", "2001:db8::1/128", true},
		{"[2001:db8::1]:443", "2001:db8::1/128", true},
		{"2001:0db8:0::1", "2001:db8::1/128", true},
		{"2001:db8::1", "2001:db8::/48", true},
		{"2001:db8::10", "2001:db8::1/128", false},
		{"at 12:30:05.7 abc", "2001:db8::/48", false},
	} {
		if got := mentions([]byte(tc.text), netip.MustParsePrefix(tc.prefix)); got != tc.want {
			t.Errorf("mentions(%q, %s) = %v", tc.text, tc.prefix, got)
		}
	}
}
