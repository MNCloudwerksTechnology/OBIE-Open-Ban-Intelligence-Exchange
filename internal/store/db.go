package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dgraph-io/badger/v4"
	"github.com/dgraph-io/badger/v4/options"
	"github.com/dgraph-io/ristretto/v2"
)

// Default intervals of the background loops.
const (
	DefaultSweepInterval = time.Minute
	DefaultGCInterval    = 10 * time.Minute
)

// DefaultMaxIndicators is the default of Options.MaxIndicators
// (store.max_indicators).
const DefaultMaxIndicators = 1_000_000

// spaceInterval is how often the store looks at its disk when nothing is
// written; memTableSize the size of Badger's memtables.
const (
	spaceInterval = 5 * time.Second
	memTableSize  = 16 << 20
)

// gcDiscardRatio is the share of stale data in a value-log file above which
// the GC rewrites it.
const gcDiscardRatio = 0.5

// Options configures a DB. Zero fields take their defaults.
type Options struct {
	// SweepInterval is how often expired verdicts and overrides are removed
	// and their indicators notified.
	SweepInterval time.Duration
	// GCInterval is how often the Badger value-log GC runs.
	GCInterval time.Duration
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// MaxIndicators caps the verdict records, one per publisher and
	// indicator. Beyond it a new one replaces the one that matters least, or
	// is refused (ADR 0054); only Self's own can exceed it.
	MaxIndicators int
	// Self is this node's peer ID: its verdicts are never evicted, and
	// always kept once they ended. Empty protects none.
	Self string
	// MaxEnded caps the verdicts of other publishers kept once they were
	// revoked, and those kept once they expired (ADR 0023); 0 means a tenth
	// of MaxIndicators, at least 1,000.
	MaxEnded int
	// EndedRetention is how long a verdict is kept after its expiry, and
	// once it ended (store.ended_retention); 0 means DefaultEndedRetention
	// (ADR 0032).
	EndedRetention time.Duration
	// MaxAge is the most time the store keeps what it holds of an address:
	// an event, a verdict and an ended one from when they were issued, and
	// an override from when it expired (node.retention); 0 for no limit. An
	// override in effect is kept (ADR 0051).
	MaxAge time.Duration
	// Trusted are the peer IDs of the publishers whose verdicts count for
	// the operator; see SetTrusted. What the store keeps for all others is
	// bounded for them together (ADR 0042).
	Trusted []string
	// Agreement says when the verdicts of those in Trusted, and of Self, are
	// enough to block an indicator: such verdicts are the last to make room.
	// Nil means never.
	Agreement Agreement
	// MaxEarlyRevocations caps the revocations kept of verdicts the store
	// has not seen: those of all publishers not in Trusted together, and
	// those of each trusted one. This node's own are always kept. 0 means a
	// tenth of MaxIndicators, at least 1,000.
	MaxEarlyRevocations int
}

func (o Options) withDefaults() Options {
	if o.SweepInterval <= 0 {
		o.SweepInterval = DefaultSweepInterval
	}
	if o.GCInterval <= 0 {
		o.GCInterval = DefaultGCInterval
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxIndicators <= 0 {
		o.MaxIndicators = DefaultMaxIndicators
	}
	if o.MaxEnded <= 0 {
		o.MaxEnded = max(o.MaxIndicators/10, minMaxEnded)
	}
	if o.MaxEarlyRevocations <= 0 {
		o.MaxEarlyRevocations = max(o.MaxIndicators/10, minMaxEnded)
	}
	if o.EndedRetention <= 0 {
		o.EndedRetention = DefaultEndedRetention
	}
	return o
}

// DB is the BadgerDB-backed Store and the lifecycle subsystem that owns the
// database: Start opens it, Stop closes it. Every method except Start, Stop,
// Name, Ready, Stats and Subscribe returns ErrClosed while it is not open.
type DB struct {
	dir  string // empty for an in-memory database
	log  *slog.Logger
	opts Options

	// mu guards db: operations hold it shared, Start and Stop exclusively,
	// so the database is never closed under a running operation.
	mu sync.RWMutex
	db *badger.DB
	// writeMu serializes all writes, so each read-check-write is atomic.
	writeMu sync.Mutex

	subsMu  sync.Mutex
	subs    map[int]func(Change)
	nextSub int

	counters counters
	// verdicts is the number of verdict records: of expiry index entries
	// pointing at one. Changed only with writeMu held.
	verdicts atomic.Int64
	// full is set once the store reached MaxIndicators; see warnFull.
	full atomic.Bool
	// room knows which record makes room for another, and removed are those
	// the running Put took out of it. The counts and the time are of
	// noteTrustedLoss. Guarded by writeMu.
	room                     *room
	removed                  []*held
	lossEvicted, lossRefused int
	lossWarned               time.Time
	// endedCounts counts the ended verdicts kept (ADR 0023), and endedFull
	// is set once other publishers' reached MaxEnded; see warnEndedFull.
	endedCounts endedTally
	endedFull   atomic.Bool
	// guests bounds what is kept for publishers besides that (ADR 0042).
	guests guests
	// queue names the events that wait to be sent (ADR 0050).
	queue outgoing

	// statfs asks about the disk and syncDB brings the database onto it;
	// tests replace them.
	statfs func(dir string) (diskSpace, error)
	syncDB func(*badger.DB) error
	// tableBytes is the size of the tables, unwritable whether the disk is
	// full or read-only; see checkSpace.
	tableBytes atomic.Int64
	spaceMu    sync.Mutex
	unwritable bool
	// journal holds the overrides changed while the disk is full; nil in
	// memory, or if it could not be set up.
	journal atomic.Pointer[journal]
	// dirSynced is the modification time of dir when it was last synced;
	// guarded by writeMu.
	dirSynced time.Time

	// dueNotified is up to when expiries were notified without a sweep; see
	// notifyDue.
	dueMu       sync.Mutex
	dueNotified time.Time

	loopMu  sync.Mutex
	loopErr error
	syncErr error
	stop    chan struct{}
	done    chan struct{}
}

var _ Store = (*DB)(nil)

// New returns the store subsystem for the database in dir, typically
// <node.state_dir>/db. The database is opened by Start.
func New(dir string, log *slog.Logger, opts Options) *DB {
	opts = opts.withDefaults()
	s := &DB{dir: dir, log: log, opts: opts, subs: map[int]func(Change){}, endedCounts: endedTally{self: opts.Self},
		guests: guests{self: opts.Self, maxEarly: opts.MaxEarlyRevocations, maxSeen: max(opts.MaxIndicators, minMaxEnded),
			early: map[string]int{}},
		room: newRoom(opts.Self), statfs: statfs, syncDB: (*badger.DB).Sync}
	s.SetTrusted(opts.Trusted, opts.Agreement)
	return s
}

// NewMemory returns a store subsystem whose database lives in memory only.
// It behaves exactly like one on disk and is meant for tests.
func NewMemory(log *slog.Logger, opts Options) *DB {
	return New("", log, opts)
}

// Name returns the subsystem name.
func (s *DB) Name() string { return Name }

// Start opens the database and starts the expiry sweep and value-log GC.
func (s *DB) Start(context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return errors.New("store already started")
	}
	if s.dir != "" {
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return fmt.Errorf("create database directory: %w", err)
		}
		if err := checkFiles(s.dir, s.badgerOptions()); err != nil {
			return openError(s.dir, err)
		}
		// Badger does not survive a full disk while it opens.
		if err := checkOpen(s.dir, s.statfs); err != nil {
			return openError(s.dir, err)
		}
	}
	db, err := badger.Open(s.badgerOptions())
	if err != nil {
		return openError(s.dir, err)
	}
	s.db = db
	if err := s.applyMaxAge(db); err != nil {
		_ = db.Close()
		s.db = nil
		return fmt.Errorf("apply the retention limit in %s: %w", s.dir, err)
	}
	var n int64
	var ended map[string]EndedCount
	var early map[string]int
	var seen int
	var waiting []*queued
	err = db.View(func(txn *badger.Txn) error {
		n = s.readRoom(txn, s.opts.Now())
		early, seen = countGuests(txn)
		var err error
		if waiting, err = s.loadQueue(txn); err != nil {
			return err
		}
		ended, err = s.countEnded(txn)
		return err
	})
	if err != nil {
		_ = db.Close()
		s.db = nil
		return fmt.Errorf("count verdicts in %s: %w", s.dir, err)
	}
	s.verdicts.Store(0)
	s.addVerdicts(int(n))
	s.endedCounts.reset(ended)
	s.guests.reset(early, seen)
	s.queue.reset(waiting)
	s.endedFull.Store(false)
	s.setLoopErr(nil)
	s.setSyncErr(nil)
	s.setUpSpace()
	s.stop, s.done = make(chan struct{}), make(chan struct{})
	go s.loop(s.stop, s.done)
	s.log.Info("database opened", "dir", s.dir, "verdicts", n, "max_indicators", s.opts.MaxIndicators)
	return nil
}

// Stop ends the background loops and closes the database. If ctx expires
// before a running sweep finished, the database is still closed once the
// sweep's current step has.
func (s *DB) Stop(ctx context.Context) error {
	s.mu.Lock()
	stop, done := s.stop, s.done
	s.stop = nil // a concurrent Stop returns right away
	s.mu.Unlock()
	if stop == nil {
		return nil
	}
	close(stop)
	select {
	case <-done:
	case <-ctx.Done():
		s.log.Warn("background loop did not stop in time; closing database anyway")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	db := s.db
	s.db = nil
	if s.dir != "" {
		if full := checkOpen(s.dir, s.statfs); full != nil {
			// Closing writes the memtable out, which a full disk turns into
			// a crash and a read-only one into an endless retry. Its log
			// holds the same, and the next start reads it.
			s.log.Warn("the database is left as after a crash, because its disk is full or read-only; the next start recovers it",
				"error", full)
			return s.syncDB(db)
		}
	}
	err := db.Close()
	if err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	return nil
}

// setUpSpace prepares the open store for a full disk: it takes the space of
// the journal and stores what an earlier run left in it.
func (s *DB) setUpSpace() {
	s.journal.Store(nil)
	if s.dir == "" {
		return
	}
	s.measureTables()
	j, err := openJournal(s.dir)
	if err == nil {
		err = j.allocate()
	}
	if j != nil {
		s.journal.Store(j)
	}
	if err != nil {
		s.log.Warn("cannot reserve space for overrides; none can be changed while the disk is full", "error", err)
	}
}

// sync returns once everything written so far is on disk. Badger only hands
// its writes to the kernel, which a power loss undoes. Callers hold writeMu,
// so that no other write moves the data into a file Sync does not cover.
func (s *DB) sync() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.dir == "" {
		return nil
	}
	if s.db == nil {
		return ErrClosed
	}
	err := s.syncDB(s.db)
	if err == nil {
		err = s.syncDir()
	}
	if err != nil {
		err = fmt.Errorf("%w: sync the database: %w", ErrNotSynced, err)
	}
	s.setSyncErr(err)
	return err
}

// syncDir syncs the database directory if files were added since the last
// time: Badger does not when it starts a new log.
func (s *DB) syncDir() error {
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	info, err := d.Stat()
	if err != nil || info.ModTime().Equal(s.dirSynced) {
		return err
	}
	if err := d.Sync(); err != nil {
		return err
	}
	s.dirSynced = info.ModTime()
	return nil
}

// Ready reports whether the database is open, its disk takes writes and the
// last sweep and sync succeeded.
func (s *DB) Ready() error {
	s.mu.RLock()
	open := s.db != nil
	s.mu.RUnlock()
	if !open {
		return ErrClosed
	}
	if err := s.checkSpace(); err != nil {
		return fmt.Errorf("new verdicts are not stored: %w", err)
	}
	s.loopMu.Lock()
	defer s.loopMu.Unlock()
	return errors.Join(s.loopErr, s.syncErr)
}

// CacheBytes returns the bytes held in Badger's block and index caches,
// which fill up to their configured sizes; 0 while the database is closed.
func (s *DB) CacheBytes() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return 0
	}
	var n int64
	for _, m := range []*ristretto.Metrics{s.db.BlockCacheMetrics(), s.db.IndexCacheMetrics()} {
		if m != nil {
			n += int64(m.CostAdded()) - int64(m.CostEvicted()) // #nosec G115 -- bounded by the cache sizes.
		}
	}
	return n
}

// Stats returns the Put outcomes counted so far.
func (s *DB) Stats() Stats {
	return s.counters.stats()
}

// Subscribe registers fn for change notifications; see Store.
func (s *DB) Subscribe(fn func(Change)) func() {
	s.subsMu.Lock()
	defer s.subsMu.Unlock()
	id := s.nextSub
	s.nextSub++
	s.subs[id] = fn
	return func() {
		s.subsMu.Lock()
		defer s.subsMu.Unlock()
		delete(s.subs, id)
	}
}

// notify calls every subscriber for each change. It must not be called with
// writeMu held, so that subscribers may read the store.
func (s *DB) notify(changes []Change) {
	if len(changes) == 0 {
		return
	}
	s.subsMu.Lock()
	subs := make([]func(Change), 0, len(s.subs))
	for _, fn := range s.subs {
		subs = append(subs, fn)
	}
	s.subsMu.Unlock()
	for _, c := range changes {
		for _, fn := range subs {
			fn(c)
		}
	}
}

// view runs fn in a read-only transaction.
func (s *DB) view(fn func(txn *badger.Txn) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return ErrClosed
	}
	return s.db.View(fn)
}

// update runs fn in a read-write transaction. Callers hold writeMu.
func (s *DB) update(fn func(txn *badger.Txn) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return ErrClosed
	}
	return s.db.Update(fn)
}

// loop runs the expiry sweep and the value-log GC until stop is closed.
func (s *DB) loop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	sweep := time.NewTicker(s.opts.SweepInterval)
	defer sweep.Stop()
	gc := time.NewTicker(s.opts.GCInterval)
	defer gc.Stop()
	space := time.NewTicker(spaceInterval)
	defer space.Stop()
	full := false
	for {
		select {
		case <-stop:
			return
		case <-space.C:
			was := full
			s.writeMu.Lock()
			err := s.writable()
			s.writeMu.Unlock()
			full = isSpaceError(err)
			if err != nil && !full {
				s.log.Error("storing the overrides changed while the disk was full failed; the node tries again", "error", err)
			}
			if was && !full {
				sweep.Reset(s.opts.SweepInterval)
				s.sweepNow(stop)
			}
		case <-sweep.C:
			s.measureTables()
			s.sweepNow(stop)
		case <-gc.C:
			if s.checkSpace() != nil {
				continue
			}
			if err := s.runValueLogGC(); err != nil {
				s.log.Warn("value log GC failed", "error", err)
			}
		}
	}
}

func isSpaceError(err error) bool {
	var space *SpaceError
	return errors.As(err, &space)
}

// sweepNow runs the sweep and records its result, unless the store is
// stopping: the result no longer reflects readiness then.
func (s *DB) sweepNow(stop <-chan struct{}) {
	err := s.Sweep(s.opts.Now())
	select {
	case <-stop:
		return
	default:
	}
	if isSpaceError(err) {
		err = nil // Ready reports it, and the sweep runs once there is space.
	}
	if err != nil {
		s.log.Error("expiry sweep failed", "error", err)
		err = fmt.Errorf("expiry sweep: %w", err)
	}
	s.setLoopErr(err)
}

func (s *DB) setSyncErr(err error) {
	s.loopMu.Lock()
	defer s.loopMu.Unlock()
	s.syncErr = err
}

func (s *DB) setLoopErr(err error) {
	s.loopMu.Lock()
	defer s.loopMu.Unlock()
	s.loopErr = err
}

// runValueLogGC rewrites value-log files until none is worth rewriting.
func (s *DB) runValueLogGC() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil || s.dir == "" {
		return nil // closed, or in memory: there is no value log
	}
	for {
		err := s.db.RunValueLogGC(gcDiscardRatio)
		switch {
		case errors.Is(err, badger.ErrNoRewrite):
			return nil
		case err != nil:
			return err
		}
	}
}

// badgerOptions sizes Badger for a small VPS (ADR 0008). Every block's
// checksum is verified when it is read, so damage on disk is reported
// instead of read as data; checkFiles verifies all tables before the
// database opens (ADR 0017).
func (s *DB) badgerOptions() badger.Options {
	opts := badger.DefaultOptions(s.dir).
		WithChecksumVerificationMode(options.OnBlockRead).
		WithLogger(badgerLogger{s.log}).
		WithMetricsEnabled(false).
		WithMemTableSize(memTableSize).
		WithNumMemtables(2).
		WithBlockCacheSize(32 << 20).
		WithIndexCacheSize(16 << 20).
		WithValueLogFileSize(64 << 20)
	if s.dir == "" {
		opts = opts.WithInMemory(true)
	}
	return opts
}

// badgerLogger forwards Badger's log output to slog. Badger's info messages
// are routine (compactions, flushes) and logged at debug level.
type badgerLogger struct{ log *slog.Logger }

func (l badgerLogger) Errorf(format string, args ...any) {
	l.log.Error(strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (l badgerLogger) Warningf(format string, args ...any) {
	l.log.Warn(strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (l badgerLogger) Infof(format string, args ...any) {
	l.log.Debug(strings.TrimSpace(fmt.Sprintf(format, args...)))
}

func (l badgerLogger) Debugf(format string, args ...any) {
	l.log.Debug(strings.TrimSpace(fmt.Sprintf(format, args...)))
}
