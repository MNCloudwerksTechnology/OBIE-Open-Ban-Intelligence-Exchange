package docs

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// adrDir holds the architecture decision records.
const adrDir = "../../documentation/adr"

// adrName is how the file of a decision record is called.
var adrName = regexp.MustCompile(`^(\d{4})-[a-z0-9-]+\.md$`)

// sharedADRNumbers are the records that share a number because it was not
// checked when they were written. They keep it: the website, other repositories
// and work packages link to them. Do not add to the list; renumber the new
// record instead.
var sharedADRNumbers = map[string][]string{
	"0012": {"0012-landing-page-content-and-design-system.md", "0012-local-verdict-reporting.md", "0012-website-inquiry-backend.md"},
	"0013": {"0013-local-sovereignty.md", "0013-website-inquiry-form.md"},
	"0014": {"0014-enforcement-reconciliation.md", "0014-website-github-project-stats.md"},
	"0015": {"0015-metrics-and-audit-log.md", "0015-nftables-enforcement-backend.md", "0015-website-seo-and-delivery.md"},
	"0017": {"0017-hardening-and-resource-limits.md", "0017-packaging-and-state-format.md"},
	"0028": {"0028-command-line-help-and-messages.md", "0028-website-mesh-demo.md"},
	"0034": {"0034-trust-simulation-by-trace-replay.md", "0034-website-visitor-statistics.md"},
}

// adrProblems returns what is wrong with the names of the files in the
// directory of the decision records: a number that more than one has, unless
// all of them are in shared, and a name without a number.
func adrProblems(files []string, shared map[string][]string) []string {
	var problems, numbers []string
	byNumber := map[string][]string{}
	for _, f := range files {
		m := adrName.FindStringSubmatch(f)
		if m == nil {
			problems = append(problems, fmt.Sprintf("%s is not called NNNN-title-in-lower-case.md", f))
			continue
		}
		if byNumber[m[1]] == nil {
			numbers = append(numbers, m[1])
		}
		byNumber[m[1]] = append(byNumber[m[1]], f)
	}
	for _, n := range numbers {
		known := !slices.ContainsFunc(byNumber[n], func(f string) bool { return !slices.Contains(shared[n], f) })
		if len(byNumber[n]) > 1 && !known {
			problems = append(problems, fmt.Sprintf("%s have the same number; give the new one the next free number",
				strings.Join(byNumber[n], " and ")))
		}
	}
	return problems
}

// TestADRNumbersAreUnique: Git reports no conflict when two branches add a
// decision record with the same number, so this does.
func TestADRNumbersAreUnique(t *testing.T) {
	entries, err := os.ReadDir(adrDir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}
	if len(files) == 0 {
		t.Fatal("no decision records found")
	}
	for _, p := range adrProblems(files, sharedADRNumbers) {
		t.Errorf("documentation/adr: %s", p)
	}
	for n, names := range sharedADRNumbers {
		for _, name := range names {
			if !slices.Contains(files, name) {
				t.Errorf("documentation/adr/%s is gone; remove it from the list of records that share the number %s", name, n)
			}
		}
	}
}

func TestADRProblems(t *testing.T) {
	shared := map[string][]string{"0002": {"0002-b.md", "0002-c.md"}}
	for _, tc := range []struct {
		name  string
		files []string
		want  []string // parts of the only problem; none if empty
	}{
		{"unique", []string{"0001-a.md", "0002-b.md", "0003-d.md"}, nil},
		{"known", []string{"0001-a.md", "0002-b.md", "0002-c.md"}, nil},
		{"new", []string{"0001-a.md", "0001-z.md"}, []string{"0001-a.md", "0001-z.md"}},
		{"new with a known number", []string{"0002-b.md", "0002-c.md", "0002-d.md"}, []string{"0002-b.md", "0002-c.md", "0002-d.md"}},
		{"without a number", []string{"0001-a.md", "1-b.md"}, []string{"1-b.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := adrProblems(tc.files, shared)
			if len(tc.want) == 0 {
				if len(got) != 0 {
					t.Errorf("problems = %q, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("problems = %q, want one", got)
			}
			for _, part := range tc.want {
				if !strings.Contains(got[0], part) {
					t.Errorf("%q does not name %s", got[0], part)
				}
			}
		})
	}
}
