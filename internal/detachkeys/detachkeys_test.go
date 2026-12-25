package detachkeys

import (
	"bytes"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in, keys, text string
	}{
		{Default, "\x10\x11", "Ctrl-P Ctrl-Q"},
		{"", "", ""},
		{"a", "a", "a"},
		{"Ctrl-A,d", "\x01d", "Ctrl-A d"},
		{"ctrl-@,ctrl-[,ctrl-\\,ctrl-],ctrl-^,ctrl-_", "\x00\x1b\x1c\x1d\x1e\x1f", "Ctrl-@ Ctrl-[ Ctrl-\\ Ctrl-] Ctrl-^ Ctrl-_"},
		{"ctrl-z", "\x1a", "Ctrl-Z"},
	} {
		got, err := Parse(tc.in)
		if err != nil || string(got) != tc.keys || Text(got) != tc.text {
			t.Errorf("Parse(%q) = %q, %v, text %q; want %q, text %q", tc.in, got, err, Text(got), tc.keys, tc.text)
		}
	}
	if got, _ := Parse(Default); !bytes.Equal(got, client.DefaultDetachKeys) {
		t.Errorf("Default gives %q, and the client has %q", got, client.DefaultDetachKeys)
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{"ctrl-", "ctrl-1", "ctrl-pq", "ab", "a,", ",", " ", "\x10", "é", "alt-a", "ctrl-p ctrl-q", strings.Repeat("a,", 16) + "a", strings.Repeat("x", 500)} {
		if got, err := Parse(in); err == nil || len(err.Error()) > 300 {
			t.Errorf("Parse(%q) = %q, %v; want a short error", in, got, err)
		}
	}
}
