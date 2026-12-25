//go:build linux

package agent

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The search for an earlier conversation of the agent
// (guestproto.OpAgentConversation). The daemon tells which files a
// conversation leaves, and the guest agent looks for them.
//
// The files belong to the agent user, so they can have each size and each
// type. The search opens only regular files, does not wait for a pipe, and
// stops at its limits. It returns only yes or no.

func init() { registerFeature(guestproto.FeatureAgentConversation) }

// Limits of one search.
const (
	conversationTime  = 3 * time.Second
	conversationNames = 20000
	conversationFiles = 2000
	conversationBytes = 512 << 20
	// conversationAfter is the number of bytes before a match that can have
	// ConversationFind.After.
	conversationAfter = 256
)

// errSearchLimit tells that a search stopped at a limit.
var errSearchLimit = errors.New("the search stopped at a limit")

// agentConversation handles guestproto.OpAgentConversation.
func (a *agent) agentConversation(req guestproto.Request) guestproto.Response {
	if err := guestproto.CheckConversationFinds(req.Find); err != nil {
		return errResp("%v", err)
	}
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err != nil {
		return errResp("%v", err)
	}
	s := conversationSearch{end: time.Now().Add(conversationTime), names: conversationNames, files: conversationFiles, bytes: conversationBytes}
	found, err := s.find(a.sys.path(u.Home), req.Find)
	if err != nil {
		a.log.printf("look for a conversation of the agent: %v", err)
		return errResp("cannot look for a conversation of the agent: %v", err)
	}
	return guestproto.Response{OK: true, Found: found}
}

// conversationSearch is one search with the rest of its limits.
type conversationSearch struct {
	end   time.Time
	names int
	files int
	bytes int64
}

// find tells if one of the finds matches a file below home.
func (s *conversationSearch) find(home string, finds []guestproto.ConversationFind) (bool, error) {
	if !filepath.IsAbs(home) || filepath.Clean(home) == "/" {
		return false, errors.New("the agent user has no home folder")
	}
	for _, f := range finds {
		found, err := s.walk(home, strings.Split(f.Glob, "/"), func(p string) (bool, error) { return s.match(p, f) })
		if found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// walk calls f for each path below dir that matches the names of a glob, the
// last name first: the names of conversations often have a date. It stops
// when f returns true or an error.
func (s *conversationSearch) walk(dir string, glob []string, f func(p string) (bool, error)) (bool, error) {
	name, rest := glob[0], glob[1:]
	names := []string{name}
	if strings.Contains(name, "*") {
		var err error
		if names, err = s.list(dir, name); err != nil {
			return false, err
		}
	}
	for _, n := range names {
		if time.Now().After(s.end) {
			return false, errSearchLimit
		}
		p := filepath.Join(dir, n)
		var found bool
		var err error
		if len(rest) == 0 {
			found, err = f(p)
		} else {
			found, err = s.walk(p, rest, f)
		}
		if found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// list returns the names in the folder dir that match glob, sorted from the
// last to the first. A folder that it cannot read has no names.
func (s *conversationSearch) list(dir, glob string) ([]string, error) {
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil
	}
	defer d.Close()
	var out []string
	for {
		names, err := d.Readdirnames(512)
		if s.names -= len(names); s.names < 0 {
			return nil, errSearchLimit
		}
		for _, n := range names {
			if ok, err := path.Match(glob, n); err == nil && ok {
				out = append(out, n)
			}
		}
		if err != nil || len(names) == 0 {
			break
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out, nil
}

// match tells if the file p matches f.
func (s *conversationSearch) match(p string, f guestproto.ConversationFind) (bool, error) {
	if s.files--; s.files < 0 {
		return false, errSearchLimit
	}
	file, fi := openRegular(p)
	if file == nil {
		return false, nil
	}
	defer file.Close()
	if fi.Size() == 0 {
		return false, nil
	}
	if f.Equal != "" {
		data, err := io.ReadAll(io.LimitReader(file, guestproto.MaxConversationText+1024))
		if err != nil || string(bytes.TrimSpace(data)) != f.Equal {
			return false, nil
		}
	}
	if f.Contains != "" {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return false, nil
		}
		var r io.Reader = file
		if f.Head > 0 {
			r = io.LimitReader(file, int64(f.Head))
		}
		if ok, err := s.contains(r, []byte(f.Contains), []byte(f.After)); !ok || err != nil {
			return false, err
		}
	}
	if f.With == "" {
		return true, nil
	}
	return s.walk(filepath.Dir(p), strings.Split(f.With, "/"), func(q string) (bool, error) {
		w, fi := openRegular(q)
		if w == nil {
			return false, nil
		}
		w.Close()
		return fi.Size() > 0, nil
	})
}

// openRegular opens a regular file, or returns nil. It does not follow a
// symbolic link at the end of p, and it does not wait for the writer of a
// pipe.
func openRegular(p string) (*os.File, fs.FileInfo) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil
	}
	return f, fi
}

// contains tells if r has the text want, with after in the
// conversationAfter bytes before it when after is not empty.
func (s *conversationSearch) contains(r io.Reader, want, after []byte) (bool, error) {
	// keep is the end of the data that a match in the next data can need.
	keep := len(want) + conversationAfter
	buf := make([]byte, 0, 256<<10+keep)
	for {
		if time.Now().After(s.end) {
			return false, errSearchLimit
		}
		n, err := io.ReadFull(r, buf[len(buf):cap(buf)])
		if s.bytes -= int64(n); s.bytes < 0 {
			return false, errSearchLimit
		}
		buf = buf[:len(buf)+n]
		for from := 0; ; {
			i := bytes.Index(buf[from:], want)
			if i < 0 {
				break
			}
			i += from
			if len(after) == 0 || bytes.Contains(buf[max(0, i-conversationAfter):i], after) {
				return true, nil
			}
			from = i + 1
		}
		if err != nil {
			// The end of the file, or an error of the read.
			return false, nil
		}
		if len(buf) > keep {
			buf = buf[:copy(buf, buf[len(buf)-keep:])]
		}
	}
}
