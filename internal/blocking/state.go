// Package blocking is the switch above node.mode: the emergency stop,
// which keeps every block out of the firewall until it is released, and
// the trial, which blocks for a limited time unless the operator confirms
// it (ADR 0038). Both are kept in the state directory, not in the
// configuration, so they work with an invalid configuration and survive a
// reload; the stop survives a restart too.
package blocking

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

const (
	// FileName is the file in the state directory that keeps the stop, the
	// trial and the last change.
	FileName = "blocking.json"
	// StopFileName is the file in the state directory an operator creates
	// by hand to stop blocking; its existence is the stop.
	StopFileName = "stop-blocking"
)

// Limits of a file read from the state directory and of a note.
const (
	maxStateFile = 64 << 10
	maxStopFile  = 4 << 10
	// MaxNoteLength is the longest note in bytes, as for an override.
	MaxNoteLength = store.MaxNoteLength
)

// State is whether the switch is in effect.
type State string

// States.
const (
	// StateNormal: the node does what node.mode says.
	StateNormal State = "normal"
	// StateStopped: nothing is blocked, whatever node.mode says.
	StateStopped State = "stopped"
	// StateTrial: the node blocks, whatever node.mode says, until the
	// trial ends.
	StateTrial State = "trial"
)

// Origins of a change besides those of the audit package.
const (
	// OriginStopFile: the stop file was created or removed.
	OriginStopFile = "stop-file"
	// OriginTimeLimit: a time limit passed.
	OriginTimeLimit = "time-limit"
	// OriginTrial: a trial ended without confirmation.
	OriginTrial = "trial"
	// OriginRestart: the node started again during a trial.
	OriginRestart = "restart"
	// OriginReload: a reload switched node.mode to observe.
	OriginReload = "reload"
	// OriginStateFile: the saved state could not be read.
	OriginStateFile = "state-file"
)

// Actor is who changed the switch, when and why.
type Actor struct {
	At time.Time `json:"at"`
	// Origin is audit.OriginAdminAPI or one of the origins above.
	Origin string `json:"origin"`
	// UserID and UserName are the local user of an operator's change.
	UserID   string `json:"user_id,omitempty"`
	UserName string `json:"user_name,omitempty"`
	Note     string `json:"note,omitempty"`
}

// Stop is an emergency stop.
type Stop struct {
	Actor
	// Until is when the stop ends on its own; nil for not until released.
	Until *time.Time `json:"until,omitempty"`
	// File is set while the stop file holds the stop: removing the file
	// releases it.
	File bool `json:"file,omitempty"`
}

// Trial is blocking on trial.
type Trial struct {
	Actor
	// Until is when the trial ends unless it is confirmed.
	Until time.Time `json:"until"`
}

// Change is the last change of the switch.
type Change struct {
	Actor
	// Action is the audit action of the change, e.g. "blocking-stopped".
	Action audit.Action `json:"action"`
}

// saved is the content of FileName. A trial may run on top of a stop,
// which is in effect again once the trial ends.
type saved struct {
	Stop  *Stop   `json:"stop,omitempty"`
	Trial *Trial  `json:"trial,omitempty"`
	Last  *Change `json:"last,omitempty"`
}

func (s saved) state() State {
	switch {
	case s.Trial != nil:
		return StateTrial
	case s.Stop != nil:
		return StateStopped
	default:
		return StateNormal
	}
}

// load reads the saved state from dir; the zero state without a file.
func load(dir string) (saved, error) {
	path := filepath.Join(dir, FileName)
	data, err := readLimited(path, maxStateFile)
	if errors.Is(err, fs.ErrNotExist) {
		return saved{}, nil
	}
	if err != nil {
		return saved{}, err
	}
	var s saved
	if err := json.Unmarshal(data, &s); err != nil {
		return saved{}, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// readLimited reads the regular file at path of at most limit bytes.
func readLimited(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path) // #nosec G304 -- a fixed name in the state directory.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// save writes s to dir atomically and durably: the rename reaches the disk
// before it returns, so a stop survives a power failure right after it.
func save(dir string, s saved) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(dir, FileName, append(data, '\n'), 0o600)
}

func writeFile(dir, name string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails harmlessly after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return err
	}
	d, err := os.Open(dir) // #nosec G304 -- the state directory.
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// WriteStopFile creates the stop file in dir, for a node that does not
// answer; until is zero for no time limit. The node reads it within a
// second, or when it starts.
func WriteStopFile(dir string, until time.Time, note string) (string, error) {
	if err := checkNote(note); err != nil {
		return "", err
	}
	var b bytes.Buffer
	if !until.IsZero() {
		fmt.Fprintf(&b, "until: %s\n", until.UTC().Format(time.RFC3339))
	}
	if note != "" {
		fmt.Fprintf(&b, "note: %s\n", strings.Join(strings.Fields(note), " "))
	}
	// The node, which runs as another user, must be able to read it.
	return filepath.Join(dir, StopFileName), writeFile(dir, StopFileName, b.Bytes(), 0o644)
}

// stopFile is what the stop file asks for.
type stopFile struct {
	until *time.Time
	note  string
}

// readStopFile reads the stop file in dir and reports whether it is there
// and its time limit has not passed at now. Only its existence matters: an
// empty, unreadable or unclear file stops blocking without a limit, and so
// does one whose existence cannot be told.
func readStopFile(dir string, now time.Time) (stopFile, bool) {
	path := filepath.Join(dir, StopFileName)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return stopFile{}, false
	}
	data, err := readLimited(path, maxStopFile)
	if err != nil {
		return stopFile{}, true
	}
	var f stopFile
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "until":
			if t, err := time.Parse(time.RFC3339, value); err == nil {
				f.until = &t
			}
		case "note":
			f.note = cutNote(value)
		}
	}
	return f, f.until == nil || now.Before(*f.until)
}

// removeStopFile removes the stop file in dir, if there is one.
func removeStopFile(dir string) error {
	err := os.Remove(filepath.Join(dir, StopFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// checkNote reports what is wrong with an operator's note.
func checkNote(note string) error {
	switch {
	case len(note) > MaxNoteLength:
		return fmt.Errorf("%w: the note is longer than %d bytes", ErrInvalid, MaxNoteLength)
	case !utf8.ValidString(note):
		return fmt.Errorf("%w: the note is not valid UTF-8", ErrInvalid)
	default:
		return nil
	}
}

// cutNote makes a note from a file fit.
func cutNote(note string) string {
	note = strings.ToValidUTF8(note, "?")
	for len(note) > MaxNoteLength {
		_, size := utf8.DecodeLastRuneInString(note)
		note = note[:len(note)-size]
	}
	return note
}
