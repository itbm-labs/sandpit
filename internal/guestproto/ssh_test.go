package guestproto

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// testHostKey is a PEM block with the form of an OpenSSH private key. The
// body is not a real key: Validate checks only the form.
const testHostKey = "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
	"dG9wLXNlY3JldC12YWx1ZQ==\n" +
	"-----END OPENSSH PRIVATE KEY-----\n"

// An SSHServe goes in Request.SSH with the JSON names of the protocol, and
// comes back with no change.
func TestSSHServeJSONRoundTrip(t *testing.T) {
	s := SSHServe{HostKey: []byte("key"), Users: []string{"agent", "root"}}
	roundTrip(t, s, `{"host_key":"a2V5","users":["agent","root"]}`)
	roundTrip(t, Request{Op: OpSSHServe, SSH: &s},
		`{"op":"ssh-server.serve","ssh":{"host_key":"a2V5","users":["agent","root"]}}`)
	if strings.Contains(mustJSON(t, Request{Op: OpHealth}), `"ssh"`) {
		t.Error("a Request with no SSH request has an ssh field")
	}
}

// SSHServe.Validate takes a good request and refuses each bad form. The
// error never quotes the key.
func TestSSHServeValidate(t *testing.T) {
	good := func() *SSHServe {
		return &SSHServe{HostKey: []byte(testHostKey), Users: []string{"agent", "root", "_svc", "a.b-c_1"}}
	}
	if err := good().Validate(); err != nil {
		t.Fatalf("a good request: %v", err)
	}
	for _, typ := range []string{"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY"} {
		s := good()
		s.HostKey = []byte(fmt.Sprintf("-----BEGIN %s-----\nAAAA\n-----END %s-----\n", typ, typ))
		if err := s.Validate(); err != nil {
			t.Errorf("a %s block: %v", typ, err)
		}
	}
	s := good()
	s.Users = []string{strings.Repeat("u", maxSSHUser)}
	if err := s.Validate(); err != nil {
		t.Errorf("a user name of %d bytes: %v", maxSSHUser, err)
	}

	var nilReq *SSHServe
	if err := nilReq.Validate(); err == nil {
		t.Error("Validate took a nil request")
	}
	big := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + strings.Repeat("dG9wLXNlY3JldC12YWx1ZQ==\n", MaxSSHHostKey/25+1) + "-----END OPENSSH PRIVATE KEY-----\n"
	for _, tc := range []struct {
		name string
		mod  func(s *SSHServe)
	}{
		{"no host key", func(s *SSHServe) { s.HostKey = nil }},
		{"large host key", func(s *SSHServe) { s.HostKey = []byte(big) }},
		{"host key that is not PEM", func(s *SSHServe) { s.HostKey = []byte("top-secret-value") }},
		{"public key", func(s *SSHServe) {
			s.HostKey = []byte("-----BEGIN PUBLIC KEY-----\ndG9wLXNlY3JldC12YWx1ZQ==\n-----END PUBLIC KEY-----\n")
		}},
		{"certificate", func(s *SSHServe) {
			s.HostKey = []byte("-----BEGIN CERTIFICATE-----\ndG9wLXNlY3JldC12YWx1ZQ==\n-----END CERTIFICATE-----\n")
		}},
		{"no users", func(s *SSHServe) { s.Users = nil }},
		{"too many users", func(s *SSHServe) { s.Users = []string{"a", "b", "c", "d", "e"} }},
		{"empty user", func(s *SSHServe) { s.Users = []string{""} }},
		{"upper-case user", func(s *SSHServe) { s.Users = []string{"Agent"} }},
		{"user that starts with a digit", func(s *SSHServe) { s.Users = []string{"1agent"} }},
		{"user that starts with a dash", func(s *SSHServe) { s.Users = []string{"-agent"} }},
		{"user with a space", func(s *SSHServe) { s.Users = []string{"a b"} }},
		{"user with a colon", func(s *SSHServe) { s.Users = []string{"a:b"} }},
		{"user with a slash", func(s *SSHServe) { s.Users = []string{"../root"} }},
		{"long user", func(s *SSHServe) { s.Users = []string{strings.Repeat("u", maxSSHUser+1)} }},
		{"same user twice", func(s *SSHServe) { s.Users = []string{"agent", "root", "agent"} }},
	} {
		s := good()
		tc.mod(s)
		err := s.Validate()
		if err == nil {
			t.Errorf("%s: Validate took the request", tc.name)
			continue
		}
		if strings.Contains(err.Error(), "top-secret-value") || strings.Contains(err.Error(), "dG9wLXNlY3JldC12YWx1ZQ") {
			t.Errorf("%s: the error quotes the key: %v", tc.name, err)
		}
	}
}

// No fmt verb and no log/slog handler shows the host key of an SSHServe.
func TestSSHServeString(t *testing.T) {
	s := SSHServe{HostKey: []byte(testHostKey), Users: []string{"agent"}}
	keyBytes := fmt.Sprint([]byte(testHostKey)[:16])
	for _, got := range []string{
		s.String(), fmt.Sprint(s), fmt.Sprintf("%v", &s), fmt.Sprintf("%+v", s),
		fmt.Sprintf("%#v", s), fmt.Sprintf("%d", s), fmt.Sprintf("%x", s), fmt.Sprintf("%s", &s),
	} {
		if strings.Contains(got, "dG9wLXNlY3JldC12YWx1ZQ") || strings.Contains(got, "PRIVATE KEY") ||
			strings.Contains(got, strings.Trim(keyBytes, "[]")) {
			t.Errorf("the text shows the key: %s", got)
		}
		if !strings.Contains(got, `"agent"`) {
			t.Errorf("the text does not show the users: %s", got)
		}
	}
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewJSONHandler(&buf, nil), slog.NewTextHandler(&buf, nil)} {
		slog.New(h).Info("serve", "ssh", s, "ptr", &s)
	}
	if got := buf.String(); strings.Contains(got, "dG9wLXNlY3JldC12YWx1ZQ") || strings.Contains(got, "PRIVATE KEY") ||
		!strings.Contains(got, "host_key_bytes") || !strings.Contains(got, "agent") {
		t.Errorf("the log shows the key, or no users and key size:\n%s", got)
	}
}
