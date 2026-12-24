package audit

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/disktest"
)

// TestFullDisk: records that do not fit are lost and counted, what was
// written of them is taken back, and once there is space every record is a
// line of its own again.
func TestFullDisk(t *testing.T) {
	disk, ok := disktest.OnOwnDisk(t, "64k")
	if !ok {
		return
	}
	var logs bytes.Buffer
	path := filepath.Join(disk, "audit.jsonl")
	l := New(path, Options{Mode: func() string { return "enforce" }}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err := l.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Stop(context.Background()) }()
	const written = 1000
	for range written {
		l.Write(record(strings.Repeat("x", 100)))
	}
	if err := l.Ready(); err == nil {
		t.Fatal("Ready on a full disk = nil")
	}
	all, invalid := lines(t, path)
	if invalid != 0 || uint64(len(all))+l.lost != written {
		t.Errorf("%d lines, %d invalid, %d lost; want them to add up to %d", len(all), invalid, l.lost, written)
	}
	if err := l.f.Truncate(int64(len(all[0])) + 1); err != nil { // e.g. copytruncate
		t.Fatal(err)
	}
	l.Write(record("again"))
	if err := l.Ready(); err != nil {
		t.Errorf("Ready with space again = %v", err)
	}
	if all, invalid := lines(t, path); len(all) != 2 || invalid != 0 {
		t.Errorf("log after recovery = %q", all)
	}
}
