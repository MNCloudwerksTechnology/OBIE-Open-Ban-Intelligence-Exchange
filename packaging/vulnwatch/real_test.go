//go:build vulnwatch

package main

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The release of the test is built with a version of golang.org/x/text that
// has a known vulnerability, and calls the vulnerable function.
const (
	knownVulnerability = "GO-2021-0113"
	vulnerableProgram  = `package main

import "golang.org/x/text/language"

func main() { _, _, _ = language.ParseAcceptLanguage("en") }
`
	vulnerableModule = `module example.org/vulnerable

go 1.21

require golang.org/x/text v0.3.5
`
)

// TestScanReportsKnownVulnerableModule publishes a release with a known
// vulnerable module and scans it with the real scanners, twice, without any
// change in between but the vulnerability databases: with a database from
// before the vulnerability was known the scan is clean, with the public ones
// it opens an issue.
func TestScanReportsKnownVulnerableModule(t *testing.T) {
	tools := map[string]string{}
	for _, name := range []string{"GOVULNCHECK", "OSV_SCANNER", "CRANE"} {
		if tools[name] = os.Getenv(name); tools[name] == "" {
			t.Fatalf("%s is not set; run the check with make vuln-watch-check", name)
		}
	}
	w := newWorld(t)
	source := t.TempDir()
	for name, text := range map[string]string{"go.mod": vulnerableModule, "main.go": vulnerableProgram} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := func(env []string, name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...) // #nosec G204 G702 -- go and the pinned crane.
		cmd.Dir = source
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
	}
	registry := startRegistry(t, tools["CRANE"])
	image := registry + "/acme/obie"
	command(nil, "go", "mod", "tidy")
	built := map[string]map[string][]byte{}
	var platformImages []string
	for _, arch := range platforms {
		command([]string{"GOOS=linux", "GOARCH=" + arch, "CGO_ENABLED=0"}, "go", "build", "-trimpath", "-ldflags", "-s -w -buildid=", "-o", "obied", ".")
		program, err := os.ReadFile(filepath.Join(source, "obied")) // #nosec G304 -- the test's own file.
		if err != nil {
			t.Fatal(err)
		}
		built[arch] = map[string][]byte{"obied": program, "obiectl": program}
		command(nil, "tar", "-cf", "layer.tar", "obied")
		tag := image + ":" + arch
		command(nil, tools["CRANE"], "append", "-f", "layer.tar", "-t", tag)
		command(nil, tools["CRANE"], "mutate", "--set-platform", "linux/"+arch, "-t", tag, tag)
		platformImages = append(platformImages, "-m", tag)
	}
	command(nil, tools["CRANE"], append([]string{"index", "append", "-t", image + ":0.1.0"}, platformImages...)...)
	w.forge.publish(t, "v0.1.0", built)

	// A database that does not know the vulnerability yet. osv-scanner has
	// no such switch, so a stand-in says "nothing found" for it.
	before := filepath.Join(t.TempDir(), "index")
	if err := os.Mkdir(before, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"db.json": `{"modified": "2021-01-01T00:00:00Z"}`, "modules.json": "[]", "vulns.json": "[]"} {
		if err := os.WriteFile(filepath.Join(before, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scanners := []string{"-image", image, "-govulncheck", tools["GOVULNCHECK"], "-crane", tools["CRANE"]}
	if code, out := w.scan(append(scanners, "-govulncheck-db", "file://"+filepath.Dir(before))...); code != 0 {
		t.Fatalf("before the vulnerability was known: exit %d\n%s", code, out)
	}

	code, out := w.scan(append(scanners, "-osv-scanner", tools["OSV_SCANNER"])...)
	if code != exitUnassessed || !strings.Contains(out, "| "+knownVulnerability+" | 0.1.0 | **none yet** |") {
		t.Fatalf("exit %d, want %d and %s\n%s", code, exitUnassessed, knownVulnerability, out)
	}
	for _, issue := range w.forge.allIssues() {
		body, _ := issue["body"].(string)
		if issue["title"] != issueTitle(finding{id: knownVulnerability}) {
			continue
		}
		for _, file := range []string{"obied (linux/amd64)", "obiectl (linux/arm64)", "image (linux/amd64)", "image (linux/arm64)"} {
			if !strings.Contains(body, file) {
				t.Errorf("the issue does not name %s:\n%s", file, body)
			}
		}
		return
	}
	t.Errorf("no issue for %s: %v", knownVulnerability, w.forge.allIssues())
}

// startRegistry starts a registry on this machine and returns its address.
func startRegistry(t *testing.T, crane string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	_ = l.Close()
	cmd := exec.Command(crane, "registry", "serve", "--address", address) // #nosec G204 G702 -- the pinned crane.
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for range 100 {
		if resp, err := http.Get("http://" + address + "/v2/"); err == nil { // #nosec G107 -- the registry just started.
			_ = resp.Body.Close()
			return address
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the registry does not answer")
	return ""
}
