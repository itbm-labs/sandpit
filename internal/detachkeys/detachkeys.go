// Package detachkeys parses the keys that end an attach and leave the
// session running, in the syntax of the Docker CLI.
package detachkeys

import (
	"fmt"
	"strings"
)

// Default is the default value: Ctrl-P, then Ctrl-Q, as in Docker.
const Default = "ctrl-p,ctrl-q"

// maxKeys is the largest number of keys of a sequence.
const maxKeys = 16

// controls are the characters after "ctrl-", in the order of their bytes
// from 0.
const controls = "@abcdefghijklmnopqrstuvwxyz[\\]^_"

// Parse returns the bytes of a sequence of keys. The keys have a comma
// between them. A key is one ASCII character, for example a, or ctrl- with a
// letter or one of @ [ \ ] ^ _, for example ctrl-p. An empty text gives nil:
// no keys end an attach.
func Parse(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	if len(parts) > maxKeys {
		return nil, fmt.Errorf("the detach keys have %d keys: use at most %d", len(parts), maxKeys)
	}
	keys := make([]byte, 0, len(parts))
	for _, p := range parts {
		k, ok := parseKey(p)
		if !ok {
			return nil, fmt.Errorf("bad detach key %q: use one character, or ctrl- with a letter or one of @ [ \\ ] ^ _, with a comma between two keys, for example %s", short(p), Default)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func parseKey(p string) (byte, bool) {
	if len(p) == 1 && p[0] > ' ' && p[0] < 0x7f {
		return p[0], true
	}
	const prefix = "ctrl-"
	if len(p) != len(prefix)+1 || !strings.EqualFold(p[:len(prefix)], prefix) {
		return 0, false
	}
	i := strings.IndexByte(controls, strings.ToLower(p)[len(prefix)])
	return byte(i), i >= 0
}

// short cuts a bad key for an error text.
func short(s string) string {
	if len(s) > 32 {
		return s[:32] + "..."
	}
	return s
}

// Text names the keys for a user, for example "Ctrl-P Ctrl-Q". It is "" for
// no keys.
func Text(keys []byte) string {
	names := make([]string, len(keys))
	for i, k := range keys {
		if int(k) < len(controls) {
			names[i] = "Ctrl-" + strings.ToUpper(controls[k:k+1])
		} else {
			names[i] = string(rune(k))
		}
	}
	return strings.Join(names, " ")
}
