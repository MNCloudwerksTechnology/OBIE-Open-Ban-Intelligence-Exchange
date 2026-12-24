package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The statuses of an assessment, as OpenVEX names them.
const (
	notAffected = "not_affected"
	affected    = "affected"
	fixed       = "fixed"
)

// justifications are OpenVEX's reasons for notAffected.
var justifications = []string{
	"component_not_present",
	"vulnerable_code_not_present",
	"vulnerable_code_not_in_execute_path",
	"vulnerable_code_cannot_be_controlled_by_adversary",
	"inline_mitigations_already_exist",
}

const (
	vexContext = "https://openvex.dev/ns/v0.2.0"
	vexID      = "https://github.com/" + githubRepo + "/blob/main/" + assessmentsFile
	vexAuthor  = "OBIE maintainers"
)

// releasePURL starts the product ID of a release: its archives and image.
var releasePURL = "pkg:github/" + strings.ToLower(githubRepo) + "@v"

var finalVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// productID names a released version in an assessment.
func productID(version string) string { return releasePURL + version }

// assessments is the OpenVEX document that records what each finding means
// for the released versions.
type assessments struct {
	Context     string      `json:"@context"`
	ID          string      `json:"@id"`
	Author      string      `json:"author"`
	Timestamp   string      `json:"timestamp"`
	LastUpdated string      `json:"last_updated,omitempty"`
	Version     int         `json:"version"`
	Statements  []statement `json:"statements"`
}

type statement struct {
	Vulnerability   vulnerability `json:"vulnerability"`
	Timestamp       string        `json:"timestamp,omitempty"`
	Products        []product     `json:"products"`
	Status          string        `json:"status"`
	Justification   string        `json:"justification,omitempty"`
	ImpactStatement string        `json:"impact_statement,omitempty"`
	ActionStatement string        `json:"action_statement,omitempty"`
}

type vulnerability struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
}

type product struct {
	ID string `json:"@id"`
}

// readAssessments reads and validates the document. There is none before the
// first assessment.
func readAssessments(path string) (*assessments, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- named by the caller.
	if errors.Is(err, fs.ErrNotExist) {
		return &assessments{Context: vexContext, ID: vexID, Author: vexAuthor}, nil
	}
	if err != nil {
		return nil, err
	}
	var a assessments
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := a.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &a, nil
}

func (a *assessments) validate() error {
	if a.Context != vexContext || a.ID == "" || a.Author == "" || a.Version < 1 || len(a.Statements) == 0 {
		return fmt.Errorf("not an OpenVEX document: @context must be %s; @id, author, version and statements are required", vexContext)
	}
	if _, err := time.Parse(time.RFC3339, a.Timestamp); err != nil {
		return fmt.Errorf("timestamp: %w", err)
	}
	seen := map[string]bool{}
	for _, s := range a.Statements {
		if err := s.validate(); err != nil {
			return fmt.Errorf("%s: %w", s.Vulnerability.Name, err)
		}
		for _, name := range append([]string{s.Vulnerability.Name}, s.Vulnerability.Aliases...) {
			for _, p := range s.Products {
				if seen[name+" "+p.ID] {
					return fmt.Errorf("%s: two assessments for %s", name, p.ID)
				}
				seen[name+" "+p.ID] = true
			}
		}
	}
	return nil
}

func (s statement) validate() error {
	if s.Vulnerability.Name == "" {
		return errors.New("an assessment needs the ID of a vulnerability")
	}
	if len(s.Products) == 0 {
		return errors.New("an assessment needs the versions it is about")
	}
	for _, p := range s.Products {
		if v, ok := strings.CutPrefix(p.ID, releasePURL); !ok || !finalVersion.MatchString(v) {
			return fmt.Errorf("product %s is no released version such as %s", p.ID, productID("0.1.0"))
		}
	}
	switch s.Status {
	case notAffected:
		if !slices.Contains(justifications, s.Justification) {
			return fmt.Errorf("justification %q of %s must be one of %s", s.Justification, notAffected, strings.Join(justifications, ", "))
		}
		if s.ImpactStatement == "" {
			return fmt.Errorf("%s needs a reason in words (impact_statement)", notAffected)
		}
	case affected:
		if s.ActionStatement == "" {
			return fmt.Errorf("%s needs what operators should do (action_statement)", affected)
		}
	case fixed:
	default:
		return fmt.Errorf("status %q must be %s, %s or %s", s.Status, notAffected, affected, fixed)
	}
	return nil
}

// record adds an assessment. It replaces what was recorded about the same
// vulnerability, by any of its names, in the same versions.
func (a *assessments) record(s statement, now time.Time) error {
	if err := s.validate(); err != nil {
		return err
	}
	at := now.UTC().Format(time.RFC3339)
	s.Timestamp = at
	var kept []statement
	for _, old := range a.Statements {
		if old.names(append([]string{s.Vulnerability.Name}, s.Vulnerability.Aliases...)...) {
			old.Products = slices.DeleteFunc(slices.Clone(old.Products), func(p product) bool { return slices.Contains(s.Products, p) })
			if len(old.Products) == 0 {
				continue
			}
		}
		kept = append(kept, old)
	}
	a.Statements = append(kept, s)
	if a.Timestamp == "" {
		a.Timestamp = at
	} else {
		a.LastUpdated = at
	}
	a.Version++
	return a.validate()
}

func (a *assessments) write(path string) error {
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644) // #nosec G306 -- a public file of the repository.
}

// of returns the assessment of a finding for a version, nil if there is none.
//
// An advisory of a distribution joins several CVEs in one finding. Then each
// of them must be named in an assessment: otherwise the old assessment of one
// would hide the new one next to it. If several assessments apply, the one
// that asks for the most attention counts.
func (a *assessments) of(f finding, version string) *statement {
	attention := []string{notAffected, affected, fixed}
	var found *statement
	covered := map[string]bool{}
	for i, s := range a.Statements {
		if !slices.Contains(s.Products, product{ID: productID(version)}) || !s.names(f.names...) {
			continue
		}
		covered[s.Vulnerability.Name] = true
		for _, alias := range s.Vulnerability.Aliases {
			covered[alias] = true
		}
		if found == nil || slices.Index(attention, s.Status) > slices.Index(attention, found.Status) {
			found = &a.Statements[i]
		}
	}
	cves := slices.DeleteFunc(slices.Clone(f.names), func(n string) bool { return !strings.HasPrefix(n, "CVE-") })
	if len(cves) > 1 && slices.ContainsFunc(cves, func(n string) bool { return !covered[n] }) {
		return nil
	}
	return found
}

// names tells whether the statement is about one of the names.
func (s statement) names(names ...string) bool {
	return slices.Contains(names, s.Vulnerability.Name) ||
		slices.ContainsFunc(s.Vulnerability.Aliases, func(n string) bool { return slices.Contains(names, n) })
}

// unassessed returns the findings, reduced to the versions in which nobody
// has assessed them. "fixed" does not count: the scan just found it there.
func (a *assessments) unassessed(found []finding) []finding {
	var out []finding
	for _, f := range found {
		left := finding{id: f.id, names: f.names}
		for _, p := range f.where {
			if s := a.of(f, p.version); s == nil || s.Status == fixed {
				left.where = append(left.where, p)
			}
		}
		if len(left.where) > 0 {
			out = append(out, left)
		}
	}
	return out
}
