//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// gitUserKeys reports whether a Git configuration file sets user.name and
// user.email. It reads only the simple INI form that Git writes.
func gitUserKeys(data string) (hasName, hasEmail bool) {
	section := ""
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				section = ""
				continue
			}
			section = strings.ToLower(strings.TrimSpace(line[1:end]))
			line = strings.TrimSpace(line[end+1:])
			if line == "" {
				continue
			}
		}
		if section != "user" {
			continue
		}
		key, _, _ := strings.Cut(line, "=")
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "name":
			hasName = true
		case "email":
			hasEmail = true
		}
	}
	return hasName, hasEmail
}

// gitQuote quotes a Git configuration value.
func gitQuote(v string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			// Drop control characters, such as a new line.
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// gitIdentityAppend returns the text to add to a Git configuration file so
// that it has user.name and user.email, or "" if nothing is missing.
func gitIdentityAppend(data, name, email string) string {
	hasName, hasEmail := gitUserKeys(data)
	var add []string
	if name != "" && !hasName {
		add = append(add, "\tname = "+gitQuote(name))
	}
	if email != "" && !hasEmail {
		add = append(add, "\temail = "+gitQuote(email))
	}
	if len(add) == 0 {
		return ""
	}
	prefix := ""
	if data != "" && !strings.HasSuffix(data, "\n") {
		prefix = "\n"
	}
	return prefix + "[user]\n" + strings.Join(add, "\n") + "\n"
}

// ensureGitIdentity adds the Git identity to ~/.gitconfig of the agent user
// if that file has none.
func (s sysRoot) ensureGitIdentity(home string, uid, gid int, name, email string) (bool, error) {
	if name == "" && email == "" {
		return false, nil
	}
	p := s.path(filepath.Join(home, ".gitconfig"))
	if fi, err := os.Lstat(p); err == nil && !fi.Mode().IsRegular() {
		return false, errors.New("~/.gitconfig is not a regular file")
	}
	data, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	add := gitIdentityAppend(string(data), name, email)
	if add == "" {
		return false, nil
	}
	created := errors.Is(err, fs.ErrNotExist)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscallNoFollow, 0o644)
	if err != nil {
		return false, err
	}
	_, werr := f.WriteString(add)
	if werr == nil && (created || os.Geteuid() == 0) {
		werr = f.Chown(uid, gid)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr == nil, werr
}

// The Git identity of git-identity@1 (guestproto.KitConfig.GitIdentity).
//
// The guest agent writes the identity to ~/.gitconfig of the user of the
// workload at the start of OpKitInstall and of OpKitStart, before the
// hooks. It removes each user.name and user.email of that file, and adds
// one [user] section with the two values at the end. It keeps all other
// lines. A [user] section that has nothing left goes too, so that the file
// does not grow at each boot. The guest agent writes the file again only
// when it changes. It does not follow a symbolic link, and does not change
// a file that is not a regular file or a file that Git cannot read
// (errGitConfigSyntax): Git cannot use an identity in that file, and each
// boot would add one more [user] section. Then the guest agent writes a
// log line, and the hooks start with no identity of the kits. The
// workload can change its own Git configuration at any time, so such a
// file does not stop the sandbox. No error and no log line holds a value
// or the content of the file.

func init() { registerFeature(guestproto.FeatureKitGitIdentity) }

// maxGitConfigFile is the largest ~/.gitconfig that the guest agent
// changes for git-identity@1, in bytes.
const maxGitConfigFile = 1 << 20

// errGitConfigSyntax tells that ~/.gitconfig has a line that Git cannot
// read.
var errGitConfigSyntax = errors.New("~/.gitconfig has a line that Git cannot read")

// applyKitGitIdentity writes the Git identity of the kits for the user of
// the workload. It does nothing when the kits have no Git identity.
func (a *agent) applyKitGitIdentity(kc *guestproto.KitConfig) error {
	g := kc.GitIdentity
	if g == nil {
		return nil
	}
	u, err := a.workloadUser()
	if err != nil {
		return err
	}
	changed, err := writeGitIdentity(a.sys.path("/"), u.Home, u.UID, u.GID, g.Name, g.Email)
	if err != nil {
		// The image or the workload made a file that the guest agent does
		// not change. Do not stop the kits for a file that the workload
		// can change.
		a.log.printf("git-identity@1: %v; the Git identity is not written", err)
		return nil
	}
	if changed {
		a.log.printf("git-identity@1: wrote the Git identity to the global Git configuration of the workload user")
	}
	return nil
}

// writeGitIdentity sets user.name and user.email in home/.gitconfig below
// the folder root (a real path), for uid and gid. Each folder of home must
// belong to uid or to root, with no symbolic link. It tells if it changed
// the file.
func writeGitIdentity(root, home string, uid, gid int, name, email string) (bool, error) {
	if !path.IsAbs(home) {
		return false, errors.New("the home folder of the user is not an absolute path")
	}
	home = path.Clean(home)
	dirfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, fmt.Errorf("open the root folder: %w", err)
	}
	defer func() { unix.Close(dirfd) }()
	if home != "/" {
		for _, elem := range strings.Split(strings.TrimPrefix(home, "/"), "/") {
			next, err := openAgentDir(dirfd, elem, uid, gid)
			if err != nil {
				return false, fmt.Errorf("a folder of the home folder: %w", err)
			}
			unix.Close(dirfd)
			dirfd = next
		}
	}
	data, perm, err := readGitConfigAt(dirfd)
	if err != nil {
		return false, err
	}
	out, ok := setGitIdentity(string(data), name, email)
	if !ok {
		return false, errGitConfigSyntax
	}
	if out == string(data) {
		return false, nil
	}
	if _, err := writeKitFileAt(dirfd, ".gitconfig", []byte(out), perm, uid, gid, false); err != nil {
		return false, err
	}
	return true, nil
}

// readGitConfigAt reads .gitconfig in the folder dirfd, and returns its
// content and its permission bits. A file that does not exist gives no
// content and the mode 0644.
func readGitConfigAt(dirfd int) ([]byte, uint32, error) {
	fd, err := unix.Openat(dirfd, ".gitconfig", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil, 0o644, nil
	case errors.Is(err, unix.ELOOP):
		return nil, 0, errors.New("~/.gitconfig is a symbolic link")
	case err != nil:
		return nil, 0, fmt.Errorf("open ~/.gitconfig: %w", err)
	}
	f := os.NewFile(uintptr(fd), ".gitconfig")
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, fmt.Errorf("examine ~/.gitconfig: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, errors.New("~/.gitconfig is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGitConfigFile+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read ~/.gitconfig: %w", err)
	}
	if len(data) > maxGitConfigFile {
		return nil, 0, fmt.Errorf("~/.gitconfig has more than %d bytes", maxGitConfigFile)
	}
	return data, uint32(fi.Mode().Perm()), nil
}

// setGitIdentity returns the Git configuration text data with user.name
// and user.email set to name and email. It removes the entries of the two
// keys from each [user] section, removes a [user] section line that then
// has nothing left, and adds a [user] section with the two values at the
// end. ok is false when data has a line that Git cannot read.
func setGitIdentity(data, name, email string) (_ string, ok bool) {
	out := data
	// A cut in a line can leave a [user] line with nothing after it, which
	// the next scan removes. So the result of a second run is the same
	// text. Each scan after the first removes only whole lines, so the
	// fourth scan finds nothing to cut.
	for range 4 {
		cuts, tail, ok := gitIdentityCuts(out)
		if !ok {
			return "", false
		}
		if len(cuts) > 0 {
			var b strings.Builder
			last := 0
			for _, c := range cuts {
				b.WriteString(out[last:c.start])
				last = c.end
			}
			b.WriteString(out[last:])
			out = b.String()
			continue
		}
		// The new section must start on a new line, and must not be a
		// part of a value that continues to the end of the text.
		switch {
		case tail != "":
			out += tail
		case out != "" && !strings.HasSuffix(out, "\n"):
			out += "\n"
		}
		return out + "[user]\n\tname = " + gitQuote(name) + "\n\temail = " + gitQuote(email) + "\n", true
	}
	// The cuts did not end. Do not change the text.
	return "", false
}

// gitSpan is a part of a text, from start up to end.
type gitSpan struct{ start, end int }

// gitIdentityCuts scans the Git configuration text s as Git reads it, and
// returns the parts to remove for setGitIdentity, in order: each entry of
// user.name and user.email in a [user] section (with its line when the
// line holds nothing else), and each [user] section line that holds
// nothing else and whose section then has nothing left. When the value of
// the last entry continues to the end of s, tail is the text that ends
// the value, so that new text after it starts a new line. ok is false at a
// syntax error.
func gitIdentityCuts(s string) (_ []gitSpan, tail string, ok bool) {
	var cuts []gitSpan
	// The current section.
	var (
		inUser  bool
		content bool
		header  *gitSpan
		// first is the index in cuts of the first cut of the section.
		first int
	)
	closeSection := func() {
		if inUser && !content && header != nil {
			// The header comes before the entries of its section.
			cuts = slices.Insert(cuts, first, *header)
		}
		inUser, content, header = false, false, nil
	}
	i := 0
	if strings.HasPrefix(s, "\xef\xbb\xbf") {
		i = 3 // Git skips a UTF-8 byte order mark.
	}
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#' || c == ';':
			content = true
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(s)
			}
		case c == '[':
			sect, sub, end, ok := gitHeader(s, i)
			if !ok {
				return nil, "", false
			}
			closeSection()
			inUser, first = sect == "user" && !sub, len(cuts)
			ls, le := lineStart(s, i), lineEnd(s, end)
			if onlySpace(s[ls:i]) && onlySpace(s[end:le]) {
				header = &gitSpan{ls, le}
			}
			i = end
		case isGitAlpha(c):
			start := i
			for i < len(s) && isGitKeyChar(s[i]) {
				i++
			}
			key := strings.ToLower(s[start:i])
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			end := i
			switch {
			case i >= len(s) || s[i] == '\n' || s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n':
			case s[i] == '=':
				var escape, ok bool
				if end, escape, ok = gitValueEnd(s, i+1); !ok {
					return nil, "", false
				}
				if end == len(s) {
					// No new line ends the value. After a backslash at
					// the end, the first new line continues the value.
					tail = "\n"
					if escape {
						tail = "\n\n"
					}
				}
				i = end
			default:
				return nil, "", false
			}
			if inUser && (key == "name" || key == "email") {
				ls, le := lineStart(s, start), lineEnd(s, end)
				if onlySpace(s[ls:start]) && onlySpace(s[end:le]) {
					cuts = append(cuts, gitSpan{ls, le})
				} else {
					cuts = append(cuts, gitSpan{start, end})
				}
				continue
			}
			content = true
		default:
			return nil, "", false
		}
	}
	closeSection()
	return cuts, tail, true
}

// gitHeader reads the section line of a Git configuration at s[i] ('['):
// [section] or [section "subsection"]. It returns the section name in
// lower case, whether it has a subsection, and the index after ']'.
func gitHeader(s string, i int) (sect string, sub bool, end int, ok bool) {
	i++ // '['
	start := i
	for i < len(s) {
		c := s[i]
		switch {
		case c == ']':
			return strings.ToLower(s[start:i]), false, i + 1, true
		case c == ' ' || c == '\t':
			name := strings.ToLower(s[start:i])
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= len(s) || s[i] != '"' {
				return "", false, 0, false
			}
			i++
			for i < len(s) && s[i] != '"' {
				switch s[i] {
				case '\n':
					return "", false, 0, false
				case '\\':
					i++
					if i >= len(s) || s[i] == '\n' {
						return "", false, 0, false
					}
				}
				i++
			}
			if i+1 >= len(s) || s[i+1] != ']' {
				return "", false, 0, false
			}
			return name, true, i + 2, true
		case isGitKeyChar(c) || c == '.':
			i++
		default:
			return "", false, 0, false
		}
	}
	return "", false, 0, false
}

// gitValueEnd reads the value of an entry from s[i], after '=', as Git
// does: quotes, escapes, comments and lines that end with a backslash. It
// returns the index of the new line that ends the value, or len(s).
// escape is true when s ends with the backslash of an escape.
func gitValueEnd(s string, i int) (end int, escape, ok bool) {
	quote, comment := false, false
	for i < len(s) {
		c := s[i]
		switch {
		case c == '\n':
			if quote {
				return 0, false, false
			}
			return i, false, true
		case comment:
		case c == '\\':
			i++
			if i >= len(s) {
				// Git reads the end of the file as a new line.
				return len(s), true, !quote
			}
			if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			switch s[i] {
			case '\n', 't', 'b', 'n', '\\', '"':
			default:
				return 0, false, false
			}
		case c == '"':
			quote = !quote
		case !quote && (c == '#' || c == ';'):
			comment = true
		}
		i++
	}
	if quote {
		return 0, false, false
	}
	return len(s), false, true
}

// lineStart returns the index of the start of the line of s[i].
func lineStart(s string, i int) int { return strings.LastIndexByte(s[:i], '\n') + 1 }

// lineEnd returns the index after the new line that ends the line of
// s[i], or len(s).
func lineEnd(s string, i int) int {
	if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
		return i + j + 1
	}
	return len(s)
}

// onlySpace tells if s has only spaces, tabs and line ends.
func onlySpace(s string) bool {
	return strings.Trim(s, " \t\r\n") == ""
}

func isGitAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isGitKeyChar(c byte) bool { return isGitAlpha(c) || c >= '0' && c <= '9' || c == '-' }
