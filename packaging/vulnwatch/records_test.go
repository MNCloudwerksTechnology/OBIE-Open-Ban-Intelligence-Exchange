package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRepositoryRecords validates the assessments and advisories of this
// repository, and that its policy names what is supported.
func TestRepositoryRecords(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := readAssessments(filepath.Join(root, assessmentsFile)); err != nil {
		t.Error(err)
	}
	if _, err := checkAdvisories(filepath.Join(root, advisoriesDir)); err != nil {
		t.Error(err)
	}
	if lines, err := supportedLines(filepath.Join(root, "SECURITY.md")); err != nil || len(lines) == 0 {
		t.Errorf("supported versions: %v, %v", lines, err)
	}
}

func TestAssessmentsAreChecked(t *testing.T) {
	valid := statement{Vulnerability: vulnerability{Name: "GO-1"}, Products: []product{{ID: productID("0.1.0")}}, Status: fixed}
	for _, tc := range []struct {
		name   string
		change func(*statement)
		want   string // "" is valid
	}{
		{"fixed", func(*statement) {}, ""},
		{"no vulnerability", func(s *statement) { s.Vulnerability.Name = "" }, "ID of a vulnerability"},
		{"no version", func(s *statement) { s.Products = nil }, "needs the versions"},
		{"no released version", func(s *statement) { s.Products = []product{{ID: productID("0.1")}} }, "no released version"},
		{"unknown status", func(s *statement) { s.Status = "fine" }, "must be not_affected"},
		{"under investigation is no assessment", func(s *statement) { s.Status = "under_investigation" }, "must be not_affected"},
		{"not affected without a justification", func(s *statement) { s.Status, s.ImpactStatement = notAffected, "x" }, "justification"},
		{"not affected without a reason", func(s *statement) { s.Status, s.Justification = notAffected, justifications[0] }, "reason"},
		{"affected without an action", func(s *statement) { s.Status = affected }, "what operators should do"},
		{"affected", func(s *statement) { s.Status, s.ActionStatement = affected, "Upgrade." }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := valid
			tc.change(&s)
			err := s.validate()
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("validate() = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestRecordReplaces checks that a new assessment replaces the old one for
// its versions only, and that the document stays valid when read again.
func TestRecordReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vex.json")
	a, err := readAssessments(path)
	if err != nil {
		t.Fatal(err)
	}
	both := []product{{ID: productID("0.1.0")}, {ID: productID("0.1.1")}}
	for _, s := range []statement{
		{Vulnerability: vulnerability{Name: "GO-1"}, Products: both, Status: affected, ActionStatement: "Wait."},
		{Vulnerability: vulnerability{Name: "GO-1"}, Products: both[1:], Status: fixed},
	} {
		if err := a.record(s, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.write(path); err != nil {
		t.Fatal(err)
	}
	if a, err = readAssessments(path); err != nil {
		t.Fatal(err)
	}
	f := finding{id: "CVE-1", names: []string{"CVE-1", "GO-1"}}
	if s := a.of(f, "0.1.0"); s == nil || s.Status != affected {
		t.Errorf("0.1.0: %v, want affected", s)
	}
	if s := a.of(f, "0.1.1"); s == nil || s.Status != fixed {
		t.Errorf("0.1.1: %v, want fixed", s)
	}
	if a.Version != 2 || a.LastUpdated == "" {
		t.Errorf("version %d, last updated %q", a.Version, a.LastUpdated)
	}
}

func TestAdvisoriesAreChecked(t *testing.T) {
	const name = "GHSA-xxxx-xxxx-xxxx.json"
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, old, with, want string
	}{
		{"valid", "", "", ""},
		{"no fixed version", `, { "fixed": "0.1.1" }`, "", "the one with the fix"},
		{"no affected version", `{ "introduced": "0.1.0" }, `, "", "first affected version"},
		{"a version in words", `"fixed": "0.1.1"`, `"fixed": "the next one"`, "is no version"},
		{"another package", `Technology/obie"`, `Technology/other"`, "affected package"},
		{"no date", `"published": "2027-01-10T09:00:00Z"`, `"published": "soon"`, "published"},
		{"no summary", `"summary"`, `"title"`, "summary"},
		{"another id", `"id": "GHSA-xxxx-xxxx-xxxx"`, `"id": "GHSA-yyyy-yyyy-yyyy"`, "named after the id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if !strings.Contains(string(data), tc.old) {
				t.Fatalf("the sample has no %s", tc.old)
			}
			text := strings.Replace(string(data), tc.old, tc.with, 1)
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil { // #nosec G703 -- the test directory.
				t.Fatal(err)
			}
			n, err := checkAdvisories(dir)
			if tc.want == "" && (err != nil || n != 1) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("checkAdvisories = %d, %v; want %q", n, err, tc.want)
			}
		})
	}
}

// TestMergeJoinsNames checks that findings under different names become one,
// also when only a later one connects them.
// TestNewCVENextToAnAssessedOne checks that an advisory that joins an
// assessed CVE with a new one is a finding again, until both are assessed.
func TestNewCVENextToAnAssessedOne(t *testing.T) {
	where := []place{{version: "0.1.0", artifact: "image (linux/amd64)", component: "tzdata 1"}}
	var known assessments
	known.Context, known.ID, known.Author = vexContext, vexID, vexAuthor
	assess := func(name string, aliases ...string) {
		t.Helper()
		if err := known.record(statement{Vulnerability: vulnerability{Name: name, Aliases: aliases}, Products: []product{{ID: productID("0.1.0")}},
			Status: notAffected, Justification: justifications[0], ImpactStatement: "No."}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	assess("CVE-2099-1")
	one := finding{id: "CVE-2099-1", names: []string{"CVE-2099-1", "DSA-1"}, where: where}
	both := finding{id: "CVE-2099-1", names: []string{"CVE-2099-1", "CVE-2099-2", "DSA-2"}, where: where}
	if left := known.unassessed([]finding{one}); len(left) != 0 {
		t.Errorf("assessed by one of its names, but reported: %v", left)
	}
	if left := known.unassessed([]finding{both}); len(left) != 1 {
		t.Error("the assessment of CVE-2099-1 hides CVE-2099-2")
	}
	if text := issueText(both); !strings.Contains(text, "-id CVE-2099-1 -aliases CVE-2099-2,DSA-2 ") {
		t.Errorf("the command in the issue does not assess both:\n%s", text)
	}
	assess("CVE-2099-1", "CVE-2099-2", "DSA-2")
	if left := known.unassessed([]finding{both, one}); len(left) != 0 || len(known.Statements) != 1 {
		t.Errorf("both assessed: left %v, statements %v", left, known.Statements)
	}
}

func TestMergeJoinsNames(t *testing.T) {
	at := func(artifact string) []place {
		return []place{{version: "0.1.0", artifact: artifact, component: "x v1"}}
	}
	got := merge([]finding{
		{id: "GHSA-1", names: []string{"GHSA-1"}, where: at("image")},
		{id: "GO-1", names: []string{"GO-1"}, where: at("obied")},
		{id: "DLA-1", names: []string{"DLA-1"}, where: at("image")},
		{id: "CVE-1", names: []string{"CVE-1", "GO-1", "GHSA-1"}, where: at("obiectl")},
		{id: "GO-1", names: []string{"GO-1"}, where: at("obied")},
	})
	if len(got) != 2 || got[0].id != "DLA-1" || got[1].id != "GO-1" || len(got[1].where) != 3 {
		t.Errorf("merge = %+v", got)
	}
}

// TestScanOfManyFindings scans a program as large as obied: govulncheck
// prints a finding for each vulnerable function, thousands of them, which
// must become one per component and not take minutes.
func TestScanOfManyFindings(t *testing.T) {
	w := newWorld(t)
	w.publish("v0.1.0")
	one := `{"finding": {"osv": "GO-2099-0001", "fixed_version": "v0.60.0", "trace": [{"module": "golang.org/x/net", "version": "v0.57.0", "function": "f"}]}}` + "\n"
	w.scanners(vulnerable+"\n"+strings.Repeat(one, 25000), 0, cleanImage, 0)
	start := time.Now()
	code, out := w.scan()
	if code != exitUnassessed || strings.Count(out, "| GO-2099-0001 |") != 1 {
		t.Errorf("exit %d, want one finding\n%.2000s", code, out)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the scan took %s", took)
	}
}
