package audit

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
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

// TestLinkedLog: if audit.path is a link, the file behind it is the one that
// is erased from and moved away, next to where it is, and the link stays.
func TestLinkedLog(t *testing.T) {
	const limit = 10 * 24 * time.Hour
	dir, elsewhere := t.TempDir(), t.TempDir()
	path, target := filepath.Join(dir, "audit.jsonl"), filepath.Join(elsewhere, "log.jsonl")
	writeFile(t, target, line(t0.Add(-time.Hour), "203.0.113.7")+line(t0.Add(-time.Hour), "203.0.113.8"), t0)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	c := &testClock{t: t0}
	l := startLimited(t, path, limit, c)
	if got, err := l.Erase(netip.MustParsePrefix("203.0.113.7/32")); err != nil || got.Records != 1 {
		t.Fatalf("Erase = %+v, %v", got, err)
	}
	if text := readFile(t, target); strings.Contains(text, "203.0.113.7\"") || !strings.Contains(text, "203.0.113.8") {
		t.Errorf("the file behind the link:\n%s", text)
	}
	for range 2 {
		c.advance(limit)
		if err := l.applyMaxAge(context.Background(), c.now()); err != nil {
			t.Fatal(err)
		}
	}
	l.Write(about("203.0.113.9"))
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link: %v, %v", info, err)
	}
	for name, records := range allRecords(t, target) {
		for _, e := range records {
			if e.Obie.Indicator != "ipv4:203.0.113.9" {
				t.Errorf("%s has %+v", name, e)
			}
		}
	}
	if got := allRecords(t, target)["log.jsonl"]; len(got) != 1 {
		t.Errorf("records in the new file = %d, want 1", len(got))
	}
}

// TestEraseWhileWriting: records written during an erasure are neither lost
// nor written twice, and whoever could read the file still can.
func TestEraseWhileWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFile(t, path, strings.Repeat(line(t0, "198.51.100.1"), 20000)+line(t0, "203.0.113.7"), t0)
	if err := os.Chmod(path, 0o664); err != nil { // #nosec G302 -- wider than the umask allows.
		t.Fatal(err)
	}
	l := startLimited(t, path, 0, &testClock{t: t0})
	stop, written := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				written <- n
				return
			default:
				l.Write(about("198.51.100.2"))
				n++
			}
		}
	}()
	got, err := l.Erase(netip.MustParsePrefix("203.0.113.7/32"))
	close(stop)
	n := <-written
	if err != nil || got.Records != 1 {
		t.Fatalf("Erase = %+v, %v", got, err)
	}
	counts := map[string]int{}
	for _, e := range allRecords(t, path)["audit.jsonl"] {
		counts[e.Obie.Indicator]++
	}
	if counts["ipv4:198.51.100.1"] != 20000 || counts["ipv4:198.51.100.2"] != n || len(counts) != 2 {
		t.Errorf("records = %v; want 20000 and the %d written meanwhile", counts, n)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o664 {
		t.Errorf("rewritten file: %v, %v", info, err)
	}
}

// TestEraseWhileMoved: a file logrotate moves while it is rewritten is not
// put back over the new one.
func TestEraseWhileMoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFile(t, path, line(t0, "203.0.113.7"), t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	moved := false
	n, err := l.rewriteCurrent(path, func([]byte) bool {
		if !moved {
			moved = true
			if err := os.Rename(path, path+".1"); err != nil {
				t.Error(err)
			}
			if err := l.Reopen(); err != nil {
				t.Error(err)
			}
			l.Write(about("203.0.113.8"))
		}
		return false
	})
	if n != 0 || err != nil {
		t.Errorf("rewriteCurrent = %d, %v", n, err)
	}
	files := allRecords(t, path)
	if len(files) != 2 || len(files["audit.jsonl"]) != 1 || files["audit.jsonl"][0].Obie.Indicator != "ipv4:203.0.113.8" {
		t.Errorf("files = %v", files)
	}
}

// TestRewriteWithAFasterWriter: for every line read two are written, so the
// end of the file is never reached. What was there at the start is rewritten,
// what came since follows as it is, and no line is looked at while records,
// and so blocks, wait. The first record written ends up on a line of its own
// where the file ended in a part of one.
func TestRewriteWithAFasterWriter(t *testing.T) {
	const erased, other = "203.0.113.7", "198.51.100.1"
	before := strings.Repeat(line(t0, erased)+line(t0, other), 500)
	for _, tc := range []struct {
		name, text  string
		lines, gone int
		kept        int // other's records from before
	}{
		{"whole lines", before, 1000, 500, 500},
		{"a part of a kept line at the end", before + line(t0, other)[:200], 1001, 500, 500},
		{"a part of a line that goes at the end", before + line(t0, erased)[:200], 1001, 501, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			writeFile(t, path, tc.text, t0)
			l := startLimited(t, path, 0, &testClock{t: t0.Add(time.Hour)})
			seen := 0
			n, err := l.rewriteCurrent(path, func(text []byte) bool {
				if seen++; seen > tc.lines {
					return true // no more records: an endless loop would not end the test
				}
				l.Write(about(erased))
				l.Write(about(other))
				return !mentions(text, netip.MustParsePrefix(erased+"/32"))
			})
			if n != tc.gone || err != nil {
				t.Fatalf("rewriteCurrent = %d, %v; want %d records gone", n, err, tc.gone)
			}
			if seen != tc.lines {
				t.Errorf("%d lines were read, want the %d from before", seen, tc.lines)
			}
			l.Write(about(other))
			old, added := map[string]int{}, map[string]int{}
			for _, e := range allRecords(t, path)["audit.jsonl"] {
				if e.Time().Equal(t0) {
					old[e.Obie.Indicator]++
				} else {
					added[e.Obie.Indicator]++
				}
			}
			if old["ipv4:"+erased] != 0 || old["ipv4:"+other] != tc.kept {
				t.Errorf("records from before = %v, want %d of %s only", old, tc.kept, other)
			}
			if added["ipv4:"+erased] != tc.lines || added["ipv4:"+other] != tc.lines+1 {
				t.Errorf("records written meanwhile = %v, want all %d and %d", added, tc.lines, tc.lines+1)
			}
			if strings.Contains(readFile(t, path), "\n\n") {
				t.Error("the file has an empty line")
			}
		})
	}
}

// TestAnotherStep: a rewrite goes on following the records written meanwhile
// only while that leaves less to copy at the end.
func TestAnotherStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n, last int64
		want    bool
	}{
		{"first step", 10 << 20, math.MaxInt64, true},
		{"catching up", 5 << 20, 10 << 20, true},
		{"caught up", fewBytes, 10 << 20, false},
		{"as fast as the copy", 10 << 20, 10 << 20, false},
		{"faster than the copy", 20 << 20, 10 << 20, false},
	} {
		if got := another(tc.n, tc.last); got != tc.want {
			t.Errorf("%s: another(%d, %d) = %v", tc.name, tc.n, tc.last, got)
		}
	}
}

// TestSearchWithAFasterWriter: the search, with which an erasure and a check
// of the age begin, ends where the file did when it began.
func TestSearchWithAFasterWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFile(t, path, strings.Repeat(line(t0, "198.51.100.1"), 1000), t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	seen := 0
	found, err := contains(path, func([]byte) bool {
		l.Write(about("198.51.100.2"))
		l.Write(about("198.51.100.2"))
		seen++
		return seen > 1000 // an endless search would not end the test
	})
	if found || err != nil || seen != 1000 {
		t.Errorf("contains = %v, %v after %d lines, want the 1000 from before", found, err, seen)
	}
}

// TestEraseOfAnAddressBeingWritten: records about the address keep arriving
// while it is erased; every one from before the erasure goes.
func TestEraseOfAnAddressBeingWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	const before = 5000
	writeFile(t, path, strings.Repeat(line(t0, "203.0.113.7"), before), t0)
	l := startLimited(t, path, 0, &testClock{t: t0.Add(time.Hour)})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					l.Write(about("203.0.113.7"))
				}
			}
		})
	}
	got, err := l.Erase(netip.MustParsePrefix("203.0.113.7/32"))
	close(stop)
	wg.Wait()
	if err != nil || got.Records < before {
		t.Fatalf("Erase = %+v, %v; want at least the %d records from before", got, err, before)
	}
	for _, e := range allRecords(t, path)["audit.jsonl"] {
		if e.Time().Equal(t0) {
			t.Fatal("a record from before the erasure is left")
		}
	}
}

// TestEraseWhileTruncated: a file that logrotate copies and empties while it
// is rewritten is not put back; the copy is one of the files moved away.
func TestEraseWhileTruncated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFile(t, path, line(t0, "203.0.113.7")+line(t0, "203.0.113.8"), t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	n, err := l.rewriteCurrent(path, func([]byte) bool {
		if err := os.Truncate(path, 0); err != nil {
			t.Error(err)
		}
		return true
	})
	if n != 0 || err != nil {
		t.Errorf("rewriteCurrent = %d, %v", n, err)
	}
	if text := readFile(t, path); text != "" {
		t.Errorf("the emptied file has\n%s", text)
	}
}

// indicators counts the records in every file next to path, by indicator.
func indicators(t *testing.T, path string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, records := range allRecords(t, path) {
		for _, e := range records {
			counts[strings.TrimPrefix(e.Obie.Indicator, "ipv4:")]++
		}
	}
	return counts
}

// TestMovedLogStillWritten: logrotate has moved the log, and the node writes on
// to the moved file until it is told to reopen the log. Whatever rewrites that
// file meanwhile, no record is lost.
func TestMovedLogStillWritten(t *testing.T) {
	const erased, old, before, after = "203.0.113.7", "203.0.113.6", "198.51.100.1", "198.51.100.2"
	const limit = 10 * 24 * time.Hour
	erase := func(t *testing.T, l *Log) {
		if got, err := l.Erase(netip.MustParsePrefix(erased + "/32")); err != nil || got.Records != 1 {
			t.Errorf("Erase = %+v, %v; want 1 record", got, err)
		}
	}
	for _, tt := range []struct {
		name    string
		text    string
		create  bool // logrotate made a new file already
		maxAge  time.Duration
		rewrite func(*testing.T, *Log)
		want    map[string]int
	}{
		{"erasure", line(t0, erased) + line(t0, before), false, 0, erase, map[string]int{before: 1, after: 2}},
		{"erasure, new file made", line(t0, erased) + line(t0, before), true, 0, erase, map[string]int{before: 1, after: 2}},
		{"erasure of every record", line(t0, erased), true, 0, erase, map[string]int{after: 2}},
		{"retention limit", line(t0.Add(-limit), old) + line(t0, before), true, limit, func(t *testing.T, l *Log) {
			if err := l.applyMaxAge(context.Background(), t0); err != nil {
				t.Error(err)
			}
		}, map[string]int{before: 1, after: 2}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			writeFile(t, path, tt.text, t0)
			l := New(path, Options{Mode: func() string { return "enforce" }, Now: func() time.Time { return t0 }, MaxAge: tt.maxAge},
				slog.New(slog.DiscardHandler))
			f, readErr, err := l.open(path)
			if err != nil {
				t.Fatal(err)
			}
			l.use(f, readErr) // without the checks Start begins
			t.Cleanup(func() { _ = l.Stop(context.Background()) })
			if err := os.Rename(path, path+".1"); err != nil {
				t.Fatal(err)
			}
			if tt.create {
				writeFile(t, path, "", t0)
			}
			tt.rewrite(t, l)
			l.Write(about(after))
			if err := l.Reopen(); err != nil {
				t.Fatal(err)
			}
			l.Write(about(after))
			if got := indicators(t, path); !maps.Equal(got, tt.want) || l.lost != 0 {
				t.Errorf("records = %v and %d lost, want %v", got, l.lost, tt.want)
			}
			if got := allRecords(t, path); len(got["audit.jsonl"]) != 1 {
				t.Errorf("files = %v, want one record in the new log", got)
			}
		})
	}
}

// TestMovedWhileErased: logrotate moves the log while it is rewritten, and the
// node is not told before the erasure ended.
func TestMovedWhileErased(t *testing.T) {
	const erased, other = "203.0.113.7", "198.51.100.1"
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFile(t, path, line(t0, erased)+line(t0, other), t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	n, err := l.rewriteCurrent(path, func(text []byte) bool {
		if err := os.Rename(path, path+".1"); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		return !mentions(text, netip.MustParsePrefix(erased+"/32"))
	})
	if n != 0 || err != nil {
		t.Fatalf("rewriteCurrent = %d, %v", n, err)
	}
	if got, err := l.Erase(netip.MustParsePrefix(erased + "/32")); err != nil || got.Records != 1 {
		t.Errorf("Erase = %+v, %v", got, err)
	}
	l.Write(about(other))
	if err := l.Reopen(); err != nil {
		t.Fatal(err)
	}
	if got := indicators(t, path); got[erased] != 0 || got[other] != 2 {
		t.Errorf("records = %v, want 2 of %s", got, other)
	}
}

// TestShiftedWhileErased: logrotate moves every file on by one while an old one
// is rewritten. The rewritten copy takes the place of no other file, and the
// address is found where the file went.
func TestShiftedWhileErased(t *testing.T) {
	const erased, other = "203.0.113.7", "198.51.100.1"
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFile(t, path, line(t0, other), t0)
	writeFile(t, path+".1", line(t0, erased)+line(t0, other), t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	shifted := false
	_, err := l.rewriteMoved(path+".1", func(text []byte) bool {
		if !shifted {
			shifted = true
			for _, move := range [][2]string{{path + ".1", path + ".2"}, {path, path + ".1"}} {
				if err := os.Rename(move[0], move[1]); err != nil {
					t.Error(err)
				}
			}
		}
		return !mentions(text, netip.MustParsePrefix(erased+"/32"))
	})
	if !errors.Is(err, errMoved) {
		t.Errorf("rewriteMoved = %v, want errMoved", err)
	}
	if got, err := l.Erase(netip.MustParsePrefix(erased + "/32")); err != nil || got.Records != 1 {
		t.Errorf("Erase = %+v, %v", got, err)
	}
	l.Write(about(other))
	if got := indicators(t, path); got[erased] != 0 || got[other] != 3 {
		t.Errorf("records = %v, want 3 of %s", got, other)
	}
}

// TestSearchAgainAfterAMove: logrotate moves the file with the address on before
// the erasure comes to it, or between finding the address and rewriting the
// file. The erasure does not take the address for gone.
func TestSearchAgainAfterAMove(t *testing.T) {
	const erased, other = "203.0.113.7", "198.51.100.1"
	p := netip.MustParsePrefix(erased + "/32")
	for _, trigger := range []string{other, erased} {
		t.Run("while reading "+trigger, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			writeFile(t, path+".1", line(t0, other), t0)
			writeFile(t, path+".2", line(t0, erased), t0)
			l := startLimited(t, path, 0, &testClock{t: t0})
			moved := false
			n, _, err := l.eraseMoved(func(text []byte) bool {
				if !moved && strings.Contains(string(text), trigger) {
					moved = true
					if err := os.Rename(path+".2", path+".3"); err != nil {
						t.Error(err)
					}
				}
				return mentions(text, p)
			})
			if n != 0 || !errors.Is(err, errMoved) {
				t.Errorf("eraseMoved = %d, %v; want errMoved", n, err)
			}
			if got, err := l.Erase(p); err != nil || got.Records != 1 {
				t.Errorf("Erase = %+v, %v", got, err)
			}
			if got := indicators(t, path); got[erased] != 0 || got[other] != 1 {
				t.Errorf("records = %v", got)
			}
		})
	}
}

// TestReopenWhileErasing: reloads, which open the log again, and rotations
// happen all the time while addresses are erased; no record is lost.
func TestReopenWhileErasing(t *testing.T) {
	const erased, other = "203.0.113.7", "198.51.100.1"
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l := startLimited(t, path, 0, &testClock{t: t0})
	l.Write(about(other))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(f func(i int)) {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					f(i)
				}
			}
		})
	}
	written := 1
	loop(func(int) { l.Write(about(other)); written++; time.Sleep(20 * time.Microsecond) })
	loop(func(i int) {
		if i%8 == 0 && i < 80 { // logrotate, which tells the node a little later
			if err := os.Rename(path, fmt.Sprintf("%s.%d", path, i+1)); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
			time.Sleep(time.Millisecond)
		}
		if err := l.Reopen(); err != nil {
			t.Error(err)
		}
	})
	for range 40 {
		l.Write(about(erased))
		if _, err := l.Erase(netip.MustParsePrefix(erased + "/32")); err != nil && !errors.Is(err, errMoved) {
			t.Error(err)
		}
	}
	close(stop)
	wg.Wait()
	if got := indicators(t, path)[other]; got != written || l.lost != 0 {
		t.Errorf("%d records, want the %d written; %d counted as lost", got, written, l.lost)
	}
}
