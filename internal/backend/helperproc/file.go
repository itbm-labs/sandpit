//go:build unix || windows

package helperproc

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxPIDFileBytes limits the size of a PID file.
const maxPIDFileBytes = 32

// ReadPIDFile reads a PID file that the helper wrote, and its time. The
// helper can write to its runtime folder, so ReadPIDFile does not follow a
// link and reads only a regular file; a FIFO does not block it.
func ReadPIDFile(p string) (int, time.Time, error) {
	f, err := openNoFollow(p)
	if err != nil {
		return 0, time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, time.Time{}, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxPIDFileBytes {
		return 0, time.Time{}, errors.New("bad PID file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPIDFileBytes+1))
	if err != nil {
		return 0, time.Time{}, err
	}
	pid, err := parsePID(data)
	return pid, fi.ModTime(), err
}

// FindHelper finds the running helper of a sandbox from the PID files of
// it: helper.pid in the runtime folder, then the lock in the data folder
// (vmmconf.LockData). The system can remove the runtime folder while the
// helper runs. alive tells if a PID is the helper of the sandbox: a PID
// file can be old, and another program can have the PID now. FindHelper
// returns the PID and the time of the file, or 0 when no helper runs. It
// returns an error when it can read none of the files.
func FindHelper(alive func(pid int) bool, files ...string) (int, time.Time, error) {
	var first error
	read := false
	for _, p := range files {
		pid, at, err := ReadPIDFile(p)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		read = true
		if alive(pid) {
			return pid, at, nil
		}
	}
	if !read {
		return 0, time.Time{}, first
	}
	return 0, time.Time{}, nil
}

// Lost tells if the runtime files of a running helper are gone: its PID
// file pidFile is not in the runtime folder.
func Lost(pidFile string) bool {
	_, err := os.Lstat(pidFile)
	return errors.Is(err, fs.ErrNotExist)
}

// parsePID reads a PID file: a decimal number and an optional new line.
func parsePID(data []byte) (int, error) {
	s := strings.TrimSuffix(string(data), "\n")
	if s == "" || len(s) > 10 || strings.TrimLeft(s, "0123456789") != "" {
		return 0, errors.New("bad PID file")
	}
	pid, err := strconv.Atoi(s)
	if err != nil || pid <= 1 {
		return 0, errors.New("bad PID file")
	}
	return pid, nil
}

// LogTail returns the end of the helper log at p for an error message: not
// more than the last maxBytes bytes. When it cuts the log, it starts at the
// next full line. The result starts with a new line and the name of the
// log. LogTail reads only a regular file, and does not follow a link. It
// returns "" when it cannot read the log, when the log is empty, or when
// maxBytes is 0 or less.
//
// LogTail does not change the text. The log can hold text that the guest
// controls, so the caller must remove control characters before it shows
// the result.
func LogTail(p string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	f, err := openNoFollow(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	off := max(fi.Size()-int64(maxBytes), 0)
	buf := make([]byte, fi.Size()-off)
	n, _ := f.ReadAt(buf, off)
	s := strings.TrimSpace(string(buf[:n]))
	if off > 0 {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
	}
	if s == "" {
		return ""
	}
	return "\nthe end of " + p + ":\n" + s
}

// CleanLogTail is LogTail for an error message: it makes each line safe
// to show. It replaces control characters, bidi controls, line and
// paragraph separators and bad UTF-8 with spaces, removes the spaces at the
// ends of each line, and cuts each line to at most maxLine bytes. Empty
// lines go. Each line of the result starts with a new line. The log holds
// guest output and the raw text of other programs, for example a panic of
// runsc or libkrun, so put CleanLogTail, not LogTail, into an error.
func CleanLogTail(p string, maxBytes, maxLine int) string {
	s := LogTail(p, maxBytes)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for line := range strings.SplitSeq(s, "\n") {
		if c := cleanLine(line, maxLine); c != "" {
			b.WriteByte('\n')
			b.WriteString(c)
		}
	}
	return b.String()
}

// cleanLine makes one line of a log safe to show (see CleanLogTail). It
// cuts the line to at most max bytes and then adds "..." to show the cut.
func cleanLine(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
