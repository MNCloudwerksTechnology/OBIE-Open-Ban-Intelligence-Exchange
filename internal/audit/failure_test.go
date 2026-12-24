package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/MNCloudwerksTechnology/obie/internal/testrights"
)

func record(reason string) Record {
	return Record{Action: ActionLocalReport, Indicator: ipv4("203.0.113.7"), Reason: reason}
}

// lines returns the lines of an audit log and how many are no JSON object.
func lines(t *testing.T, path string) (all []string, invalid int) {
	t.Helper()
	text := readFile(t, path)
	if !strings.HasSuffix(text, "\n") {
		t.Errorf("the log ends in a part of a line: %q", text[max(0, len(text)-40):])
	}
	all = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for _, line := range all {
		if !json.Valid([]byte(line)) {
			invalid++
		}
	}
	return all, invalid
}

// TestFailedWritesAreCounted: a device that is always full stands for a full
// disk where a test cannot have one.
func TestFailedWritesAreCounted(t *testing.T) {
	var logs bytes.Buffer
	l := New("/dev/full", Options{Mode: func() string { return "enforce" }}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err := l.Start(context.Background()); err != nil {
		testrights.Missing(t, "%v", err)
	}
	defer func() { _ = l.Stop(context.Background()) }()
	if err := l.Ready(); err != nil {
		t.Errorf("Ready before the first record = %v", err)
	}
	before := testutil.ToFloat64(lostTotal)
	for range 3 {
		l.Write(record("x"))
	}
	if err := l.Ready(); !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "lost since the start: 3") {
		t.Errorf("Ready = %v, want the cause and 3 lost records", err)
	}
	if got := testutil.ToFloat64(lostTotal) - before; got != 3 {
		t.Errorf("obie_audit_records_lost_total rose by %v, want 3", got)
	}
	if got := testutil.ToFloat64(failingGauge); got != 1 {
		t.Errorf("obie_audit_failing = %v, want 1", got)
	}
	failingGauge.Set(0)
}

// TestRecoversAfterPartOfALine: a file that ends in half a line, as a crash
// leaves it, gets every new record on a line of its own.
func TestRecoversAfterPartOfALine(t *testing.T) {
	var logs bytes.Buffer
	l, path := startLog(t, "enforce", &logs)
	l.Write(record("one"))
	if err := l.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- a test file.
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"@timestamp":"2026-`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.Write(record("two"))
	l.Write(record("three"))
	all, invalid := lines(t, path)
	if len(all) != 4 || invalid != 1 || !json.Valid([]byte(all[2])) {
		t.Errorf("%d lines, %d invalid, want 4 and only the torn one:\n%s", len(all), invalid, strings.Join(all, "\n"))
	}
}

func TestReadyIsClearedByAWrite(t *testing.T) {
	var logs bytes.Buffer
	l, path := startLog(t, "enforce", &logs)
	open := l.f
	l.f = nil
	l.Write(record("lost"))
	if err := l.Ready(); err == nil {
		t.Error("Ready without an open file = nil")
	}
	l.f = open
	l.Write(record("kept"))
	if err := l.Ready(); err != nil {
		t.Errorf("Ready after a write = %v", err)
	}
	if got := l.Detail(); got != "records lost since the start: 1" {
		t.Errorf("Detail = %q", got)
	}
	if all, invalid := lines(t, path); len(all) != 1 || invalid != 0 {
		t.Errorf("log = %q", all)
	}
}
