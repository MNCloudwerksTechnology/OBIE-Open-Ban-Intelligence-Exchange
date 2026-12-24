package audit

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// This file keeps no record longer than Options.MaxAge, and erases those
// about an address (ADR 0051). For the limit, the file in use is only moved
// away, so that a log shipper that follows it sees nothing twice. The files
// moved away, by the node or by logrotate, are deleted when they are past the
// limit, or rewritten without the records that are.

const (
	// segments is into how many files the node divides Options.MaxAge: it
	// moves the file away once its first record is that part of it old, and
	// deletes a file once its first record reaches the limit. A record is
	// therefore kept for at least all but one of the parts.
	segments = 8
	// tmpSuffix ends the name of a file while it is rewritten.
	tmpSuffix = ".obie-tmp"
	// rotatedFormat is what the node appends to the name of a file it moves
	// away.
	rotatedFormat = "20060102T150405Z"
	// A rewrite follows the records written meanwhile in up to maxSteps steps,
	// until one finds at most fewBytes or does not catch up (another). The rest
	// is copied while they wait.
	fewBytes = 64 << 10
	maxSteps = 8
	// maxTries is how often an erasure goes through the files moved away if
	// logrotate moves them on meanwhile.
	maxTries = 5
)

// file returns the file in use: the path of the log, or what that links to, so that
// a link stays one and the file behind it is the one moved or rewritten.
func (l *Log) file() string {
	if target, err := filepath.EvalSymlinks(l.path); err == nil {
		return target
	}
	return l.path // nothing is there, or no file, such as a pipe
}

// segment is the time a file is written to with Options.MaxAge.
func (l *Log) segment() time.Duration { return l.maxAge / segments }

// checkInterval is how often the files are checked. A record goes up to two
// of them early, so that none is ever past the limit.
func (l *Log) checkInterval() time.Duration {
	return min(max(l.segment()/24, time.Second), time.Hour)
}

// startRetention applies Options.MaxAge now and from then on.
func (l *Log) startRetention() {
	if l.maxAge <= 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	l.stopRetention = func() { cancel(); <-done }
	go func() {
		defer close(done)
		tick := time.NewTicker(l.checkInterval())
		defer tick.Stop()
		failing := false
		for {
			err := l.applyMaxAge(ctx, l.now())
			if err != nil && !failing && ctx.Err() == nil {
				l.log.Warn("old audit records cannot be removed; the node tries again", "error", err)
			}
			failing = err != nil
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

// applyMaxAge removes the records that are past Options.MaxAge at now, or
// will be before the next check.
func (l *Log) applyMaxAge(ctx context.Context, now time.Time) error {
	due := now.Add(2*l.checkInterval() - l.maxAge)
	l.forgetMemory(func(e *Entry) bool { return e.Time().Before(due) })
	if l.path == "" {
		return nil
	}
	l.filesMu.Lock()
	defer l.filesMu.Unlock()
	var errs []error
	if first, ok, err := l.firstRecord(l.file()); err != nil {
		errs = append(errs, err)
	} else if ok && !first.After(now.Add(-l.segment())) {
		errs = append(errs, l.rotate(now))
	}
	files, err := l.rotated()
	errs = append(errs, err)
	for _, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		errs = append(errs, l.trim(f, due, now.Add(l.segment()-l.maxAge)))
	}
	return errors.Join(errs...)
}

// trim removes a file moved away once its first record is before due:
// entirely, or but for its records from keep on.
func (l *Log) trim(path string, due, keep time.Time) error {
	first, ok, err := l.firstRecord(path)
	if err != nil {
		return err
	}
	if !ok {
		// Compressed in a way the node cannot read, or no audit records: the
		// time of its last change stands for all of it.
		info, err := os.Lstat(path)
		if err != nil || !info.ModTime().Before(due) || l.writesTo(info) {
			return ignoreMissing(err)
		}
		return ignoreMissing(os.Remove(path))
	}
	if !first.Before(due) {
		return nil
	}
	keeping := false
	_, err = l.rewriteMoved(path, func(line []byte) bool {
		if e, ok := parseEntry(line); ok {
			keeping = !e.Time().Before(keep)
		}
		return keeping // a line that is no record goes with the one before
	})
	if errors.Is(err, errMoved) {
		return nil // the next check finds it where it is now
	}
	return err
}

// firstRecord returns the time of the first record in the file at path; ok
// is false if there is none, or the node cannot read the file.
func (l *Log) firstRecord(path string) (first time.Time, ok bool, err error) {
	if !readable(path) {
		return time.Time{}, false, nil
	}
	err = eachLine(path, func(line []byte) error {
		if e, isEntry := parseEntry(line); isEntry {
			first, ok = e.Time(), true
			return io.EOF
		}
		return nil
	})
	return first, ok, ignoreMissing(err)
}

// writesTo reports whether info is of the file records are written to, which
// logrotate may have moved already.
func (l *Log) writesTo(info fs.FileInfo) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return false
	}
	mine, err := l.f.Stat()
	return err == nil && os.SameFile(info, mine)
}

// rotate moves the file in use away and starts a new one. Callers hold
// filesMu.
func (l *Log) rotate(now time.Time) error {
	path := l.file()
	info, err := os.Stat(path)
	if err != nil || !l.writesTo(info) || !info.Mode().IsRegular() {
		return ignoreMissing(err) // logrotate moved it, and will say so
	}
	name := path + "." + now.UTC().Format(rotatedFormat)
	for i := 2; ; i++ {
		if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s.%s-%d", path, now.UTC().Format(rotatedFormat), i)
	}
	if err := os.Rename(path, name); err != nil {
		return err
	}
	return l.Reopen()
}

// rotated returns the files next to the audit log that were it: those the
// node moved away and those logrotate did, whatever its options.
func (l *Log) rotated() ([]string, error) {
	dir, base := filepath.Split(l.file())
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	const part, packed = `[.-][0-9][0-9A-Za-z_-]*`, `(\.(gz|xz|bz2|zst|lz4|Z))?$`
	name := regexp.MustCompile(`^(` + regexp.QuoteMeta(base) + part + `|` + regexp.QuoteMeta(stem) + part +
		regexp.QuoteMeta(ext) + `)` + packed)
	entries, err := os.ReadDir(filepath.Clean(dir + "."))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		switch {
		case !e.Type().IsRegular() || e.Name() == base:
		case strings.HasPrefix(e.Name(), base) && strings.HasSuffix(e.Name(), tmpSuffix):
			_ = os.Remove(filepath.Join(dir, e.Name())) // left by a crash
		case name.MatchString(e.Name()):
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// readable reports whether the node can read the lines of the file at path:
// if it is not compressed, or with gzip.
func readable(path string) bool {
	return !slices.Contains([]string{".xz", ".bz2", ".zst", ".lz4", ".Z"}, filepath.Ext(path))
}

// eachLine calls fn with every line the file at path has now, without its
// newline, until fn fails; io.EOF ends it without an error. What is added
// meanwhile is not read, since it may come faster than fn takes it.
func eachLine(path string, fn func(line []byte) error) error {
	f, err := os.Open(path) // #nosec G304 -- the audit log and its siblings.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	r := io.LimitReader(f, info.Size())
	if filepath.Ext(path) == ".gz" {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}
	rest, err := readLines(bufio.NewReaderSize(r, 64<<10), fn)
	if err == nil && len(rest) > 0 {
		err = fn(rest)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// readLines calls fn with every whole line of r, without its newline. It
// returns what follows the last newline.
func readLines(r *bufio.Reader, fn func(line []byte) error) (rest []byte, err error) {
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return line, nil
		}
		if err == nil {
			err = fn(line[:len(line)-1])
		}
		if err != nil {
			return nil, err
		}
	}
}

// size returns the size of f, a file of the audit log. No record is being
// written then, so what is below it is final: whole records, but for a part of
// one that a crash or a full disk left at the end.
func (l *Log) size(f *os.File) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sizeOf(f)
}

func sizeOf(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// rewrite replaces the file at path by one with the lines keep is true for,
// or deletes it if there are none, and returns how many are gone. It asks keep
// only about what the file had at the start: the time it takes does not depend
// on how fast others append to it. What they do follows as it is.
//
// hold is called once nearly all of the new file is on the disk. If the node
// writes to the old one, hold says so and keeps mu; records then go to the new
// one. It may fail. It is not called for a compressed file.
//
// The new file only takes the place of the one it was made of: if logrotate
// moved that one away or emptied it meanwhile, rewrite fails with errMoved.
func (l *Log) rewrite(path string, keep func(line []byte) bool, hold func(src *os.File) (inUse bool, err error)) (removed int, err error) {
	src, err := os.Open(path) // #nosec G304 -- the audit log and its siblings.
	if err != nil {
		return 0, ignoreMissing(err)
	}
	defer func() { _ = src.Close() }()
	info, err := src.Stat()
	if err != nil {
		return 0, err
	}
	defer func() { err = spaceError(path, info.Size(), err) }()
	at, err := l.size(src)
	if err != nil {
		return 0, err
	}
	tmp := path + tmpSuffix
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) // #nosec G304 -- next to the audit log.
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(tmp)
		}
	}()
	// Whoever could read the file still can, whatever the umask; the group
	// stays if the node may set it.
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = out.Chown(-1, int(st.Gid))
	}
	if err := out.Chmod(info.Mode().Perm()); err != nil {
		return 0, err
	}
	var in io.Reader = io.NewSectionReader(src, 0, at)
	buf := bufio.NewWriterSize(out, 64<<10)
	var w io.Writer = buf
	var gz *gzip.Writer
	if filepath.Ext(path) == ".gz" {
		unpacked, err := gzip.NewReader(in)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", path, err)
		}
		in, gz = unpacked, gzip.NewWriter(buf)
		w = gz
	}
	kept := 0
	copyLine := func(line []byte) error {
		if !keep(line) {
			removed++
			return nil
		}
		kept++
		_, err := w.Write(append(line, '\n'))
		return err
	}
	rest, err := readLines(bufio.NewReaderSize(in, 64<<10), copyLine)
	next := at // where to go on
	if err == nil && len(rest) > 0 {
		err = copyLine(rest)
		next++ // the next record begins by ending this line
	}
	// follow copies what was added up to end, and returns how much it was.
	follow := func(end int64) (n int64, err error) {
		if end < at {
			return 0, errMoved // logrotate copied and emptied it
		}
		if at = end; end <= next {
			return 0, nil
		}
		n, err = io.Copy(buf, io.NewSectionReader(src, next, end-next))
		if err == nil && n < end-next {
			err = errMoved
		}
		next += n
		kept++
		return n, err
	}
	last := int64(math.MaxInt64)
	for step := 0; err == nil && gz == nil && step < maxSteps; step++ {
		var end, n int64
		if end, err = l.size(src); err != nil {
			break
		}
		if n, err = follow(end); err != nil {
			break
		}
		if err = errors.Join(buf.Flush(), out.Sync()); !another(n, last) {
			break
		}
		last = n
	}
	inUse := false
	if err == nil && gz == nil {
		if inUse, err = hold(src); err == nil {
			var end int64
			if end, err = sizeOf(src); err == nil {
				_, err = follow(end)
			}
		}
	}
	if err == nil && gz != nil {
		err = gz.Close()
	}
	if err == nil {
		err = errors.Join(buf.Flush(), out.Sync())
	}
	if err != nil {
		return 0, err
	}
	if err := out.Close(); err != nil {
		return 0, err
	}
	var newLog *os.File // what records are written to from now on
	var readErr error
	if inUse {
		// Before the old file is gone: if this fails, nothing has changed.
		if newLog, readErr, err = l.open(tmp); err != nil {
			return 0, err
		}
		defer func() {
			if err != nil {
				_ = newLog.Close()
			}
		}()
	}
	if at, statErr := os.Stat(path); statErr != nil || !os.SameFile(at, info) {
		return 0, errMoved
	}
	if kept == 0 && !inUse {
		return removed, errors.Join(os.Remove(tmp), os.Remove(path))
	}
	if err := errors.Join(os.Chtimes(tmp, time.Time{}, info.ModTime()), os.Rename(tmp, path)); err != nil {
		return 0, err
	}
	if inUse {
		_ = l.f.Close() // nothing of it is needed any more
		l.use(newLog, readErr)
	}
	return removed, nil
}

// SpaceError says why a file of the audit log could not be rewritten: its file
// system has no room for a second copy, or is read-only.
type SpaceError struct {
	Path string
	// Need is the size of the file.
	Need int64
	Err  error
}

// Error names the condition and, after "; ", what to do about it.
func (e *SpaceError) Error() string {
	dir := filepath.Dir(e.Path)
	if errors.Is(e.Err, syscall.EROFS) {
		return fmt.Sprintf("the file system of %s is read-only; look for disk errors (sudo dmesg) and make it writable again", e.Path)
	}
	return fmt.Sprintf("the disk is full: a second copy of %s needs up to %.1f MiB; free up disk space (sudo df -h %s shows how much there is)",
		e.Path, math.Ceil(float64(e.Need)/(1<<20)*10)/10, dir)
}

// Unwrap returns the error of the operating system.
func (e *SpaceError) Unwrap() error { return e.Err }

// spaceError makes err, from rewriting the file of size bytes at path, a
// *SpaceError if it is one.
func spaceError(path string, size int64, err error) error {
	for _, no := range []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS} {
		if errors.Is(err, no) {
			return &SpaceError{Path: path, Need: size, Err: err}
		}
	}
	return err
}

// another reports whether a rewrite takes another step after one that copied n
// bytes, and the one before it last. If n is not less, records come at least
// as fast as they are copied: every further step would only leave more for the
// end, when they wait.
func another(n, last int64) bool { return n > fewBytes && n < last }

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// forgetMemory forgets the records in memory that match, and returns how
// many.
func (l *Log) forgetMemory(match func(*Entry) bool) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for i, e := range l.tail {
		if e != nil && match(e) {
			l.tail[i] = nil
			n++
		}
	}
	return n
}

// Erased is what Erase did.
type Erased struct {
	// Records counts the records removed from the files, or from memory if
	// there are none.
	Records int
	// Unread are the files next to the audit log that the node could not
	// search, and why.
	Unread []string
}

// Erase removes every record about an address or range that p contains, from
// memory, from the audit log and from the files it was moved to; also those
// whose text names p itself, such as a note. A record written after it began
// may stay.
func (l *Log) Erase(p netip.Prefix) (Erased, error) {
	var out Erased
	if l == nil {
		return out, nil
	}
	about := func(line []byte) bool { return mentions(line, p) }
	inMemory := l.forgetMemory(func(e *Entry) bool {
		return mentions([]byte(e.Obie.Indicator+" "+e.Obie.Note+" "+e.Event.Reason), p)
	})
	if l.path == "" {
		out.Records = inMemory
		return out, nil
	}
	l.filesMu.Lock()
	defer l.filesMu.Unlock()
	path := l.file()
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		out.Unread = append(out.Unread, l.path+": not a regular file")
		return out, nil
	}
	found, err := contains(path, about)
	if errors.Is(err, fs.ErrPermission) {
		out.Unread = append(out.Unread, l.path+": "+ErrWriteOnly.Error())
	} else if err != nil {
		return out, err
	}
	if found {
		n, err := l.rewriteCurrent(path, func(line []byte) bool { return !about(line) })
		if err != nil {
			return out, err
		}
		out.Records += n
	}
	unread := out.Unread
	for try := 1; ; try++ {
		out.Unread = slices.Clone(unread)
		n, unreadable, err := l.eraseMoved(about)
		out.Records += n
		out.Unread = append(out.Unread, unreadable...)
		// logrotate moves all files on within moments.
		if !errors.Is(err, errMoved) || try == maxTries {
			return out, err
		}
	}
}

// eraseMoved removes the matching lines from the files moved away. It returns
// how many, and the files it could not search. It fails with errMoved if the
// files changed their names meanwhile.
func (l *Log) eraseMoved(match func(line []byte) bool) (removed int, unread []string, err error) {
	files, err := l.rotated()
	if err != nil {
		return 0, nil, err
	}
	var errs []error
	for _, f := range files {
		if !readable(f) {
			unread = append(unread, f+": compressed in a way the node cannot read")
			continue
		}
		found, err := contains(f, match)
		if err == nil && found {
			var n int
			n, err = l.rewriteMoved(f, func(line []byte) bool { return !match(line) })
			removed += n
			if err == nil && n == 0 {
				err = errMoved // another file has the name now, or none
			}
		}
		errs = append(errs, err)
	}
	// A file that got another name meanwhile may have been passed over.
	if now, err := l.rotated(); err != nil || !slices.Equal(now, files) {
		errs = append(errs, cmp.Or(err, errMoved))
	}
	return removed, unread, errors.Join(errs...)
}

// errMoved: logrotate moved or emptied the file while it was rewritten.
var errMoved = errors.New("the audit log was moved meanwhile")

// rewriteCurrent rewrites the file in use, at path, as rewrite does. Records
// wait only while the last ones are copied, since blocks wait for them. If
// logrotate moves the file meanwhile, or copies and empties it, it is one of
// the files moved away, and the new one is left alone. Callers hold filesMu.
func (l *Log) rewriteCurrent(path string, keep func(line []byte) bool) (int, error) {
	n, err := l.rewriteHeld(path, keep, func(inUse bool) error {
		switch {
		case inUse:
			return nil
		case l.f == nil:
			return errors.New("the audit log is not open")
		default:
			return errMoved
		}
	})
	if errors.Is(err, errMoved) {
		return 0, nil
	}
	return n, err
}

// rewriteMoved rewrites a file moved away, at path, as rewrite does. The node
// still writes to it if logrotate has moved it and the node was not told yet;
// it goes on in the new file then, in the same place. Callers hold filesMu.
func (l *Log) rewriteMoved(path string, keep func(line []byte) bool) (int, error) {
	return l.rewriteHeld(path, keep, func(bool) error { return nil })
}

// rewriteHeld is rewrite with a hold that keeps mu until the file was replaced
// if the node writes to it. check, called with mu held, may refuse to go on.
func (l *Log) rewriteHeld(path string, keep func(line []byte) bool, check func(inUse bool) error) (int, error) {
	held := false
	defer func() {
		if held {
			l.mu.Unlock()
		}
	}()
	return l.rewrite(path, keep, func(src *os.File) (bool, error) {
		l.mu.Lock()
		held = sameFile(src, l.f)
		if !held {
			defer l.mu.Unlock()
		}
		return held, check(held)
	})
}

// contains reports whether a line of the file at path matches.
func contains(path string, match func(line []byte) bool) (found bool, err error) {
	err = eachLine(path, func(line []byte) error {
		if match(line) {
			found = true
			return io.EOF
		}
		return nil
	})
	return found, ignoreMissing(err)
}

// mentions reports whether text names an address or range that p contains, in
// any way of writing it, also with a port.
func mentions(text []byte, p netip.Prefix) bool {
	part := func(r rune) bool {
		return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == ':' || r == '.' || r == '/'
	}
	for _, kind := range []string{obieproto.KindIPv4, obieproto.KindIPv6} { // their digit would join the address
		text = bytes.ReplaceAll(text, []byte(kind+":"), []byte(" "))
	}
	for word := range bytes.FieldsFuncSeq(text, func(r rune) bool { return !part(r) }) {
		if len(word) < len("::") || bytes.IndexByte(word, '.') < 0 && bytes.IndexByte(word, ':') < 0 {
			continue
		}
		w := strings.TrimRight(string(word), "./")
		// "cidr:2001:db8::/64" leaves a colon before, "192.0.2.7: failed" one after.
		for _, form := range []string{w, strings.TrimPrefix(w, ":"), strings.TrimSuffix(w, ":"), strings.Trim(w, ":")} {
			if names(form, p) {
				return true
			}
		}
	}
	return false
}

// names reports whether word is an address or range that p contains.
func names(word string, p netip.Prefix) bool {
	if of, err := netip.ParsePrefix(word); err == nil {
		return p.Bits() <= of.Bits() && p.Contains(of.Addr())
	}
	word, _, _ = strings.Cut(word, "/")
	if at, err := netip.ParseAddrPort(word); err == nil {
		return p.Contains(at.Addr().Unmap())
	}
	addr, err := netip.ParseAddr(word)
	return err == nil && p.Contains(addr.Unmap())
}
