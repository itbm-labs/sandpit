package mcpdef

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestNormaliseScope(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{"", ScopeGlobal, true},
		{"global", ScopeGlobal, true},
		{"web", "web", true},
		{"sandbox:web", "web", true},
		{"Web.App", "Web.App", true},
		{"sandbox:sandbox", "sandbox", true},
		{"Global", "", false},
		{"sandbox:global", "", false},
		{"sandbox:", "", false},
		{"sandbox:sandbox:web", "", false},
		{"system", "", false},
		{"w", "", false},
		{"0123456789ab", "", false},
		{"web/app", "", false},
	} {
		got, err := NormaliseScope(tt.in)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("NormaliseScope(%q) = %q, %v; want %q, ok %v", tt.in, got, err, tt.want, tt.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalid) {
			t.Errorf("NormaliseScope(%q): error %v does not wrap ErrInvalid", tt.in, err)
		}
	}
}

func TestKeyAndRuleID(t *testing.T) {
	s := remoteServer()
	if s.Key() != "global/linear" || s.RuleID() != "mcp:global/linear" {
		t.Errorf("key %q, rule %q", s.Key(), s.RuleID())
	}
	s.Scope = "web"
	if s.RuleID() != "mcp:web/linear" {
		t.Errorf("rule %q", s.RuleID())
	}
}

func TestHostPort(t *testing.T) {
	for _, tt := range []struct {
		url  string
		host string
		port uint16
	}{
		{"https://MCP.Example.com/mcp", "mcp.example.com", 443},
		{"https://mcp.example.com:8443/mcp", "mcp.example.com", 8443},
		{"http://192.0.2.1/mcp", "192.0.2.1", 80},
		{"https://[2001:db8::1]:9000/mcp", "2001:db8::1", 9000},
		{"https://mcp.example.com:0/mcp", "", 0},
		{"ftp://mcp.example.com/", "", 0},
		{"::bad", "", 0},
	} {
		s := remoteServer()
		s.URL = tt.url
		host, port := s.HostPort()
		if host != tt.host || port != tt.port {
			t.Errorf("HostPort(%q) = %q, %d; want %q, %d", tt.url, host, port, tt.host, tt.port)
		}
	}
	if host, port := stdioServer().HostPort(); host != "" || port != 0 {
		t.Errorf("stdio HostPort = %q, %d", host, port)
	}
}

func TestToolAllowed(t *testing.T) {
	s := remoteServer()
	for _, name := range []string{"list_issues", "a.b-c"} {
		if !s.ToolAllowed(name) {
			t.Errorf("no filter: %q is not allowed", name)
		}
	}
	for _, name := range []string{"", "a/b", "a b", strings.Repeat("a", MaxToolName+1), "caf\u00e9"} {
		if s.ToolAllowed(name) {
			t.Errorf("no filter: the bad name %q is allowed", name)
		}
	}
	s.Tools = ToolFilter{Allow: []string{"list_*", "get_?"}, Deny: []string{"*_secret*"}}
	for name, want := range map[string]bool{
		"list_issues":       true,
		"get_a":             true,
		"get_ab":            false,
		"create_issue":      false,
		"list_secret_notes": false,
	} {
		if got := s.ToolAllowed(name); got != want {
			t.Errorf("ToolAllowed(%q) = %v, want %v", name, got, want)
		}
	}
	// A deny wins over an allow.
	s.Tools = ToolFilter{Allow: []string{"*"}, Deny: []string{"delete_*"}}
	if s.ToolAllowed("delete_repo") || !s.ToolAllowed("read_repo") {
		t.Error("deny does not win over allow")
	}
	// A name with a slash is never allowed, so "*" in Deny cannot miss
	// it.
	s.Tools = ToolFilter{Allow: []string{"*", "*/*"}}
	if s.ToolAllowed("a/b") {
		t.Error("a name with a slash is allowed")
	}
}

func TestAllowsForward(t *testing.T) {
	s := remoteServer()
	if s.AllowsForward(ForwardSampling) {
		t.Error("no forward allows sampling")
	}
	s.Forward = []string{ForwardElicitation}
	if s.AllowsForward(ForwardSampling) || !s.AllowsForward(ForwardElicitation) {
		t.Errorf("forward %q", s.Forward)
	}
}

func TestCloneAndSameSpec(t *testing.T) {
	s := fullStdio()
	c := s.Clone()
	if !s.SameSpec(c) || !sameServer(s, c) {
		t.Fatal("a clone is not the same")
	}
	c.Env["LOG_LEVEL"] = "debug"
	c.Command[0] = "other"
	c.NetworkAllow[0] = "other.example.com"
	c.Tools.Allow[0] = "x"
	c.Forward[0] = "x"
	if s.Env["LOG_LEVEL"] != "info" || s.Command[0] != "uvx" || s.NetworkAllow[0] != "api.github.com" ||
		s.Tools.Allow[0] != "*" || s.Forward[0] != ForwardSampling {
		t.Error("a change of the clone changed the original")
	}
	r := fullRemote()
	rc := r.Clone()
	rc.Headers["X-Client"] = "x"
	rc.Auth.Scopes[0] = "x"
	if r.Headers["X-Client"] != "sandpit" || r.Auth.Scopes[0] != "read" {
		t.Error("a change of the clone changed the original")
	}

	// Nil and empty are the same, and the order of Forward does not
	// matter.
	a := remoteServer()
	b := remoteServer()
	b.Headers = map[string]string{}
	b.Agents = []string{}
	a.Forward = []string{ForwardSampling, ForwardElicitation}
	b.Forward = []string{ForwardElicitation, ForwardSampling}
	if !a.SameSpec(b) {
		t.Error("nil and empty are not the same")
	}
	// Name, scope, source, approval and time are not part of the spec.
	b.Name, b.Scope, b.Source, b.Approved, b.CreatedAt = "other", "web", SourceEnv, true, time.Now()
	if !a.SameSpec(b) {
		t.Error("SameSpec compares the metadata")
	}
	for i, edit := range []func(*Server){
		func(s *Server) { s.URL += "x" },
		func(s *Server) { s.Transport = TransportSSE },
		func(s *Server) { s.Headers = map[string]string{"X-A": "b"} },
		func(s *Server) { s.Auth.Secret = "k" },
		func(s *Server) { s.Auth.OAuth = true },
		func(s *Server) { s.Auth.Scopes = []string{"a"} },
		func(s *Server) { s.Tools.Deny = []string{"a"} },
		func(s *Server) { s.ToolPrefix = "p" },
		func(s *Server) { s.Timeout = time.Second },
		func(s *Server) { s.Agents = []string{"claude"} },
		func(s *Server) { s.Enabled = false },
		func(s *Server) { s.Forward = []string{ForwardSampling} },
		func(s *Server) { s.Resources.CPUs = 1 },
		func(s *Server) { s.Image = "x" },
	} {
		c := a.Clone()
		edit(&c)
		if a.SameSpec(c) {
			t.Errorf("change %d: SameSpec gives true", i)
		}
	}
}

func TestApprovedAfterPut(t *testing.T) {
	user := remoteServer()
	userFwd := user.Clone()
	userFwd.Forward = []string{ForwardSampling}
	env := user.Clone()
	env.Source = SourceEnv
	envFwd := env.Clone()
	envFwd.Forward = []string{ForwardSampling}
	envChanged := env.Clone()
	envChanged.URL = "https://other.example.com/mcp"
	with := func(s Server, approved bool) *Server {
		s.Approved = approved
		return &s
	}
	for _, tt := range []struct {
		name string
		old  *Server
		s    Server
		want bool
	}{
		{"new user", nil, user, true},
		{"new user with forward", nil, userFwd, true},
		{"user, same forward", with(user, true), user, true},
		{"user changes the URL", with(user, true), envChanged.withSource(SourceUser), true},
		{"user adds forward", with(user, true), userFwd, false},
		{"user removes forward", with(userFwd, true), user, false},
		{"user keeps forward of a waiting definition", with(userFwd, false), userFwd, false},
		{"user replaces a waiting env definition", with(env, false), user, true},
		{"user changes forward of an env definition", with(env, true), userFwd, false},
		{"new env", nil, env, false},
		{"env, same spec, approved", with(env, true), env, true},
		{"env, same spec, waiting", with(env, false), env, false},
		{"env changes the URL", with(env, true), envChanged, false},
		{"env changes forward", with(env, true), envFwd, false},
		{"env replaces an approved user definition", with(user, true), env, true},
	} {
		if got := approvedAfterPut(tt.old, tt.s); got != tt.want {
			t.Errorf("%s: approved %v, want %v", tt.name, got, tt.want)
		}
	}
}

func (s Server) withSource(src Source) Server {
	s.Source = src
	return s
}

func TestLogValue(t *testing.T) {
	r := fullRemote()
	r.URL = "https://mcp.example.com/secret-path?region=VALUE-q"
	r.Headers = map[string]string{"X-Client": "VALUE-h"}
	s := fullStdio()
	s.Command = []string{"/usr/local/bin/fakemcp", "--token-file=VALUE-a"}
	s.Env = map[string]string{"LOG_LEVEL": "VALUE-e"}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("x", "mcp", r)
	log.Info("x", "mcp", s)
	out := buf.String()
	for _, bad := range []string{"VALUE-", "secret-path", "region"} {
		if strings.Contains(out, bad) {
			t.Errorf("the log %q holds %q", out, bad)
		}
	}
	for _, want := range []string{"mcp.server=global/linear", "mcp.host=mcp.example.com", "mcp.port=443", "mcp.program=fakemcp", "mcp.transport=stdio", "mcp.approved=false"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log %q does not hold %q", out, want)
		}
	}
}

func TestFieldError(t *testing.T) {
	err := error(&FieldError{Field: "url", Msg: "bad"})
	if err.Error() != "url: bad" || !errors.Is(err, ErrInvalid) {
		t.Errorf("error %q", err)
	}
	if (&FieldError{Msg: "bad"}).Error() != "bad" {
		t.Error("an error with no field")
	}
}

// fullRemote returns a remote definition that uses all remote fields.
func fullRemote() Server {
	s := remoteServer()
	s.Transport = TransportSSE
	s.URL = "https://mcp.example.com:8443/sse?region=eu"
	s.Headers = map[string]string{"X-Client": "sandpit", "Accept-Language": "en-GB"}
	s.Auth = Auth{OAuth: true, ClientID: "https://client.example.com/m.json", Scopes: []string{"read", "write"}}
	s.Tools = ToolFilter{Allow: []string{"*"}, Deny: []string{"delete_*"}}
	s.ToolPrefix = "ex_"
	s.Timeout = 10 * time.Minute
	s.Agents = []string{"claude", "codex"}
	s.Forward = []string{ForwardElicitation, ForwardSampling}
	return s
}

// fullStdio returns a stdio definition that uses all stdio fields.
func fullStdio() Server {
	s := stdioServer()
	s.Image = "docker.io/library/python:3.13"
	s.Env = map[string]string{"LOG_LEVEL": "info", "QUOTE": `a "b" 'c' : # x`}
	s.Secrets = map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "github"}
	s.NetworkAllow = []string{"api.github.com", "*.example.com"}
	s.Resources = Resources{CPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 16 << 30}
	s.Tools = ToolFilter{Allow: []string{"*"}}
	s.Enabled = false
	s.Forward = []string{ForwardSampling}
	return s
}
