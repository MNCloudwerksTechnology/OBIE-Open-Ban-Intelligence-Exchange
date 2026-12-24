package audit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// TestEraseOnAFullDisk: an erasure that has no room for a second copy of the
// log says so, leaves the log as it was, and works once there is room.
func TestEraseOnAFullDisk(t *testing.T) {
	disk, ok := disktest.OnOwnDisk(t, "256k")
	if !ok {
		return
	}
	path := filepath.Join(disk, "audit.jsonl")
	text := strings.Repeat(line(t0, "198.51.100.1"), 400) + line(t0, "203.0.113.7")
	writeFile(t, path, text, t0)
	l := startLimited(t, path, 0, &testClock{t: t0})
	free := disktest.Fill(t, disk)
	p := netip.MustParsePrefix("203.0.113.7/32")
	var space *SpaceError
	if got, err := l.Erase(p); !errors.As(err, &space) || !errors.Is(err, syscall.ENOSPC) || got.Records != 0 {
		t.Fatalf("Erase on a full disk = %+v, %v; want a SpaceError", got, err)
	}
	if msg := space.Error(); !strings.Contains(msg, "the disk is full") || !strings.Contains(msg, path) {
		t.Errorf("the message is %q", msg)
	}
	if files, err := os.ReadDir(disk); err != nil || len(files) != 2 || readFile(t, path) != text {
		t.Errorf("the log changed, or a copy is left: %v, %v", files, err)
	}
	free()
	if got, err := l.Erase(p); err != nil || got.Records != 1 {
		t.Errorf("Erase with room again = %+v, %v", got, err)
	}
	l.Write(record("again"))
	if err := l.Ready(); err != nil {
		t.Error(err)
	}
}
