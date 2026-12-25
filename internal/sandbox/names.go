package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Name limits.
const (
	minNameLen = 2
	maxNameLen = 63
	// suffixLen is the length of the suffix "-" + 4 hex digits that makes a
	// default name unique.
	suffixLen = 5
)

// reservedNames cannot be sandbox names, because they are secret scopes.
var reservedNames = map[string]bool{"default": true, "global": true, "system": true}

// validID tells if s is a sandbox ID: 12 lower-case hex digits.
func validID(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// randHex returns 2n hex digits from crypto/rand.
func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand does not fail on supported platforms.
		panic("crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// newID returns a new sandbox ID.
func newID() string { return randHex(6) }

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// validateName checks a sandbox name: 2 to 63 ASCII letters, digits,
// hyphens or periods. Each dot-separated part starts and ends with a letter
// or a digit. The reserved names and names that look like a sandbox ID are
// not valid.
func validateName(name string) error {
	if len(name) < minNameLen || len(name) > maxNameLen {
		return fmt.Errorf("the sandbox name %q must have %d to %d characters", cleanText(name, 80), minNameLen, maxNameLen)
	}
	for _, part := range strings.Split(name, ".") {
		if part == "" || !isAlnum(part[0]) || !isAlnum(part[len(part)-1]) {
			return fmt.Errorf("the sandbox name %q is not valid: each part between periods must start and end with a letter or a digit", cleanText(name, 80))
		}
		for i := 0; i < len(part); i++ {
			if !isAlnum(part[i]) && part[i] != '-' {
				return fmt.Errorf("the sandbox name %q is not valid: use only letters, digits, hyphens and periods", cleanText(name, 80))
			}
		}
	}
	if reservedNames[strings.ToLower(name)] {
		return fmt.Errorf("the sandbox name %q is reserved", name)
	}
	if validID(name) {
		return errors.New("the sandbox name " + name + " looks like a sandbox ID; use another name")
	}
	return nil
}

// defaultName returns the default name of a sandbox: "<agent>-<workspace
// base name>", changed to a valid name. In the folder of a worktree that
// Sandpit makes, the branch replaces the base name, so that feat/x and fix/x
// get different names. A mountless sandbox gets
// "<agent>-mountless". The result leaves space for the suffix of
// uniqueName.
func defaultName(agent, dir string) string {
	base := "mountless"
	if dir != "" {
		base = workspace.WorktreeName(dir)
	}
	name := sanitizeName(agent+"-"+base, maxNameLen-suffixLen)
	if validateName(name) != nil {
		name = sanitizeName(agent+"-workspace", maxNameLen-suffixLen)
	}
	if validateName(name) != nil {
		name = "sandbox"
	}
	return name
}

// sanitizeName changes s into a valid name of at most max characters, or
// returns "" when nothing is left. It changes letters to lower case and
// other characters to hyphens.
func sanitizeName(s string, max int) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.':
			b.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
		default:
			b.WriteByte('-')
		}
	}
	clean := func(s string) string {
		var parts []string
		for _, p := range strings.Split(s, ".") {
			for strings.Contains(p, "--") {
				p = strings.ReplaceAll(p, "--", "-")
			}
			p = strings.Trim(p, "-")
			if p != "" {
				parts = append(parts, p)
			}
		}
		return strings.Join(parts, ".")
	}
	out := clean(b.String())
	if len(out) > max {
		out = clean(out[:max])
	}
	return out
}

// withSuffix adds "-" and 4 hex digits to a default name.
func withSuffix(name string) string {
	return name + "-" + randHex(2)
}
