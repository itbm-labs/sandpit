package mcpdef

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// remoteServer returns a valid definition of a remote server.
func remoteServer() Server {
	return Server{Name: "linear", Scope: ScopeGlobal, Source: SourceUser, Transport: TransportHTTP,
		URL: "https://mcp.linear.app/mcp", Enabled: true}
}

// stdioServer returns a valid definition of a stdio server.
func stdioServer() Server {
	return Server{Name: "fetch", Scope: "web", Source: SourceUser, Transport: TransportStdio,
		Command: []string{"uvx", "mcp-server-fetch"}, Enabled: true}
}

func TestValidate(t *testing.T) {
	long := strings.Repeat("a", 33)
	tests := []struct {
		name  string
		base  func() Server
		edit  func(*Server)
		field string // "" means valid
	}{
		// Valid definitions.
		{"remote", remoteServer, func(s *Server) {}, ""},
		{"stdio", stdioServer, func(s *Server) {}, ""},
		{"sse", remoteServer, func(s *Server) { s.Transport = TransportSSE }, ""},
		{"env source", remoteServer, func(s *Server) { s.Source = SourceEnv }, ""},
		{"http to IPv4", remoteServer, func(s *Server) { s.URL = "http://192.0.2.10:8080/mcp" }, ""},
		{"https to IPv6", remoteServer, func(s *Server) { s.URL = "https://[2001:db8::1]:8443/mcp" }, ""},
		{"http to IPv6", remoteServer, func(s *Server) { s.URL = "http://[2001:db8::1]/mcp" }, ""},
		{"query that is not a credential", remoteServer, func(s *Server) { s.URL = "https://example.com/mcp?region=eu&v=2" }, ""},
		{"single-label host", remoteServer, func(s *Server) { s.URL = "https://mcpserver/mcp" }, ""},
		{"empty scope", remoteServer, func(s *Server) { s.Scope = "" }, ""},
		{"sandbox scope", remoteServer, func(s *Server) { s.Scope = "web" }, ""},
		{"long sandbox scope", remoteServer, func(s *Server) { s.Scope = "sandbox:web" }, ""},
		{"sandbox name with capitals and periods", remoteServer, func(s *Server) { s.Scope = "Web.App-1" }, ""},
		{"name of 32 characters", remoteServer, func(s *Server) { s.Name = strings.Repeat("a", 32) }, ""},
		{"name with digit and hyphen", remoteServer, func(s *Server) { s.Name = "0-linear-2" }, ""},
		{"headers", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-Client": "sandpit", "Accept-Language": "en-GB\tx"} }, ""},
		{"auth secret", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "linear-key"} }, ""},
		{"auth bearer", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "linear.key_1", Kind: AuthBearer} }, ""},
		{"auth header", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthHeader, Header: "X-Api-Key"} }, ""},
		{"auth header Authorization", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthHeader, Header: "Authorization"} }, ""},
		{"auth basic", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthBasicPassword} }, ""},
		{"oauth", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true} }, ""},
		{"oauth client ID", remoteServer, func(s *Server) {
			s.Auth = Auth{OAuth: true, ClientID: "sandpit-123", Scopes: []string{"read", "write:issues"}}
		}, ""},
		{"oauth client metadata URL", remoteServer, func(s *Server) {
			s.Auth = Auth{OAuth: true, ClientID: "https://client.example.com/metadata.json"}
		}, ""},
		{"stdio fields", stdioServer, func(s *Server) {
			s.Image = "docker.io/library/python:3.13"
			s.Env = map[string]string{"LOG_LEVEL": "info", "GIT_AUTHOR_NAME": "Sandpit", "OAUTH_CALLBACK_PORT": "0"}
			s.Secrets = map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "github"}
			s.NetworkAllow = []string{"api.github.com", "*.example.com", "10.0.0.0/8:5432", "**"}
			s.Resources = Resources{CPUs: 2, MemoryBytes: 1 << 30, DiskBytes: 16 << 30}
		}, ""},
		{"stdio argument with tab and Unicode", stdioServer, func(s *Server) { s.Command = []string{"/usr/bin/srv", "--name=caf\u00e9\tx"} }, ""},
		{"tool lists", remoteServer, func(s *Server) {
			s.Tools = ToolFilter{Allow: []string{"*"}, Deny: []string{"delete_*", "[!a]?x", "drop.table-?"}}
		}, ""},
		{"tool prefix", remoteServer, func(s *Server) { s.ToolPrefix = "lin_" }, ""},
		{"timeout", remoteServer, func(s *Server) { s.Timeout = time.Hour }, ""},
		{"agents", remoteServer, func(s *Server) { s.Agents = []string{"claude", "docker-agent"} }, ""},
		{"forward", remoteServer, func(s *Server) { s.Forward = []string{ForwardElicitation, ForwardSampling} }, ""},
		{"forward on stdio", stdioServer, func(s *Server) { s.Forward = []string{ForwardSampling} }, ""},
		{"disabled", remoteServer, func(s *Server) { s.Enabled = false }, ""},

		// Names.
		{"no name", remoteServer, func(s *Server) { s.Name = "" }, "name"},
		{"capital in name", remoteServer, func(s *Server) { s.Name = "Linear" }, "name"},
		{"name starts with hyphen", remoteServer, func(s *Server) { s.Name = "-linear" }, "name"},
		{"name too long", remoteServer, func(s *Server) { s.Name = long }, "name"},
		{"underscore in name", remoteServer, func(s *Server) { s.Name = "lin_ear" }, "name"},

		// Scopes.
		{"scope of one character", remoteServer, func(s *Server) { s.Scope = "w" }, "scope"},
		{"reserved scope", remoteServer, func(s *Server) { s.Scope = "default" }, "scope"},
		{"reserved scope in capitals", remoteServer, func(s *Server) { s.Scope = "System" }, "scope"},
		{"sandbox:global", remoteServer, func(s *Server) { s.Scope = "sandbox:global" }, "scope"},
		{"sandbox: with no name", remoteServer, func(s *Server) { s.Scope = "sandbox:" }, "scope"},
		{"scope like an ID", remoteServer, func(s *Server) { s.Scope = "0123456789ab" }, "scope"},
		{"scope with empty part", remoteServer, func(s *Server) { s.Scope = "a..b" }, "scope"},
		{"scope with underscore", remoteServer, func(s *Server) { s.Scope = "web_app" }, "scope"},
		{"scope too long", remoteServer, func(s *Server) { s.Scope = strings.Repeat("a", 64) }, "scope"},

		// Source and transport.
		{"no source", remoteServer, func(s *Server) { s.Source = "" }, "source"},
		{"kit source", remoteServer, func(s *Server) { s.Source = "kit" }, "source"},
		{"no transport", remoteServer, func(s *Server) { s.Transport = "" }, "transport"},
		{"bad transport", remoteServer, func(s *Server) { s.Transport = "ws" }, "transport"},

		// URLs.
		{"no URL", remoteServer, func(s *Server) { s.URL = "" }, "url"},
		{"http to a name", remoteServer, func(s *Server) { s.URL = "http://mcp.example.com/mcp" }, "url"},
		{"ftp", remoteServer, func(s *Server) { s.URL = "ftp://mcp.example.com/mcp" }, "url"},
		{"user info", remoteServer, func(s *Server) { s.URL = "https://user:pw@mcp.example.com/mcp" }, "url"},
		{"fragment", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/mcp#x" }, "url"},
		{"empty fragment", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/mcp#" }, "url"},
		{"credential in query", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/mcp?api_key=abc" }, "url"},
		{"token in query", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/mcp?a=1&access_token=abc" }, "url"},
		{"signature in query", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/mcp?sig=abc" }, "url"},
		{"bad query", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/mcp?a=%zz" }, "url"},
		{"space", remoteServer, func(s *Server) { s.URL = "https://mcp.example .com/mcp" }, "url"},
		{"not ASCII", remoteServer, func(s *Server) { s.URL = "https://b\u00fccher.example/mcp" }, "url"},
		{"too long", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com/" + strings.Repeat("a", MaxURL) }, "url"},
		{"port 0", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com:0/mcp" }, "url"},
		{"port too large", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com:99999/mcp" }, "url"},
		{"empty port", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com:/mcp" }, "url"},
		{"IPv6 zone", remoteServer, func(s *Server) { s.URL = "https://[fe80::1%25eth0]/mcp" }, "url"},
		{"sandbox name", remoteServer, func(s *Server) { s.URL = "https://mcp.sandpit.internal:8811/mcp" }, "url"},
		{"no host", remoteServer, func(s *Server) { s.URL = "https:///mcp" }, "url"},
		{"opaque", remoteServer, func(s *Server) { s.URL = "https:mcp.example.com" }, "url"},
		{"bad host label", remoteServer, func(s *Server) { s.URL = "https://-mcp.example.com/mcp" }, "url"},
		{"trailing period", remoteServer, func(s *Server) { s.URL = "https://mcp.example.com./mcp" }, "url"},
		{"percent in host", remoteServer, func(s *Server) { s.URL = "https://mcp%2eexample.com/mcp" }, "url"},

		// Fields of the other kind of server.
		{"remote with command", remoteServer, func(s *Server) { s.Command = []string{"x"} }, "command"},
		{"remote with image", remoteServer, func(s *Server) { s.Image = "python" }, "image"},
		{"remote with env", remoteServer, func(s *Server) { s.Env = map[string]string{"A": "b"} }, "env"},
		{"remote with secrets", remoteServer, func(s *Server) { s.Secrets = map[string]string{"A": "b"} }, "secrets"},
		{"remote with network", remoteServer, func(s *Server) { s.NetworkAllow = []string{"example.com"} }, "network_allow"},
		{"remote with resources", remoteServer, func(s *Server) { s.Resources.CPUs = 1 }, "resources"},
		{"stdio with URL", stdioServer, func(s *Server) { s.URL = "https://example.com" }, "url"},
		{"stdio with headers", stdioServer, func(s *Server) { s.Headers = map[string]string{"X-A": "b"} }, "headers"},
		{"stdio with auth", stdioServer, func(s *Server) { s.Auth = Auth{OAuth: true} }, "auth"},

		// Headers.
		{"Authorization header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Authorization": "Bearer x"} }, "headers"},
		{"Cookie header", remoteServer, func(s *Server) { s.Headers = map[string]string{"cookie": "a=b"} }, "headers"},
		{"Proxy-Authorization header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Proxy-Authorization": "x"} }, "headers"},
		{"Host header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Host": "x"} }, "headers"},
		{"session header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Mcp-Session-Id": "x"} }, "headers"},
		{"Accept-Encoding header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Accept-Encoding": "gzip"} }, "headers"},
		{"Content-Encoding header", remoteServer, func(s *Server) { s.Headers = map[string]string{"content-encoding": "gzip"} }, "headers"},
		{"API key header", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-Api-Key": "x"} }, "headers"},
		{"token header", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-Auth-Token": "x"} }, "headers"},
		{"private token header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Private-Token": "x"} }, "headers"},
		{"subscription key header", remoteServer, func(s *Server) { s.Headers = map[string]string{"Ocp-Apim-Subscription-Key": "x"} }, "headers"},
		{"CR LF in value", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-A": "a\r\nX-B: c"} }, "headers"},
		{"not ASCII in value", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-A": "caf\u00e9"} }, "headers"},
		{"value too long", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-A": strings.Repeat("a", MaxHeaderValue+1)} }, "headers"},
		{"header twice", remoteServer, func(s *Server) { s.Headers = map[string]string{"X-A": "a", "x-a": "b"} }, "headers"},
		{"bad header name", remoteServer, func(s *Server) { s.Headers = map[string]string{"X A": "a"} }, "headers"},
		{"empty header name", remoteServer, func(s *Server) { s.Headers = map[string]string{"": "a"} }, "headers"},
		{"too many headers", remoteServer, func(s *Server) {
			s.Headers = map[string]string{}
			for i := 0; i <= MaxHeaders; i++ {
				s.Headers["X-H"+strings.Repeat("a", i)] = "v"
			}
		}, "headers"},
		{"header of auth in headers", remoteServer, func(s *Server) {
			s.Auth = Auth{Secret: "k", Kind: AuthHeader, Header: "X-Client"}
			s.Headers = map[string]string{"x-client": "a"}
		}, "headers"},

		// Auth.
		{"secret and oauth", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", OAuth: true} }, "auth"},
		{"kind with no secret", remoteServer, func(s *Server) { s.Auth = Auth{Kind: AuthBearer} }, "auth.kind"},
		{"header with no secret", remoteServer, func(s *Server) { s.Auth = Auth{Header: "X-Key"} }, "auth.header"},
		{"bad secret name", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "-k"} }, "auth.secret"},
		{"secret name too long", remoteServer, func(s *Server) { s.Auth = Auth{Secret: strings.Repeat("k", MaxSecretName+1)} }, "auth.secret"},
		{"kind header with no header", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthHeader} }, "auth.header"},
		{"kind bearer with header", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Header: "X-A"} }, "auth.header"},
		{"bad kind", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: "digest"} }, "auth.kind"},
		{"auth header Host", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthHeader, Header: "Host"} }, "auth.header"},
		{"auth header Cookie", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthHeader, Header: "Cookie"} }, "auth.header"},
		{"auth header bad name", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", Kind: AuthHeader, Header: "X:A"} }, "auth.header"},
		{"client ID with no oauth", remoteServer, func(s *Server) { s.Auth = Auth{Secret: "k", ClientID: "x"} }, "auth.client_id"},
		{"scopes with no oauth", remoteServer, func(s *Server) { s.Auth = Auth{Scopes: []string{"a"}} }, "auth.scopes"},
		{"client ID http URL", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true, ClientID: "http://192.0.2.1/m.json"} }, "auth.client_id"},
		{"client ID with space", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true, ClientID: "a b"} }, "auth.client_id"},
		{"scope with space", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true, Scopes: []string{"a b"}} }, "auth.scopes"},
		{"scope with quote", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true, Scopes: []string{`a"`}} }, "auth.scopes"},
		{"empty scope value", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true, Scopes: []string{""}} }, "auth.scopes"},
		{"scope twice", remoteServer, func(s *Server) { s.Auth = Auth{OAuth: true, Scopes: []string{"a", "a"}} }, "auth.scopes"},
		{"too many scopes", remoteServer, func(s *Server) {
			s.Auth = Auth{OAuth: true}
			for i := 0; i <= MaxOAuthScopes; i++ {
				s.Auth.Scopes = append(s.Auth.Scopes, "s"+strings.Repeat("x", i))
			}
		}, "auth.scopes"},

		// Stdio servers.
		{"no command", stdioServer, func(s *Server) { s.Command = nil }, "command"},
		{"empty program", stdioServer, func(s *Server) { s.Command = []string{"", "x"} }, "command"},
		{"newline in argument", stdioServer, func(s *Server) { s.Command = []string{"srv", "a\nb"} }, "command"},
		{"NUL in argument", stdioServer, func(s *Server) { s.Command = []string{"srv", "a\x00b"} }, "command"},
		{"bad UTF-8 in argument", stdioServer, func(s *Server) { s.Command = []string{"srv", "a\xffb"} }, "command"},
		{"bidi control in argument", stdioServer, func(s *Server) { s.Command = []string{"srv", "a\u202eb"} }, "command"},
		{"argument too long", stdioServer, func(s *Server) { s.Command = []string{"srv", strings.Repeat("a", MaxArg+1)} }, "command"},
		{"too many arguments", stdioServer, func(s *Server) { s.Command = make([]string, MaxCommand+1); s.Command[0] = "srv" }, "command"},
		{"image with space", stdioServer, func(s *Server) { s.Image = "python 3" }, "image"},
		{"image too long", stdioServer, func(s *Server) { s.Image = strings.Repeat("a", MaxImage+1) }, "image"},
		{"reserved variable", stdioServer, func(s *Server) { s.Env = map[string]string{"PATH": "/x"} }, "env"},
		{"reserved variable in lower case", stdioServer, func(s *Server) { s.Env = map[string]string{"https_proxy": "x"} }, "env"},
		{"SANDPIT variable", stdioServer, func(s *Server) { s.Env = map[string]string{"SANDPIT_X": "x"} }, "env"},
		{"LD_ variable", stdioServer, func(s *Server) { s.Env = map[string]string{"LD_PRELOAD": "x"} }, "env"},
		{"credential variable", stdioServer, func(s *Server) { s.Env = map[string]string{"GITHUB_TOKEN": "x"} }, "env"},
		{"API key variable", stdioServer, func(s *Server) { s.Env = map[string]string{"OPENAI_API_KEY": "x"} }, "env"},
		{"password variable", stdioServer, func(s *Server) { s.Env = map[string]string{"DB_PASSWORD": "x"} }, "env"},
		{"bad variable name", stdioServer, func(s *Server) { s.Env = map[string]string{"1X": "x"} }, "env"},
		{"variable name with hyphen", stdioServer, func(s *Server) { s.Env = map[string]string{"A-B": "x"} }, "env"},
		{"control character in value", stdioServer, func(s *Server) { s.Env = map[string]string{"A": "x\x1by"} }, "env"},
		{"value too long", stdioServer, func(s *Server) { s.Env = map[string]string{"A": strings.Repeat("a", MaxEnvValue+1)} }, "env"},
		{"too many variables", stdioServer, func(s *Server) {
			s.Env = map[string]string{}
			for i := 0; i <= MaxEnv; i++ {
				s.Env["V"+strings.Repeat("A", i)] = "v"
			}
		}, "env"},
		{"secret variable also in env", stdioServer, func(s *Server) {
			s.Env = map[string]string{"GH": "x"}
			s.Secrets = map[string]string{"GH": "github"}
		}, "secrets"},
		{"bad secret name in secrets", stdioServer, func(s *Server) { s.Secrets = map[string]string{"GH_TOKEN": "a b"} }, "secrets"},
		{"reserved secret variable", stdioServer, func(s *Server) { s.Secrets = map[string]string{"HOME": "github"} }, "secrets"},
		{"too many secrets", stdioServer, func(s *Server) {
			s.Secrets = map[string]string{}
			for i := 0; i <= MaxSecrets; i++ {
				s.Secrets["S"+strings.Repeat("A", i)] = "github"
			}
		}, "secrets"},
		{"bad host pattern", stdioServer, func(s *Server) { s.NetworkAllow = []string{"*"} }, "network_allow"},
		{"host pattern with space", stdioServer, func(s *Server) { s.NetworkAllow = []string{"exa mple.com"} }, "network_allow"},
		{"empty host pattern", stdioServer, func(s *Server) { s.NetworkAllow = []string{""} }, "network_allow"},
		{"too many host patterns", stdioServer, func(s *Server) { s.NetworkAllow = make([]string, MaxNetworkAllow+1) }, "network_allow"},
		{"negative CPUs", stdioServer, func(s *Server) { s.Resources.CPUs = -1 }, "resources"},
		{"too many CPUs", stdioServer, func(s *Server) { s.Resources.CPUs = MaxCPUs + 1 }, "resources"},
		{"memory too small", stdioServer, func(s *Server) { s.Resources.MemoryBytes = 1 << 20 }, "resources"},
		{"negative memory", stdioServer, func(s *Server) { s.Resources.MemoryBytes = -1 }, "resources"},
		{"disk too large", stdioServer, func(s *Server) { s.Resources.DiskBytes = MaxDisk + 1 }, "resources"},

		// Common fields.
		{"empty tool pattern", remoteServer, func(s *Server) { s.Tools.Allow = []string{""} }, "tools_allow"},
		{"slash in tool pattern", remoteServer, func(s *Server) { s.Tools.Allow = []string{"a/b"} }, "tools_allow"},
		{"backslash in tool pattern", remoteServer, func(s *Server) { s.Tools.Deny = []string{`a\*`} }, "tools_deny"},
		{"open bracket", remoteServer, func(s *Server) { s.Tools.Deny = []string{"[a"} }, "tools_deny"},
		{"tool pattern too long", remoteServer, func(s *Server) { s.Tools.Deny = []string{strings.Repeat("a", MaxToolPattern+1)} }, "tools_deny"},
		{"too many tool patterns", remoteServer, func(s *Server) {
			s.Tools.Allow = make([]string, MaxToolPatterns+1)
			for i := range s.Tools.Allow {
				s.Tools.Allow[i] = "a"
			}
		}, "tools_allow"},
		{"tool prefix with space", remoteServer, func(s *Server) { s.ToolPrefix = "a b" }, "tool_prefix"},
		{"tool prefix too long", remoteServer, func(s *Server) { s.ToolPrefix = long }, "tool_prefix"},
		{"negative timeout", remoteServer, func(s *Server) { s.Timeout = -time.Second }, "timeout_seconds"},
		{"timeout too long", remoteServer, func(s *Server) { s.Timeout = time.Hour + time.Second }, "timeout_seconds"},
		{"timeout not whole seconds", remoteServer, func(s *Server) { s.Timeout = 1500 * time.Millisecond }, "timeout_seconds"},
		{"bad agent", remoteServer, func(s *Server) { s.Agents = []string{"Claude"} }, "agents"},
		{"agent twice", remoteServer, func(s *Server) { s.Agents = []string{"claude", "claude"} }, "agents"},
		{"too many agents", remoteServer, func(s *Server) {
			for i := 0; i <= MaxAgents; i++ {
				s.Agents = append(s.Agents, "a"+strings.Repeat("b", i))
			}
		}, "agents"},
		{"bad forward", remoteServer, func(s *Server) { s.Forward = []string{"roots"} }, "forward"},
		{"forward twice", remoteServer, func(s *Server) { s.Forward = []string{ForwardSampling, ForwardSampling} }, "forward"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.base()
			tt.edit(&s)
			err := Validate(s)
			if tt.field == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				// The normal form must be valid too.
				if err := Validate(normalise(s)); err != nil {
					t.Fatalf("Validate(normalise): %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate gave no error, want an error for %s", tt.field)
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("error %v does not wrap ErrInvalid", err)
			}
			var fe *FieldError
			if !errors.As(err, &fe) {
				t.Fatalf("error %T is not a *FieldError", err)
			}
			if fe.Field != tt.field {
				t.Errorf("field %q, want %q (error: %v)", fe.Field, tt.field, err)
			}
			if !strings.HasPrefix(err.Error(), tt.field+": ") {
				t.Errorf("error %q does not start with the field", err)
			}
		})
	}
}

// TestValidateNoValues checks that an error never holds the value of a
// header, an environment variable, a command argument or a URL query.
func TestValidateNoValues(t *testing.T) {
	const value = "VALUE-7f3a9c"
	tests := []func(*Server){
		func(s *Server) { s.Headers = map[string]string{"X-A": value + "\n"} },
		func(s *Server) { s.Headers = map[string]string{"X-A": value + strings.Repeat("a", MaxHeaderValue)} },
		func(s *Server) { s.Headers = map[string]string{"Authorization": value} },
		func(s *Server) { s.URL = "https://mcp.example.com/mcp?token=" + value },
		func(s *Server) { s.URL = "https://mcp.example.com/" + value + "#frag" },
		func(s *Server) { s.URL = "https://user:" + value + "@mcp.example.com/" },
		func(s *Server) { s.URL = "http://mcp.example.com/" + value },
		func(s *Server) { s.URL = "https://mcp.example.com/" + value + " x" },
		func(s *Server) { s.URL = "https://mcp.example.com/?a=" + value + "%zz" },
		func(s *Server) {
			*s = stdioServer()
			s.Command = []string{"srv", value + "\x00"}
		},
		func(s *Server) {
			*s = stdioServer()
			s.Env = map[string]string{"A": value + "\x07"}
		},
		func(s *Server) {
			*s = stdioServer()
			s.Env = map[string]string{"API_TOKEN": value}
		},
	}
	for i, edit := range tests {
		s := remoteServer()
		edit(&s)
		err := Validate(s)
		if err == nil {
			t.Fatalf("case %d: no error", i)
		}
		if strings.Contains(err.Error(), value) {
			t.Errorf("case %d: the error %q holds the value", i, err)
		}
	}
}

func TestCredentialName(t *testing.T) {
	for _, tt := range []struct {
		name string
		want bool
	}{
		{"X-Api-Key", true},
		{"x-api-key", true},
		{"X-Auth-Token", true},
		{"Private-Token", true},
		{"X-Goog-Api-Key", true},
		{"Ocp-Apim-Subscription-Key", true},
		{"access_token", true},
		{"accessToken", true},
		{"apikey", true},
		{"sig", true},
		{"GITHUB_PERSONAL_ACCESS_TOKEN", true},
		{"GH_TOKEN", true},
		{"ANTHROPIC_API_KEY", true},
		{"AWS_SECRET_ACCESS_KEY", true},
		{"AWS_ACCESS_KEY_ID", true},
		{"CLIENT_SECRET", true},
		{"DB_PASSWORD", true},
		{"BASIC_AUTH", true},
		{"GITHUB_PAT", true},
		{"SSH_KEY", true},
		{"X-Client", false},
		{"Accept-Language", false},
		{"User-Agent", false},
		{"GIT_AUTHOR_NAME", false},
		{"OAUTH_CALLBACK_PORT", false},
		{"KEYBOARD_LAYOUT", false},
		{"LOG_LEVEL", false},
		{"region", false},
		{"key_id_format", false},
	} {
		if got := credentialName(tt.name); got != tt.want {
			t.Errorf("credentialName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestNormalise(t *testing.T) {
	s := remoteServer()
	s.Scope = "sandbox:web"
	s.Auth = Auth{Secret: "k", Scopes: []string{}}
	s.Forward = []string{ForwardSampling, ForwardElicitation}
	s.Headers = map[string]string{}
	s.Agents = []string{}
	s.CreatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	n := normalise(s)
	if n.Scope != "web" {
		t.Errorf("scope %q", n.Scope)
	}
	if n.Auth.Kind != AuthBearer {
		t.Errorf("kind %q", n.Auth.Kind)
	}
	if n.Forward[0] != ForwardElicitation || n.Forward[1] != ForwardSampling {
		t.Errorf("forward %q", n.Forward)
	}
	if n.Headers != nil || n.Agents != nil || n.Auth.Scopes != nil {
		t.Errorf("empty values are not nil: %#v", n)
	}
	if n.CreatedAt.Location() != time.UTC || !n.CreatedAt.Equal(s.CreatedAt) {
		t.Errorf("created at %v", n.CreatedAt)
	}
	// normalise does not change its argument.
	if s.Scope != "sandbox:web" || s.Forward[0] != ForwardSampling {
		t.Errorf("normalise changed its argument")
	}
}

func TestQuote(t *testing.T) {
	for _, tt := range []struct {
		in   string
		max  int
		want string
	}{
		{"abc", 8, `"abc"`},
		{"abcdef", 3, `"abc"...`},
		// A cut in the middle of a rune removes the rest of the rune.
		{"ab\u00e9", 3, `"ab"...`},
		{"a\u4e16b", 3, `"a"...`},
		// A bad byte before the cut stays, escaped.
		{"\xffabcdef", 4, `"\xffabc"...`},
		{"ab\xffcdef", 5, `"ab\xffcd"...`},
		{"\x1b[31m", 16, `"\x1b[31m"`},
		{"\u202eabc", 16, `"\u202eabc"`},
	} {
		if got := quote(tt.in, tt.max); got != tt.want {
			t.Errorf("quote(%q, %d) = %s, want %s", tt.in, tt.max, got, tt.want)
		}
	}
}
