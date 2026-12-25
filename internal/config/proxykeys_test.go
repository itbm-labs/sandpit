package config

import (
	"strings"
	"testing"
)

// with checks the default settings with a change.
func with(change func(*Settings)) error {
	s := Defaults()
	change(&s)
	return s.Validate()
}

func TestValidateNoProxy(t *testing.T) {
	for _, ok := range [][]string{nil, {"*"}, {"intranet.example.com", ".example.com", "*.example.com", "10.0.0.0/8", "fd00::/8", "10.1.2.3", "wiki", "host.example.com:8443", "[fd00::1]:443", "::1", "*.example.com:8443"}} {
		if err := with(func(s *Settings) { s.Network.NoProxy = ok }); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for bad, want := range map[string]string{
		"":                      "is empty",
		"a.example,b.example":   "has a comma",
		"https://a.example.com": "is a URL",
		"a b":                   "has a space",
		"10.0.0.0/99":           "is not a block",
		"a.*.example.com":       "in the wrong place",
		"*example.com":          "in the wrong place",
		"*:8443":                "in the wrong place",
		":8443":                 "has no host",
	} {
		err := with(func(s *Settings) { s.Network.NoProxy = []string{"ok.example.com", bad} })
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "network.no_proxy[1]") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := with(func(s *Settings) { s.Network.NoProxy = make([]string, MaxNoProxy+1) }); err == nil {
		t.Error("no error for too many entries")
	}
}

func TestValidateHelperCommands(t *testing.T) {
	check := func(c map[string][]string) error {
		return with(func(s *Settings) { s.CredentialHelpers.Commands = c })
	}
	if err := check(map[string][]string{"gh": {absPath("/usr/bin/gh"), "auth", "token"}, "a.b-c_1": {absPath("/bin/true")}}); err != nil {
		t.Error(err)
	}
	for _, tc := range []struct {
		key  string
		argv []string
		want string
	}{
		{"a/b", []string{absPath("/bin/true")}, "the key"},
		{"", []string{absPath("/bin/true")}, "the key"},
		{"x", nil, "is empty"},
		{"x", []string{"gh", "hunter2"}, "absolute path"},
		{"x", []string{absPath("/bin/true"), "hunter2\x00"}, "NUL"},
		{"x", make([]string, MaxHelperArgs+1), "the limit is"},
	} {
		err := check(map[string][]string{tc.key: tc.argv})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q %q: %v", tc.key, tc.argv, err)
		}
	}
}

func TestValidateMirrorUpstreams(t *testing.T) {
	if err := with(func(s *Settings) {
		s.Mirror.Upstreams = map[string]string{"docker.io": "https://mirror.example.com/hub"}
	}); err != nil {
		t.Error(err)
	}
	if err := with(func(s *Settings) { s.Mirror.Upstreams = map[string]string{"docker.io": "ftp://mirror.example.com"} }); err == nil || !strings.Contains(err.Error(), "mirror.upstreams") {
		t.Errorf("a bad target: %v", err)
	}
}
