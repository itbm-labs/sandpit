//go:build !windows

package cli

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The extra headers of httpGate.
const (
	gateID     = "laptop.access"
	gateSecret = "hunter2-gate"
)

// startHTTP starts a server on 127.0.0.1 in front of the fake daemon. With
// gate, a request needs the headers X-Gate-Id and X-Gate-Secret, else it
// gets a redirect to a login page. It returns the http:// URL.
func (f *remoteFake) startHTTP(t *testing.T, gate bool) string {
	t.Helper()
	h := f.handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gate && (r.Header.Get("X-Gate-Id") != gateID || r.Header.Get("X-Gate-Secret") != gateSecret) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// noSecret checks that the output of the CLI and the hosts file have no
// credential.
func (rh *remoteHarness) noSecret(values ...string) {
	rh.t.Helper()
	file, err := os.ReadFile(rh.paths.HostsFile())
	if err != nil && !os.IsNotExist(err) {
		rh.t.Fatal(err)
	}
	for _, v := range values {
		if strings.Contains(rh.out()+rh.errs()+string(file), v) {
			rh.t.Errorf("the output or the hosts file has the credential %q", v)
		}
	}
}

// TestHTTPHost checks an http:// host with a server in front of the daemon
// that needs extra headers: host add asks for the token and the headers,
// keeps them in the keychain, and --host NAME then uses them.
func TestHTTPHost(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.fake.requireToken = true
	_, value := rh.fake.addToken("phone", api.TokenScopeRun, nil)
	u := rh.fake.startHTTP(t, true)

	// Without the headers, the server asks for a login.
	rh.stdin = strings.NewReader(value + "\n")
	if code := rh.run("host", "add", "home", u); code != 125 ||
		!strings.Contains(rh.errs(), "host home is not saved: the server in front of the Sandpit daemon at "+u+" asks for a login (HTTP 302)") ||
		!strings.Contains(rh.errs(), "sandpit host add NAME URL --header HEADER") {
		t.Errorf("no headers: exit %d\n%s", code, rh.errs())
	}
	rh.noSecret(value)

	rh.stdin = strings.NewReader(value + "\n" + gateID + "\r\n" + gateSecret + "\n")
	rh.mustRun(0, "host", "add", "home", u, "--header", "x-gate-id", "--header", "X-Gate-Secret")
	rh.noSecret(value, gateID, gateSecret)
	if !strings.Contains(rh.out(), "Saved host home: "+u+" (access run over http") || !strings.Contains(rh.out(), "the values of the headers X-Gate-Id, X-Gate-Secret") {
		t.Errorf("host add:\n%s", rh.out())
	}
	if strings.Contains(rh.errs(), "admin scope") {
		t.Errorf("a warning about a run token:\n%s", rh.errs())
	}
	h, err := rh.store().Get("home")
	if err != nil || h.URL != u || h.Scope != "run" || h.TokenName != "phone" || !slices.Equal(h.HeaderNames, []string{"X-Gate-Id", "X-Gate-Secret"}) {
		t.Fatalf("saved host %+v, %v", h, err)
	}
	c, err := rh.store().Credentials(h)
	if err != nil || c.Token != value || !maps.Equal(c.Headers, map[string]string{"X-Gate-Id": gateID, "X-Gate-Secret": gateSecret}) {
		t.Errorf("credentials %+v, %v", c, err)
	}

	// The name and the URL of the saved host work.
	for _, host := range []string{"home", u + "/"} {
		rh.mustRun(0, "--host", host, "system", "info")
		if !strings.Contains(rh.out(), "run over http (token phone)") {
			t.Errorf("--host %s:\n%s", host, rh.out())
		}
	}
	rh.mustRun(0, "--host", "home", "doctor")
	if !strings.Contains(rh.out(), "HTTP to the HTTP listener of the daemon") {
		t.Errorf("doctor:\n%s", rh.out())
	}
	rh.mustRun(0, "host", "ls")
	if !strings.Contains(rh.out(), "token+headers") {
		t.Errorf("host ls:\n%s", rh.out())
	}
	rh.mustRun(0, "--format", "json", "host", "ls")
	var views []hostView
	if err := json.Unmarshal([]byte(rh.out()), &views); err != nil || len(views) != 1 || views[0].Auth != "token" || len(views[0].Headers) != 2 {
		t.Errorf("host ls JSON: %v\n%s", err, rh.out())
	}
	rh.noSecret(value, gateID, gateSecret)

	// SANDPIT_TOKEN replaces the token, and the saved headers stay.
	_, other := rh.fake.addToken("other", api.TokenScopeRead, nil)
	rh.env[client.EnvToken] = other
	rh.mustRun(0, "--host", "home", "system", "info")
	if !strings.Contains(rh.out(), "read over http (token other)") {
		t.Errorf("SANDPIT_TOKEN:\n%s", rh.out())
	}
	// SANDPIT_HEADERS replaces all the saved headers.
	rh.env[client.EnvHeaders] = "X-Gate-Id: " + gateID
	if code := rh.run("--host", "home", "system", "info"); code != 125 || !strings.Contains(rh.errs(), "asks for a login") {
		t.Errorf("one header: exit %d\n%s", code, rh.errs())
	}
	// With the two variables, the CLI needs no keychain.
	rh.env[client.EnvHeaders] = "X-Gate-Id: " + gateID + "\nX-Gate-Secret: " + gateSecret
	rh.mustRun(0, "host", "rm", "home")
	if list, _ := rh.secrets.List(); len(list) != 0 {
		t.Errorf("host rm left %v in the keychain", list)
	}
	rh.mustRun(0, "--host", u, "system", "info")
}

// TestHTTPHostTokenVariable checks that SANDPIT_TOKEN replaces all the
// credentials of a saved host with no extra headers: the CLI then works
// also when the keychain does not give them.
func TestHTTPHostTokenVariable(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.fake.requireToken = true
	_, value := rh.fake.addToken("phone", api.TokenScopeRun, nil)
	u := rh.fake.startHTTP(t, false)
	rh.stdin = strings.NewReader(value + "\n")
	rh.mustRun(0, "host", "add", "home", u)
	list, err := rh.secrets.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("keychain: %v, %v", list, err)
	}
	if err := rh.secrets.Delete(list[0].Scope, list[0].Name); err != nil {
		t.Fatal(err)
	}
	if code := rh.run("--host", "home", "system", "info"); code != 125 {
		t.Errorf("no credentials: exit %d\n%s", code, rh.errs())
	}
	rh.env[client.EnvToken] = value
	for _, host := range []string{"home", u} {
		rh.mustRun(0, "--host", host, "system", "info")
		if !strings.Contains(rh.out(), "run over http (token phone)") {
			t.Errorf("--host %s:\n%s", host, rh.out())
		}
	}
}

// TestHTTPHostHints checks that the hints name the headers when the headers
// are the problem, and not the value of --host.
func TestHTTPHostHints(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	_, value := newTokenValue()
	u := rh.fake.startHTTP(t, true)

	// host add does not read SANDPIT_HEADERS, so its hint names only --header.
	rh.stdin = strings.NewReader(value + "\n")
	if code := rh.run("host", "add", "home", u); code != 125 || !strings.Contains(rh.errs(), "--header HEADER") || strings.Contains(rh.errs(), client.EnvHeaders) {
		t.Errorf("no headers: exit %d\n%s", code, rh.errs())
	}
	rh.stdin = strings.NewReader(value + "\n" + gateSecret + "\x01\n")
	if code := rh.run("host", "add", "home", u, "--header", "X-A"); code != 125 || !strings.Contains(rh.errs(), "Give the value of the header again") || strings.Contains(rh.errs(), "sandpit host ls") {
		t.Errorf("bad value: exit %d\n%s", code, rh.errs())
	}

	rh.env[client.EnvToken] = value
	for _, text := range []string{"X-A " + gateSecret, "Authorization: " + gateSecret} {
		rh.env[client.EnvHeaders] = text
		for _, args := range [][]string{{"--host", u, "system", "info"}, {"--host", u, "mcp", "serve"}} {
			if code := rh.run(args...); code != 125 || !strings.Contains(rh.errs(), "SANDPIT_HEADERS: ") || !strings.Contains(rh.errs(), `one "Name: value" on each line`) || strings.Contains(rh.errs(), "sandpit host ls") {
				t.Errorf("%q %v: exit %d\n%s", text, args, code, rh.errs())
			}
			rh.noSecret(gateSecret)
		}
	}

	// The MCP server tells about the login of the server in front of the
	// daemon, as the other commands do.
	delete(rh.env, client.EnvHeaders)
	if code := rh.run("--host", u, "mcp", "serve"); code != 125 || !strings.Contains(rh.errs(), "asks for a login") || !strings.Contains(rh.errs(), "Give the headers that the server needs") {
		t.Errorf("mcp serve: exit %d\n%s", code, rh.errs())
	}
}

// TestHTTPHostTerminal checks host add in a terminal: it asks for the token
// and each header with no echo.
func TestHTTPHostTerminal(t *testing.T) {
	mh := newMappedHarness(t)
	const u = "https://sandpit.example.com"
	mh.mapHost(u, mh.srv)
	mh.srv.Lock()
	mh.srv.Info.Client = &api.ClientAccess{Transport: api.ClientAccessTransportHTTP}
	mh.srv.Unlock()
	_, value := newTokenValue()
	mh.terminal = &seqTerm{fakeTerm: &fakeTerm{isTerm: true}, answers: []string{value, " " + gateID + " ", gateSecret}}
	if code := mh.run("host", "add", "home", u+":443/", "--header", "X-Gate-Id", "--header", "X-Gate-Secret"); code != 0 {
		t.Fatalf("exit %d\n%s", code, mh.errs())
	}
	for _, want := range []string{"Token for host home (no echo): ", "Value of the header X-Gate-Id (no echo): ", "Value of the header X-Gate-Secret (no echo): ",
		"Warning: the token has the admin scope, and the server in front of the daemon at " + u + " can read and use it."} {
		if !strings.Contains(mh.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, mh.errs())
		}
	}
	for _, v := range []string{value, gateID, gateSecret} {
		if strings.Contains(mh.out()+mh.errs(), v) {
			t.Errorf("the output has the credential %q", v)
		}
	}
	reqs := mh.srv.RequestsTo("GET", "/v1/system/info")
	if len(reqs) == 0 {
		t.Fatal("no check of the connection")
	}
	hdr := reqs[len(reqs)-1].Header
	if hdr.Get("Authorization") != "Bearer "+value || hdr.Get("X-Gate-Id") != gateID || hdr.Get("X-Gate-Secret") != gateSecret {
		t.Error("the check did not use the token and the headers")
	}

	// Doctor tells how the CLI connects.
	mh.terminal = nil
	mh.env[client.EnvHost] = "home"
	if code := mh.run("doctor"); code != 0 {
		t.Fatalf("doctor: exit %d\n%s", code, mh.errs())
	}
	for _, want := range []string{"HTTPS to the server in front of the HTTP listener of the daemon", "the admin scope", "can read and use this token"} {
		if !strings.Contains(mh.out(), want) {
			t.Errorf("doctor has no %q:\n%s", want, mh.out())
		}
	}
}

// TestHTTPHostUsage checks the command lines and the input that host add
// refuses. No error has a value.
func TestHTTPHostUsage(t *testing.T) {
	_, value := newTokenValue()
	many := []string{"host", "add", "x", "https://server"}
	for i := range hostcreds.MaxHeaders + 1 {
		many = append(many, "--header", "X-"+string(rune('A'+i)))
	}
	two := []string{"host", "add", "x", "https://server", "--header", "X-A", "--header", "X-B"}
	for name, tc := range map[string]struct {
		stdin string
		args  []string
		want  string
	}{
		"value on the command line":  {"", []string{"host", "add", "x", "https://server", "--header", "X-A: " + gateSecret}, "--header takes only the name of a header"},
		"value with an equals sign":  {"", []string{"host", "add", "x", "https://server", "--header", "X-A=" + gateSecret}, "--header takes only the name of a header"},
		"authorization":              {"", []string{"host", "add", "x", "https://server", "--header", "authorization"}, "must use another header"},
		"reserved":                   {"", []string{"host", "add", "x", "https://server", "--header", "origin"}, "cannot set the header Origin"},
		"twice":                      {"", []string{"host", "add", "x", "https://server", "--header", "X-A", "--header", "x-a"}, "the name X-A two times"},
		"too many":                   {"", many, "the limit is 16"},
		"ssh":                        {"", []string{"host", "add", "x", "ssh://server", "--header", "X-A"}, "--header is only for"},
		"bundle":                     {"", []string{"host", "add", "x", "--bundle", "f", "--header", "X-A"}, "--header is only for"},
		"scope":                      {"", []string{"host", "add", "x", "https://server", "--scope", "run"}, "--scope is only for the token that add makes over ssh"},
		"http to another computer":   {"", []string{"host", "add", "x", "http://server:7780"}, "only for this computer"},
		"path":                       {"", []string{"host", "add", "x", "https://server/x"}, "must not have a path"},
		"no token":                   {" \n", []string{"host", "add", "x", "https://server"}, "no token on stdin"},
		"no header value":            {value + "\n" + gateSecret + "\n", two, "stdin has 2 lines; the token and the headers need 3"},
		"empty header value":         {value + "\n\n" + gateSecret, two, "the value of the header X-A is empty"},
		"too many lines":             {value + "\n" + gateSecret + "\nb\nc", two, "stdin has 4 lines"},
		"control character in value": {value + "\n" + gateSecret + "\x1b[2J\nb", two, "X-A has a character that is not allowed"},
		"not a token":                {gateSecret, []string{"host", "add", "x", "https://server"}, "the token on stdin is not valid"},
		"too long":                   {strings.Repeat("a", maxTokenInput+maxHeaderInput+1), two, "longer than"},
	} {
		t.Run(name, func(t *testing.T) {
			rh := newRemoteHarness(t, "cli")
			rh.stdin = strings.NewReader(tc.stdin)
			if code := rh.run(tc.args...); code != 125 || !strings.Contains(rh.errs(), tc.want) {
				t.Errorf("exit %d, want %q\n%s", code, tc.want, rh.errs())
			}
			rh.noSecret(gateSecret, value)
			if hosts, _, err := rh.store().List(); err != nil || len(hosts) != 0 {
				t.Errorf("hosts after a failed add: %v %v", hosts, err)
			}
		})
	}
	// --no-input does not ask in a terminal.
	rh := newRemoteHarness(t, "cli")
	rh.term.isTerm = true
	if code := rh.run("--no-input", "host", "add", "x", "https://server", "--header", "X-A"); code != 125 || !strings.Contains(rh.errs(), "on the first line of stdin") {
		t.Errorf("--no-input: exit %d\n%s", code, rh.errs())
	}
}

// TestHTTPHostUnreachable checks the hints when nothing listens on the port,
// and when the server in front of the daemon does not reach the daemon.
func TestHTTPHostUnreachable(t *testing.T) {
	h := newHarness(t)
	h.env[client.EnvToken] = "x"
	status := http.StatusBadGateway
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
	}))
	h.env[client.EnvHost] = ts.URL
	if code := h.run("ls"); code != 125 || !strings.Contains(h.errs(), "the server in front of it answered HTTP 502") || !strings.Contains(h.errs(), "it does not reach the daemon") {
		t.Errorf("bad gateway: exit %d\n%s", code, h.errs())
	}
	status = http.StatusGatewayTimeout
	if code := h.run("ls"); code != 125 || !strings.Contains(h.errs(), "did not wait for the answer of the daemon (HTTP 504)") || !strings.Contains(h.errs(), "can still do the work") {
		t.Errorf("gateway timeout: exit %d\n%s", code, h.errs())
	}
	ts.Close()
	if code := h.run("ls"); code != 125 || !strings.Contains(h.errs(), "connection refused") || !strings.Contains(h.errs(), "in its setting remote.http.listen") {
		t.Errorf("closed port: exit %d\n%s", code, h.errs())
	}
	for _, host := range []string{"http://server:7780", "https://me:hunter2@server"} {
		h.env[client.EnvHost] = host
		if code := h.run("ls"); code != 125 || !strings.Contains(h.errs(), "https://host[:port]") || strings.Contains(h.errs(), "hunter2") {
			t.Errorf("%s: exit %d\n%s", host, code, h.errs())
		}
	}
}

// TestDoctorHTTPListener checks the line of doctor for the HTTP listener.
func TestDoctorHTTPListener(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	line := func() check { return h.doctorJSON(t, 0)["http-listener"] }
	if c := line(); c.ID != "" {
		t.Errorf("an older daemon: %+v", c)
	}
	h.srv.SetRemoteAccess(api.RemoteAccess{Http: &api.RemoteHTTPAccess{}})
	if c := line(); c.ID != "" {
		t.Errorf("no listener in the settings: %+v", c)
	}
	h.srv.Lock()
	h.srv.EditSettings = func(l *api.SettingsList) {
		for i := range l.Settings {
			if l.Settings[i].Key == "remote.http.listen" {
				l.Settings[i].Value = "127.0.0.1:7780"
			}
		}
	}
	h.srv.Unlock()
	if c := line(); c.Status != checkWarn || !strings.Contains(c.Message, "does not run, and remote.http.listen is 127.0.0.1:7780") || !strings.Contains(c.Hint, "Another program can have the port") {
		t.Errorf("the listener did not start: %+v", c)
	}
	// After a change of the setting, the line of the settings tells it.
	h.srv.Lock()
	h.srv.Info.SettingsRestartKeys = &[]string{"remote.http"}
	h.srv.Unlock()
	if c := line(); c.ID != "" {
		t.Errorf("a new setting: %+v", c)
	}
	h.srv.SetRemoteAccess(api.RemoteAccess{Http: &api.RemoteHTTPAccess{Enabled: true, Listen: ptr("127.0.0.1:7780")}})
	if c := line(); c.Status != checkOK || c.Message != "on at 127.0.0.1:7780" {
		t.Errorf("on: %+v", c)
	}
}
