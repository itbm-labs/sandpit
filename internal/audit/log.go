package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/events"
)

// Defaults and limits.
const (
	defaultMaxBytes = 64 << 20
	defaultLimit    = 100
	// maxLine is the longest line that Query reads. Write keeps records
	// much shorter than this.
	maxLine = 64 << 10
)

// Field limits. Hosts, paths and reasons can come from a guest.
const (
	maxHost   = 255
	maxIP     = 64
	maxPath   = 2048
	maxMethod = 32
	maxReason = 1024
	maxShort  = 128
)

// warnEvery is the shortest time between two warnings that records are
// lost. A disk that is almost full can take one record and refuse the next.
const warnEvery = time.Minute

type log struct {
	path   string
	max    int64
	bus    *events.Bus
	logger *slog.Logger

	mu   sync.Mutex
	f    *os.File
	w    *bufio.Writer
	size int64
	// cut tells that the file does not end with a newline: a write stopped
	// in the middle of a line. The next record starts a new line.
	cut    bool
	closed bool
	status Status
	// warned is the time of the warning about the lost records. Zero means
	// that there is none, or that the daemon log tells that the writes
	// work again. lost counts the records since that warning.
	warned time.Time
	lost   int64

	// pending holds the Limiters that count records for a summary.
	pendingMu sync.Mutex
	pending   map[*Limiter]struct{}
}

func open(opts Options) (*Log, error) {
	if opts.Path == "" {
		return nil, errors.New("audit: no log path")
	}
	l := &log{path: opts.Path, max: opts.MaxBytes, bus: opts.Bus, logger: opts.Logger}
	if l.logger == nil {
		l.logger = slog.New(slog.DiscardHandler)
	}
	if l.max <= 0 {
		l.max = defaultMaxBytes
	}
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o700); err != nil {
		return nil, err
	}
	if err := l.openFile(); err != nil {
		return nil, err
	}
	return &Log{impl: l}, nil
}

// openFile opens the current file for append. The caller holds l.mu, or
// no other goroutine has l yet.
func (l *log) openFile() error {
	f, err := os.OpenFile(l.path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	// The file can be older, with a wider mode.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.w, l.size = f, bufio.NewWriterSize(f, 8<<10), fi.Size()
	// The daemon or the computer can stop in the middle of a write, and a
	// full disk takes only a part of a line. The next record must not
	// continue that line, because Query skips a damaged line. A read error
	// counts as a cut line: an empty line does no harm.
	l.cut = false
	if l.size > 0 {
		var last [1]byte
		_, err := f.ReadAt(last[:], l.size-1)
		l.cut = err != nil || last[0] != '\n'
	}
	return nil
}

func (l *log) write(r Record) {
	if r.Time.IsZero() {
		r.Time = time.Now()
	}
	r.Time = r.Time.UTC()
	if r.Kind == "" {
		r.Kind = KindNetwork
	}
	r = clean(r)
	line, err := json.Marshal(r)
	if err == nil {
		line = append(line, '\n')
		l.mu.Lock()
		if !l.closed {
			l.count(l.append(line))
		}
		l.mu.Unlock()
	}
	if l.bus != nil {
		l.bus.Publish(events.Event{Type: events.TypeNetworkDecision, Sandbox: r.Sandbox, Time: r.Time, Data: r})
	}
}

// count keeps the status of the log after the write of one record, and
// tells about lost records in the daemon log. The caller holds l.mu.
func (l *log) count(err error) {
	now := time.Now()
	if err == nil {
		l.status.Failing = false
		if !l.warned.IsZero() && now.Sub(l.warned) >= warnEvery {
			l.logger.Warn("audit: the network log works again, and it does not have the lost records", "path", l.path, "lost", l.lost)
			l.warned, l.lost = time.Time{}, 0
		}
		return
	}
	l.status.Failing = true
	l.status.Lost++
	l.status.LastLost = now.UTC()
	l.status.Error = err.Error()
	l.lost++
	if l.warned.IsZero() {
		l.logger.Error("audit: cannot write the network log, so records are lost", "path", l.path, "err", err)
		l.warned = now
	}
}

// append writes one line. The caller holds l.mu. An error closes the file,
// and the next record opens it again.
func (l *log) append(line []byte) error {
	if l.f == nil {
		if err := l.openFile(); err != nil {
			return err
		}
	}
	if l.size > 0 && l.size+int64(len(line)) > l.max {
		if err := l.rotate(); err != nil {
			// On Windows, a program that reads one of the two files stops
			// the rename, also a Query that runs now. Do not lose the
			// record: write to the current file, and rotate at a later
			// record. The file does not grow over two times the limit.
			l.drop()
			if oerr := l.openFile(); oerr != nil {
				return oerr
			}
			if l.size+int64(len(line)) > 2*l.max {
				l.drop()
				return fmt.Errorf("the log is full, and it cannot rotate: %w", err)
			}
		}
	}
	if l.cut {
		line = append([]byte{'\n'}, line...)
	}
	if _, err := l.w.Write(line); err != nil {
		l.drop()
		return err
	}
	if err := l.w.Flush(); err != nil {
		l.drop()
		return err
	}
	l.cut = false
	l.size += int64(len(line))
	return nil
}

func (l *log) getStatus() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

// rotate renames the current file to Path + ".1" and opens a new file.
func (l *log) rotate() error {
	l.w.Flush() //nolint:errcheck // The file is closed next.
	l.f.Close()
	l.f, l.w = nil, nil
	if err := os.Rename(l.path, l.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return l.openFile()
}

// drop closes a file after an error.
func (l *log) drop() {
	if l.f != nil {
		l.f.Close()
	}
	l.f, l.w = nil, nil
}

// setPending tells if a Limiter counts records that are not in the log yet.
func (l *log) setPending(lim *Limiter, on bool) {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	if !on {
		delete(l.pending, lim)
		return
	}
	if l.pending == nil {
		l.pending = map[*Limiter]struct{}{}
	}
	l.pending[lim] = struct{}{}
}

// pendingLimiters returns the Limiters that count records.
func (l *log) pendingLimiters() []*Limiter {
	l.pendingMu.Lock()
	defer l.pendingMu.Unlock()
	return slices.Collect(maps.Keys(l.pending))
}

func (l *log) close() error {
	for _, lim := range l.pendingLimiters() {
		lim.Flush()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.f == nil {
		return nil
	}
	err := l.w.Flush()
	if cerr := l.f.Close(); err == nil {
		err = cerr
	}
	l.f, l.w = nil, nil
	return err
}

// clean limits the length of the text fields, and removes the query string
// and the fragment of the path, because they can hold secrets.
func clean(r Record) Record {
	if i := strings.IndexAny(r.Path, "?#"); i >= 0 {
		r.Path = r.Path[:i]
	}
	r.Sandbox = limit(r.Sandbox, maxShort)
	r.Host = limit(r.Host, maxHost)
	r.IP = limit(r.IP, maxIP)
	r.Path = limit(r.Path, maxPath)
	r.Method = limit(r.Method, maxMethod)
	r.Reason = limit(r.Reason, maxReason)
	r.RuleID = limit(r.RuleID, maxShort)
	r.Decision = limit(r.Decision, maxShort)
	r.Kind = limit(r.Kind, maxShort)
	r.PathType = PathType(limit(string(r.PathType), maxShort))
	r.MCPServer = limit(r.MCPServer, maxShort)
	r.MCPTool = limit(r.MCPTool, maxShort)
	r.MCPMethod = limit(r.MCPMethod, maxShort)
	return r
}

// limit cuts s to at most n bytes, and does not cut a rune in two. It
// replaces bytes that are not valid UTF-8.
func limit(s string, n int) string {
	if len(s) > n {
		s = s[:n]
		for i := 0; i < utf8.UTFMax && len(s) > 0; i++ {
			if r, size := utf8.DecodeLastRuneInString(s); r != utf8.RuneError || size != 1 {
				break
			}
			s = s[:len(s)-1]
		}
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

func (l *log) query(q Query) ([]Record, error) {
	for _, lim := range l.pendingLimiters() {
		lim.flushForQuery(time.Now())
	}
	n := q.Limit
	if n <= 0 {
		n = defaultLimit
	}
	// Open both files under the lock, so that a rotation cannot move
	// records between the two reads. Each read stops at the size of the
	// file at this time, so that a record that is written now is not read
	// in part.
	type part struct {
		f    *os.File
		size int64
	}
	var parts []part
	l.mu.Lock()
	for _, p := range []string{l.path + ".1", l.path} {
		f, err := os.Open(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			l.mu.Unlock()
			for _, x := range parts {
				x.f.Close()
			}
			return nil, err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			continue
		}
		parts = append(parts, part{f, fi.Size()})
	}
	l.mu.Unlock()

	m := newMatcher(q)
	ring := newRing(n)
	var firstErr error
	for _, p := range parts {
		err := scanLines(io.LimitReader(p.f, p.size), func(line []byte) {
			if !m.prefilter(line) {
				return
			}
			var r Record
			if json.Unmarshal(line, &r) != nil {
				return // A damaged line.
			}
			if m.match(r) {
				ring.add(r)
			}
		})
		p.f.Close()
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return ring.records(), nil
}

// scanLines calls fn for each line. It skips lines that are longer than
// maxLine.
func scanLines(r io.Reader, fn func([]byte)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var long bool
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		switch {
		case err == nil:
			switch {
			case long:
			case len(buf) > 0:
				fn(bytes.TrimSpace(append(buf, chunk...)))
			default:
				fn(bytes.TrimSpace(chunk))
			}
			long, buf = false, buf[:0]
		case errors.Is(err, bufio.ErrBufferFull):
			if !long {
				buf = append(buf, chunk...)
				if len(buf) > maxLine {
					long, buf = true, buf[:0]
				}
			}
		case errors.Is(err, io.EOF):
			// A last line with no newline is a record that is not
			// complete. Skip it.
			return nil
		default:
			return err
		}
	}
}

// matcher selects records.
type matcher struct {
	q       Query
	sandbox []byte
	dec     []byte
}

func newMatcher(q Query) *matcher {
	m := &matcher{q: q}
	if q.Sandbox != "" {
		v, _ := json.Marshal(q.Sandbox)
		m.sandbox = append([]byte(`"sandbox":`), v...)
	}
	if q.Decision != "" {
		v, _ := json.Marshal(q.Decision)
		m.dec = append([]byte(`"decision":`), v...)
	}
	return m
}

// prefilter is a quick check on the raw line. It never refuses a line that
// match accepts, because Write encodes all records with encoding/json.
func (m *matcher) prefilter(line []byte) bool {
	if m.sandbox != nil && !bytes.Contains(line, m.sandbox) {
		return false
	}
	if m.dec != nil && !bytes.Contains(line, m.dec) {
		return false
	}
	return true
}

func (m *matcher) match(r Record) bool {
	if m.q.Sandbox != "" && r.Sandbox != m.q.Sandbox {
		return false
	}
	if m.q.Decision != "" && r.Decision != m.q.Decision {
		return false
	}
	if !m.q.Since.IsZero() && r.Time.Before(m.q.Since) {
		return false
	}
	if !m.q.Until.IsZero() && r.Time.After(m.q.Until) {
		return false
	}
	return m.q.Match == nil || m.q.Match(r)
}

// ring keeps the newest n records.
type ring struct {
	n    int
	buf  []Record
	next int
}

func newRing(n int) *ring { return &ring{n: n} }

func (r *ring) add(x Record) {
	if len(r.buf) < r.n {
		r.buf = append(r.buf, x)
		return
	}
	r.buf[r.next] = x
	r.next = (r.next + 1) % r.n
}

// records returns the records, oldest first.
func (r *ring) records() []Record {
	out := make([]Record, 0, len(r.buf))
	out = append(out, r.buf[r.next:]...)
	return append(out, r.buf[:r.next]...)
}
