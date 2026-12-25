package sandbox

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/modelserver/modeltest"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// newModels starts a fake model server.
func newModels(t *testing.T, models ...string) *modeltest.Server {
	t.Helper()
	s := modeltest.New(models)
	t.Cleanup(s.Close)
	return s
}

// hostView is the address of a fake server in the sandbox.
func hostView(s *modeltest.Server) string { return netconf.HostName + ":" + strconv.Itoa(s.Port()) }

// deadURL returns the base URL of a port with no server.
func deadURL(t *testing.T) string {
	t.Helper()
	s := modeltest.New(nil)
	defer s.Close()
	return s.URL
}

// failOp waits for an operation that must fail.
func (te *testEnv) failOp(op *Operation, err error) *Error {
	te.t.Helper()
	var xerr *Error
	if errors.As(err, &xerr) {
		return xerr
	}
	if err != nil {
		te.t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil {
		te.t.Fatalf("operation %s %s: state %s, want a failure", o.Kind, o.Target, o.State)
	}
	return o.Err
}

// decide asks the policy as the gateway does.
func (te *testEnv) decide(name, host string, port uint16, ip netip.Addr, method, path string) policy.Action {
	te.t.Helper()
	d := te.pol.Decide(bg, policy.Request{Sandbox: name, Host: host, Port: port, IP: ip})
	if d.Action != policy.Allow || method == "" {
		return d.Action
	}
	return te.pol.Decide(bg, policy.Request{Sandbox: name, Host: host, Port: port, IP: ip, Phase: policy.PhaseHTTP, Method: method, Path: path}).Action
}

func TestModelServerCreate(t *testing.T) {
	te := newTestEnv(t)
	te.setSecret("anthropic", "sk-ant-REALREALREAL")
	srv := newModels(t, "coder:30b", "tiny:latest")
	ws := workspaceDir(t, "proj")
	req := CreateRequest{Agent: "claude", Workspace: ws, Start: true, Model: &ModelRequest{Provider: "ollama", Name: "coder:30b", BaseURL: srv.URL}}
	sb := te.create(req)
	want := &ModelConfig{Provider: "ollama", Name: "coder:30b", BaseURL: "http://localhost:" + strconv.Itoa(srv.Port()), Context: assumedWindow}
	if sb.Model == nil || sb.Model.Provider != want.Provider || sb.Model.Name != want.Name || sb.Model.BaseURL != want.BaseURL || sb.Model.Context != want.Context {
		t.Fatalf("model %+v, want %+v", sb.Model, want)
	}
	env := te.drv.spec(sb.ID).Guest.Env
	for k, v := range map[string]string{
		"ANTHROPIC_BASE_URL":   "http://" + hostView(srv),
		"ANTHROPIC_AUTH_TOKEN": modelNoKey,
		"ANTHROPIC_MODEL":      "coder:30b",
		"ANTHROPIC_API_KEY":    "",
	} {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if slices.ContainsFunc(sb.Creds.Bindings, func(b credentials.Binding) bool { return b.Service == "anthropic" }) {
		t.Errorf("the sandbox has the credential of the model service of the agent: %+v", sb.Creds.Bindings)
	}

	// The rules: this port and the model calls, and nothing else.
	host, ip, port := netconf.HostName, netconf.HostServicesIP, uint16(srv.Port())
	for _, c := range []struct {
		host         string
		port         uint16
		method, path string
		want         policy.Action
	}{
		{host, port, "POST", "/v1/messages", policy.Allow},
		{host, port, "POST", "/v1/messages/count_tokens", policy.Allow},
		{host, port, "GET", "/v1/models", policy.Allow},
		{host, port, "DELETE", "/api/delete", policy.Deny},
		{host, port, "POST", "/api/pull", policy.Deny},
		{host, port, "GET", "/api/tags", policy.Deny},
		{host, port, "GET", "/v1/messages", policy.Deny},
		{host, port + 1, "", "", policy.Deny},
	} {
		if got := te.decide(sb.Name, c.host, c.port, ip, c.method, c.path); got != c.want {
			t.Errorf("%s %s:%d%s: %s, want %s", c.method, c.host, c.port, c.path, got, c.want)
		}
	}
	other := te.create(CreateRequest{Agent: "shell", Name: "other"})
	if got := te.decide(other.Name, host, port, ip, "POST", "/v1/messages"); got != policy.Deny {
		t.Errorf("another sandbox can use the model server: %s", got)
	}
	if hosts := templateHosts(te, sb.Name); slices.Contains(hosts, "api.anthropic.com:443") {
		t.Errorf("the sandbox has the rules of the model service of the agent: %q", hosts)
	}

	// The daemon keeps the server and its rules.
	te.reopen()
	if got := te.decide(sb.Name, host, port, ip, "POST", "/v1/messages"); got != policy.Allow {
		t.Errorf("after a restart of the daemon: %s", got)
	}
	// The same request, and a request with no model, find the sandbox.
	for _, r := range []CreateRequest{req, {Agent: "claude", Workspace: ws}} {
		if again := te.create(r); again.ID != sb.ID {
			t.Errorf("a new sandbox %s", again.Name)
		}
	}
	xerr := wantCode(t, second(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Model: &ModelRequest{Provider: "ollama", Name: "tiny"}})), CodeConflict)
	if !strings.Contains(xerr.Message, "coder:30b") || !strings.Contains(xerr.Hint, "sandpit rm "+sb.Name) {
		t.Errorf("error %+v", xerr)
	}
	te.mustOp(te.m.Remove(bg, sb.ID, true))
	if hosts := templateHosts(te, sb.Name); len(hosts) != 0 {
		t.Errorf("rules after the removal: %q", hosts)
	}
}

func second[T any](_ T, err error) error { return err }

// The configuration files of an agent, for the agents that do not read the
// server from the environment.
func TestModelServerFiles(t *testing.T) {
	te := newTestEnv(t)
	srv := newModels(t, "coder:30b")
	sb := te.create(CreateRequest{Agent: "codex", Start: true, Model: &ModelRequest{Provider: "ollama", BaseURL: srv.URL}})
	if sb.Model == nil || sb.Model.Name != "coder:30b" {
		t.Fatalf("model %+v, want the only model of the server", sb.Model)
	}
	g := te.drv.spec(sb.ID).Guest
	text := func(f guestproto.AgentFile) string { return fmt.Sprintf("%s", f.Merge) }
	i := slices.IndexFunc(g.Files, func(f guestproto.AgentFile) bool { return strings.Contains(text(f), hostView(srv)) })
	if i < 0 || len(g.TOMLKeys) != 1 {
		t.Fatalf("files %+v, keys %+v", g.Files, g.TOMLKeys)
	}
	if got := string(g.TOMLKeys[0].Set["model"]); got != `"coder:30b"` {
		t.Errorf("model %s", got)
	}
	if strings.Contains(text(g.Files[i]), modelNoKey) {
		t.Errorf("the file has the key: %s", text(g.Files[i]))
	}
	// Prepare does not get the files, and a second start gets them again.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	if g := te.drv.spec(sb.ID).Guest; len(g.TOMLKeys) != 1 {
		t.Errorf("second start: %+v", g.TOMLKeys)
	}
}

// A sandbox with kits keeps the rules and the variables of its agent, so the
// model server works for it too.
func TestModelServerKit(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeProbeKitLayout(t, false)
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatal(err)
	}
	srv := newModels(t, "coder:30b")
	sb := te.create(CreateRequest{Agent: "codex", Name: "kitmodel", Kits: []kits.RefArgs{{Ref: ref}},
		Env: map[string]string{"GREETING": "hello"}, Model: &ModelRequest{Provider: "ollama", BaseURL: srv.URL}})
	if sb.Kit == nil || sb.Model == nil || sb.Model.Name != "coder:30b" {
		t.Fatalf("kit %+v, model %+v", sb.Kit, sb.Model)
	}
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, sb.ID))
	if g := te.drv.spec(sb.ID).Guest; g.Kit == nil || len(g.TOMLKeys) != 1 {
		t.Errorf("guest kit %+v, keys %+v", g.Kit, g.TOMLKeys)
	}
	port := uint16(srv.Port())
	if got := te.decide(sb.Name, netconf.HostName, port, netconf.HostServicesIP, "POST", "/v1/responses"); got != policy.Allow {
		t.Errorf("the model server: %s", got)
	}
	if got := te.decide(sb.Name, netconf.HostName, port, netconf.HostServicesIP, "DELETE", "/api/delete"); got != policy.Deny {
		t.Errorf("another call of the server: %s", got)
	}
	// The start command comes from the kit, so the prompts cannot change.
	// The daemon knows that a kit is a workload kit after the pull, so the
	// operation fails.
	xerr := te.failOp(te.m.Create(bg, CreateRequest{Agent: "codex", Name: "kitask", Kits: []kits.RefArgs{{Ref: ref}}, Ask: new(true)}))
	if xerr.Code != CodeInvalid || !strings.Contains(xerr.Message, "workload kit") {
		t.Errorf("error %+v", xerr)
	}
}

func TestModelServerErrors(t *testing.T) {
	te := newTestEnv(t)
	srv := newModels(t, "coder:30b", "tiny:latest")
	dead := deadURL(t)
	notServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer notServer.Close()
	locked := modeltest.New([]string{"a"}, modeltest.WithKey("k"))
	defer locked.Close()
	empty := newModels(t)
	for _, c := range []struct {
		name, agent string
		req         ModelRequest
		code        string
		msg, hint   string
	}{
		{"model with no provider", "claude", ModelRequest{Name: "coder"}, CodeInvalid, "a model needs a model provider", "sandpit run claude -- --model NAME"},
		{"unknown provider", "claude", ModelRequest{Provider: "olama"}, CodeInvalid, `the model provider "olama" is not known`, "ollama, lmstudio"},
		{"none with a model", "claude", ModelRequest{Provider: "none", Name: "a"}, CodeInvalid, "the provider none has no model", ""},
		{"agent with no adapter", "gemini", ModelRequest{Provider: "ollama", Name: "a"}, CodeInvalid, "the agent gemini cannot use another model server", "claude, "},
		{"API that the server does not have", "claude", ModelRequest{Provider: "openai-compatible", Name: "a", BaseURL: srv.URL}, CodeInvalid, "needs a server with the API Anthropic messages", "codex"},
		{"no URL", "codex", ModelRequest{Provider: "openai-compatible", Name: "a"}, CodeInvalid, "the provider openai-compatible needs a base URL", "--base-url"},
		{"more than one model of a compatible server", "codex", ModelRequest{Provider: "openai-compatible", BaseURL: srv.URL}, CodeInvalid, "has more than one model", "--model"},
		{"no list and no model", "codex", ModelRequest{Provider: "openai-compatible", BaseURL: locked.URL}, CodeInvalid, "does not give a list of its models", "--model"},
		{"bad URL", "codex", ModelRequest{Provider: "ollama", Name: "a", BaseURL: "localhost:1"}, CodeInvalid, "must start with http://", ""},
		{"bad window", "codex", ModelRequest{Provider: "ollama", Name: "a", Context: 1}, CodeInvalid, "the context window must have", ""},
		{"server does not run", "claude", ModelRequest{Provider: "ollama", Name: "coder:30b", BaseURL: dead}, CodeUnavailable,
			"Ollama does not answer at " + strings.Replace(dead, "127.0.0.1", "localhost", 1) + ": the connection was refused", "Start the server with: ollama serve"},
		{"compatible server does not run", "codex", ModelRequest{Provider: "openai-compatible", Name: "a", BaseURL: dead}, CodeUnavailable, "the OpenAI-compatible server does not answer at", "Check the URL"},
		{"model is missing", "claude", ModelRequest{Provider: "ollama", Name: "coder:7b", BaseURL: srv.URL}, CodeInvalid,
			"does not have the model coder:7b. It has: coder:30b, tiny:latest", "Get the model with: ollama pull coder:7b"},
		{"more than one model", "claude", ModelRequest{Provider: "ollama", BaseURL: srv.URL}, CodeInvalid, "has more than one model: coder:30b, tiny:latest", "--model"},
		{"server has no model", "claude", ModelRequest{Provider: "ollama", BaseURL: empty.URL}, CodeInvalid, "has no model", "ollama pull NAME"},
		{"other program", "claude", ModelRequest{Provider: "lmstudio", BaseURL: notServer.URL}, CodeUnavailable, "does not answer as LM Studio", "Another program"},
		{"server with a key", "claude", ModelRequest{Provider: "vllm", Name: "a", BaseURL: locked.URL}, CodeUnavailable, "needs a key", "with no key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := te.m.Create(bg, CreateRequest{Agent: c.agent, Name: "box", Model: &c.req})
			xerr := wantCode(t, err, c.code)
			if !strings.Contains(xerr.Message, c.msg) || !strings.Contains(xerr.Hint, c.hint) {
				t.Errorf("error %q, hint %q", xerr.Message, xerr.Hint)
			}
		})
	}
	if list := te.m.List(bg, ListFilter{}); len(list) != 0 {
		t.Errorf("a failed create left %d sandboxes", len(list))
	}
}

// The settings give an agent a model server, and the request can change each
// part of it.
func TestModelServerSettings(t *testing.T) {
	te := newTestEnv(t)
	a, b := newModels(t, "coder:30b", "tiny:latest"), newModels(t, "other")
	te.setSettings(func(s *config.Settings) {
		s.AgentModels = map[string]config.AgentModel{
			"claude": {Provider: "ollama", Name: "coder:30b", BaseURL: a.URL, ContextWindow: 32768},
			"codex":  {Provider: "none"},
			"*":      {Provider: "lmstudio", BaseURL: b.URL},
		}
	})
	for _, c := range []struct {
		agent string
		req   *ModelRequest
		want  string // provider, name and window
	}{
		{"claude", nil, "ollama coder:30b 32768"},
		{"claude", &ModelRequest{}, "ollama coder:30b 32768"},
		{"claude", &ModelRequest{Name: "tiny"}, "ollama tiny 65536"},
		{"claude", &ModelRequest{Provider: "ollama", Context: 8192}, "ollama coder:30b 8192"},
		{"claude", &ModelRequest{Provider: "ollama", BaseURL: b.URL}, "ollama other 65536"},
		{"claude", &ModelRequest{Provider: "none"}, ""},
		{"codex", nil, ""},
		{"gemini", nil, ""},
		{"shell", nil, ""},
	} {
		sb := te.create(CreateRequest{Agent: c.agent, Model: c.req, Name: "box"})
		got := ""
		if m := sb.Model; m != nil {
			got = m.Provider + " " + m.Name + " " + strconv.Itoa(m.Context)
		}
		if got != c.want {
			t.Errorf("%s %+v: %q, want %q", c.agent, c.req, got, c.want)
		}
		note := slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, "agent_models") })
		if note != (c.agent == "gemini") {
			t.Errorf("%s: warnings %q", c.agent, sb.Warnings)
		}
		te.mustOp(te.m.Remove(bg, sb.ID, true))
	}
}

// A sandbox that exists opens also when its server does not run, with a
// warning that names the server.
func TestModelServerReuse(t *testing.T) {
	te := newTestEnv(t)
	srv := modeltest.New([]string{"coder:30b"})
	te.setSettings(func(s *config.Settings) {
		s.AgentModels = map[string]config.AgentModel{"claude": {Provider: "ollama", BaseURL: srv.URL}}
	})
	ws := workspaceDir(t, "proj")
	req := CreateRequest{Agent: "claude", Workspace: ws, Start: true}
	sb := te.create(req)
	if op := te.mustOp(te.m.Create(bg, req)); slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool { return strings.Contains(w, "Ollama") }) {
		t.Errorf("warnings %q", op.Sandbox.Warnings)
	}
	srv.Close()
	op := te.mustOp(te.m.Create(bg, req))
	if op.Sandbox.ID != sb.ID || !slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "Ollama does not answer at http://localhost:") && strings.Contains(w, "ollama serve")
	}) {
		t.Errorf("warnings %q", op.Sandbox.Warnings)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	if w := te.mustOp(te.m.Start(bg, sb.ID)).Sandbox.Warnings; !slices.ContainsFunc(w, func(w string) bool { return strings.Contains(w, "does not answer") }) {
		t.Errorf("warnings of a start: %q", w)
	}
	if w := te.get(sb.ID).Warnings; len(w) != 0 {
		t.Errorf("the state has the warnings %q", w)
	}
	// The settings change only new sandboxes.
	te.setSettings(func(s *config.Settings) { s.AgentModels = nil })
	if got := te.get(sb.ID); got.Model == nil || got.Model.Name != "coder:30b" {
		t.Errorf("model %+v", got.Model)
	}
}

// A deny rule for the server stops the create with an error, and not the
// agent with a connection error.
func TestModelServerDenied(t *testing.T) {
	te := newTestEnv(t)
	srv := newModels(t, "coder:30b")
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{hostView(srv)}}); err != nil {
		t.Fatal(err)
	}
	xerr := te.failOp(te.m.Create(bg, CreateRequest{Agent: "claude", Name: "box", Model: &ModelRequest{Provider: "ollama", BaseURL: srv.URL}}))
	if xerr.Code != CodeForbidden || !strings.Contains(xerr.Message, srv.URL[len("http://127.0.0.1"):]) || !strings.Contains(xerr.Hint, "sandpit policy ls") {
		t.Errorf("error %+v", xerr)
	}
}

// remoteModels makes a fake model server for the names, and an upstream proxy
// that sends each connection to it.
func (te *testEnv) remoteModels(names []string, models ...string) {
	t := te.t
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Error("the check sent a key")
		}
		if len(models) == 0 {
			http.Error(w, "no key", http.StatusUnauthorized)
			return
		}
		data := []map[string]any{}
		for _, m := range models {
			data = append(data, map[string]any{"id": m, "context_length": 200000})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: names, NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "no CONNECT", http.StatusBadRequest)
			return
		}
		up, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer up.Close()
		down, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer down.Close()
		_, _ = io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, down) }()
		_, _ = io.Copy(down, up)
	}))
	t.Cleanup(proxy.Close)
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	te.mi.modelProxy = func(*url.URL) (*url.URL, error) { return u, nil }
	te.mi.modelRoots = x509.NewCertPool()
	te.mi.modelRoots.AddCert(cert)
}

// setResolver replaces the name lookup.
func setResolver(t *testing.T, f func(host string) []string) {
	t.Helper()
	old := lookupModelHost
	t.Cleanup(func() { lookupModelHost = old })
	lookupModelHost = func(_ context.Context, host string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, s := range f(host) {
			out = append(out, netip.MustParseAddr(s))
		}
		if len(out) == 0 {
			return nil, errors.New("no such host")
		}
		return out, nil
	}
}

// withCustom gives the manager a store of custom secrets.
func withCustom(t *testing.T) (*credentials.CustomStore, envOpt) {
	t.Helper()
	store, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	return store, func(_ *testEnv, o *Options) { o.CustomSecrets = store }
}

// A server on the internet gets one network rule for its host and its port.
// The agent sends the placeholder of the secret that is bound to the host.
func TestModelServerRemote(t *testing.T) {
	custom, opt := withCustom(t)
	te := newTestEnv(t, opt)
	setResolver(t, func(string) []string { return []string{"8.8.8.8"} })
	te.remoteModels([]string{"models.example.com", "openrouter.ai"}, "acme/coder-20b")
	req := CreateRequest{Agent: "codex", Name: "first", Start: true,
		Model: &ModelRequest{Provider: "openai-compatible", Name: "acme/coder-20b", BaseURL: "https://models.example.com/v1"}}
	noKey := func(w string) bool {
		return strings.Contains(w, "sandpit secret set-custom NAME --host models.example.com")
	}
	sb := te.create(req)
	if sb.Model == nil || sb.Model.Context != 200000 || len(sb.Model.Addresses) != 0 || !slices.ContainsFunc(sb.Warnings, noKey) {
		t.Errorf("model %+v, warnings %q", sb.Model, sb.Warnings)
	}
	if hosts := templateHosts(te, sb.Name); !slices.Equal(hosts, []string{"models.example.com:443"}) {
		t.Errorf("hosts %q", hosts)
	}
	ip := netip.MustParseAddr("8.8.8.8")
	if got := te.decide(sb.Name, "models.example.com", 443, ip, "GET", "/other"); got != policy.Allow {
		t.Errorf("another path of a public server: %s", got)
	}
	// The name cannot open an address of the local network.
	if got := te.decide(sb.Name, "models.example.com", 443, netip.MustParseAddr("192.168.1.1"), "", ""); got != policy.Deny {
		t.Errorf("a private address of a public server: %s", got)
	}
	env := te.drv.spec(sb.ID).Guest.Env
	if env["SANDPIT_MODEL_KEY"] != modelNoKey {
		t.Errorf("key %q with no secret", env["SANDPIT_MODEL_KEY"])
	}

	// The custom secret of the host.
	if _, err := custom.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "models", Hosts: []string{"models.example.com"}, Env: []string{"MODELS_KEY"}, Prefix: "mk-"}); err != nil {
		t.Fatal(err)
	}
	te.setSecret("models", "mk-REALREALREAL")
	req.Name = "second"
	sb = te.create(req)
	env = te.drv.spec(sb.ID).Guest.Env
	if key := env["SANDPIT_MODEL_KEY"]; !strings.HasPrefix(key, "mk-") || key != env["MODELS_KEY"] || strings.Contains(key, "REAL") {
		t.Errorf("key %q, placeholder %q", key, env["MODELS_KEY"])
	}
	if slices.ContainsFunc(sb.Warnings, noKey) {
		t.Errorf("warnings with a key: %q", sb.Warnings)
	}
}

func TestModelServerOpenRouter(t *testing.T) {
	te := newTestEnv(t)
	setResolver(t, func(string) []string { return []string{"8.8.8.8"} })
	te.remoteModels([]string{"openrouter.ai"}, "acme/coder-20b")
	te.setSecret("anthropic", "sk-ant-REALREALREAL")
	req := CreateRequest{Agent: "claude", Name: "router", Start: true, Model: &ModelRequest{Provider: "openrouter", Name: "acme/coder-20b"}}
	xerr := wantCode(t, second(te.m.Create(bg, req)), CodeInvalid)
	if !strings.Contains(xerr.Message, "OpenRouter needs an API key") || xerr.Hint != "Set the key with: sandpit secret set openrouter" {
		t.Errorf("error %+v", xerr)
	}
	te.setSecret("openrouter", "sk-or-v1-REALREALREAL")
	none := req
	none.NoCredentials = true
	if xerr := wantCode(t, second(te.m.Create(bg, none)), CodeInvalid); !strings.Contains(xerr.Message, "no credentials") {
		t.Errorf("a create with no credentials: %+v", xerr)
	}
	sb := te.create(req)
	env := te.drv.spec(sb.ID).Guest.Env
	if key := env["ANTHROPIC_AUTH_TOKEN"]; key == "" || key != env["OPENROUTER_API_KEY"] || strings.Contains(key, "REAL") {
		t.Errorf("key %q, placeholder %q", key, env["OPENROUTER_API_KEY"])
	}
	if env["ANTHROPIC_BASE_URL"] != "https://openrouter.ai/api" || env["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("URL %q, key of the model service %q", env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_API_KEY"])
	}
	// Each later start keeps the services.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	if env := te.drv.spec(sb.ID).Guest.Env; env["ANTHROPIC_API_KEY"] != "" || env["OPENROUTER_API_KEY"] == "" {
		t.Errorf("second start: %q %q", env["ANTHROPIC_API_KEY"], env["OPENROUTER_API_KEY"])
	}
}

// A server that needs a key for its model list passes the check, because the
// check has no key.
func TestModelServerRemoteNoList(t *testing.T) {
	te := newTestEnv(t)
	setResolver(t, func(string) []string { return nil })
	te.remoteModels([]string{"models.example.com"})
	sb := te.create(CreateRequest{Agent: "codex", Model: &ModelRequest{Provider: "openai-compatible", Name: "a", BaseURL: "https://models.example.com/v1"}})
	if sb.Model == nil || sb.Model.Context != 0 {
		t.Errorf("model %+v", sb.Model)
	}
}

// A server in the local network needs rules for its address. The HTTP rules
// open only the calls of the model. A new address applies at the next start.
func TestModelServerLocalNetwork(t *testing.T) {
	te := newTestEnv(t)
	addrs := []string{"192.168.7.1"}
	setResolver(t, func(string) []string { return addrs })
	te.remoteModels([]string{"gpu.example.com"}, "coder")
	sb := te.create(CreateRequest{Agent: "codex", Start: true, Model: &ModelRequest{Provider: "openai-compatible", Name: "coder", BaseURL: "https://gpu.example.com:8000/v1"}})
	first, next := netip.MustParseAddr("192.168.7.1"), netip.MustParseAddr("192.168.7.2")
	check := func(when string, ip netip.Addr, want policy.Action) {
		t.Helper()
		if got := te.decide(sb.Name, "gpu.example.com", 8000, ip, "POST", "/v1/responses"); got != want {
			t.Errorf("%s: %s: %s, want %s", when, ip, got, want)
		}
	}
	check("create", first, policy.Allow)
	check("create", next, policy.Deny)
	if got := te.decide(sb.Name, "gpu.example.com", 8000, first, "POST", "/admin"); got != policy.Deny {
		t.Errorf("another path: %s", got)
	}
	if got := te.decide(sb.Name, "gpu.example.com", 22, first, "", ""); got != policy.Deny {
		t.Errorf("another port: %s", got)
	}
	addrs = []string{"192.168.7.2"}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	check("second start", next, policy.Allow)
	check("second start", first, policy.Deny)
	// An address of this computer or of a metadata service never gets a
	// rule.
	for _, bad := range []string{"127.0.0.1", "169.254.169.254", "0.0.0.0", "::1", "::ffff:127.0.0.1"} {
		addrs = []string{bad}
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
		te.mustOp(te.m.Start(bg, sb.ID))
		if got := te.get(sb.ID).Model.Addresses; !slices.Equal(got, []netip.Addr{next}) {
			t.Errorf("%s: addresses %v", bad, got)
		}
		_, err := te.m.Create(bg, CreateRequest{Agent: "codex", Name: "bad", Model: &ModelRequest{Provider: "openai-compatible", Name: "coder", BaseURL: "https://gpu.example.com:8000/v1"}})
		if wantCode(t, err, CodeInvalid); err == nil {
			t.Errorf("%s: a create works", bad)
		}
	}
	te.reopen()
	check("restart of the daemon", next, policy.Allow)
}

// A state file that somebody changed does not open another address.
func TestModelStateCheck(t *testing.T) {
	good := ModelConfig{Provider: "ollama", Name: "a", BaseURL: "http://gpu.example.com:1", Addresses: []netip.Addr{netip.MustParseAddr("10.0.0.1")}}
	if err := good.check(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*ModelConfig){
		"provider": func(c *ModelConfig) { c.Provider = "x" },
		"name":     func(c *ModelConfig) { c.Name = "" },
		"URL":      func(c *ModelConfig) { c.BaseURL = "http://169.254.169.254" },
		"window":   func(c *ModelConfig) { c.Context = -1 },
		"loopback": func(c *ModelConfig) { c.Addresses = []netip.Addr{netip.MustParseAddr("127.0.0.1")} },
		"metadata": func(c *ModelConfig) { c.Addresses = []netip.Addr{netip.MustParseAddr("169.254.169.254")} },
		"public":   func(c *ModelConfig) { c.Addresses = []netip.Addr{netip.MustParseAddr("8.8.8.8")} },
		"invalid":  func(c *ModelConfig) { c.Addresses = []netip.Addr{{}} },
	} {
		c := good.clone()
		f(c)
		if c.check() == nil {
			t.Errorf("%s: %+v is valid", name, c)
		}
	}
}

// CheckModel tells what a create gets, and makes no sandbox.
func TestCheckModel(t *testing.T) {
	te := newTestEnv(t)
	srv := newModels(t, "coder:30b", "tiny:latest")
	got, err := te.m.CheckModel(bg, "claude", &ModelRequest{Provider: "ollama", Name: "tiny", BaseURL: srv.URL}, false)
	if err != nil || got.Model == nil || got.Model.Name != "tiny" || got.Model.Context != assumedWindow || len(got.Models) != 2 {
		t.Errorf("check %+v, %v", got, err)
	}
	// Without a model server.
	if got, err := te.m.CheckModel(bg, "claude", nil, false); err != nil || got.Model != nil || got.Models != nil {
		t.Errorf("check with no server %+v, %v", got, err)
	}
	// An error of the create is an error of the check. A list has no
	// error for the model.
	for _, name := range []string{"", "other"} {
		req := &ModelRequest{Provider: "ollama", Name: name, BaseURL: srv.URL}
		_, err := te.m.CheckModel(bg, "claude", req, false)
		wantCode(t, err, CodeInvalid)
		if got, err := te.m.CheckModel(bg, "claude", req, true); err != nil || len(got.Models) != 2 || got.Model.Name != name {
			t.Errorf("list %+v, %v", got, err)
		}
	}
	_, err = te.m.CheckModel(bg, "claude", &ModelRequest{Provider: "ollama", BaseURL: deadURL(t)}, true)
	wantCode(t, err, CodeUnavailable)
	_, err = te.m.CheckModel(bg, "nobody", nil, false)
	wantCode(t, err, CodeInvalid)
	if list := te.m.List(bg, ListFilter{}); len(list) != 0 {
		t.Errorf("the check made %d sandboxes", len(list))
	}
}
