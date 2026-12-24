package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// maxAsset bounds a downloaded file, maxAnswer an answer of the API.
	maxAsset  = 256 << 20
	maxAnswer = 32 << 20
	// maxPages bounds how much of a list is read.
	maxPages = 50
)

var client = &http.Client{Timeout: 5 * time.Minute}

// forge is a repository on GitHub or Gitea, whose APIs agree in what is used
// here.
type forge struct {
	api, repo, token string
}

// release is a published release.
type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

func (r release) version() string { return strings.TrimPrefix(r.Tag, "v") }

// errNotFound is the forge's answer 404.
var errNotFound = errors.New("not found")

// call sends a request below the repository's API and decodes the answer
// into out, if out is not nil.
func (f *forge) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.api+"/repos/"+f.repo+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.token != "" {
		req.Header.Set("Authorization", "token "+f.token)
	}
	resp, err := client.Do(req) // #nosec G704 -- the forge the caller names.
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s %s: %w", method, path, errNotFound)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: HTTP %d: %.200s", method, path, resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// list reads every page of a list; path has a query.
func list[T any](ctx context.Context, f *forge, path string) ([]T, error) {
	var all []T
	for page := 1; page <= maxPages; page++ {
		var part []T
		// GitHub reads per_page, Gitea limit.
		if err := f.call(ctx, http.MethodGet, fmt.Sprintf("%s&per_page=50&limit=50&page=%d", path, page), nil, &part); err != nil {
			return nil, err
		}
		if len(part) == 0 {
			return all, nil
		}
		all = append(all, part...)
	}
	return nil, fmt.Errorf("%s: more than %d pages", path, maxPages)
}

var (
	// supportedLine is a supported version line in SECURITY.md's table.
	supportedLine = regexp.MustCompile(`(?m)^\| *(\d+\.\d+)\.x *\| *yes\b`)
	finalTag      = regexp.MustCompile(`^v(\d+\.\d+)\.\d+$`)
)

// supportedLines reads the supported version lines, such as "0.1", from the
// security policy: there is one place that says what is supported.
func supportedLines(policy string) ([]string, error) {
	data, err := os.ReadFile(policy) // #nosec G304 -- named by the caller.
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, m := range supportedLine.FindAllSubmatch(data, -1) {
		lines = append(lines, string(m[1]))
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("%s names no supported version as \"| 1.2.x | yes\"", policy)
	}
	return lines, nil
}

// supportedReleases returns the published final releases of the supported
// lines: every one of them, since all of them are still installed somewhere.
func (f *forge) supportedReleases(ctx context.Context, lines []string) ([]release, error) {
	all, err := list[release](ctx, f, "/releases?draft=false")
	if err != nil {
		return nil, err
	}
	var supported []release
	for _, r := range all {
		m := finalTag.FindStringSubmatch(r.Tag)
		if m != nil && !r.Draft && !r.Prerelease && slices.Contains(lines, m[1]) {
			supported = append(supported, r)
		}
	}
	slices.SortFunc(supported, func(a, b release) int { return strings.Compare(a.Tag, b.Tag) })
	return supported, nil
}

// download returns a file of a release.
func (f *forge) download(ctx context.Context, r release, name string) ([]byte, error) {
	i := slices.IndexFunc(r.Assets, func(a asset) bool { return a.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("the release has no file %s", name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.Assets[i].URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req) // #nosec G704 -- a file of the forge the caller names.
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", name, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAsset+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(data) > maxAsset {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, maxAsset)
	}
	return data, nil
}

// issue is an issue of the repository.
type issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
}

// syncIssues makes sure that an open issue tells the maintainer about each
// finding: it opens a missing one, opens a closed one again and brings the
// text up to date. Only issues of author count, so that nobody silences a
// finding by opening an issue with its title first.
func (f *forge) syncIssues(ctx context.Context, findings []finding, author, assignee string, out io.Writer) error {
	if len(findings) == 0 {
		return nil
	}
	existing, err := list[issue](ctx, f, "/issues?state=all")
	if err != nil {
		return err
	}
	for _, found := range findings {
		title, body := issueTitle(found), issueText(found)
		i := slices.IndexFunc(existing, func(i issue) bool {
			return i.Title == title && i.User.Login == author && (len(i.PullRequest) == 0 || string(i.PullRequest) == "null")
		})
		if i < 0 {
			created, err := f.openIssue(ctx, title, body, assignee)
			if err != nil {
				return fmt.Errorf("opening an issue for %s: %w", found.id, err)
			}
			_, _ = fmt.Fprintf(out, "opened issue #%d for %s\n", created.Number, found.id)
			continue
		}
		if existing[i].State == "open" && strings.TrimSpace(existing[i].Body) == strings.TrimSpace(body) {
			continue
		}
		change := map[string]any{"state": "open", "body": body}
		if err := f.call(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", existing[i].Number), change, nil); err != nil {
			return fmt.Errorf("updating the issue for %s: %w", found.id, err)
		}
		_, _ = fmt.Fprintf(out, "updated issue #%d for %s\n", existing[i].Number, found.id)
	}
	return nil
}

func (f *forge) openIssue(ctx context.Context, title, body, assignee string) (issue, error) {
	in := map[string]any{"title": title, "body": body}
	if assignee != "" {
		in["assignees"] = []string{assignee}
	}
	var created issue
	err := f.call(ctx, http.MethodPost, "/issues", in, &created)
	if err != nil && assignee != "" {
		// An organization, for example, cannot be assigned; the issue
		// matters more.
		delete(in, "assignees")
		err = f.call(ctx, http.MethodPost, "/issues", in, &created)
	}
	return created, err
}

// checkSchedule says whether the scheduled workflow still runs, and fails if
// it stopped. GitHub runs schedules only from the default branch and switches
// them off in a repository without activity.
func (f *forge) checkSchedule(ctx context.Context, name string, maxAge time.Duration, now time.Time) (string, error) {
	var workflow struct {
		State     string    `json:"state"`
		CreatedAt time.Time `json:"created_at"`
	}
	path := "/actions/workflows/" + url.PathEscape(name)
	err := f.call(ctx, http.MethodGet, path, nil, &workflow)
	if errors.Is(err, errNotFound) {
		err = f.call(ctx, http.MethodGet, "/contents/.github/workflows/"+url.PathEscape(name), nil, nil)
		if errors.Is(err, errNotFound) {
			return name + " is not on the default branch yet; the schedule starts with the next release to main", nil
		}
		if err == nil {
			err = fmt.Errorf("%s is on the default branch, but the forge does not know it as a workflow", name)
		}
	}
	if err != nil {
		return "", err
	}
	enable := fmt.Sprintf("switch it on again: gh workflow enable %s -R %s; then run it once: gh workflow run %s -R %s", name, f.repo, name, f.repo)
	if workflow.State != "active" {
		return "", fmt.Errorf("the scheduled scan is switched off (%s); %s", workflow.State, enable)
	}
	var runs struct {
		Runs []struct {
			Conclusion string    `json:"conclusion"`
			CreatedAt  time.Time `json:"created_at"`
			URL        string    `json:"html_url"`
		} `json:"workflow_runs"`
	}
	if err := f.call(ctx, http.MethodGet, path+"/runs?event=schedule&status=completed&per_page=20", nil, &runs); err != nil {
		return "", err
	}
	last, what := workflow.CreatedAt, "it never ran since it was added"
	for _, r := range runs.Runs { // the newest first
		// A run that found something ends as a failure, and did its work.
		if r.Conclusion == "success" || r.Conclusion == "failure" {
			last, what = r.CreatedAt, "last run "+r.URL
			break
		}
	}
	age := now.Sub(last).Round(time.Minute)
	if age > maxAge {
		return "", fmt.Errorf("the scheduled scan stopped: nothing for %s (%s); %s", age, what, enable)
	}
	return fmt.Sprintf("the scheduled scan runs: %s, %s ago", what, age), nil
}
