//go:build linux

package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestBuildEnv(t *testing.T) {
	u := userInfo{Name: "agent", UID: 1000, GID: 1000, Home: "/home/agent", Shell: "/bin/bash"}
	env := buildEnv(envSpec{
		Image:  []string{"PATH=/opt/bin:/usr/bin", "HOME=/root", "NODE_VERSION=22", "SSL_CERT_FILE=/image.pem", "bad"},
		User:   u,
		Config: map[string]string{"HTTPS_PROXY": "http://gateway:3128", "REQUESTS_CA_BUNDLE": "/mine.pem", "NODE_VERSION": "20"},
		CA: map[string]string{
			"SSL_CERT_FILE":       "/etc/ssl/certs/ca-certificates.crt",
			"REQUESTS_CA_BUNDLE":  "/etc/ssl/certs/ca-certificates.crt",
			"NODE_EXTRA_CA_CERTS": "/.sandpit/ca.pem",
		},
		Request: map[string]string{"FOO": "bar", "NODE_EXTRA_CA_CERTS": "/req.pem"},
		TTY:     true,
	})
	want := []string{
		"FOO=bar",
		"HOME=/home/agent",
		"HTTPS_PROXY=http://gateway:3128",
		"LANG=C.UTF-8",
		"LOGNAME=agent",
		"NODE_EXTRA_CA_CERTS=/req.pem",
		"NODE_VERSION=20",
		"PATH=/opt/bin:/usr/bin",
		"REQUESTS_CA_BUNDLE=/mine.pem",
		"SHELL=/bin/bash",
		"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
		"TERM=xterm-256color",
		"USER=agent",
	}
	if !slices.Equal(env, want) {
		t.Fatalf("got\n%q\nwant\n%q", env, want)
	}
}

func TestBuildEnvDefaults(t *testing.T) {
	u := userInfo{Name: "root", Home: "/root", Shell: "/bin/sh"}
	env := buildEnv(envSpec{User: u, Request: map[string]string{"LANG": "de_DE.UTF-8"}})
	if envValue(env, "PATH") != defaultPath {
		t.Fatalf("PATH %q", envValue(env, "PATH"))
	}
	if envValue(env, "TERM") != "" {
		t.Fatal("TERM is set with no TTY")
	}
	if envValue(env, "LANG") != "de_DE.UTF-8" {
		t.Fatal("LANG was replaced")
	}
	env = buildEnv(envSpec{User: u, Config: map[string]string{"TERM": "dumb"}, TTY: true})
	if envValue(env, "TERM") != "dumb" {
		t.Fatal("TERM was replaced")
	}
}

// TestBuildEnvTerminal checks the layer of the terminal: it is above the
// image, below each value that the user gives, and only for a TTY.
func TestBuildEnvTerminal(t *testing.T) {
	u := userInfo{Name: "agent", Home: "/home/agent", Shell: "/bin/sh"}
	spec := envSpec{
		Image:    []string{"COLORTERM=image", "TERM_PROGRAM=image"},
		User:     u,
		Terminal: map[string]string{"COLORTERM": "truecolor", "TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.5"},
		Config:   map[string]string{"TERM_PROGRAM": "user"},
		Request:  map[string]string{"TERM_PROGRAM_VERSION": "exec"},
		TTY:      true,
	}
	env := buildEnv(spec)
	for k, want := range map[string]string{"COLORTERM": "truecolor", "TERM_PROGRAM": "user", "TERM_PROGRAM_VERSION": "exec", "TERM": "xterm-256color"} {
		if got := envValue(env, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	spec.TTY, spec.Request = false, nil
	env = buildEnv(spec)
	if got := envValue(env, "COLORTERM"); got != "image" {
		t.Errorf("COLORTERM = %q with no TTY", got)
	}
	if got := envValue(env, "TERM_PROGRAM_VERSION"); got != "" {
		t.Errorf("TERM_PROGRAM_VERSION = %q with no TTY", got)
	}
}

// TestAgentTerminal checks the terminal of the agent session: the request
// wins over the boot config, also with a terminal that has no variables.
func TestAgentTerminal(t *testing.T) {
	a := newTestAgent("/")
	a.cfg = guestproto.Config{AgentUser: "0", AgentCommand: []string{"/bin/sh"}, Terminal: map[string]string{"TERM_PROGRAM": "boot"}}
	for _, tc := range []struct {
		name     string
		terminal map[string]string
		want     string
	}{
		{"the daemon knows no terminal", nil, "boot"},
		{"another terminal", map[string]string{"TERM_PROGRAM": "other"}, "other"},
		{"a terminal with no variables", map[string]string{}, ""},
	} {
		b, err := json.Marshal(guestproto.Request{Op: guestproto.OpExecStart, Terminal: tc.terminal})
		if err != nil {
			t.Fatal(err)
		}
		var req guestproto.Request
		if err := json.Unmarshal(b, &req); err != nil {
			t.Fatal(err)
		}
		spec, err := a.resolveExec(req, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := envValue(spec.env, "TERM_PROGRAM"); got != tc.want {
			t.Errorf("%s: TERM_PROGRAM %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCheckEnv(t *testing.T) {
	for _, bad := range []map[string]string{
		{"": "x"},
		{"A=B": "x"},
		{"A\x00": "x"},
		{"A": "x\x00y"},
	} {
		if err := checkEnv(bad); err == nil {
			t.Fatalf("%q: no error", bad)
		}
	}
	if err := checkEnv(map[string]string{"A": "x=y z"}); err != nil {
		t.Fatal(err)
	}
	// The error never shows the value.
	err := checkEnv(map[string]string{"TOKEN": "secret\x00"})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("bad error %v", err)
	}
}
