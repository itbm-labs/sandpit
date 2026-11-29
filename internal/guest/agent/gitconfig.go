//go:build linux

package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
