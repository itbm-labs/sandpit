package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
)

// Limits of the log of a plug-in.
const (
	// maxLogFile is the largest log file of a plug-in. A longer log moves
	// to <name>.log.1.
	maxLogFile = 1 << 20
	// maxLogLine is the largest line of the standard error of a plug-in
	// that go-plugin reads at once (PluginLogBufferSize).
	maxLogLine = 16 << 10
	// maxLogMsg is the largest message of a log line in the daemon log.
	maxLogMsg = 1024
	// maxLogValue is the largest value of a log line in the daemon log.
	maxLogValue = 256
	// maxLogAttrs is the largest number of values of a log line.
	maxLogAttrs = 16
	// maxLogLines is the largest number of lines of a plug-in in the daemon
	// log in one second. The log file gets all lines.
	maxLogLines = 100
)

// hclogLevel returns the level of the go-plugin logger for log.
func hclogLevel(log *slog.Logger) hclog.Level {
	if log.Enabled(context.Background(), slog.LevelDebug) {
		return hclog.Debug
	}
	return hclog.Info
}

// logWriter takes the JSON lines of the go-plugin logger, which also
// carries the log lines of the plug-in, and writes them as clean lines to
// the daemon log. It drops the arguments of the plug-in, which go-plugin
// logs when it starts the program, and it writes at most maxLogLines
// lines a second.
type logWriter struct {
	log *slog.Logger

	mu      sync.Mutex
	buf     []byte
	second  time.Time
	lines   int
	dropped int
}

func newLogWriter(log *slog.Logger) *logWriter { return &logWriter{log: log} }

// droppedKeys are the keys of go-plugin log lines that the daemon log does
// not get: the arguments of the plug-in can hold settings values, and the
// time is in the daemon log line.
var droppedKeys = []string{"args", "@timestamp", "timestamp", "@caller"}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if len(w.buf)+len(p) > maxLogLine {
				// A line with no end: log what there is.
				w.buf = append(w.buf, p[:maxLogLine-len(w.buf)]...)
				w.line(w.buf)
				w.buf = w.buf[:0]
			} else {
				w.buf = append(w.buf, p...)
			}
			break
		}
		line := p[:i]
		if len(w.buf) > 0 {
			w.buf = append(w.buf, line...)
			line = w.buf
		}
		w.line(line)
		w.buf = w.buf[:0]
		p = p[i+1:]
	}
	return n, nil
}

// line writes one line to the daemon log. w.mu must be held.
func (w *logWriter) line(b []byte) {
	if len(b) > maxLogLine {
		b = b[:maxLogLine]
	}
	now := time.Now()
	if now.Sub(w.second) >= time.Second {
		if w.dropped > 0 {
			w.log.Warn("the daemon log dropped lines of the driver plug-in; the plug-in log file has them", "lines", w.dropped)
		}
		w.second, w.lines, w.dropped = now, 0, 0
	}
	if w.lines >= maxLogLines {
		w.dropped++
		return
	}
	w.lines++
	var entry map[string]any
	if err := json.Unmarshal(b, &entry); err != nil {
		w.log.Debug(cleanText(string(b), maxLogMsg))
		return
	}
	msg, _ := entry["@message"].(string)
	level, _ := entry["@level"].(string)
	module, _ := entry["@module"].(string)
	keys := make([]string, 0, len(entry))
	for k := range entry {
		if !strings.HasPrefix(k, "@") && !slices.Contains(droppedKeys, k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	attrs := make([]any, 0, 2*min(len(keys), maxLogAttrs)+2)
	if module != "" {
		attrs = append(attrs, "module", cleanText(module, maxWord))
	}
	for i, k := range keys {
		if i == maxLogAttrs {
			break
		}
		attrs = append(attrs, cleanText(k, maxWord), cleanText(fmt.Sprint(entry[k]), maxLogValue))
	}
	msg = cleanText(msg, maxLogMsg)
	switch level {
	case "trace", "debug":
		w.log.Debug(msg, attrs...)
	case "warn":
		w.log.Warn(msg, attrs...)
	case "error":
		w.log.Error(msg, attrs...)
	default:
		w.log.Info(msg, attrs...)
	}
}

// capWriter writes the standard error of a plug-in to its log file. It
// replaces control characters except the line end and the tab, and it
// moves a file of more than max bytes to path.1. It is safe for
// concurrent use.
type capWriter struct {
	path string
	max  int64

	mu sync.Mutex
	f  *os.File
	n  int64
}

func openCapWriter(path string, max int64) (*capWriter, error) {
	w := &capWriter{path: path, max: max}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

// open opens the log file for appending. A symbolic link at the path is
// removed first. w.mu must be held, or w must be new.
func (w *capWriter) open() error {
	if fi, err := os.Lstat(w.path); err == nil && !fi.Mode().IsRegular() {
		if err := os.Remove(w.path); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(w.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.f, w.n = f, fi.Size()
	return nil
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return len(p), nil
	}
	if w.n+int64(len(p)) > w.max {
		w.f.Close()
		w.f = nil
		_ = os.Rename(w.path, w.path+".1")
		if err := w.open(); err != nil {
			return len(p), nil
		}
	}
	// A failed write does not stop the plug-in: go-plugin ignores the
	// error, and the daemon log still gets the lines.
	n, _ := w.f.Write(cleanLog(p))
	w.n += int64(n)
	return len(p), nil
}

// Close closes the log file.
func (w *capWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// cleanLog replaces the control characters of p, except the line end and
// the tab, and the bytes that are not valid UTF-8, with a space.
func cleanLog(p []byte) []byte {
	return []byte(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unsafeRune(r) {
			return ' '
		}
		return r
	}, string(p)))
}
