//go:build linux

package agent

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// logger writes one line for each message to stderr. The helper captures the
// output in vmm.log. Never give it environment values or file contents.
type logger struct {
	mu sync.Mutex
	w  io.Writer
}

func newLogger(w io.Writer) *logger { return &logger{w: w} }

func (l *logger) printf(format string, args ...any) {
	if l == nil || l.w == nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	// Keep one message on one line, so that a guest-controlled string cannot
	// make a log line that looks like another message.
	msg = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, msg)
	line := time.Now().UTC().Format("2006-01-02T15:04:05.000Z") + " sandpit-init: " + msg + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = io.WriteString(l.w, line)
}
