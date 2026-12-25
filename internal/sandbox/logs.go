package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/daemonlog"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/termlog"
)

// The logs of a sandbox (Manager.Logs): the output of the agent session, and
// the log of the helper process. They stay after a stop, until the sandbox is
// removed.
//
// While a sandbox runs, logLoop is a client of the agent session, as
// "sandpit attach" is, but it sends no input. So it works with each guest
// agent. A termlog.Recorder makes lines of plain text from the output.
//
// The guest agent keeps the last output of the session (agentRing), and gives
// it to each new client. After a restart of the daemon, or after a lost
// connection, the log has a part of it already. logState has the number of
// bytes and the last bytes that the log has, so that logLoop finds the place
// at which the log goes on.
//
// The helper writes its log to the runtime folder, which the next start and a
// restart of the computer empty. syncHelper copies the new lines.

const (
	agentLogFile  = "agent.log"
	helperLogFile = "helper.log"
	logStateFile  = "state.json"

	// The size at which a log rotates. daemonlog keeps two old files of
	// this size.
	maxAgentLog  = 4 << 20
	maxHelperLog = 1 << 20

	// agentRing is the output that the guest agent keeps for a new client.
	agentRing = 256 << 10
	// logTail is the number of the last bytes in logState.
	logTail = 4 << 10
	// logReplayWait and logReplayMax limit the wait for the output that the
	// guest agent kept: the time with no output, and the time in all. Before
	// the output has all that the log has already, logReplayMax is the time
	// with no output, and the wait goes on after it when a part of the output
	// came. Then the time in all starts again.
	logReplayWait = 300 * time.Millisecond
	logReplayMax  = 3 * time.Second

	// logSettle is the time with no output after which the picture on the
	// terminal is final, and logHold is the longest time that lines wait
	// for it.
	logSettle = 2 * time.Second
	logHold   = 5 * time.Second
	// logSync is the time between two copies of the helper log, and between
	// two looks at an agent that does not run.
	logSync = 5 * time.Second
	// logSave is the time after which a new logState goes to its file.
	logSave = 30 * time.Second

	// logKeepAlive is the time between two calls of emit while there is no
	// new entry.
	logKeepAlive = 15 * time.Second
	// logQueue is the number of entries that wait for a client that
	// follows the logs. A slow client misses the entries above it.
	logQueue = 4 << 10
)

// LogSource is the source of a log entry.
type LogSource string

// Log sources.
const (
	LogAgent  LogSource = "agent"
	LogHelper LogSource = "helper"
)

// LogEntry is one line of the logs of a sandbox.
type LogEntry struct {
	// Time is zero for a line with no time.
	Time   time.Time
	Source LogSource
	// Message is plain text with no control characters. It is untrusted
	// data of the sandbox.
	Message string
}

// LogRequest is the input of Logs.
type LogRequest struct {
	// Source selects one source. Empty means both.
	Source LogSource
	// Tail is the number of the last entries of each source, or less than 0
	// for all entries.
	Tail int
	// Follow also gives the entries that come, until the sandbox stops.
	Follow bool
}

// logState is the place in the agent session and in the helper log up to
// which the logs have the output.
type logState struct {
	// Run is the start time of the run of the sandbox, and PID the process
	// of the agent session in the guest.
	Run time.Time `json:"run,omitzero"`
	PID int       `json:"pid,omitempty"`
	// Total is the number of bytes of the session, and Tail the last of
	// them.
	Total int64  `json:"total,omitempty"`
	Tail  []byte `json:"tail,omitempty"`
	// Done tells that the log has the end of the session.
	Done bool `json:"done,omitempty"`
	Cols int  `json:"cols,omitempty"`
	Rows int  `json:"rows,omitempty"`
	// Helper is the number of bytes of the helper log.
	Helper int64 `json:"helper,omitempty"`
}

// logBook holds the logs of one sandbox.
type logBook struct {
	dir string
	// helperDir is the folder of the helper log.
	helperDir string
	warn      func(msg string, err error)

	mu    sync.Mutex
	files map[LogSource]*daemonlog.File
	st    logState
	// read tells that st came from its file, and dirty that it changed.
	read, dirty bool
	// rec is the terminal of the agent session, or nil. While mute is true,
	// its lines are in the log already.
	rec  *termlog.Recorder
	mute bool
	last time.Time
	subs map[*logSub]struct{}
	// active is true while a runtime records the logs. Only then a client
	// can follow them.
	active bool
	// gone is true after the remove of the sandbox: no write makes the
	// folder again.
	gone bool
}

// logSub is a client that follows the logs.
type logSub struct {
	source LogSource
	ch     chan LogEntry
	// shown are the lines on the terminal that the client has already. When
	// they go to the log, the client does not get them again.
	shown []string
	lost  int
}

// logBook returns the logs of e.
func (m *manager) logBook(e *entry) *logBook {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.logs == nil {
		name := e.sb.Name
		e.logs = &logBook{
			dir:       m.paths.SandboxLogDir(e.sb.ID),
			helperDir: m.paths.SandboxRuntimeDir(e.sb.ID),
			warn: func(msg string, err error) {
				m.log.Warn(msg, "sandbox", name, "err", err)
			},
		}
	}
	return e.logs
}

// loadLocked reads the state file one time.
func (b *logBook) loadLocked() {
	if b.read {
		return
	}
	b.read = true
	data, err := os.ReadFile(filepath.Join(b.dir, logStateFile))
	if err != nil {
		return
	}
	var st logState
	if json.Unmarshal(data, &st) == nil && st.Total >= 0 && st.Helper >= 0 && len(st.Tail) <= logTail {
		b.st = st
	}
}

// saveLocked writes the state file when the state changed.
func (b *logBook) saveLocked() {
	if !b.dirty || b.gone {
		return
	}
	data, err := json.Marshal(b.st)
	if err == nil {
		if err = paths.MakeDir(b.dir); err == nil {
			err = writeFileAtomic(filepath.Join(b.dir, logStateFile), data)
		}
	}
	if err != nil {
		b.warn("cannot write the state of the sandbox logs", err)
	}
	b.dirty = false
}

// addLocked writes entries to the log of source, and gives them to the
// clients that follow.
func (b *logBook) addLocked(source LogSource, entries ...LogEntry) {
	if b.gone || len(entries) == 0 {
		return
	}
	f := b.files[source]
	if f == nil {
		err := paths.MakeDir(b.dir)
		if err == nil {
			name, size := agentLogFile, int64(maxAgentLog)
			if source == LogHelper {
				name, size = helperLogFile, maxHelperLog
			}
			f, err = daemonlog.Open(filepath.Join(b.dir, name), size)
		}
		if err != nil {
			b.warn("cannot write the logs of a sandbox", err)
			return
		}
		f.StartRotation()
		if b.files == nil {
			b.files = map[LogSource]*daemonlog.File{}
		}
		b.files[source] = f
	}
	var buf bytes.Buffer
	for _, e := range entries {
		buf.WriteString(e.Time.UTC().Format(logTime))
		buf.WriteByte(' ')
		buf.WriteString(e.Message)
		buf.WriteByte('\n')
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		b.warn("cannot write the logs of a sandbox", err)
	}
	for s := range b.subs {
		if s.source != "" && s.source != source {
			continue
		}
		for _, e := range entries {
			s.push(e)
		}
	}
}

// logTime is the format of the time at the start of a line of a log.
const logTime = "2006-01-02T15:04:05.000Z"

func (s *logSub) push(e LogEntry) {
	if e.Source == LogAgent && len(s.shown) > 0 {
		if s.shown[0] == e.Message {
			s.shown = s.shown[1:]
			return
		}
		s.shown = nil
	}
	if s.lost > 0 {
		note := LogEntry{Time: e.Time, Source: e.Source, Message: fmt.Sprintf("[sandpit: %d lines are missing here, because the client was too slow]", s.lost)}
		select {
		case s.ch <- note:
			s.lost = 0
		default:
		}
	}
	select {
	case s.ch <- e:
	default:
		s.lost++
	}
}

// session starts the record of the agent session with the process pid of the
// run that started at run. replay is the output that the guest agent kept:
// session finds the part of it that the log does not have.
func (b *logBook) session(run time.Time, pid int, replay []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	same := b.st.Run.Equal(run) && b.st.PID == pid
	have := 0
	if same {
		have = b.st.have(replay)
	}
	if have < 0 {
		same, have = false, 0
	}
	if !same {
		b.closeSessionLocked()
		b.st = logState{Run: run, PID: pid, Cols: b.st.Cols, Rows: b.st.Rows, Helper: b.st.Helper}
	}
	if b.rec == nil {
		b.rec = termlog.New(b.st.Cols, b.st.Rows, b.lineLocked)
		// The daemon restarted. Its new terminal gets the output that the
		// log has, so that the program finds its picture.
		b.mute = true
		_, _ = b.rec.Write(replay[:have])
		b.mute = false
	}
	b.writeLocked(replay[have:])
}

// kept returns the number of bytes that the guest agent still has of the output
// in the log of the session pid of run. The replay has these bytes at least.
func (b *logBook) kept(run time.Time, pid int) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	if !b.st.Run.Equal(run) || b.st.PID != pid || b.st.Done {
		return 0
	}
	return int(min(b.st.Total, agentRing))
}

// partial tells if replay, which is shorter than the output that the guest
// agent kept of the session in the log, can be the start of this output. A new
// session can have the same process ID. The log then knows it only when the log
// has the output from its start.
func (b *logBook) partial(replay []byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if int64(len(b.st.Tail)) < b.st.Total {
		return len(replay) > 0
	}
	return len(replay) > 0 && bytes.HasPrefix(b.st.Tail, replay)
}

// have returns the number of bytes at the start of replay that the log has.
// It returns less than 0 when replay is of another session.
func (st *logState) have(replay []byte) int {
	if len(replay) < agentRing {
		// The guest agent still has all the output.
		if st.Total > int64(len(replay)) {
			return -1
		}
		if n := int(st.Total); bytes.HasSuffix(replay[:n], st.Tail) {
			return n
		}
		// No: it lost the start, and the end did not come yet.
	}
	if i := bytes.LastIndex(replay, st.Tail); i >= 0 && len(st.Tail) > 0 {
		return i + len(st.Tail)
	}
	// The log misses some output.
	return 0
}

// lineLocked gets the lines of the terminal.
func (b *logBook) lineLocked(l string) {
	if !b.mute {
		b.addLocked(LogAgent, LogEntry{Time: time.Now(), Source: LogAgent, Message: l})
	}
}

// write adds output of the agent session.
func (b *logBook) write(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writeLocked(p)
}

func (b *logBook) writeLocked(p []byte) {
	if b.rec == nil || len(p) == 0 {
		return
	}
	b.last, b.dirty = time.Now(), true
	b.st.Total += int64(len(p))
	if len(p) >= logTail {
		b.st.Tail = bytes.Clone(p[len(p)-logTail:])
	} else {
		t := append(b.st.Tail, p...)
		b.st.Tail = bytes.Clone(t[max(0, len(t)-logTail):])
	}
	_, _ = b.rec.Write(p)
	if w := b.rec.Waiting(); !w.IsZero() && time.Since(w) > logHold {
		b.rec.Settle()
	}
}

// settle tells that the session wrote nothing for logSettle.
func (b *logBook) settle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rec != nil {
		b.rec.Settle()
	}
}

// resize sets the size of the terminal of the agent session.
func (b *logBook) resize(cols, rows int) {
	if cols <= 0 || rows <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	b.st.Cols, b.st.Rows, b.dirty = cols, rows, true
	if b.rec != nil {
		b.rec.Resize(cols, rows)
	}
}

// ended tells if the log has the end of the agent session pid of run.
func (b *logBook) ended(run time.Time, pid int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	return b.st.Done && b.st.PID == pid && b.st.Run.Equal(run)
}

// closeSession writes the last lines of the agent session, which ended.
func (b *logBook) closeSession() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeSessionLocked()
	b.saveLocked()
}

func (b *logBook) closeSessionLocked() {
	if b.rec != nil {
		b.rec.Close()
		b.rec, b.st.Done, b.dirty = nil, true, true
	}
}

// tick does the work that comes from time to time.
func (b *logBook) tick(save bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.syncHelperLocked()
	if save {
		b.saveLocked()
	}
}

// begin starts the record of the logs of a sandbox that runs.
func (b *logBook) begin() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	b.active = !b.gone
}

// startHelper tells that the driver makes a new helper log.
func (b *logBook) startHelper() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	b.syncHelperLocked()
	// With the old file, a client that reads the logs before the driver
	// makes the new one would get the old lines again.
	if root, err := os.OpenRoot(b.helperDir); err == nil {
		_ = root.Remove(vmmLogFile)
		_ = root.Close()
	}
	b.st.Helper, b.dirty = 0, true
	b.saveLocked()
}

// endRun writes the rest of the logs of a run that ended, and ends the
// clients that follow.
func (b *logBook) endRun() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeSessionLocked()
	b.syncHelperLocked()
	b.pauseLocked()
}

// pause ends the work with the logs of a sandbox that runs on, because the
// daemon stops.
func (b *logBook) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pauseLocked()
}

func (b *logBook) pauseLocked() {
	b.saveLocked()
	b.active = false
	for s := range b.subs {
		close(s.ch)
	}
	b.subs = nil
	for _, f := range b.files {
		_ = f.Close()
	}
	b.files = nil
}

// remove removes the logs with the sandbox.
func (b *logBook) remove() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rec, b.gone = nil, true
	b.pauseLocked()
	return os.RemoveAll(b.dir)
}

// syncHelperLocked copies the new lines of the helper log.
func (b *logBook) syncHelperLocked() {
	b.loadLocked()
	if b.gone {
		return
	}
	data, off, err := readHelperLog(b.helperDir, b.st.Helper)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			b.warn("cannot read the helper log of a sandbox", err)
		}
		return
	}
	if off == b.st.Helper && len(data) == 0 {
		return
	}
	var entries []LogEntry
	now := time.Now()
	at := now
	for line := range bytes.Lines(data) {
		msg := string(bytes.TrimRight(line, "\r\n"))
		if v, rest, ok := slogTime(msg); ok {
			at, msg = v, rest
		}
		if msg = termlog.Plain(msg); msg == "" {
			continue
		}
		entries = append(entries, LogEntry{Time: at, Source: LogHelper, Message: msg})
	}
	b.addLocked(LogHelper, entries...)
	b.st.Helper, b.dirty = off+int64(len(data)), true
}

// slogTime takes the time off a line of slog.TextHandler.
func slogTime(line string) (t time.Time, rest string, ok bool) {
	v, ok := strings.CutPrefix(line, "time=")
	if !ok {
		return time.Time{}, line, false
	}
	v, rest, _ = strings.Cut(v, " ")
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, line, false
	}
	return t, rest, true
}

// readHelperLog reads the full lines of the helper log in dir from the byte
// off on, and at most the last maxHelperLog bytes. It returns the place of
// the data. A log that is shorter than off is a new log.
//
// The helper can write in its runtime folder. So the log must be a regular
// file, and the daemon does not follow a link that goes out of the folder.
func readHelperLog(dir string, off int64) (data []byte, at int64, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, off, err
	}
	defer root.Close()
	name := vmmLogFile
	if fi, err := root.Lstat(name); err != nil {
		return nil, off, err
	} else if !fi.Mode().IsRegular() {
		return nil, off, errors.New("the helper log is not a regular file")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, off, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, off, err
	}
	if fi.Size() < off {
		off = 0
	}
	cut := fi.Size()-off > maxHelperLog
	if cut {
		off = fi.Size() - maxHelperLog
	}
	if data, err = io.ReadAll(io.NewSectionReader(f, off, fi.Size()-off)); err != nil {
		return nil, off, err
	}
	if cut {
		// The first line is not complete.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data, off = data[i+1:], off+int64(i)+1
		}
	}
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		data = data[:i+1]
	} else if len(data) < termlog.MaxLine {
		data = nil
	}
	return data, off, nil
}

// vmmLogFile is the log of the helper in the runtime folder
// (vmmconf.LogFile).
const vmmLogFile = "vmm.log"

// open reads the last entries of the logs, and adds a client when follow is
// true. stop removes the client.
func (b *logBook) open(req LogRequest) (entries []LogEntry, ch <-chan LogEntry, stop func(), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.syncHelperLocked()
	var lists [2][]LogEntry
	var shown []string
	for i, source := range []LogSource{LogAgent, LogHelper} {
		if req.Source != "" && req.Source != source {
			continue
		}
		name := agentLogFile
		if source == LogHelper {
			name = helperLogFile
		}
		list, err := readLogFiles(filepath.Join(b.dir, name), source, req.Tail)
		if err != nil {
			return nil, nil, nil, err
		}
		if source == LogAgent && b.rec != nil {
			shown = b.rec.Screen()
			for _, l := range shown {
				list = append(list, LogEntry{Time: b.last, Source: source, Message: l})
			}
			list = lastEntries(list, req.Tail)
		}
		lists[i] = list
	}
	entries = mergeEntries(lists[0], lists[1])
	if !req.Follow || !b.active {
		return entries, nil, func() {}, nil
	}
	s := &logSub{source: req.Source, ch: make(chan LogEntry, logQueue), shown: shown}
	if b.subs == nil {
		b.subs = map[*logSub]struct{}{}
	}
	b.subs[s] = struct{}{}
	return entries, s.ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.subs, s)
	}, nil
}

func lastEntries(list []LogEntry, tail int) []LogEntry {
	if tail >= 0 && len(list) > tail {
		return list[len(list)-tail:]
	}
	return list
}

// mergeEntries merges two lists by time. The entries of one list keep their
// sequence.
func mergeEntries(a, b []LogEntry) []LogEntry {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]LogEntry, 0, len(a)+len(b))
	for len(a) > 0 && len(b) > 0 {
		if b[0].Time.Before(a[0].Time) {
			out, b = append(out, b[0]), b[1:]
		} else {
			out, a = append(out, a[0]), a[1:]
		}
	}
	return append(append(out, a...), b...)
}

// readLogFiles reads the last tail entries of a log and its old files.
func readLogFiles(path string, source LogSource, tail int) ([]LogEntry, error) {
	var out []LogEntry
	files := daemonlog.Files(path)
	// From the newest file on, until there are enough entries.
	for _, name := range slices.Backward(files) {
		if tail >= 0 && len(out) >= tail {
			break
		}
		list, err := readLogFile(name, source)
		if err != nil {
			return nil, err
		}
		out = append(list, out...)
	}
	return lastEntries(out, tail), nil
}

func readLogFile(name string, source LogSource) ([]LogEntry, error) {
	f, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the log of the sandbox: %w", err)
	}
	defer f.Close()
	var out []LogEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 4*termlog.MaxLine)
	for sc.Scan() {
		e := LogEntry{Source: source, Message: sc.Text()}
		if v, rest, ok := strings.Cut(e.Message, " "); ok {
			if t, err := time.Parse(logTime, v); err == nil {
				e.Time, e.Message = t, rest
			}
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read the log of the sandbox: %w", err)
	}
	return out, nil
}

// logLoop records the output of the agent session and the helper log while
// the sandbox runs.
func (rt *runtime) logLoop() {
	b := rt.m.logBook(rt.e)
	defer func() {
		// At a stop of the sandbox, endRun writes the last lines.
		if rt.m.ctx.Err() != nil {
			b.pause()
		}
	}()
	saved := time.Now()
	for {
		wait := logSync
		if !rt.helper {
			done, err := rt.recordAgent(b)
			if err != nil {
				rt.hasOutput.Store(false)
			}
			if !done && time.Since(rt.started) < time.Minute {
				wait = time.Second
			}
		}
		save := time.Since(saved) >= logSave
		if save {
			saved = time.Now()
		}
		b.tick(save)
		select {
		case <-rt.ctx.Done():
			return
		case <-rt.agentStarted:
		case <-time.After(wait):
		}
	}
}

// wakeLog tells logLoop that a client started the agent session.
func (rt *runtime) wakeLog() {
	select {
	case rt.agentStarted <- struct{}{}:
	default:
	}
}

// recordAgent records one agent session until its end. done is false when
// there is no session, or when the connection to it closed.
func (rt *runtime) recordAgent(b *logBook) (done bool, err error) {
	ctx, cancel := context.WithTimeout(rt.ctx, statusTimeout)
	defer cancel()
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	if err != nil {
		if resp.Error != "" {
			// The guest agent did not start the session yet.
			return false, nil
		}
		return false, err
	}
	if !resp.Running && b.ended(rt.run, resp.PID) {
		rt.hasOutput.Store(true)
		return true, nil
	}
	pid := resp.PID
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpExecAttach, ExecID: guestproto.AgentExecID})
	if err != nil {
		return false, err
	}
	defer st.Close()
	defer context.AfterFunc(rt.ctx, func() { _ = st.SetDeadline(time.Now()) })()
	_ = st.SetDeadline(time.Time{})
	rt.hasOutput.Store(true)

	frames := make(chan []byte, 16)
	readErr := make(chan error, 1)
	readCtx, stop := context.WithCancel(rt.ctx)
	defer stop()
	go func() {
		defer close(frames)
		readErr <- readFrames(readCtx, st, frames)
	}()
	err = rt.recordFrames(b, cmp.Or(resp.PID, pid), frames, readErr)
	return err == nil, err
}

// errAgentEnded tells that the agent session ended.
var errAgentEnded = errors.New("the agent session ended")

// readFrames gives the output frames of st to out until the session ends or
// the connection closes.
func readFrames(ctx context.Context, st net.Conn, out chan<- []byte) error {
	for {
		typ, data, err := guestproto.ReadTyped(st)
		switch {
		case err != nil:
			return err
		case typ == guestproto.FrameExit:
			return errAgentEnded
		case typ != guestproto.FrameStdout && typ != guestproto.FrameStderr:
			continue
		}
		select {
		case out <- data:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// recordFrames writes the output of one session to the log.
func (rt *runtime) recordFrames(b *logBook, pid int, frames <-chan []byte, readErr <-chan error) error {
	// First the output that the guest agent kept. A guest or a host with much
	// work can send it late or in parts, so the wait goes on until all the
	// output that the log has is there. Without it, the log would get these
	// lines two times.
	var replay []byte
	open, kept := true, b.kept(rt.run, pid)
	pause := func() time.Duration {
		if len(replay) < kept {
			return logReplayMax
		}
		return logReplayWait
	}
	quiet, latest := time.NewTimer(pause()), time.NewTimer(logReplayMax)
	defer quiet.Stop()
	defer latest.Stop()
	for wait := true; wait && open; {
		select {
		case p, ok := <-frames:
			if open = ok; ok {
				if n := len(replay); n < kept && n+len(p) >= kept {
					// A program that writes all the time has no quiet time.
					latest.Reset(logReplayMax)
				}
				replay = append(replay, p...)
				wait = len(replay) < 2*agentRing
				quiet.Reset(pause())
			}
		case <-quiet.C:
			// The guest can stop in the middle of this output for a long
			// time, for example while it has no CPU time. The rest comes
			// when it goes on.
			if wait = len(replay) < kept && b.partial(replay); wait {
				quiet.Reset(pause())
				b.tick(true)
			}
		case <-latest.C:
			wait = len(replay) < kept
		}
	}
	if open && kept > 0 && len(replay) == 0 {
		return errors.New("the guest agent did not send the output that it kept")
	}
	var err error
	if !open {
		if err = <-readErr; len(replay) < kept && !errors.Is(err, errAgentEnded) {
			// The connection closed before the end of this output. The next
			// connection gives all of it.
			return err
		}
	}
	rt.output.Add(int64(len(replay)))
	b.session(rt.run, pid, replay)

	tick := time.NewTicker(logSync)
	defer tick.Stop()
	saved := time.Now()
	quiet.Reset(logSettle)
	for open {
		select {
		case p, ok := <-frames:
			if open = ok; !ok {
				break
			}
			rt.output.Add(int64(len(p)))
			start := time.Now()
			b.write(p)
			rt.rest(time.Since(start))
			quiet.Reset(logSettle)
		case <-quiet.C:
			b.settle()
		case <-tick.C:
			save := time.Since(saved) >= logSave
			if save {
				saved = time.Now()
			}
			b.tick(save)
		}
	}
	if err == nil {
		err = <-readErr
	}
	if errors.Is(err, errAgentEnded) {
		b.closeSession()
		return nil
	}
	return err
}

// rest waits after work of the time d, so that a guest that writes without
// end does not take more than a part of one CPU of the host. The guest agent
// drops the output that the daemon does not read.
func (rt *runtime) rest(d time.Duration) {
	if d < time.Millisecond {
		return
	}
	t := time.NewTimer(min(3*d, time.Second))
	defer t.Stop()
	select {
	case <-t.C:
	case <-rt.ctx.Done():
	}
}

// logs is Manager.Logs. It calls emit for each entry.
func (m *manager) logs(ctx context.Context, key string, req LogRequest, emit func([]LogEntry) error) error {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return xerr
	}
	switch req.Source {
	case "", LogAgent, LogHelper:
	default:
		return errInvalid("Use agent or helper.", "unknown log source %q", cleanText(string(req.Source), 64))
	}
	entries, ch, stop, err := m.logBook(e).open(req)
	if err != nil {
		return newError(CodeInternal, "", "%s", cleanText(err.Error(), maxErrText))
	}
	defer stop()
	if err := emit(entries); err != nil || ch == nil {
		return err
	}
	tick := time.NewTicker(logKeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if err := emit(nil); err != nil {
				return err
			}
		case v, ok := <-ch:
			if !ok {
				return nil
			}
			list := []LogEntry{v}
			for more := true; more && len(list) < 256; {
				select {
				case v, ok := <-ch:
					if !ok {
						return emit(list)
					}
					list = append(list, v)
				default:
					more = false
				}
			}
			if err := emit(list); err != nil {
				return err
			}
		}
	}
}

// removeOldLogs removes the logs of sandboxes that do not exist.
func (m *manager) removeOldLogs() {
	dirs, err := os.ReadDir(m.paths.SandboxLogsDir())
	if err != nil {
		return
	}
	for _, d := range dirs {
		m.mu.Lock()
		_, known := m.byID[d.Name()]
		m.mu.Unlock()
		if !known {
			_ = os.RemoveAll(m.paths.SandboxLogDir(d.Name()))
		}
	}
}
