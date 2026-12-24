package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// modulePath is what an advisory names as the affected package.
const modulePath = "github.com/MNCloudwerksTechnology/obie"

// advisory is a published advisory in the OSV format
// (https://ossf.github.io/osv-schema/), as far as it is checked here.
type advisory struct {
	SchemaVersion string `json:"schema_version"`
	ID            string `json:"id"`
	Published     string `json:"published"`
	Modified      string `json:"modified"`
	Summary       string `json:"summary"`
	Details       string `json:"details"`
	Affected      []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		Ranges []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
	} `json:"affected"`
}

// checkAdvisories validates every advisory in dir and returns their number.
// There is no directory before the first one.
func checkAdvisories(dir string) (int, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil {
		return 0, err
	}
	for _, path := range paths {
		data, err := os.ReadFile(path) // #nosec G304 -- a file of the repository.
		if err != nil {
			return 0, err
		}
		var a advisory
		if err := json.Unmarshal(data, &a); err != nil {
			return 0, fmt.Errorf("%s: %w", path, err)
		}
		if err := a.validate(); err != nil {
			return 0, fmt.Errorf("%s: %w", path, err)
		}
		if filepath.Base(path) != a.ID+".json" {
			return 0, fmt.Errorf("%s: the file must be named after the id %s", path, a.ID)
		}
	}
	return len(paths), nil
}

// validate checks that a program can tell from the advisory which versions
// are affected and which have the fix.
func (a advisory) validate() error {
	if a.SchemaVersion == "" || a.ID == "" || a.Summary == "" || a.Details == "" {
		return errors.New("schema_version, id, summary and details are required")
	}
	for name, at := range map[string]string{"published": a.Published, "modified": a.Modified} {
		if _, err := time.Parse(time.RFC3339, at); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if len(a.Affected) == 0 {
		return errors.New("no affected package")
	}
	for _, p := range a.Affected {
		if p.Package.Ecosystem != "Go" || p.Package.Name != modulePath {
			return fmt.Errorf("the affected package must be %s in the ecosystem Go", modulePath)
		}
		if len(p.Ranges) == 0 {
			return errors.New("no range of affected versions")
		}
		for _, r := range p.Ranges {
			if r.Type != "SEMVER" {
				return fmt.Errorf("range of type %q, want SEMVER", r.Type)
			}
			has := map[string]bool{}
			for _, e := range r.Events {
				for event, version := range e {
					if !finalVersion.MatchString(version) && (event != "introduced" || version != "0") {
						return fmt.Errorf("%s %q is no version such as 0.1.1", event, version)
					}
					has[event] = true
				}
			}
			if !has["introduced"] || !has["fixed"] {
				return errors.New("a range must name the first affected version (introduced) and the one with the fix (fixed)")
			}
		}
	}
	if strings.ContainsAny(a.ID, "/\\") {
		return fmt.Errorf("id %q", a.ID)
	}
	return nil
}
