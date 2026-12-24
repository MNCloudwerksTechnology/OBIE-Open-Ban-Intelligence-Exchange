package packaging_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/testrights"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// fakeForge is a minimal release API of GitHub or Gitea: one repository with
// one release, looked up by tag or, as a draft, found in the list only, as on
// GitHub; created, given assets and changed.
type fakeForge struct {
	gitea bool
	tag   string

	mu sync.Mutex
	// lookupStatus, if set, is the status of every release lookup.
	lookupStatus int
	url          string
	release      map[string]any // nil until created
	created      map[string]any // body of the create request
	uploaded     map[string]string
	// changed holds the bodies of the requests that changed the release.
	changed []map[string]any
	// newer, if set, is the tag of another published release.
	newer string
}

func newFakeForge(t *testing.T, gitea bool) *fakeForge {
	f := &fakeForge{gitea: gitea, tag: "v1.2.3", uploaded: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.mu.Lock() // the server may already be serving
	f.url = srv.URL
	f.mu.Unlock()
	return f
}

func (f *fakeForge) apiPrefix() string {
	if f.gitea {
		return "/api/v1"
	}
	return "/api"
}

func (f *fakeForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "token secret" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	repo := f.apiPrefix() + "/repos/acme/obie/releases"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == repo+"/tags/"+f.tag:
		if f.lookupStatus != 0 {
			http.Error(w, "lookup failed", f.lookupStatus)
			return
		}
		if f.release == nil || f.release["draft"] == true {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(f.view())
	case r.Method == http.MethodGet && r.URL.Path == repo:
		list := []map[string]any{{"id": 7, "tag_name": "v0.0.1", "draft": false}}
		if f.newer != "" {
			list = append(list, map[string]any{"id": 8, "tag_name": f.newer, "draft": false})
		}
		if f.release != nil {
			list = append(list, f.view())
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == http.MethodPost && r.URL.Path == repo:
		if err := json.NewDecoder(r.Body).Decode(&f.created); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.release = maps.Clone(f.created)
		f.release["id"] = 42
		f.release["upload_url"] = f.url + "/uploads/42/assets{?name,label}"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(f.view())
	case r.Method == http.MethodPatch && r.URL.Path == repo+"/42":
		var change map[string]any
		if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.changed = append(f.changed, change)
		maps.Copy(f.release, change)
		_ = json.NewEncoder(w).Encode(f.view())
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/"):
		data, ok := f.uploaded[strings.TrimPrefix(r.URL.Path, "/files/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, data)
	case f.gitea && r.Method == http.MethodPost && r.URL.Path == repo+"/42/assets":
		f.uploadMultipart(w, r)
	case !f.gitea && r.Method == http.MethodPost && r.URL.Path == "/uploads/42/assets":
		data, _ := io.ReadAll(r.Body)
		f.uploaded[r.URL.Query().Get("name")] = string(data)
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusTeapot)
	}
}

func (f *fakeForge) uploadMultipart(w http.ResponseWriter, r *http.Request) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	part, err := multipart.NewReader(r.Body, params["boundary"]).NextPart()
	if err != nil || part.FormName() != "attachment" {
		http.Error(w, fmt.Sprintf("no attachment: %v", err), http.StatusBadRequest)
		return
	}
	data, _ := io.ReadAll(part)
	f.uploaded[r.URL.Query().Get("name")] = string(data)
}

// state returns copies of the create request and the uploaded assets; the
// handlers run on other goroutines.
func (f *fakeForge) state() (created map[string]any, uploaded map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.created), maps.Clone(f.uploaded)
}

// view is the release as the forge shows it, with its assets. The caller
// holds f.mu.
func (f *fakeForge) view() map[string]any {
	assets := []map[string]string{}
	for name := range f.uploaded {
		assets = append(assets, map[string]string{"name": name,
			"url": f.url + "/files/" + name, "browser_download_url": f.url + "/files/" + name})
	}
	view := maps.Clone(f.release)
	view["assets"] = assets
	return view
}

// current returns a copy of the release, nil if there is none.
func (f *fakeForge) current() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.release)
}

// digestA and digestB are digests of an image.
var (
	digestA = "sha256:" + strings.Repeat("a", 64)
	digestB = "sha256:" + strings.Repeat("b", 64)
)

// publish runs publish-release.sh for tag v1.2.3 against forge, without a
// release key.
func publish(t *testing.T, forge *fakeForge, dir string) string {
	t.Helper()
	out, err := runPublish(forge, dir)
	if err != nil {
		t.Fatalf("publish-release.sh: %v\n%s", err, out)
	}
	return out
}

// runPublish runs publish-release.sh for tag v1.2.3 against forge, with more
// environment variables.
func runPublish(forge *fakeForge, dir string, extra ...string) (string, error) {
	env := append(forge.env(), "IMAGE=registry.example/acme/obie", "IMAGE_DIGEST="+digestA, "RELEASE_KEY=/nonexistent")
	env = append(env, extra...)
	cmd := exec.Command("/bin/sh", "publish-release.sh", dir) // #nosec G204 -- test script.
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// env is what the release scripts need to use the forge.
func (f *fakeForge) env() []string {
	return []string{"TOKEN=secret", "SERVER_URL=" + f.url, "REPO=acme/obie", "TAG=" + f.tag,
		"GITHUB_API_URL=" + f.url + "/api", fmt.Sprintf("GITEA_ACTIONS=%s", map[bool]string{true: "true"}[f.gitea])}
}

// requireTools skips the test unless curl and jq work; in CI, it fails then.
func requireTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"curl", "jq"} {
		testrights.Program(t, tool, "--version")
	}
}

func TestPublishReleaseStopsOnLookupFailure(t *testing.T) {
	requireTools(t)
	forge := newFakeForge(t, false)
	forge.mu.Lock()
	forge.lookupStatus = http.StatusInternalServerError
	forge.mu.Unlock()
	out, err := runPublish(forge, t.TempDir())
	if err == nil || !strings.Contains(out, "failed with HTTP 500") {
		t.Errorf("publish-release.sh = %v, want an HTTP 500 error:\n%s", err, out)
	}
	if created, _ := forge.state(); created != nil {
		t.Errorf("release created although the lookup failed: %v", created)
	}
}

func TestPublishRelease(t *testing.T) {
	requireTools(t)
	files := []string{"obie-1.2.3-linux-amd64.tar.gz", "obie-1.2.3-linux-amd64.obied.cdx.json", "SHA256SUMS"}
	dir := t.TempDir()
	for _, name := range files {
		writeFile(t, filepath.Join(dir, name), "content of "+name, 0o644)
	}
	for name, gitea := range map[string]bool{"github": false, "gitea": true} {
		t.Run(name, func(t *testing.T) {
			forge := newFakeForge(t, gitea)
			out := publish(t, forge, dir)
			if !strings.Contains(out, "created release v1.2.3") {
				t.Errorf("no release created:\n%s", out)
			}
			created, uploaded := forge.state()
			if created["tag_name"] != "v1.2.3" || created["prerelease"] != false || created["draft"] != false {
				t.Errorf("create request = %v", created)
			}
			// Without a release key, the release says that it is not signed.
			body, _ := created["body"].(string)
			for _, want := range []string{"This release is not signed", "sends `" + obieproto.Spec + "` and accepts `" + obieproto.Spec + "`", "registry.example/acme/obie@" + digestA} {
				if !strings.Contains(body, want) {
					t.Errorf("the release's text does not contain %q:\n%s", want, body)
				}
			}
			if !strings.Contains(out, "WITHOUT a signature") {
				t.Errorf("the output does not say that the release is unsigned:\n%s", out)
			}
			for _, name := range files {
				if got := uploaded[name]; got != "content of "+name {
					t.Errorf("asset %s = %q", name, got)
				}
			}

			// A re-run reuses the release and uploads nothing again.
			out = publish(t, forge, dir)
			if strings.Contains(out, "created release") || strings.Contains(out, "attached ") || strings.Contains(out, "updated ") {
				t.Errorf("re-run created or uploaded again:\n%s", out)
			}
			if _, uploaded := forge.state(); len(uploaded) != len(files) {
				t.Errorf("assets = %v", uploaded)
			}
		})
	}
}

// writeKeyPair writes a throw-away release key, made by openssl as
// security/README.md says, and returns the private and the public file.
func writeKeyPair(t *testing.T) (private, public string) {
	t.Helper()
	testrights.Program(t, "openssl", "version")
	dir := t.TempDir()
	private, public = filepath.Join(dir, "key.pem"), filepath.Join(dir, "release-key.pub")
	for _, args := range [][]string{
		{"genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256", "-out", private},
		{"pkey", "-in", private, "-pubout", "-out", public},
	} {
		if out, err := exec.Command("openssl", args...).CombinedOutput(); err != nil { // #nosec G204 -- fixed arguments.
			t.Fatalf("openssl %v: %v\n%s", args, err, out)
		}
	}
	return private, public
}

// TestPublishReleaseWithKeyStaysDraft checks that a release stays a draft
// once the repository holds a release key, that a rerun finds the draft and
// names a new image, and that nothing touches a release with a signature.
func TestPublishReleaseWithKeyStaysDraft(t *testing.T) {
	requireTools(t)
	_, public := writeKeyPair(t)
	dir := t.TempDir()
	for _, name := range []string{"obie-1.2.3-linux-amd64.tar.gz", "obie-1.2.3-linux-amd64.obied.cdx.json", "SHA256SUMS"} {
		writeFile(t, filepath.Join(dir, name), "content of "+name, 0o644)
	}
	for name, gitea := range map[string]bool{"github": false, "gitea": true} {
		t.Run(name, func(t *testing.T) {
			forge := newFakeForge(t, gitea)
			run := func(arg, digest string) (string, error) {
				return runPublish(forge, arg, "RELEASE_KEY="+public, "IMAGE_DIGEST="+digest)
			}
			if out, err := run("--check", ""); err != nil {
				t.Fatalf("--check without a release: %v\n%s", err, out)
			}
			out, err := run(dir, digestA)
			if err != nil {
				t.Fatalf("publish-release.sh: %v\n%s", err, out)
			}
			release := forge.current()
			body, _ := release["body"].(string)
			if release["draft"] != true || !strings.Contains(body, "This release is signed") || !strings.Contains(body, digestA) {
				t.Errorf("release = %v, want a draft that says how to check it", release)
			}

			out, err = run(dir, digestB)
			if err != nil || strings.Contains(out, "created release") {
				t.Errorf("rerun: %v, want the draft reused:\n%s", err, out)
			}
			release = forge.current()
			body, _ = release["body"].(string)
			if release["draft"] != true || !strings.Contains(body, digestB) || strings.Contains(body, digestA) {
				t.Errorf("after a rerun: release = %v, want a draft with the new digest", release)
			}

			forge.mu.Lock()
			forge.uploaded["SHA256SUMS.sig"] = "signature"
			before := len(forge.changed)
			forge.mu.Unlock()
			for _, arg := range []string{"--check", dir} {
				if out, err := run(arg, digestA); err == nil || !strings.Contains(out, "is signed and never changes") {
					t.Errorf("%s on a signed release: %v, want a refusal:\n%s", arg, err, out)
				}
			}
			forge.mu.Lock()
			defer forge.mu.Unlock()
			if len(forge.changed) != before {
				t.Error("the signed release was changed")
			}
		})
	}
}

// TestPublishReleaseNeedsTheDigest checks that no release appears without the
// digest of its image.
func TestPublishReleaseNeedsTheDigest(t *testing.T) {
	requireTools(t)
	for _, digest := range []string{"", "1.2.3"} {
		forge := newFakeForge(t, false)
		if out, err := runPublish(forge, t.TempDir(), "IMAGE_DIGEST="+digest); err == nil {
			t.Errorf("IMAGE_DIGEST=%q: published:\n%s", digest, out)
		}
		if forge.current() != nil {
			t.Errorf("IMAGE_DIGEST=%q: release created", digest)
		}
	}
}

// TestSignReleaseSignsOffline runs the step on the machine with the key: it
// needs the directory that "prepare" writes and openssl only, refuses to run
// in CI and with another key, and what it signs verifies with the public key
// until a file changes.
func TestSignReleaseSignsOffline(t *testing.T) {
	private, public := writeKeyPair(t)
	other, _ := writeKeyPair(t)
	dir := t.TempDir()
	key, err := os.ReadFile(public) // #nosec G304 -- the test's own file.
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"SHA256SUMS", "image-index.json", "image-amd64.json", "image-arm64.json"}
	for _, name := range files {
		writeFile(t, filepath.Join(dir, name), "content of "+name+"\n", 0o644)
	}
	writeFile(t, filepath.Join(dir, "release-key.pub"), string(key), 0o644)
	sign := func(private string, env ...string) (string, error) {
		cmd := exec.Command("/bin/sh", "sign-release.sh", "sign", dir, private) // #nosec G204 -- test script.
		cmd.Env = append(os.Environ(), "CI=", "GITHUB_ACTIONS=", "GITEA_ACTIONS=")
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, ci := range []string{"CI=true", "GITHUB_ACTIONS=true", "GITEA_ACTIONS=true"} {
		if out, err := sign(private, ci); err == nil || !strings.Contains(out, "must never be there") {
			t.Errorf("%s: %v, want a refusal:\n%s", ci, err, out)
		}
	}
	if out, err := sign(other); err == nil || !strings.Contains(out, "does not belong to the release key") {
		t.Errorf("another key: %v, want a refusal:\n%s", err, out)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.sig")); len(left) > 0 {
		t.Fatalf("a refused run left %v", left)
	}
	if out, err := sign(private); err != nil {
		t.Fatalf("sign: %v\n%s", err, out)
	}
	for _, name := range files {
		path := filepath.Join(dir, name)
		verify := func() error {
			return exec.Command("openssl", "dgst", "-sha256", "-verify", public, "-signature", path+".sig", path).Run() // #nosec G204 -- fixed arguments.
		}
		if err := verify(); err != nil {
			t.Errorf("%s: the signature does not verify: %v", name, err)
		}
		writeFile(t, path, "changed\n", 0o644)
		if verify() == nil {
			t.Errorf("%s: the signature verifies after the file changed", name)
		}
	}
}

// TestWorkflowsHoldNoSigningKey checks that the workflows use no secret but
// the forge's own token and the registry's, and never sign.
func TestWorkflowsHoldNoSigningKey(t *testing.T) {
	allowed := map[string]bool{"GITHUB_TOKEN": true, "REGISTRY_TOKEN": true}
	secret := regexp.MustCompile(`secrets\s*(?:\.\s*(\w+)|\[[^\]]*\])|secrets: *inherit|toJSON\(secrets\)`)
	paths, err := filepath.Glob("../.gitea/workflows/*.yml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path) // #nosec G304 -- repository file.
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range secret.FindAllStringSubmatch(string(data), -1) {
			if !allowed[m[1]] {
				t.Errorf("%s uses %s; a signing key must never reach CI", path, m[0])
			}
		}
		if strings.Contains(string(data), "sign-release.sh sign") {
			t.Errorf("%s signs; that happens outside CI", path)
		}
	}
}

// TestPublishedArtefactsArePinned checks that the release workflow and the
// image are built from actions and base images pinned by digest.
func TestPublishedArtefactsArePinned(t *testing.T) {
	for path, re := range map[string]*regexp.Regexp{
		"../.gitea/workflows/release.yml": regexp.MustCompile(`(?m)^\s*(?:- )?uses: (.+)$`),
		"../Dockerfile":                   regexp.MustCompile(`(?m)^(?:FROM|# syntax=)(.+)$`),
	} {
		data, err := os.ReadFile(path) // #nosec G304 -- repository file.
		if err != nil {
			t.Fatal(err)
		}
		lines := re.FindAllStringSubmatch(string(data), -1)
		if len(lines) == 0 {
			t.Errorf("%s: nothing to check", path)
		}
		pinned := regexp.MustCompile(`@(sha256:[0-9a-f]{64}|[0-9a-f]{40})\b`)
		for _, m := range lines {
			if !pinned.MatchString(m[1]) {
				t.Errorf("%s: %s is not pinned by digest", path, strings.TrimSpace(m[0]))
			}
		}
	}
}
