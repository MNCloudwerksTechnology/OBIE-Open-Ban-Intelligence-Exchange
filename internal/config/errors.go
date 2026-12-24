package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Problem is one configuration mistake at a YAML key path such as
// "trust.publishers[1].weight".
type Problem struct {
	// Path is the key path; empty for a mistake that concerns no key, such
	// as a line of an allow-list file.
	Path string
	// File is the roster or allow-list file the mistake is in; empty for
	// the configuration file itself.
	File string
	// Line is the 1-based line in the file, or 0 if unknown.
	Line    int
	Message string
}

func (p Problem) String() string {
	if p.File != "" {
		return p.File + ": " + p.text()
	}
	return p.text()
}

func (p Problem) text() string {
	switch {
	case p.Path == "" && p.Line > 0:
		return fmt.Sprintf("line %d: %s", p.Line, p.Message)
	case p.Path == "":
		return p.Message
	case p.Line > 0:
		return fmt.Sprintf("%s (line %d): %s", p.Path, p.Line, p.Message)
	}
	return fmt.Sprintf("%s: %s", p.Path, p.Message)
}

// Error reports every problem found in a configuration.
type Error struct {
	Problems []Problem
}

func (e *Error) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return "invalid configuration:\n  " + strings.Join(lines, "\n  ")
}

// ProblemsOf returns every problem err reports: those of an *Error, else one
// with the text of err, which names the file if it is a *RosterError.
func ProblemsOf(err error) []Problem {
	var invalid *Error
	var roster *RosterError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &invalid):
		return slices.Clone(invalid.Problems)
	case errors.As(err, &roster):
		return []Problem{{File: roster.Path, Message: err.Error()}}
	}
	return []Problem{{Message: err.Error()}}
}

// problems collects Problems while decoding or validating.
type problems []Problem

func (ps *problems) addf(path string, line int, format string, args ...any) {
	*ps = append(*ps, Problem{Path: path, Line: line, Message: fmt.Sprintf(format, args...)})
}

// err returns nil when no problem was recorded.
func (ps problems) err() error {
	if len(ps) == 0 {
		return nil
	}
	return &Error{Problems: ps}
}
