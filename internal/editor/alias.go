package editor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Suffix is the end of each host alias.
const Suffix = ".sandpit"

// LocalHost is the host value of the local daemon in an Entry and in the
// ProxyCommand. It is the name "local" of package hostcreds.
const LocalHost = "local"

// Limits of the names.
const (
	// MaxSandboxName is the longest sandbox name, as in the daemon.
	MaxSandboxName = 63
	// MaxHost is the longest host value.
	MaxHost = 512
	// maxLabel is the longest label of a host in an alias.
	maxLabel = 24
)

// errSandboxName is the error for a sandbox name that is not valid. It
// does not quote the name, because the name can come from a guest.
var errSandboxName = errors.New("the sandbox name is not valid: a sandbox name has 2 to 63 letters, digits, hyphens and periods, and each part between periods starts and ends with a letter or a digit")

// CheckSandboxName checks a sandbox name with the rules of the daemon: 2
// to 63 ASCII letters, digits, hyphens or periods, and each part between
// periods starts and ends with a letter or a digit. So a name never starts
// with a hyphen, and it needs no quotes in a shell or in an SSH
// configuration.
func CheckSandboxName(name string) error {
	if len(name) < 2 || len(name) > MaxSandboxName {
		return errSandboxName
	}
	for _, part := range strings.Split(name, ".") {
		if part == "" || !isAlnum(part[0]) || !isAlnum(part[len(part)-1]) {
			return errSandboxName
		}
		for i := 0; i < len(part); i++ {
			if !isAlnum(part[i]) && part[i] != '-' {
				return errSandboxName
			}
		}
	}
	return nil
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// IsLocal tells if a host value is the local daemon: "" or "local".
func IsLocal(host string) bool { return host == "" || host == LocalHost }

// Alias returns the SSH host alias of a sandbox. host is the --host value
// of the daemon: "" or "local" for the local daemon, else the name of a
// saved host or a host URL.
//
//   - For the local daemon, the alias is <name>.sandpit, for example
//     claude-my-app.sandpit.
//   - For another daemon, it is <name>.<label>-<8 hex digits>.sandpit. The
//     label comes from the host name of the daemon, and the hex digits
//     come from a SHA-256 hash of the whole host value, so that two hosts
//     get different aliases.
//
// ssh changes a host name to lower case before it reads the
// configuration, so the alias is in lower case. A sandbox name with upper
// case letters gets "-" and 8 hex digits of a hash of the name, so that
// the sandboxes Box and box of one daemon get different aliases. An alias
// has only the characters a to z, 0 to 9, "." and "-".
func Alias(host, sandbox string) (string, error) {
	if err := CheckSandboxName(sandbox); err != nil {
		return "", err
	}
	if !IsLocal(host) {
		if err := checkHostChars(host); err != nil {
			return "", err
		}
	}
	name := strings.ToLower(sandbox)
	if name != sandbox {
		name += "-" + shortHash("sandbox", sandbox)
	}
	if IsLocal(host) {
		return name + Suffix, nil
	}
	return name + "." + hostLabel(host) + "-" + shortHash("host", host) + Suffix, nil
}

// shortHash returns 8 hex digits of the SHA-256 hash of kind and s.
func shortHash(kind, s string) string {
	h := sha256.Sum256([]byte(kind + "\x00" + s))
	return hex.EncodeToString(h[:4])
}

// checkHostChars checks a host value that is not the local daemon: 1 to
// MaxHost bytes of printable ASCII, with no space, and none of the
// characters that a shell or ssh reads in a quoted argument (" ' \ $ `)
// and no "#". It must not start with "-".
func checkHostChars(host string) error {
	if host == "" || len(host) > MaxHost {
		return fmt.Errorf("the host value must have 1 to %d characters", MaxHost)
	}
	if host[0] == '-' {
		return errors.New("the host value must not start with \"-\"")
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("\"'\\$`#", c) >= 0 {
			return errors.New("the host value has a character that the SSH configuration cannot hold: use only printable ASCII characters, with no space and none of \" ' \\ $ ` #")
		}
	}
	return nil
}

// hostLabel returns the label of a host value in an alias: the name of a
// saved host, or the host name of a URL, in lower case, with only a to z,
// 0 to 9 and "-", and at most maxLabel characters. A socket URL with no
// host name gives its scheme, for example unix.
func hostLabel(host string) string {
	h := host
	if scheme, rest, ok := strings.Cut(h, "://"); ok {
		// [user@]host[:port][/path]
		if i := strings.IndexAny(rest, "/?"); i >= 0 {
			rest = rest[:i]
		}
		if i := strings.LastIndexByte(rest, '@'); i >= 0 {
			rest = rest[i+1:]
		}
		switch {
		case strings.HasPrefix(rest, "["):
			if i := strings.IndexByte(rest, ']'); i > 0 {
				rest = rest[1:i]
			}
		case strings.Count(rest, ":") == 1:
			rest, _, _ = strings.Cut(rest, ":")
		}
		h = rest
		if h == "" {
			h = scheme
		}
	}
	var b strings.Builder
	dash := false
	for i := 0; i < len(h) && b.Len() < maxLabel; i++ {
		c := h[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
			b.WriteByte(c)
			dash = false
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
			dash = false
		default:
			if b.Len() > 0 && !dash {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	label := strings.TrimRight(b.String(), "-")
	if label == "" {
		return "host"
	}
	return label
}

// ValidAlias tells if s has the form of an alias of this package: 1 to
// 253 characters a to z, 0 to 9, "." and "-", that end with Suffix, with
// no empty part between periods and no part that starts with "-".
func ValidAlias(s string) bool {
	if len(s) <= len(Suffix) || len(s) > 253 || !strings.HasSuffix(s, Suffix) {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" || part[0] == '-' {
			return false
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}
