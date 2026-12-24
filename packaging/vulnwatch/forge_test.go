package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	bot  = "github-actions[bot]"
	repo = "acme/obie"
)

// fakeForge is the part of GitHub's API that vulnwatch uses, for acme/obie.
type fakeForge struct {
	url string

	mu       sync.Mutex
	releases []release
	files    map[string][]byte
	issues   []map[string]any
	// refuseAssignee answers 422 to an issue with an assignee.
	refuseAssignee bool
	// workflow and runs are the answers about the scheduled workflow; nil is
	// not found. onBranch says whether its file is on the default branch.
	workflow map[string]any
	runs     []map[string]any
	onBranch bool
}

func newFakeForge(t *testing.T) *fakeForge {
	t.Helper()
	f := &fakeForge{files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.mu.Lock()
	f.url = srv.URL
	f.mu.Unlock()
	return f
}

func (f *fakeForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo)
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	write := r.Method != http.MethodGet
	if write && r.Header.Get("Authorization") != "token secret" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case !write && path == "/releases":
		answer(page(r, f.releases))
	case !write && strings.HasPrefix(path, "/files/"):
		data, ok := f.files[strings.TrimPrefix(path, "/files/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	case !write && path == "/issues":
		answer(page(r, f.issues))
	case write && path == "/issues":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["assignees"] != nil && f.refuseAssignee {
			http.Error(w, "assignee", http.StatusUnprocessableEntity)
			return
		}
		in["number"], in["state"], in["user"] = len(f.issues)+1, "open", map[string]any{"login": bot}
		f.issues = append(f.issues, in)
		w.WriteHeader(http.StatusCreated)
		answer(in)
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/issues/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(path, "/issues/"))
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		for k, v := range in {
			f.issues[n-1][k] = v
		}
		answer(f.issues[n-1])
	case path == "/actions/workflows/vulnerability-watch.yml" && f.workflow != nil:
		answer(f.workflow)
	case path == "/actions/workflows/vulnerability-watch.yml/runs" && f.workflow != nil:
		answer(map[string]any{"workflow_runs": f.runs})
	case path == "/contents/.github/workflows/vulnerability-watch.yml" && f.onBranch:
		answer(map[string]any{})
	default:
		http.NotFound(w, r)
	}
}

// page returns the page of a list that the request asks for.
func page[T any](r *http.Request, all []T) []T {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	from := min((n-1)*size, len(all))
	return slices.Clone(all[from:min(from+size, len(all))])
}

// publish adds a release with an archive for each platform that holds the
// programs, and SHA256SUMS.
func (f *fakeForge) publish(t *testing.T, tag string, programs map[string]map[string][]byte) {
	t.Helper()
	version := strings.TrimPrefix(tag, "v")
	files := map[string][]byte{}
	sums := ""
	for arch, content := range programs {
		name := fmt.Sprintf("obie-%s-linux-%s", version, arch)
		files[name+".tar.gz"] = archive(t, name, content)
		sums += fmt.Sprintf("%x  %s.tar.gz\n", sha256.Sum256(files[name+".tar.gz"]), name)
	}
	files["SHA256SUMS"] = []byte(sums)
	f.mu.Lock()
	defer f.mu.Unlock()
	r := release{Tag: tag, Prerelease: strings.Contains(tag, "-")}
	for name, data := range files {
		f.files[tag+"/"+name] = data
		r.Assets = append(r.Assets, asset{Name: name, URL: f.url + "/repos/" + repo + "/files/" + tag + "/" + name})
	}
	f.releases = append(f.releases, r)
}

func archive(t *testing.T, name string, programs map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	for program, data := range programs {
		if err := w.WriteHeader(&tar.Header{Name: name + "/bin/" + program, Mode: 0o755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []io.Closer{w, z} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

// allIssues returns the issues of the forge.
func (f *fakeForge) allIssues() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.issues)
}
