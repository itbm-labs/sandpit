package credentials

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	dockerRealUser  = "octo-REAL-user"
	dockerRealPass  = "ghp_REAL0123456789docker"
	dockerHubUser   = "hub-REAL-user"
	dockerHubPass   = "dckr_pat_REAL9876543210"
	dockerRealToken = "eyREAL.token.value"
	dockerRealRefr  = "REAL-refresh-token-value"
	dockerRealSig   = "X-Amz-Signature=REALSIGNATURE"
	dockerRealState = "_state=REALUPLOADSTATE"
	dockerRealmURL  = "https://auth.ghcr.test/token"
	dockerChallenge = `Bearer realm="` + dockerRealmURL + `",service="ghcr.io",scope="repository:acme/app:pull"`
)

var (
	dockerUserRE    = regexp.MustCompile(`^sandpit-docker-user-[0-9a-f]{32}$`)
	dockerSecretRE  = regexp.MustCompile(`^sandpit-docker-secret-[0-9a-f]{32}$`)
	dockerTokenRE   = regexp.MustCompile(`^sandpit-docker-token-[0-9a-f]{32}$`)
	dockerRefreshRE = regexp.MustCompile(`^sandpit-docker-refresh-[0-9a-f]{32}$`)
)

// dockerReals are the real values of the tests. No guest-facing output may
// hold one.
var dockerReals = []string{dockerRealUser, dockerRealPass, dockerHubUser, dockerHubPass, dockerRealToken, dockerRealRefr, "REALSIGNATURE", "REALUPLOADSTATE"}

// testDockerClock is a clock that a test moves.
type testDockerClock struct{ t time.Time }

func (c *testDockerClock) now() time.Time { return c.t }

// newTestDockerAuth returns a DockerAuth with logins for ghcr.io and Docker
// Hub, and its clock.
func newTestDockerAuth(t *testing.T) (*DockerAuth, *testDockerClock) {
	t.Helper()
	d, err := NewDockerAuth(map[string]DockerLogin{
		"ghcr.io": {Username: dockerRealUser, Password: dockerRealPass},
		DockerHub: {Username: dockerHubUser, Password: dockerHubPass},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &testDockerClock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	d.now = c.now
	return d, c
}

// basicOf returns a Basic header value.
func basicOf(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// dockerReq returns a request to rawURL with the Authorization values.
func dockerReq(t *testing.T, method, rawURL string, auth ...string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(method, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range auth {
		r.Header.Add("Authorization", a)
	}
	return r
}

// dockerResp returns an answer.
func dockerResp(status int, body string, hdr ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(hdr); i += 2 {
		h.Add(hdr[i], hdr[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

// prepareDocker calls Prepare and fails the test on an error.
func prepareDocker(t *testing.T, d *DockerAuth, r *http.Request, host string, tls bool) *DockerExchange {
	t.Helper()
	x, err := d.Prepare(r, host, tls)
	if err != nil {
		t.Fatalf("Prepare(%s %s): %v", r.Method, r.URL, err)
	}
	return x
}

// noDockerReal fails the test when s holds a real value.
func noDockerReal(t *testing.T, what, s string) {
	t.Helper()
	for _, v := range dockerReals {
		if strings.Contains(s, v) {
			t.Fatalf("%s has a real value: %q", what, s)
		}
	}
}

// answerText returns the headers and the body of the answer as text.
func answerText(t *testing.T, resp *http.Response) (string, []byte) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	var b strings.Builder
	_ = resp.Header.Write(&b)
	return b.String(), body
}

// learnRealm makes the registry ghcr.io name the realm of dockerChallenge.
func learnRealm(t *testing.T, d *DockerAuth) {
	t.Helper()
	x := prepareDocker(t, d, dockerReq(t, "GET", "https://ghcr.io/v2/"), "ghcr.io:443", true)
	if x == nil {
		t.Fatal("no exchange for an API host")
	}
	if err := x.Response(dockerResp(401, "", "Www-Authenticate", dockerChallenge)); err != nil {
		t.Fatal(err)
	}
}

// getToken does a token request with the placeholder login and returns the
// token placeholder and the refresh placeholder.
func getToken(t *testing.T, d *DockerAuth, answer string) (string, string) {
	t.Helper()
	ph := d.Placeholders()["ghcr.io"]
	r := dockerReq(t, "GET", dockerRealmURL+"?service=ghcr.io&scope=repository:acme/app:pull", basicOf(ph.Username, ph.Password))
	r.Header.Set("Accept-Encoding", "gzip")
	x := prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	if got := r.Header.Get("Authorization"); got != basicOf(dockerRealUser, dockerRealPass) {
		t.Fatalf("the realm got %q, want the real login", got)
	}
	if r.Header.Get("Accept-Encoding") != "" {
		t.Fatal("the token request keeps Accept-Encoding")
	}
	resp := dockerResp(200, answer, "Content-Type", "application/json", "X-Echo", dockerRealToken, "Set-Cookie", "s="+dockerRealRefr)
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	hdr, body := answerText(t, resp)
	noDockerReal(t, "the token answer headers", hdr)
	noDockerReal(t, "the token answer", string(body))
	if resp.Header.Get("X-Echo") != "" || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("the token answer keeps other headers: %q", hdr)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("the token answer is not JSON: %v", err)
	}
	tok, _ := out["token"].(string)
	refresh, _ := out["refresh_token"].(string)
	return tok, refresh
}

func TestParseDockerConfig(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	cfg := fmt.Sprintf(`{
		"auths": {
			"https://index.docker.io/v1/": {"auth": %q},
			"ghcr.io": {"username": "u1", "password": "p1"},
			"quay.io": {"identitytoken": "only-a-token"},
			"Registry.Example.COM:5000": {"auth": %q}
		},
		"bindings": {"ghcr.io": {"username": "u2", "password": "p2"}},
		"credsStore": "desktop"
	}`, b64("hub:hp"), b64("r:rp:with:colons"))
	got, err := ParseDockerConfig([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]DockerLogin{
		DockerHub:                   {Username: "hub", Password: "hp"},
		"ghcr.io":                   {Username: "u2", Password: "p2"},
		"registry.example.com:5000": {Username: "r", Password: "rp:with:colons"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d logins, want %d", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("login of %s is not right", k)
		}
	}

	bad := []struct {
		name, cfg, secret string
	}{
		{"not json", `{"auths":`, ""},
		{"not object", `[1]`, ""},
		{"bad base64", `{"auths":{"ghcr.io":{"auth":"!!SECRETVALUE!!"}}}`, "SECRETVALUE"},
		{"no colon", fmt.Sprintf(`{"auths":{"ghcr.io":{"auth":%q}}}`, b64("SECRETVALUE")), "SECRETVALUE"},
		{"control", `{"auths":{"ghcr.io":{"username":"u","password":"SECRET\u0007VALUE"}}}`, "SECRET"},
		{"colon user", `{"auths":{"ghcr.io":{"username":"u:SECRETVALUE","password":"p"}}}`, "SECRETVALUE"},
		{"no password", `{"auths":{"ghcr.io":{"username":"SECRETVALUE"}}}`, "SECRETVALUE"},
		{"bad key", `{"auths":{"ftp://SECRETVALUE":{"username":"u","password":"p"}}}`, "SECRETVALUE"},
		{"bad binding", `{"bindings":{"a b":{"username":"u","password":"p"}}}`, ""},
	}
	for _, c := range bad {
		_, err := ParseDockerConfig([]byte(c.cfg))
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		if c.secret != "" && strings.Contains(err.Error(), c.secret) {
			t.Errorf("%s: the error %q has the value", c.name, err)
		}
	}

	if _, err := ParseDockerConfig(bytes.Repeat([]byte(" "), MaxDockerConfig+1)); err == nil {
		t.Error("no error for a configuration that is too large")
	}
	var many strings.Builder
	many.WriteString(`{"auths":{`)
	for i := range MaxDockerLogins + 1 {
		if i > 0 {
			many.WriteString(",")
		}
		fmt.Fprintf(&many, `"r%d.example":{"username":"u","password":"p"}`, i)
	}
	many.WriteString(`}}`)
	if _, err := ParseDockerConfig([]byte(many.String())); err == nil {
		t.Error("no error for too many logins")
	}
}

func TestDockerRegistryName(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"ghcr.io", "ghcr.io", true},
		{"GHCR.IO", "ghcr.io", true},
		{"https://ghcr.io/v2/", "ghcr.io", true},
		{"http://registry.example.com:5000", "registry.example.com:5000", true},
		{"https://index.docker.io/v1/", DockerHub, true},
		{"registry-1.docker.io", DockerHub, true},
		{"registry.hub.docker.com", DockerHub, true},
		{"docker.io", DockerHub, true},
		{" localhost:5000 ", "localhost:5000", true},
		{"10.0.0.1:5000", "10.0.0.1:5000", true},
		{"", "", false},
		{"ftp://ghcr.io", "", false},
		{"ghcr.io:0", "", false},
		{"ghcr.io:05000", "", false},
		{"ghcr.io:99999", "", false},
		{"ghcr.io:", "", false},
		{"a_b.example", "", false},
		{"-a.example", "", false},
		{"a..example", "", false},
		{"[::1]:5000", "", false},
		{"user@ghcr.io", "", false},
	}
	for _, c := range cases {
		got, ok := DockerRegistryName(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("DockerRegistryName(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestDockerLoginRedacted(t *testing.T) {
	l := DockerLogin{Username: dockerRealUser, Password: dockerRealPass}
	var b strings.Builder
	fmt.Fprintf(&b, "%v %+v %#v %s %q %x", l, l, l, l, l, l)
	fmt.Fprint(&b, l, []DockerLogin{l}, map[string]DockerLogin{"r": l})
	slog.New(slog.NewTextHandler(&b, nil)).Info("x", "login", l)
	slog.New(slog.NewJSONHandler(&b, nil)).Info("x", "login", l)
	noDockerReal(t, "the text form of a login", b.String())
	if !strings.Contains(b.String(), Redacted) {
		t.Errorf("the text form %q has no %q", b.String(), Redacted)
	}
}

func TestNewDockerAuth(t *testing.T) {
	logins := map[string]DockerLogin{"ghcr.io": {Username: "u", Password: "p"}, "quay.io": {Username: "u", Password: "p"}}
	d, err := NewDockerAuth(logins, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Registries(); len(got) != 2 || got[0] != "ghcr.io" || got[1] != "quay.io" {
		t.Fatalf("Registries() = %v", got)
	}
	phs := d.Placeholders()
	for reg, ph := range phs {
		if !dockerUserRE.MatchString(ph.Username) || !dockerSecretRE.MatchString(ph.Password) {
			t.Errorf("the placeholder of %s has a wrong form: %+v", reg, ph)
		}
	}
	if phs["ghcr.io"] == phs["quay.io"] {
		t.Error("two registries have the same placeholder")
	}

	// A restart keeps the placeholders of the earlier state.
	d2, err := NewDockerAuth(logins, phs)
	if err != nil {
		t.Fatal(err)
	}
	if got := d2.Placeholders(); got["ghcr.io"] != phs["ghcr.io"] || got["quay.io"] != phs["quay.io"] {
		t.Error("NewDockerAuth did not keep the placeholders")
	}
	// A placeholder that is not valid, or that is used twice, is replaced.
	keep := map[string]DockerPlaceholder{"ghcr.io": {Username: "x", Password: "y"}, "quay.io": phs["ghcr.io"]}
	d3, err := NewDockerAuth(logins, map[string]DockerPlaceholder{"ghcr.io": phs["ghcr.io"], "quay.io": phs["ghcr.io"]})
	if err != nil {
		t.Fatal(err)
	}
	if got := d3.Placeholders(); got["ghcr.io"] != phs["ghcr.io"] || got["quay.io"] == phs["ghcr.io"] {
		t.Error("a placeholder is used for two registries")
	}
	d4, err := NewDockerAuth(logins, keep)
	if err != nil {
		t.Fatal(err)
	}
	if got := d4.Placeholders()["ghcr.io"]; !dockerUserRE.MatchString(got.Username) {
		t.Error("a placeholder that is not valid was kept")
	}

	for _, bad := range []map[string]DockerLogin{
		{"GHCR.io": {Username: "u", Password: "p"}},
		{"https://ghcr.io": {Username: "u", Password: "p"}},
		{"ghcr.io": {Username: "u", Password: ""}},
		{"ghcr.io": {Username: "u:x", Password: "p"}},
	} {
		if _, err := NewDockerAuth(bad, nil); err == nil {
			t.Errorf("NewDockerAuth(%v) gave no error", bad)
		}
	}
}

func TestDockerGuestConfig(t *testing.T) {
	d, _ := newTestDockerAuth(t)
	cfg := d.GuestConfig()
	noDockerReal(t, "the guest configuration", string(cfg))
	var f struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(cfg, &f); err != nil {
		t.Fatal(err)
	}
	phs := d.Placeholders()
	for _, key := range []string{"ghcr.io", DockerHub, "https://index.docker.io/v1/"} {
		reg, _ := DockerRegistryName(key)
		raw, err := base64.StdEncoding.DecodeString(f.Auths[key].Auth)
		if err != nil {
			t.Fatalf("auth of %s: %v", key, err)
		}
		if want := phs[reg].Username + ":" + phs[reg].Password; string(raw) != want {
			t.Errorf("auth of %s = %q, want the placeholder login", key, raw)
		}
	}
	// The guest configuration reads back as the placeholder logins.
	got, err := ParseDockerConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got["ghcr.io"].Username != phs["ghcr.io"].Username || got[DockerHub].Password != phs[DockerHub].Password {
		t.Error("the guest configuration does not read back")
	}
}

func TestDockerAuthTokenFlow(t *testing.T) {
	d, clock := newTestDockerAuth(t)
	ph := d.Placeholders()["ghcr.io"]

	if d.Intercepts("auth.ghcr.test", 443) {
		t.Fatal("an unknown realm is intercepted")
	}
	if !d.Intercepts("GHCR.IO.", 443) || !d.Intercepts("registry-1.docker.io", 443) {
		t.Fatal("an API host is not intercepted")
	}
	if d.Intercepts("ghcr.io", 80) || d.Intercepts("example.com", 443) {
		t.Fatal("another host or port is intercepted")
	}

	// A Basic placeholder before the challenge does not reach the realm.
	early := dockerReq(t, "GET", dockerRealmURL+"?service=ghcr.io", basicOf(ph.Username, ph.Password))
	if x := prepareDocker(t, d, early, "auth.ghcr.test:443", true); x != nil || early.Header.Get("Authorization") != "" {
		t.Fatalf("the placeholder went to a host that is not a realm: %q", early.Header.Get("Authorization"))
	}

	// A challenge over plain HTTP, or with a realm that is not HTTPS, is
	// not learnt.
	x := prepareDocker(t, d, dockerReq(t, "GET", "http://ghcr.io/v2/"), "ghcr.io:80", false)
	_ = x.Response(dockerResp(401, "", "Www-Authenticate", `Bearer realm="https://plain.ghcr.test/token"`))
	x = prepareDocker(t, d, dockerReq(t, "GET", "https://ghcr.io/v2/"), "ghcr.io:443", true)
	_ = x.Response(dockerResp(401, "", "Www-Authenticate", `Bearer realm="http://plain.ghcr.test/token"`))
	if d.Intercepts("plain.ghcr.test", 443) {
		t.Fatal("a realm of an unsafe challenge was learnt")
	}

	learnRealm(t, d)
	if !d.Intercepts("auth.ghcr.test", 443) {
		t.Fatal("the realm is not intercepted")
	}

	// The realm gets the real login only for the same path and service.
	for _, c := range []struct {
		url, host string
		tls       bool
	}{
		{"https://auth.ghcr.test/not-token?service=ghcr.io", "auth.ghcr.test:443", true},
		{dockerRealmURL + "?service=other", "auth.ghcr.test:443", true},
		{"http://auth.ghcr.test/token?service=ghcr.io", "auth.ghcr.test:80", false},
		{"https://auth.ghcr.test:8443/token?service=ghcr.io", "auth.ghcr.test:8443", true},
		{"https://cdn.ghcr.test/token?service=ghcr.io", "cdn.ghcr.test:443", true},
	} {
		r := dockerReq(t, "GET", c.url, basicOf(ph.Username, ph.Password))
		prepareDocker(t, d, r, c.host, c.tls)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("%s got the Authorization %q", c.url, got)
		}
	}
	// The placeholder of Docker Hub does not work at the realm of ghcr.io.
	hub := d.Placeholders()[DockerHub]
	r := dockerReq(t, "GET", dockerRealmURL+"?service=ghcr.io", basicOf(hub.Username, hub.Password))
	prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Errorf("the realm of ghcr.io got the login of Docker Hub: %q", got)
	}
	// A wrong placeholder password fails closed.
	r = dockerReq(t, "GET", "https://ghcr.io/v2/", basicOf(ph.Username, "sandpit-docker-secret-00000000000000000000000000000000"))
	prepareDocker(t, d, r, "ghcr.io:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Errorf("a wrong placeholder password gave %q", got)
	}

	issued := clock.t.Add(-10 * time.Second).Format(time.RFC3339)
	tok, refresh := getToken(t, d, fmt.Sprintf(`{"token":%q,"access_token":%q,"refresh_token":%q,"expires_in":300,"issued_at":%q,"extra":%q}`,
		dockerRealToken, dockerRealToken, dockerRealRefr, issued, dockerRealPass))
	if !dockerTokenRE.MatchString(tok) || !dockerRefreshRE.MatchString(refresh) {
		t.Fatalf("token placeholders have a wrong form: %q %q", tok, refresh)
	}

	// The token placeholder works on the API of its registry.
	r = dockerReq(t, "GET", "https://ghcr.io/v2/acme/app/manifests/latest", "Bearer "+tok)
	x = prepareDocker(t, d, r, "ghcr.io:443", true)
	if got := r.Header.Get("Authorization"); got != "Bearer "+dockerRealToken {
		t.Fatalf("the API got %q, want the real token", got)
	}
	resp := dockerResp(200, "{}", "X-Echo", "Bearer "+dockerRealToken, "Docker-Content-Digest", "sha256:abc")
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Echo") != "" || resp.Header.Get("Docker-Content-Digest") == "" {
		t.Errorf("Response did not remove only the header with the real token: %v", resp.Header)
	}

	// The token placeholder does not work elsewhere.
	for _, c := range []struct {
		url, host string
		tls       bool
		auth      string
	}{
		{"https://ghcr.io/not-api", "ghcr.io:443", true, "Bearer " + tok},
		{"https://ghcr.io/v2x", "ghcr.io:443", true, "Bearer " + tok},
		{"https://registry-1.docker.io/v2/", "registry-1.docker.io:443", true, "Bearer " + tok},
		{"https://evil.example/v2/", "evil.example:443", true, "Bearer " + tok},
		{"http://ghcr.io/v2/", "ghcr.io:80", false, "Bearer " + tok},
		{"https://ghcr.io:8443/v2/", "ghcr.io:8443", true, "Bearer " + tok},
		{"https://ghcr.io/v2/", "ghcr.io:443", true, "Bearer " + refresh},
		{"https://ghcr.io/v2/", "ghcr.io:443", true, "Bearer sandpit-docker-token-00000000000000000000000000000000"},
		{"https://evil.example/", "evil.example:443", true, "Bearer sandpit-docker-token-whatever"},
		{"https://evil.example/", "evil.example:443", true, basicOf(ph.Username, ph.Password)},
		{"https://ghcr.io/v2/", "ghcr.io:443", true, "Bearer guest-own-token"},
		{"https://auth.ghcr.test/token", "auth.ghcr.test:443", true, "Basic Z3Vlc3Q6b3du"},
	} {
		r := dockerReq(t, "GET", c.url, c.auth)
		prepareDocker(t, d, r, c.host, c.tls)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("%s with %.30q got the Authorization %q", c.url, c.auth, got)
		}
	}
	// A request to another host keeps its own Authorization.
	r = dockerReq(t, "GET", "https://api.example.com/", "Bearer own-token")
	if x := prepareDocker(t, d, r, "api.example.com:443", true); x != nil || r.Header.Get("Authorization") != "Bearer own-token" {
		t.Fatal("a request to another host lost its Authorization")
	}

	// The token does not work after it expires (issued 10 seconds ago,
	// for 300 seconds).
	clock.t = clock.t.Add(289 * time.Second)
	r = dockerReq(t, "GET", "https://ghcr.io/v2/", "Bearer "+tok)
	prepareDocker(t, d, r, "ghcr.io:443", true)
	if r.Header.Get("Authorization") == "" {
		t.Fatal("the token stopped before it expired")
	}
	clock.t = clock.t.Add(2 * time.Second)
	r = dockerReq(t, "GET", "https://ghcr.io/v2/", "Bearer "+tok)
	prepareDocker(t, d, r, "ghcr.io:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Fatalf("an expired token gave %q", got)
	}

	// The refresh grant gets the real refresh token at the same realm only.
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "service": {"ghcr.io"}, "scope": {"repository:acme/app:pull"}}
	r = formReq(t, dockerRealmURL, form)
	x = prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	if got := readForm(t, r); got.Get("refresh_token") != dockerRealRefr {
		t.Fatal("the refresh grant did not get the real refresh token")
	}
	resp = dockerResp(200, fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"expires_in":60}`, dockerRealToken, dockerRealRefr), "Content-Type", "application/json")
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	_, body := answerText(t, resp)
	noDockerReal(t, "the refresh answer", string(body))
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if out["refresh_token"] != refresh {
		t.Errorf("the same refresh token has a new placeholder: %v", out["refresh_token"])
	}
	tok2, _ := out["access_token"].(string)
	r = dockerReq(t, "GET", "https://ghcr.io/v2/", "Bearer "+tok2)
	prepareDocker(t, d, r, "ghcr.io:443", true)
	if r.Header.Get("Authorization") != "Bearer "+dockerRealToken {
		t.Fatal("the token of the refresh grant does not work")
	}

	// The refresh placeholder does not work at another path of the realm
	// host.
	r = formReq(t, "https://auth.ghcr.test/other", form)
	prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	if got := readForm(t, r); got.Has("refresh_token") {
		t.Fatal("a placeholder stayed in a form to another path")
	}

	// End withdraws everything.
	d.End()
	if d.Intercepts("ghcr.io", 443) {
		t.Error("an ended state intercepts")
	}
	r = dockerReq(t, "GET", "https://ghcr.io/v2/", "Bearer "+tok2)
	if x := prepareDocker(t, d, r, "ghcr.io:443", true); x != nil || r.Header.Get("Authorization") == "Bearer "+dockerRealToken {
		t.Fatal("a token works after End")
	}
}

// formReq returns a POST of the form.
func formReq(t *testing.T, rawURL string, form url.Values) *http.Request {
	t.Helper()
	r, err := http.NewRequest("POST", rawURL, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	return r
}

// readForm reads the form body of r.
func readForm(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	if r.ContentLength != int64(len(b)) {
		t.Errorf("ContentLength = %d, body has %d bytes", r.ContentLength, len(b))
	}
	v, err := url.ParseQuery(string(b))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestDockerAuthRealmOnAPIHost checks a registry whose token service is
// below /v2/ on its API host, as quay.io and gcr.io have: the real login
// goes there only as a known token request, so the guest never gets the
// real token.
func TestDockerAuthRealmOnAPIHost(t *testing.T) {
	d, err := NewDockerAuth(map[string]DockerLogin{"quay.io": {Username: dockerRealUser, Password: dockerRealPass}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ph := d.Placeholders()["quay.io"]
	const realm = "https://quay.io/v2/auth"
	tokenURL := realm + "?service=quay.io&scope=repository:acme/app:pull"

	// Before the challenge, the token service is not known: the login
	// does not go there.
	r := dockerReq(t, "GET", tokenURL, basicOf(ph.Username, ph.Password))
	prepareDocker(t, d, r, "quay.io:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Fatalf("an unknown token service got %q", got)
	}

	x := prepareDocker(t, d, dockerReq(t, "GET", "https://quay.io/v2/"), "quay.io:443", true)
	if err := x.Response(dockerResp(401, "", "Www-Authenticate", `Bearer realm="`+realm+`",service="quay.io"`)); err != nil {
		t.Fatal(err)
	}

	// The token request gets the real login, and its answer gets token
	// placeholders.
	r = dockerReq(t, "GET", tokenURL, basicOf(ph.Username, ph.Password))
	x = prepareDocker(t, d, r, "quay.io:443", true)
	if got := r.Header.Get("Authorization"); got != basicOf(dockerRealUser, dockerRealPass) {
		t.Fatalf("the token service got %q, want the real login", got)
	}
	resp := dockerResp(200, fmt.Sprintf(`{"token":%q}`, dockerRealToken), "Content-Type", "application/json")
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	_, body := answerText(t, resp)
	noDockerReal(t, "the token answer", string(body))

	// The same path with another service, and another API path after a
	// Bearer challenge, get no login.
	for _, u := range []string{realm + "?service=other", "https://quay.io/v2/acme/app/manifests/1"} {
		r = dockerReq(t, "GET", u, basicOf(ph.Username, ph.Password))
		prepareDocker(t, d, r, "quay.io:443", true)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("%s got %q", u, got)
		}
	}
}

// TestDockerAuthBasicChallenge checks a registry that asks for a Basic
// login on its API: the API gets the real login only after the challenge.
func TestDockerAuthBasicChallenge(t *testing.T) {
	d, err := NewDockerAuth(map[string]DockerLogin{"registry.example.com": {Username: dockerRealUser, Password: dockerRealPass}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ph := d.Placeholders()["registry.example.com"]
	const manifest = "https://registry.example.com/v2/acme/app/manifests/1"
	r := dockerReq(t, "GET", manifest, basicOf(ph.Username, ph.Password))
	prepareDocker(t, d, r, "registry.example.com:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Fatalf("the API got %q before a Basic challenge", got)
	}

	// A challenge of a request that is not to the API, or over port 8443,
	// does not count.
	for _, c := range []struct{ url, host string }{
		{"https://registry.example.com/login", "registry.example.com:443"},
		{"https://registry.example.com:8443/v2/", "registry.example.com:8443"},
	} {
		x, err := d.Prepare(dockerReq(t, "GET", c.url), c.host, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := x.Response(dockerResp(401, "", "Www-Authenticate", `Basic realm="Registry"`)); err != nil {
			t.Fatal(err)
		}
	}
	r = dockerReq(t, "GET", manifest, basicOf(ph.Username, ph.Password))
	prepareDocker(t, d, r, "registry.example.com:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Fatalf("the API got %q after a challenge outside the API", got)
	}

	x := prepareDocker(t, d, dockerReq(t, "GET", "https://registry.example.com/v2/"), "registry.example.com:443", true)
	if err := x.Response(dockerResp(401, "", "Www-Authenticate", `Basic realm="Registry"`)); err != nil {
		t.Fatal(err)
	}
	r = dockerReq(t, "GET", manifest, basicOf(ph.Username, ph.Password))
	x = prepareDocker(t, d, r, "registry.example.com:443", true)
	if got := r.Header.Get("Authorization"); got != basicOf(dockerRealUser, dockerRealPass) {
		t.Fatalf("the API got %q after the Basic challenge, want the real login", got)
	}
	resp := dockerResp(200, "{}", "X-Echo", basicOf(dockerRealUser, dockerRealPass))
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Echo") != "" {
		t.Error("the answer keeps a header with the real login")
	}
}

// TestDockerAuthRealmHostOtherPath checks that the other paths of a realm
// host keep their own Authorization header, for example the header of
// another credential binding, and get no login.
func TestDockerAuthRealmHostOtherPath(t *testing.T) {
	d, _ := newTestDockerAuth(t)
	learnRealm(t, d)
	ph := d.Placeholders()["ghcr.io"]
	r := dockerReq(t, "GET", "https://auth.ghcr.test/api/v4/user", "Bearer other-binding")
	if x := prepareDocker(t, d, r, "auth.ghcr.test:443", true); x != nil || r.Header.Get("Authorization") != "Bearer other-binding" {
		t.Fatalf("another path of the realm host lost its Authorization: %q", r.Header.Get("Authorization"))
	}
	r = dockerReq(t, "GET", "https://auth.ghcr.test/api/v4/user", basicOf(ph.Username, ph.Password))
	prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	if got := r.Header.Get("Authorization"); got != "" {
		t.Fatalf("another path of the realm host got %q", got)
	}
}

func TestDockerAuthPasswordGrant(t *testing.T) {
	d, _ := newTestDockerAuth(t)
	learnRealm(t, d)
	ph := d.Placeholders()["ghcr.io"]
	form := url.Values{"grant_type": {"password"}, "username": {ph.Username}, "password": {ph.Password}, "service": {"ghcr.io"}, "client_id": {"docker"}}
	r := formReq(t, dockerRealmURL, form)
	x := prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	got := readForm(t, r)
	if got.Get("username") != dockerRealUser || got.Get("password") != dockerRealPass || got.Get("client_id") != "docker" {
		t.Fatal("the password grant did not get the real login")
	}
	if err := x.Response(dockerResp(200, fmt.Sprintf(`{"access_token":%q,"refresh_token":%q}`, dockerRealToken, dockerRealRefr))); err != nil {
		t.Fatal(err)
	}

	// The same form to the realm with the wrong service keeps no
	// placeholder.
	form.Set("service", "other")
	r = formReq(t, dockerRealmURL, form)
	prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	got = readForm(t, r)
	if got.Has("username") || got.Has("password") || got.Get("client_id") != "docker" {
		t.Fatalf("a form with the wrong service is not right: %v", got)
	}

	// An encoded or a large form is refused.
	r = formReq(t, dockerRealmURL, form)
	r.Header.Set("Content-Encoding", "gzip")
	var re *RequestError
	if _, err := d.Prepare(r, "auth.ghcr.test:443", true); !errors.As(err, &re) || re.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("an encoded form gave %v", err)
	}
	big := url.Values{"x": {strings.Repeat("a", maxDockerForm)}}
	if _, err := d.Prepare(formReq(t, dockerRealmURL, big), "auth.ghcr.test:443", true); !errors.As(err, &re) || re.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a large form gave %v", err)
	}
}

func TestDockerAuthTokenAnswers(t *testing.T) {
	d, _ := newTestDockerAuth(t)
	learnRealm(t, d)
	ph := d.Placeholders()["ghcr.io"]
	exchange := func() *DockerExchange {
		r := dockerReq(t, "GET", dockerRealmURL+"?service=ghcr.io", basicOf(ph.Username, ph.Password))
		return prepareDocker(t, d, r, "auth.ghcr.test:443", true)
	}

	// An error answer gets a fixed body.
	resp := dockerResp(401, `{"details":"bad login for `+dockerRealUser+`"}`, "Content-Type", "application/json", "Www-Authenticate", `Basic realm="`+dockerRealUser+`"`)
	if err := exchange().Response(resp); err != nil {
		t.Fatal(err)
	}
	hdr, body := answerText(t, resp)
	noDockerReal(t, "the error answer", hdr+string(body))
	if string(body) != dockerTokenFailed || resp.StatusCode != 401 {
		t.Errorf("the error answer is %d %q", resp.StatusCode, body)
	}

	var re *RequestError
	for name, resp := range map[string]*http.Response{
		"encoded":   dockerResp(200, "\x1f\x8b", "Content-Encoding", "gzip"),
		"not json":  dockerResp(200, "token="+dockerRealToken),
		"no token":  dockerResp(200, `{"other":"x"}`),
		"bad token": dockerResp(200, `{"token":"a\u0000b"}`),
		"too big":   dockerResp(200, `{"token":"`+strings.Repeat("a", maxDockerTokenAnswer)+`"}`),
	} {
		err := exchange().Response(resp)
		if !errors.As(err, &re) || re.StatusCode != http.StatusBadGateway {
			t.Errorf("%s: Response gave %v", name, err)
			continue
		}
		noDockerReal(t, name+" error", err.Error())
	}

	// A token answer with no expiry gives the default life, and a long
	// expiry is cut.
	resp = dockerResp(200, `{"token":"t1","expires_in":999999999}`)
	if err := exchange().Response(resp); err != nil {
		t.Fatal(err)
	}
	_, body = answerText(t, resp)
	var out struct {
		Token     string `json:"token"`
		ExpiresIn int64  `json:"expires_in"`
	}
	_ = json.Unmarshal(body, &out)
	if out.ExpiresIn != int64(maxDockerExpiry/time.Second) {
		t.Errorf("expires_in = %d, want %d", out.ExpiresIn, int64(maxDockerExpiry/time.Second))
	}
}

func TestDockerAuthLocations(t *testing.T) {
	d, clock := newTestDockerAuth(t)
	learnRealm(t, d)
	tok, _ := getToken(t, d, fmt.Sprintf(`{"token":%q,"expires_in":3600}`, dockerRealToken))

	// A blob redirect to a signed URL gets an opaque location.
	r := dockerReq(t, "GET", "https://ghcr.io/v2/acme/app/blobs/sha256:abc", "Bearer "+tok)
	x := prepareDocker(t, d, r, "ghcr.io:443", true)
	resp := dockerResp(307, "", "Location", "https://cdn.ghcr.test/blobs/abc?"+dockerRealSig+"&X-Amz-Expires=300")
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	loc := resp.Header.Get("Location")
	noDockerReal(t, "the location", loc)
	u, err := url.Parse(loc)
	if err != nil || u.Scheme != "https" || u.Host != "cdn.ghcr.test" || u.Path != "/blobs/abc" || len(u.Query()) != 1 || u.Query().Get(DockerLocationParam) == "" {
		t.Fatalf("the opaque location is %q", loc)
	}
	if !d.Intercepts("cdn.ghcr.test", 443) {
		t.Fatal("the host of the location is not intercepted")
	}
	// The guest follows it with no Authorization.
	r = dockerReq(t, "GET", loc)
	if x := prepareDocker(t, d, r, "cdn.ghcr.test:443", true); x != nil {
		t.Error("a request to a blob store has an exchange")
	}
	if r.URL.RawQuery != dockerRealSig+"&X-Amz-Expires=300" {
		t.Fatalf("the restored query is %q", r.URL.RawQuery)
	}
	// It does not work at another path, another host, over plain HTTP,
	// twice in one query, or after it ends.
	id := u.Query().Get(DockerLocationParam)
	var re *RequestError
	for _, c := range []struct {
		url, host string
		tls       bool
	}{
		{"https://cdn.ghcr.test/blobs/other?" + DockerLocationParam + "=" + id, "cdn.ghcr.test:443", true},
		{"https://evil.example/blobs/abc?" + DockerLocationParam + "=" + id, "evil.example:443", true},
		{"http://cdn.ghcr.test/blobs/abc?" + DockerLocationParam + "=" + id, "cdn.ghcr.test:80", false},
		{"https://cdn.ghcr.test/blobs/abc?" + DockerLocationParam + "=" + id + "&" + DockerLocationParam + "=" + id, "cdn.ghcr.test:443", true},
		{"https://cdn.ghcr.test/blobs/abc?" + DockerLocationParam + "=00000000000000000000000000000000", "cdn.ghcr.test:443", true},
		{"https://cdn.ghcr.test/blobs/abc?" + DockerLocationParam + "=", "cdn.ghcr.test:443", true},
	} {
		_, err := d.Prepare(dockerReq(t, "GET", c.url), c.host, c.tls)
		if !errors.As(err, &re) || re.StatusCode != http.StatusForbidden {
			t.Errorf("%s gave %v", c.url, err)
		}
	}

	// An upload location of the registry is relative; the client adds the
	// digest to it.
	r = dockerReq(t, "POST", "https://ghcr.io/v2/acme/app/blobs/uploads/", "Bearer "+tok)
	x = prepareDocker(t, d, r, "ghcr.io:443", true)
	resp = dockerResp(202, "", "Location", "/v2/acme/app/blobs/uploads/u-1?"+dockerRealState, "Docker-Upload-Uuid", "u-1")
	if err := x.Response(resp); err != nil {
		t.Fatal(err)
	}
	loc = resp.Header.Get("Location")
	noDockerReal(t, "the upload location", loc)
	if !strings.HasPrefix(loc, "https://ghcr.io/v2/acme/app/blobs/uploads/u-1?"+DockerLocationParam+"=") {
		t.Fatalf("the upload location is %q", loc)
	}
	r = dockerReq(t, "PUT", loc+"&digest=sha256%3Aabc", "Bearer "+tok)
	prepareDocker(t, d, r, "ghcr.io:443", true)
	if r.URL.RawQuery != dockerRealState+"&digest=sha256%3Aabc" || r.Header.Get("Authorization") != "Bearer "+dockerRealToken {
		t.Fatalf("the upload request is %q with %q", r.URL.RawQuery, r.Header.Get("Authorization"))
	}

	// A location with no query stays as it is.
	x = prepareDocker(t, d, dockerReq(t, "GET", "https://ghcr.io/v2/acme/app/manifests/x"), "ghcr.io:443", true)
	resp = dockerResp(301, "", "Location", "https://pkg.ghcr.test/plain")
	if err := x.Response(resp); err != nil || resp.Header.Get("Location") != "https://pkg.ghcr.test/plain" {
		t.Fatalf("a plain location changed to %q (%v)", resp.Header.Get("Location"), err)
	}
	// A credential-bearing location that is not HTTPS is refused.
	x = prepareDocker(t, d, dockerReq(t, "GET", "https://ghcr.io/v2/acme/app/blobs/sha256:abc"), "ghcr.io:443", true)
	err = x.Response(dockerResp(307, "", "Location", "http://cdn.ghcr.test/b?"+dockerRealSig))
	if !errors.As(err, &re) || re.StatusCode != http.StatusBadGateway {
		t.Fatalf("a plain HTTP signed location gave %v", err)
	}
	noDockerReal(t, "the location error", err.Error())

	// The location ends after its time.
	clock.t = clock.t.Add(dockerLocationTTL + time.Second)
	if d.Intercepts("cdn.ghcr.test", 443) {
		t.Error("the host of an old location is intercepted")
	}
	if _, err := d.Prepare(dockerReq(t, "GET", loc), "ghcr.io:443", true); !errors.As(err, &re) {
		t.Errorf("an old location gave %v", err)
	}
}

func TestDockerAuthRegistry(t *testing.T) {
	d1, _ := newTestDockerAuth(t)
	d2, _ := newTestDockerAuth(t)
	const id = "sb-docker-test"
	t.Cleanup(func() { EndDockerAuth(id) })
	if DockerAuthFor(id) != nil {
		t.Fatal("a state exists before SetDockerAuth")
	}
	SetDockerAuth(id, d1)
	if DockerAuthFor(id) != d1 {
		t.Fatal("DockerAuthFor did not return the state")
	}
	SetDockerAuth(id, d2)
	if DockerAuthFor(id) != d2 || !d1.ended {
		t.Fatal("SetDockerAuth did not end the old state")
	}
	EndDockerAuth(id)
	if DockerAuthFor(id) != nil || !d2.ended {
		t.Fatal("EndDockerAuth did not end and remove the state")
	}
	EndDockerAuth(id)

	var nd *DockerAuth
	if nd.Intercepts("ghcr.io", 443) {
		t.Error("a nil state intercepts")
	}
	if x, err := nd.Prepare(dockerReq(t, "GET", "https://ghcr.io/v2/"), "ghcr.io:443", true); x != nil || err != nil {
		t.Error("a nil state prepared a request")
	}
	var nx *DockerExchange
	if err := nx.Response(dockerResp(200, "")); err != nil {
		t.Error(err)
	}
}

func TestParseAuthParams(t *testing.T) {
	got := parseAuthParams(` realm="https://a.example/t\"x", service=reg.example ,scope="repository:a/b:pull,push",realm=second`)
	if got["realm"] != `https://a.example/t"x` || got["service"] != "reg.example" || got["scope"] != "repository:a/b:pull,push" {
		t.Errorf("parseAuthParams = %v", got)
	}
	for _, c := range []struct {
		in   string
		ok   bool
		want dockerRealm
	}{
		{`Bearer realm="https://Auth.Example/token",service="s"`, true, dockerRealm{host: "auth.example", path: "/token", service: "s"}},
		{`bearer realm=https://auth.example:443`, true, dockerRealm{host: "auth.example", path: "/"}},
		{`Basic realm="https://auth.example/token"`, false, dockerRealm{}},
		{`Bearer realm="https://auth.example:8443/token"`, false, dockerRealm{}},
		{`Bearer realm="https://u:p@auth.example/token"`, false, dockerRealm{}},
		{`Bearer realm="https://10.0.0.1/token"`, true, dockerRealm{host: "10.0.0.1", path: "/token"}},
		{`Bearer realm="https://[::1]/token"`, false, dockerRealm{}},
		{`Bearer service="s"`, false, dockerRealm{}},
		{`Bearer realm="https://auth.example/token`, false, dockerRealm{}},
	} {
		got, ok := parseDockerChallenge(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("parseDockerChallenge(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// FuzzDockerConfig checks that ParseDockerConfig never panics, that each
// login that it returns is valid and has a registry name as its key, and
// that no error text has a value of the input.
func FuzzDockerConfig(f *testing.F) {
	f.Add([]byte(`{"auths":{"ghcr.io":{"auth":"dTpw"}}}`))
	f.Add([]byte(`{"auths":{"https://index.docker.io/v1/":{"username":"u","password":"p"}},"bindings":{"docker.io":{"auth":"eDp5"}}}`))
	f.Add([]byte(`{"auths":{"quay.io":{"identitytoken":"t"}}}`))
	f.Add([]byte(`{"auths":{"#bad#":{"auth":"#"}}}`))
	f.Add([]byte(`{"bindings":{"localhost:5000":{"username":"#u","password":"#p\u0000"}}}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		logins, err := ParseDockerConfig(data)
		if err != nil {
			msg := err.Error()
			if strings.Contains(msg, "#") {
				t.Fatalf("the error %q has a value of the input", msg)
			}
			return
		}
		if len(logins) > MaxDockerLogins {
			t.Fatalf("%d logins", len(logins))
		}
		for reg, l := range logins {
			if got, ok := DockerRegistryName(reg); !ok || got != reg {
				t.Fatalf("the key %q is not a registry name", reg)
			}
			if !l.valid() {
				t.Fatalf("the login of %q is not valid", reg)
			}
		}
		if _, err := NewDockerAuth(logins, nil); err != nil {
			t.Fatalf("NewDockerAuth: %v", err)
		}
	})
}

// FuzzDockerChallenge checks that parseDockerChallenge never panics and
// that each realm that it returns is a safe token service.
func FuzzDockerChallenge(f *testing.F) {
	f.Add(dockerChallenge)
	f.Add(`Bearer realm=https://a.example,service=x`)
	f.Add(`Bearer realm="https://a.example:443/t\\\"",scope="a,b"`)
	f.Add(`Bearer realm="http://a.example/t"`)
	f.Add(`Basic realm="x"`)
	f.Add(`Bearer ,,,=,"`)
	f.Fuzz(func(t *testing.T, v string) {
		rl, ok := parseDockerChallenge(v)
		if !ok {
			if rl != (dockerRealm{}) {
				t.Fatal("a refused challenge gave a realm")
			}
			return
		}
		if !dockerHostName(rl.host) || !strings.HasPrefix(rl.path, "/") {
			t.Fatalf("the realm %+v is not valid", rl)
		}
		if len(parseAuthParams(v)) > 16 {
			t.Fatal("too many parameters")
		}
	})
}
