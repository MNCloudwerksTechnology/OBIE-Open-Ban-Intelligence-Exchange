// Package audit writes the decision audit log: one JSON object per line
// for every decision change, with Elastic Common Schema (ECS) field names,
// so Loki, Elasticsearch, Splunk and other SIEMs ingest it as is. The file
// is only ever appended to and is reopened on SIGHUP, so logrotate can
// move it away (ADR 0015); with node.retention the node does so itself
// (ADR 0051). The last records are also kept in memory, with
// or without a file, and both can be read back newest first for the
// console's activity timeline (ADR 0025).
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Name is the subsystem name of the audit log.
const Name = "audit"

// fileMode is the mode of a newly created audit log.
const fileMode = 0o640

// timeFormat is the format of @timestamp: UTC with milliseconds.
const timeFormat = "2006-01-02T15:04:05.000Z07:00"

// Action is the event.action of a record.
type Action string

// Actions, one per kind of decision change.
const (
	// ActionBlockAdded: an indicator became blocked.
	ActionBlockAdded Action = "block-added"
	// ActionBlockUpdated: a block's expiry, score, publishers or rule changed.
	ActionBlockUpdated Action = "block-updated"
	// ActionBlockRemoved: an indicator is no longer blocked.
	ActionBlockRemoved Action = "block-removed"
	// ActionAllowed: the allow-list or a force-allow override keeps an
	// indicator with verdicts from being blocked.
	ActionAllowed Action = "allowed-by-allowlist"
	// ActionGroupLimited: an indicator would be blocked if every publisher
	// of a group counted, and is not (ADR 0043).
	ActionGroupLimited Action = "group-limited"
	// ActionOverrideSet: the operator set or replaced an override.
	ActionOverrideSet Action = "override-set"
	// ActionOverrideRemoved: the operator deleted an override.
	ActionOverrideRemoved Action = "override-removed"
	// ActionLocalReport: this node issued a verdict on a local detection.
	ActionLocalReport Action = "local-report"
	// ActionRevocation: this node revoked one of its verdicts.
	ActionRevocation Action = "revocation"
	// ActionAddressErased: the operator erased an address from the node; the
	// record does not name it (ADR 0051).
	ActionAddressErased Action = "address-erased"
	// ActionPeerConnected: the mesh connected to a peer.
	ActionPeerConnected Action = "peer-connected"
	// ActionPeerDisconnected: the mesh lost its last connection to a peer.
	ActionPeerDisconnected Action = "peer-disconnected"
	// ActionConfigReloaded: a reload of the configuration took effect.
	ActionConfigReloaded Action = "config-reloaded"
	// ActionModeChanged: a reload switched node.mode.
	ActionModeChanged Action = "mode-changed"
	// ActionBlockingStopped: an emergency stop removed every block (ADR
	// 0040).
	ActionBlockingStopped Action = "blocking-stopped"
	// ActionBlockingReleased: the emergency stop ended.
	ActionBlockingReleased Action = "blocking-released"
	// ActionBlockingTrialStarted: the node blocks until a time limit.
	ActionBlockingTrialStarted Action = "blocking-trial-started"
	// ActionBlockingTrialConfirmed: the operator ended the trial, and the
	// node goes on blocking.
	ActionBlockingTrialConfirmed Action = "blocking-trial-confirmed"
	// ActionBlockingTrialEnded: the trial ended without a confirmation.
	ActionBlockingTrialEnded Action = "blocking-trial-ended"
)

// OutcomeSuccess is the event.outcome of every record: only changes that
// took effect are recorded.
const OutcomeSuccess = "success"

// Scores are the numbers behind a decision.
type Scores struct {
	Score     float64
	Threshold float64
	// Publishers counts the publishers whose verdicts contribute, a group
	// once.
	Publishers int
}

// Contributor is a verdict that counts in a block: one entry of
// obie.contributors (ADR 0032).
type Contributor struct {
	PeerID     string  `json:"peer_id"`
	Weight     float64 `json:"weight"`
	Confidence float64 `json:"confidence"`
	VerdictID  string  `json:"verdict_id"`
	// Group is the publisher's group, if any (ADR 0043).
	Group string `json:"group,omitempty"`
}

// Group is how a group of publishers counts in a decision: one entry of
// obie.groups (ADR 0043).
type Group struct {
	Group string `json:"group"`
	// Publishers counts its publishers among the contributors; Score is the
	// highest of their scores, the one that counts.
	Publishers int     `json:"publishers"`
	Score      float64 `json:"score"`
}

// Record is one change: of a decision, an override, a verdict this node
// issued, a peer's connection, the configuration or the mode (ADR 0025).
type Record struct {
	Action Action
	// Indicator is the address or range the change is about; zero for
	// changes about no address.
	Indicator obieproto.Indicator
	// Rule names the rule behind the change (rule.name), e.g. "consensus",
	// "allowlist" or "force_block".
	Rule string
	// Reason explains the change in one line (event.reason).
	Reason string
	// State is the decision state after the change; empty for records that
	// are not decisions.
	State string
	// Scores are set for decisions.
	Scores *Scores
	// Contributors are the verdicts that count in a block, or in what is
	// none because of a group; set (if empty, not nil) for those records
	// only. Groups are the groups among them, by label.
	Contributors []Contributor
	Groups       []Group
	// Cause is what triggered a decision change, e.g. "verdict" or "reload".
	Cause string
	// ExpiresAt is when a block, override, verdict, emergency stop or trial
	// ends; zero for never.
	ExpiresAt time.Time
	// EventID is the ID of the event this node issued.
	EventID string
	// Revokes is the ID of the verdict a revocation withdraws.
	Revokes string
	// Note is the operator's note on an override or on the blocking switch.
	Note string
	// PreviousMode is node.mode before a mode change.
	PreviousMode string
	// PeerID and PeerName are the peer of a connection change; PeerName
	// is its trust.publishers name, if any.
	PeerID, PeerName string
	// Settings are the keys a reload changed and applied; RestartSettings
	// the keys that wait for a restart.
	Settings, RestartSettings []string
	// Erased counts what an erasure removed, by where it was.
	Erased map[string]int
	// Origin is who carried out an operator action, and through which
	// door; zero for changes no operator made (ADR 0026), except those of
	// the blocking switch, whose Via says what made them.
	Origin Origin
}

// Log appends Records to the audit log file and keeps the last
// MemoryEntries of them in memory. It implements lifecycle.Subsystem:
// Start opens the file, Stop closes it. Without a path it keeps the
// records in memory only. The methods of a nil *Log do nothing, so callers
// need not check whether auditing is enabled.
type Log struct {
	path string
	mode func() string
	now  func() time.Time
	log  *slog.Logger
	// maxAge is Options.MaxAge; stopRetention ends the goroutine that applies
	// it. filesMu serializes what moves or rewrites files.
	maxAge        time.Duration
	stopRetention func()
	filesMu       sync.Mutex

	mu sync.Mutex
	f  *os.File
	// readErr says why f cannot be read back; nil if it can. gen counts
	// the files opened, so a cursor into an earlier one is recognized.
	readErr error
	gen     uint64
	// torn is set while the file ends in a part of a line, which the next
	// record must not continue.
	torn bool
	// failed is why the last record was lost, nil once one was written; lost
	// counts the records lost since the start.
	failed error
	lost   uint64
	// seq numbers the records from 1; tail holds the record with number n
	// at (n-1) % MemoryEntries, the last MemoryEntries of them.
	seq  uint64
	tail []*Entry
}

// Options configures a Log.
type Options struct {
	// Mode returns the current node.mode for obie.mode. Required.
	Mode func() string
	// Now is the clock of @timestamp; time.Now when nil.
	Now func() time.Time
	// MaxAge is the most time a record is kept, in memory, in the file and in
	// the files it was moved to (node.retention); 0 for no limit (ADR 0051).
	MaxAge time.Duration
}

// New returns the audit log at path; with an empty path, the records are
// kept in memory only.
func New(path string, opts Options, log *slog.Logger) *Log {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Log{path: path, mode: opts.Mode, now: opts.Now, log: log, maxAge: opts.MaxAge, stopRetention: func() {}, tail: make([]*Entry, MemoryEntries)}
}

// Path returns the path of the audit log file; empty if the records are
// kept in memory only.
func (l *Log) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Name returns the subsystem name.
func (l *Log) Name() string { return Name }

// Start opens the file, creating it if needed; without a path it does
// nothing.
func (l *Log) Start(context.Context) error {
	if l.path == "" {
		l.startRetention()
		return nil
	}
	f, readErr, err := l.open(l.path)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = f.Close()
		return errors.New("audit log already started")
	}
	l.use(f, readErr)
	l.log.Info("audit log opened", "path", l.path)
	l.startRetention()
	return nil
}

// use makes f the file records are written to; readErr says why it
// cannot be read back. A file other than the previous one starts a new
// generation: positions in the previous one do not apply to it. The
// caller holds mu.
func (l *Log) use(f *os.File, readErr error) {
	if !sameFile(l.f, f) {
		l.gen++
		l.torn = false
	}
	if readErr == nil {
		l.torn = endsInPartOfLine(f)
	}
	l.f, l.readErr = f, readErr
	if readErr != nil {
		l.log.Warn("the console cannot show the audit log's history", "path", l.path, "reason", readErr)
	}
}

// endsInPartOfLine reports whether the last line of f has no end, as a crash
// or a full disk leaves it.
func endsInPartOfLine(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	var last [1]byte
	_, err = f.ReadAt(last[:], info.Size()-1)
	return err == nil && last[0] != '\n'
}

// Ready returns why the last record could not be written, and how many were
// lost since the start.
func (l *Log) Ready() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed == nil {
		return nil
	}
	return fmt.Errorf("the last record could not be written; records lost since the start: %d: %w", l.lost, l.failed)
}

// Detail says how many records are missing in the file, also after the log
// recovered.
func (l *Log) Detail() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost == 0 {
		return ""
	}
	return fmt.Sprintf("records lost since the start: %d", l.lost)
}

// lose counts a record that could not be written because of err. Callers
// hold mu.
func (l *Log) lose(err error) {
	l.failed = err
	l.lost++
	lostTotal.Inc()
	failingGauge.Set(1)
}

// sameFile reports whether a and b are open on the same file, as when a
// reload reopens a log that logrotate did not move.
func sameFile(a, b *os.File) bool {
	if a == nil || b == nil {
		return false
	}
	ia, errA := a.Stat()
	ib, errB := b.Stat()
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// Stop closes the file.
func (l *Log) Stop(context.Context) error {
	l.stopRetention()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	if err != nil {
		return fmt.Errorf("close audit log: %w", err)
	}
	return nil
}

// Reopen opens the file at the configured path again, e.g. after
// logrotate moved it away, and closes the previous one. If the file cannot
// be opened, writing goes on to the previous one.
func (l *Log) Reopen() error {
	if l == nil || l.path == "" {
		return nil
	}
	l.mu.Lock()
	// With mu held: a rewrite could else replace the file just opened, and
	// what is written to it would be lost.
	f, readErr, err := l.open(l.path)
	if err != nil {
		l.mu.Unlock()
		l.log.Error("reopening the audit log failed; writing on to the previous file", "path", l.path, "error", err)
		return err
	}
	old := l.f
	l.use(f, readErr)
	l.mu.Unlock()
	if old != nil {
		if err := old.Close(); err != nil {
			l.log.Warn("closing the previous audit log failed", "error", err)
		}
	}
	l.log.Info("audit log reopened", "path", l.path)
	return nil
}

// open opens the file at path for appending, and for reading back too if the
// node may read it (ADR 0025); readErr says why it cannot, nil if it can.
func (l *Log) open(path string) (f *os.File, readErr error, err error) {
	f, err = os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, fileMode) // #nosec G304 -- the operator chooses audit.path.
	if errors.Is(err, fs.ErrPermission) {
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode) // #nosec G304 -- as above.
		readErr = ErrWriteOnly
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open audit log: %w", err)
	}
	if info, statErr := f.Stat(); readErr == nil && (statErr != nil || !info.Mode().IsRegular()) {
		readErr = ErrNotRegular // e.g. /dev/stdout: what was written cannot be read back
	}
	return f, readErr, nil
}

// Write appends r as one line and keeps it in memory. A failure is
// logged; the change it records takes effect anyway.
func (l *Log) Write(r Record) {
	if l == nil {
		return
	}
	e := l.entry(r)
	if l.path == "" {
		l.mu.Lock()
		l.keep(&e)
		l.mu.Unlock()
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // one line, ending in a newline
	enc.SetEscapeHTML(false)     // reasons hold ">=" and "<"
	if err := enc.Encode(e); err != nil {
		l.log.Error("encoding an audit record failed", "action", r.Action, "error", err)
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lose(err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keep(&e)
	if l.f == nil {
		l.lose(errors.New("the audit log is not open"))
		l.log.Error("audit log is not open; record lost", "action", r.Action, "indicator", indicatorKey(r.Indicator))
		return
	}
	if err := l.append(buf.Bytes()); err != nil {
		l.lose(err)
		l.log.Error("writing the audit log failed; record lost", "action", r.Action, "indicator", indicatorKey(r.Indicator),
			"error", err)
		return
	}
	if l.failed != nil {
		l.failed = nil
		failingGauge.Set(0)
		l.log.Info("the audit log is written again", "path", l.path, "lost", l.lost)
	}
}

// append writes line to the file, on a line of its own. If only a part of it
// fits, that part is taken back, or else ended before the next record.
// Callers hold mu.
func (l *Log) append(line []byte) error {
	if l.torn {
		line = append([]byte{'\n'}, line...)
	}
	n, err := l.f.Write(line)
	switch {
	case err == nil:
		l.torn = false
	case n > 0:
		info, statErr := l.f.Stat()
		taken := statErr == nil && info.Mode().IsRegular() && l.f.Truncate(info.Size()-int64(n)) == nil
		l.torn = l.torn || !taken
	}
	return err
}

// Entry is a record in ECS form: one line of the audit log, and one entry
// of the console's activity timeline (ADR 0025).
type Entry struct {
	Timestamp string        `json:"@timestamp"`
	Event     EventFields   `json:"event"`
	Source    *SourceFields `json:"source,omitempty"`
	Rule      *RuleFields   `json:"rule,omitempty"`
	User      *UserFields   `json:"user,omitempty"`
	Obie      ObieFields    `json:"obie"`
}

// EventFields are the ECS event.* fields.
type EventFields struct {
	Kind    string `json:"kind"`
	Module  string `json:"module"`
	Dataset string `json:"dataset"`
	Action  Action `json:"action"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// SourceFields are the ECS source.* fields.
type SourceFields struct {
	IP string `json:"ip"`
}

// RuleFields are the ECS rule.* fields.
type RuleFields struct {
	Name string `json:"name"`
}

// UserFields are the ECS user.* fields: the local user who carried out an
// operator action.
type UserFields struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// ObieFields are OBIE's own fields.
type ObieFields struct {
	Indicator  string   `json:"indicator,omitempty"`
	Mode       string   `json:"mode"`
	State      string   `json:"state,omitempty"`
	Score      *float64 `json:"score,omitempty"`
	Threshold  *float64 `json:"threshold,omitempty"`
	Publishers *int     `json:"publishers,omitempty"`
	// Contributors is written for block and group-limited records, as [] if
	// none counts, and left out of the others.
	Contributors    []Contributor `json:"contributors,omitzero"`
	Groups          []Group       `json:"groups,omitempty"`
	Cause           string        `json:"cause,omitempty"`
	ExpiresAt       string        `json:"expires_at,omitempty"`
	EventID         string        `json:"event_id,omitempty"`
	Revokes         string        `json:"revokes,omitempty"`
	Note            string        `json:"note,omitempty"`
	PreviousMode    string        `json:"previous_mode,omitempty"`
	PeerID          string        `json:"peer_id,omitempty"`
	PeerName        string        `json:"peer_name,omitempty"`
	Settings        []string      `json:"settings,omitempty"`
	RestartSettings []string      `json:"restart_settings,omitempty"`
	// Erased counts what an erasure removed, by where it was.
	Erased map[string]int `json:"erased,omitempty"`
	// Origin is the door of an operator action: console or admin-api. The
	// blocking switch has more: internal/blocking.
	Origin string `json:"origin,omitempty"`
}

// Time returns @timestamp as a time; zero if it is not one.
func (e *Entry) Time() time.Time {
	t, err := time.Parse(time.RFC3339Nano, e.Timestamp)
	if err != nil {
		return time.Time{}
	}
	return t
}

func (l *Log) entry(r Record) Entry {
	e := Entry{
		Timestamp: l.now().UTC().Format(timeFormat),
		Event: EventFields{Kind: "event", Module: "obie", Dataset: "obie.audit", Action: r.Action, Outcome: OutcomeSuccess,
			Reason: r.Reason},
		Obie: ObieFields{Indicator: indicatorKey(r.Indicator), Mode: l.mode(), State: r.State, Cause: r.Cause,
			EventID: r.EventID, Revokes: r.Revokes, Note: r.Note, PreviousMode: r.PreviousMode, PeerID: r.PeerID,
			PeerName: r.PeerName, Settings: r.Settings, RestartSettings: r.RestartSettings, Erased: r.Erased,
			Origin:       r.Origin.Via,
			Contributors: r.Contributors, Groups: r.Groups},
	}
	if r.Origin.UserID != "" {
		e.User = &UserFields{ID: r.Origin.UserID, Name: r.Origin.UserName}
	}
	if ip, ok := singleAddress(r.Indicator); ok {
		e.Source = &SourceFields{IP: ip.String()}
	}
	if r.Rule != "" {
		e.Rule = &RuleFields{Name: r.Rule}
	}
	if s := r.Scores; s != nil {
		e.Obie.Score, e.Obie.Threshold, e.Obie.Publishers = &s.Score, &s.Threshold, &s.Publishers
	}
	if !r.ExpiresAt.IsZero() {
		e.Obie.ExpiresAt = r.ExpiresAt.UTC().Format(timeFormat)
	}
	return e
}

// indicatorKey returns the key of ind, or "" for the zero indicator of a
// record about no address.
func indicatorKey(ind obieproto.Indicator) string {
	if ind.Kind == "" {
		return ""
	}
	return ind.Key()
}

// singleAddress returns the address of an indicator that names one
// address; source.ip holds no ranges.
func singleAddress(ind obieproto.Indicator) (netip.Addr, bool) {
	p, err := sovereignty.PrefixOf(ind)
	if err != nil || !p.IsSingleIP() {
		return netip.Addr{}, false
	}
	return p.Addr(), true
}
