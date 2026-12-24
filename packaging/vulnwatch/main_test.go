package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The scanners of the tests print what the real ones print about a program
// with a vulnerable golang.org/x/net: govulncheck and osv-scanner name it
// differently, and the image adds a package of its base.
const (
	vulnerable = `{"config": {"scanner_name": "govulncheck"}}
{"osv": {"id": "GO-2099-0001", "aliases": ["CVE-2099-1", "GHSA-aaaa-bbbb-cccc"]}}
{"osv": {"id": "GO-2099-0002", "aliases": ["CVE-2099-2"]}}
{"finding": {"osv": "GO-2099-0001", "fixed_version": "v0.60.0", "trace": [{"module": "golang.org/x/net", "version": "v0.57.0"}]}}`
	clean          = `{"config": {"scanner_name": "govulncheck"}}`
	vulnerableBase = `{"results": [{"packages": [
{"package": {"name": "golang.org/x/net", "version": "0.57.0"}, "groups": [{"ids": ["GHSA-aaaa-bbbb-cccc"], "aliases": ["CVE-2099-1"]}]},
{"package": {"name": "tzdata", "version": "2026a"}, "groups": [{"ids": ["DLA-9999-1"], "aliases": ["DLA-9999-1"]}]}]}]}`
	cleanImage = `{"results": []}`
)

// world is a forge with releases, scanners that print what the test says,
// and the files of the repository.
type world struct {
	t     *testing.T
	forge *fakeForge
	dir   string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, forge: newFakeForge(t), dir: t.TempDir()}
	w.write("SECURITY.md", "| Version | Supported |\n|---|---|\n| 0.1.x | yes: patches |\n| 0.0.x | no |\n", 0o600)
	w.scanners(clean, 0, cleanImage, 0)
	w.write("crane", "#!/bin/sh\n[ \"$1 $2\" = 'pull --platform' ] && echo image >\"$5\"\n", 0o700)
	return w
}

func (w *world) write(name, text string, mode os.FileMode) string {
	w.t.Helper()
	path := filepath.Join(w.dir, name)
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (w *world) scanners(govulncheck string, code int, osv string, osvCode int) {
	w.t.Helper()
	w.write("govulncheck.out", govulncheck, 0o600)
	w.write("osv.out", osv, 0o600)
	w.write("govulncheck", "#!/bin/sh\ncat \"$0.out\"\nexit "+strconv.Itoa(code)+"\n", 0o700)
	w.write("osv", "#!/bin/sh\ncat \"$0.out\"\nexit "+strconv.Itoa(osvCode)+"\n", 0o700)
}

func (w *world) publish(tag string) {
	program := map[string][]byte{"obied": []byte("obied " + tag), "obiectl": []byte("obiectl " + tag)}
	w.forge.publish(w.t, tag, map[string]map[string][]byte{"amd64": program, "arm64": program})
}

func (w *world) run(args ...string) (int, string) {
	w.t.Helper()
	var out bytes.Buffer
	code := run(context.Background(), args, &out, &out)
	return code, out.String()
}

func (w *world) scan(args ...string) (int, string) {
	w.t.Helper()
	w.t.Setenv("TOKEN", "secret")
	path := func(name string) string { return filepath.Join(w.dir, name) }
	return w.run(append([]string{"scan", "-api", w.forge.url, "-repo", repo, "-image", "registry.example/obie", "-issues", "-summary", "",
		"-policy", path("SECURITY.md"), "-assessments", path("vex.json"),
		"-govulncheck", path("govulncheck"), "-osv-scanner", path("osv"), "-crane", path("crane")}, args...)...)
}

// TestScanTellsTheMaintainerOnce takes one finding through its life: a clean
// scan, a new entry in the databases without any change in the repository,
// repeated scans, the issue closed too early, the assessment.
func TestScanTellsTheMaintainerOnce(t *testing.T) {
	w := newWorld(t)
	w.publish("v0.1.0")
	if code, out := w.scan(); code != 0 || !strings.Contains(out, "No known vulnerability") {
		t.Fatalf("clean scan: exit %d\n%s", code, out)
	}

	w.scanners(vulnerable, 0, vulnerableBase, 1)
	for range 2 {
		code, out := w.scan("-assignee", "maintainer")
		if code != exitUnassessed {
			t.Fatalf("exit %d, want %d\n%s", code, exitUnassessed, out)
		}
	}
	issues := w.forge.allIssues()
	if len(issues) != 2 {
		t.Fatalf("%d issues, want one for each of the two findings: %v", len(issues), issues)
	}
	title, _ := issues[1]["title"].(string)
	body, _ := issues[1]["body"].(string)
	if !strings.Contains(title, "GO-2099-0001") {
		t.Errorf("title %q", title)
	}
	for _, want := range []string{"CVE-2099-1", "obied (linux/amd64)", "obiectl (linux/arm64)", "image (linux/arm64)", "`golang.org/x/net 0.57.0`", "v0.60.0", "-versions 0.1.0"} {
		if !strings.Contains(body, want) {
			t.Errorf("the issue does not name %q:\n%s", want, body)
		}
	}
	if issues[1]["assignees"] == nil {
		t.Error("the issue is assigned to nobody")
	}

	w.forge.mu.Lock()
	w.forge.issues[1]["state"] = "closed"
	w.forge.mu.Unlock()
	w.scan()
	if issues = w.forge.allIssues(); len(issues) != 2 || issues[1]["state"] != "open" {
		t.Errorf("an issue closed without an assessment is not open again: %v", issues)
	}

	vex := filepath.Join(w.dir, "vex.json")
	if code, out := w.run("assess", "-assessments", vex, "-id", "CVE-2099-1", "-versions", "0.1.0", "-status", "not_affected",
		"-justification", "vulnerable_code_not_in_execute_path", "-reason", "OBIE serves no HTTP/2."); code != 0 {
		t.Fatalf("assess: exit %d\n%s", code, out)
	}
	if code, out := w.scan(); code != exitUnassessed || !strings.Contains(out, "| GO-2099-0001 | 0.1.0 | not_affected |") {
		t.Errorf("one of two assessed: exit %d\n%s", code, out)
	}
	if code, out := w.run("assess", "-assessments", vex, "-id", "DLA-9999-1", "-versions", "0.1.0", "-status", "affected", "-action", "Upgrade to 0.1.1."); code != 0 {
		t.Fatalf("assess: exit %d\n%s", code, out)
	}
	if code, out := w.scan(); code != 0 || !strings.Contains(out, "| DLA-9999-1 | 0.1.0 | affected |") {
		t.Errorf("both assessed: exit %d\n%s", code, out)
	}

	// The next version is another question.
	w.publish("v0.1.1")
	if code, out := w.scan(); code != exitUnassessed || !strings.Contains(out, "| DLA-9999-1 | 0.1.1 | **none yet** |") {
		t.Errorf("a new version with an old finding: exit %d\n%s", code, out)
	}
	if code, out := w.run("assess", "-assessments", vex, "-id", "DLA-9999-1", "-versions", "0.1.1", "-status", "fixed"); code != 0 {
		t.Fatalf("assess: exit %d\n%s", code, out)
	}
	if code, out := w.scan(); code != exitUnassessed || !strings.Contains(out, "| DLA-9999-1 | 0.1.1 | **recorded as fixed, but found** |") {
		t.Errorf("found in a version recorded as fixed: exit %d\n%s", code, out)
	}
}

// TestScanCoversSupportedReleases checks what is scanned: every published
// final release of a supported line.
func TestScanCoversSupportedReleases(t *testing.T) {
	w := newWorld(t)
	if code, out := w.scan(); code != 0 || !strings.Contains(out, "Nothing scanned: no release of a supported version (0.1.x)") {
		t.Errorf("no release: exit %d\n%s", code, out)
	}
	for _, tag := range []string{"v0.0.9", "v0.1.0-rc.1", "v0.1.0", "v0.1.1", "v0.2.0", "website-v0.1.0"} {
		w.publish(tag)
	}
	w.publish("v0.1.2")
	w.forge.mu.Lock()
	w.forge.releases[len(w.forge.releases)-1].Draft = true
	w.forge.mu.Unlock()
	if code, out := w.scan(); code != 0 || !strings.Contains(out, "amd64 and arm64: 0.1.0, 0.1.1.") {
		t.Errorf("exit %d, want 0.1.0 and 0.1.1 scanned\n%s", code, out)
	}
}

// TestScanFailsLoudly checks that a scan that could not look at everything
// never passes for a clean one.
func TestScanFailsLoudly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		breaks func(*world)
		want   string
	}{
		{"govulncheck fails", func(w *world) { w.scanners(clean, 1, cleanImage, 0) }, "govulncheck"},
		{"govulncheck prints nothing", func(w *world) { w.scanners("", 0, cleanImage, 0) }, "printed no result"},
		{"osv-scanner fails", func(w *world) { w.scanners(clean, 0, cleanImage, 9) }, "osv"},
		{"osv-scanner prints no result", func(w *world) { w.scanners(clean, 0, "{}", 0) }, "printed no result"},
		{"no image", func(w *world) { w.write("crane", "#!/bin/sh\necho denied >&2\nexit 1\n", 0o700) }, "denied"},
		{"no policy", func(w *world) { w.write("SECURITY.md", "nothing\n", 0o600) }, "names no supported version"},
		{"damaged archive", func(w *world) {
			w.forge.files["v0.1.0/obie-0.1.0-linux-arm64.tar.gz"] = []byte("damaged")
		}, "does not match SHA256SUMS"},
		{"missing archive", func(w *world) {
			w.forge.releases[0].Assets = w.forge.releases[0].Assets[:0]
		}, "has no file SHA256SUMS"},
		{"invalid assessments", func(w *world) { w.write("vex.json", "{}", 0o600) }, "not an OpenVEX document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.publish("v0.1.0")
			w.forge.mu.Lock()
			tc.breaks(w)
			w.forge.mu.Unlock()
			code, out := w.scan()
			if code != exitFailed || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want %d and %q\n%s", code, exitFailed, tc.want, out)
			}
			if strings.Contains(out, "No known vulnerability") {
				t.Errorf("an incomplete scan passes for a clean one:\n%s", out)
			}
		})
	}
}

// TestBrokenReleaseHidesNoFinding checks that the maintainer hears of what was
// found although one release and one scanner cannot be used, for as long as
// that lasts.
func TestBrokenReleaseHidesNoFinding(t *testing.T) {
	w := newWorld(t)
	w.publish("v0.1.0")
	w.publish("v0.1.1")
	w.scanners(vulnerable, 0, "", 9)
	w.forge.mu.Lock()
	w.forge.releases[0].Assets = nil
	w.forge.mu.Unlock()
	code, out := w.scan()
	if code != exitFailed {
		t.Errorf("exit %d, want %d", code, exitFailed)
	}
	for _, want := range []string{"**Incomplete:**", "release 0.1.0: the release has no file SHA256SUMS", "image for linux/arm64", "| GO-2099-0001 | 0.1.1 | **none yet** |"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not contain %q:\n%s", want, out)
		}
	}
	if issues := w.forge.allIssues(); len(issues) != 1 {
		t.Errorf("issues = %v, want one for GO-2099-0001", issues)
	}
}

// TestIssuesOfOthersDoNotCount checks that nobody silences a finding by
// opening an issue with its title first, and that an assignee the forge
// refuses costs no issue.
func TestIssuesOfOthersDoNotCount(t *testing.T) {
	w := newWorld(t)
	w.publish("v0.1.0")
	w.scanners(vulnerable, 0, cleanImage, 0)
	w.forge.refuseAssignee = true
	w.forge.issues = []map[string]any{{
		"number": 1, "state": "closed", "title": issueTitle(finding{id: "GO-2099-0001"}),
		"user": map[string]any{"login": "mallory"},
	}}
	if code, out := w.scan("-assignee", "acme"); code != exitUnassessed {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if issues := w.forge.allIssues(); len(issues) != 2 || issues[0]["state"] != "closed" || issues[1]["state"] != "open" {
		t.Errorf("issues = %v, want one of the scan's own", issues)
	}
}

func TestSchedule(t *testing.T) {
	now := time.Now()
	run := func(age time.Duration, conclusion string) map[string]any {
		return map[string]any{"conclusion": conclusion, "created_at": now.Add(-age).Format(time.RFC3339), "html_url": "https://example.org/run"}
	}
	workflow := func(state string, age time.Duration) map[string]any {
		return map[string]any{"state": state, "created_at": now.Add(-age).Format(time.RFC3339)}
	}
	const month = 30 * 24 * time.Hour
	for _, tc := range []struct {
		name     string
		workflow map[string]any
		onBranch bool
		runs     []map[string]any
		code     int
		want     string
	}{
		{"not released yet", nil, false, nil, 0, "not on the default branch yet"},
		{"on the branch but unknown", nil, true, nil, exitFailed, "does not know it"},
		{"runs", workflow("active", month), true, []map[string]any{run(time.Hour, "success")}, 0, "the scheduled scan runs"},
		{"runs and finds something", workflow("active", month), true, []map[string]any{run(time.Hour, "failure")}, 0, "the scheduled scan runs"},
		{"just added", workflow("active", time.Hour), true, nil, 0, "never ran"},
		{"never ran", workflow("active", month), true, nil, exitFailed, "the scheduled scan stopped"},
		{"stopped", workflow("active", month), true, []map[string]any{run(48*time.Hour, "success")}, exitFailed, "gh workflow enable"},
		{"only timed out lately", workflow("active", month), true, []map[string]any{run(time.Hour, "timed_out"), run(48*time.Hour, "success")}, exitFailed, "stopped"},
		{"switched off", workflow("disabled_inactivity", month), true, []map[string]any{run(time.Hour, "success")}, exitFailed, "disabled_inactivity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.forge.workflow, w.forge.runs, w.forge.onBranch = tc.workflow, tc.runs, tc.onBranch
			code, out := w.run("schedule", "-api", w.forge.url, "-repo", repo)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want %d and %q\n%s", code, tc.code, tc.want, out)
			}
		})
	}
}
