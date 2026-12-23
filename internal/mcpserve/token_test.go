package mcpserve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// tokenClient returns a client of the fake with the token value.
func tokenClient(t *testing.T, fake *clienttest.Server, value string) *client.Client {
	t.Helper()
	c, err := client.New(fake.Host(), client.WithToken(value), client.WithPollInterval(time.Millisecond, 5*time.Millisecond))
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return c
}

// acquire calls Acquire and closes the access at the end of the test.
func acquire(t *testing.T, c *client.Client, opts AccessOptions) *Access {
	t.Helper()
	acc, err := Acquire(context.Background(), c, opts)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	t.Cleanup(func() { _ = acc.Close(context.Background()) })
	return acc
}

// TestAcquireGivenToken uses a token that the user gives as it is: no
// createToken call, the scope of the token, and no revoke at Close.
func TestAcquireGivenToken(t *testing.T) {
	cases := []struct {
		scope    api.TokenScope
		readOnly bool
		want     string
	}{
		{api.TokenScope(ScopeRun), false, ScopeRun},
		{api.TokenScope(ScopeRun), true, ScopeRead},
		{api.TokenScope(ScopeRead), false, ScopeRead},
		{api.TokenScope(ScopeAdmin), false, ScopeAdmin},
		{api.TokenScope(ScopeAdmin), true, ScopeRead},
	}
	for _, tc := range cases {
		t.Run(string(tc.scope), func(t *testing.T) {
			fake := clienttest.New(t)
			fake.SetRequireToken(true)
			tok, value, err := fake.AddToken("given", tc.scope)
			if err != nil {
				t.Fatal(err)
			}
			c := tokenClient(t, fake, value)
			acc, err := Acquire(context.Background(), c, AccessOptions{ReadOnly: tc.readOnly, Roots: []string{"/work"}})
			if err != nil {
				t.Fatalf("Acquire: %v", err)
			}
			if acc.Client != c {
				t.Error("Acquire made a new client for a given token")
			}
			if acc.Scope != tc.want || acc.Ephemeral || acc.TokenID != tok.Id || acc.TokenName != "given" {
				t.Errorf("Acquire = scope %q, ephemeral %v, token %q %q; want %q, false, %q given",
					acc.Scope, acc.Ephemeral, acc.TokenID, acc.TokenName, tc.want, tok.Id)
			}
			if err := acc.Close(context.Background()); err != nil {
				t.Errorf("Close: %v", err)
			}
			if n := len(fake.RequestsTo(http.MethodPost, "/v1/tokens")); n != 0 {
				t.Errorf("Acquire sent %d createToken requests, want 0", n)
			}
			if n := len(fake.RequestsTo(http.MethodDelete, "/v1/tokens/"+tok.Id)); n != 0 {
				t.Errorf("Close revoked the given token (%d requests)", n)
			}
			// The token still works.
			if _, err := c.SystemInfo(context.Background()); err != nil {
				t.Errorf("the given token stopped: %v", err)
			}
		})
	}
}

// tokenCreateBody decodes the body of a createToken request.
func tokenCreateBody(t *testing.T, r clienttest.Request) api.TokenCreate {
	t.Helper()
	var body api.TokenCreate
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("decode the createToken body: %v", err)
	}
	return body
}

// TestAcquireEphemeral makes a temporary run token with the roots when
// the client has no token, and revokes it at Close.
func TestAcquireEphemeral(t *testing.T) {
	fake := clienttest.New(t)
	root := t.TempDir()
	admin := newClient(t, fake)
	acc, err := Acquire(context.Background(), admin, AccessOptions{Roots: []string{root}})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if !acc.Ephemeral || acc.Scope != ScopeRun || acc.Client == admin {
		t.Fatalf("Acquire = ephemeral %v, scope %q, same client %v; want true, run, false", acc.Ephemeral, acc.Scope, acc.Client == admin)
	}
	if !strings.HasPrefix(acc.TokenName, tokenNamePrefix) || len(acc.TokenName) != len(tokenNamePrefix)+8 {
		t.Errorf("token name %q, want %s and 8 hex characters", acc.TokenName, tokenNamePrefix)
	}
	posts := fake.RequestsTo(http.MethodPost, "/v1/tokens")
	if len(posts) != 1 {
		t.Fatalf("%d createToken requests, want 1", len(posts))
	}
	body := tokenCreateBody(t, posts[0])
	if body.Scope != api.TokenScope(ScopeRun) || deref(body.Ephemeral) != true ||
		deref(body.ExpiresIn) != int64(ephemeralLifetime/time.Second) ||
		!slices.Equal(deref(body.Roots), []string{root}) || deref(body.Description) != tokenDescription ||
		body.Name != acc.TokenName {
		t.Errorf("createToken body = %+v", body)
	}

	// The new client uses the token.
	info, err := acc.Client.SystemInfo(context.Background())
	if err != nil {
		t.Fatalf("SystemInfo with the token: %v", err)
	}
	if info.Client == nil || deref(info.Client.TokenId) != acc.TokenID || info.Client.Scope != api.TokenScope(ScopeRun) {
		t.Errorf("the new client is %+v, want the token %s with the run scope", info.Client, acc.TokenID)
	}
	// The token can use a workspace in its root only.
	toks, err := admin.ListTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 || toks[0].Id != acc.TokenID || !deref(toks[0].Ephemeral) || toks[0].ExpiresAt == nil {
		t.Errorf("the daemon has the tokens %+v", toks)
	}

	if err := acc.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if n := len(fake.RequestsTo(http.MethodDelete, "/v1/tokens/"+acc.TokenID)); n != 1 {
		t.Errorf("Close sent %d revoke requests, want 1", n)
	}
	if _, err := acc.Client.SystemInfo(context.Background()); !client.IsUnauthenticated(err) {
		t.Errorf("SystemInfo after Close = %v, want unauthenticated", err)
	}
	if toks, _ := admin.ListTokens(context.Background()); len(toks) != 0 {
		t.Errorf("the daemon has the tokens %+v after Close", toks)
	}
	// A second Close does nothing.
	if err := acc.Close(context.Background()); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if n := len(fake.RequestsTo(http.MethodDelete, "/v1/tokens/"+acc.TokenID)); n != 1 {
		t.Errorf("a second Close sent more revoke requests (%d)", n)
	}
}

// TestAcquireEphemeralReadOnly makes a temporary read token with no roots.
func TestAcquireEphemeralReadOnly(t *testing.T) {
	fake := clienttest.New(t)
	acc := acquire(t, newClient(t, fake), AccessOptions{ReadOnly: true, Roots: []string{"/work"}})
	if !acc.Ephemeral || acc.Scope != ScopeRead {
		t.Fatalf("Acquire = ephemeral %v, scope %q; want true, read", acc.Ephemeral, acc.Scope)
	}
	posts := fake.RequestsTo(http.MethodPost, "/v1/tokens")
	if len(posts) != 1 {
		t.Fatalf("%d createToken requests, want 1", len(posts))
	}
	if body := tokenCreateBody(t, posts[0]); body.Scope != api.TokenScope(ScopeRead) || body.Roots != nil {
		t.Errorf("createToken body = %+v, want the read scope with no roots", body)
	}
	info, err := acc.Client.SystemInfo(context.Background())
	if err != nil || info.Client == nil || info.Client.Scope != api.TokenScope(ScopeRead) {
		t.Fatalf("SystemInfo = %+v, %v; want the read scope", info, err)
	}
}

// TestAcquireRenews makes a new token at half of the lifetime and revokes
// the old tokens. The client keeps working.
func TestAcquireRenews(t *testing.T) {
	fake := clienttest.New(t)
	admin := newClient(t, fake)
	acc := acquire(t, admin, AccessOptions{lifetime: 2 * time.Second})
	first := acc.TokenID
	deadline := time.Now().Add(20 * time.Second)
	for len(fake.RequestsTo(http.MethodPost, "/v1/tokens")) < 4 {
		if time.Now().After(deadline) {
			t.Fatal("the server made no new tokens")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(fake.RequestsTo(http.MethodDelete, "/v1/tokens/"+first)) != 1 {
		t.Error("the renewal did not revoke the first token")
	}
	info, err := acc.Client.SystemInfo(context.Background())
	if err != nil {
		t.Fatalf("SystemInfo after the renewal: %v", err)
	}
	if info.Client == nil || deref(info.Client.TokenId) == first {
		t.Errorf("the client uses the token %+v, want a new token", info.Client)
	}
	if err := acc.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if toks, _ := admin.ListTokens(context.Background()); len(toks) != 0 {
		t.Errorf("the daemon has %d tokens after Close", len(toks))
	}
}

// TestAcquireErrors checks the errors of Acquire. They never have a token
// value or a control character.
func TestAcquireErrors(t *testing.T) {
	t.Run("unauthenticated", func(t *testing.T) {
		fake := clienttest.New(t)
		fake.SetRequireToken(true)
		_, err := Acquire(context.Background(), newClient(t, fake), AccessOptions{})
		if !client.IsUnauthenticated(err) {
			t.Errorf("Acquire = %v, want unauthenticated", err)
		}
	})
	t.Run("relative root", func(t *testing.T) {
		fake := clienttest.New(t)
		_, err := Acquire(context.Background(), newClient(t, fake), AccessOptions{Roots: []string{"work\x1b[31m"}})
		if err == nil || !strings.Contains(err.Error(), "absolute") || strings.ContainsRune(err.Error(), 0x1b) {
			t.Errorf("Acquire = %v, want a clean error about an absolute path", err)
		}
		if n := len(fake.RequestsTo(http.MethodPost, "/v1/tokens")); n != 0 {
			t.Errorf("Acquire sent %d createToken requests", n)
		}
	})
	t.Run("no client", func(t *testing.T) {
		if _, err := Acquire(context.Background(), nil, AccessOptions{}); err == nil {
			t.Error("Acquire(nil) did not fail")
		}
	})
	t.Run("daemon refuses", func(t *testing.T) {
		fake := clienttest.New(t)
		// The daemon refuses a negative expiry time. The error tells the
		// scope.
		acc := &Access{}
		acc.admin = newClient(t, fake)
		acc.create = api.TokenCreate{Scope: api.TokenScope(ScopeRun), ExpiresIn: ptr(int64(-1))}
		_, err := acc.newToken(context.Background())
		if err == nil || !strings.Contains(err.Error(), "temporary run token") {
			t.Errorf("newToken = %v, want an error about the temporary run token", err)
		}
	})
}

// TestScopeFilterWithToken serves the tools of the scope of a given token.
func TestScopeFilterWithToken(t *testing.T) {
	for _, tc := range []struct {
		scope api.TokenScope
		want  []string
	}{
		{api.TokenScope(ScopeRead), readTools},
		{api.TokenScope(ScopeRun), allTools},
	} {
		t.Run(string(tc.scope), func(t *testing.T) {
			fake := clienttest.New(t)
			fake.SetRequireToken(true)
			_, value, err := fake.AddToken("given", tc.scope)
			if err != nil {
				t.Fatal(err)
			}
			acc := acquire(t, tokenClient(t, fake, value), AccessOptions{})
			srv, err := New(Options{Client: acc.Client, Scope: acc.Scope})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			if got := srv.Tools(); !slices.Equal(got, tc.want) {
				t.Errorf("tools = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadTokenFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secret := "sandpit_abcdefghijklmnop_SECRETSECRET"
	got, err := ReadTokenFile(write("ok", "  "+secret+"\r\n"))
	if err != nil || got != secret {
		t.Errorf("ReadTokenFile = %q, %v; want the token", got, err)
	}
	bad := map[string]string{
		"empty":     "\n \n",
		"two lines": secret + "\n" + secret + "\n",
		"space":     "Bearer " + secret,
		"control":   secret + "\x1b[31m",
		"long":      strings.Repeat("a", maxTokenValue+1),
		"large":     strings.Repeat("a", maxTokenFile+1),
		"not ascii": secret + "é",
	}
	for name, content := range bad {
		_, err := ReadTokenFile(write(strings.ReplaceAll(name, " ", "-"), content))
		if err == nil {
			t.Errorf("%s: ReadTokenFile did not fail", name)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "aaaa") || strings.ContainsRune(err.Error(), 0x1b) {
			t.Errorf("%s: the error has the content of the file: %v", name, err)
		}
	}
	if _, err := ReadTokenFile(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadTokenFile(missing) = %v, want not exist", err)
	}
}

func TestNewBearerToken(t *testing.T) {
	a, err := NewBearerToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBearerToken()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || !strings.HasPrefix(a, "mcpserve_") || len(a) != len("mcpserve_")+43 {
		t.Errorf("NewBearerToken = %q, %q", a, b)
	}
	if v, ok := bearerValue("Bearer " + a); !ok || v != a {
		t.Errorf("the HTTP transport does not accept the token %q", a)
	}
}

// roundTripFunc is an http.RoundTripper of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestBearerTransport adds the token only to requests to the daemon, and
// does not change the request of the caller.
func TestBearerTransport(t *testing.T) {
	var got []string
	bt := &bearerTransport{host: "sandpitd", base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: r}, nil
	})}
	do := func(u string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bt.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		if req.Header.Get("Authorization") != "" {
			t.Error("RoundTrip changed the request of the caller")
		}
	}
	do("http://sandpitd/v1/info")
	bt.set("one")
	do("http://sandpitd/v1/info")
	do("http://example.com/v1/info")
	bt.set("two")
	do("http://sandpitd/v1/info")
	want := []string{"", "Bearer one", "", "Bearer two"}
	if !slices.Equal(got, want) {
		t.Errorf("Authorization headers = %q, want %q", got, want)
	}
}

// FuzzParseTokenFile checks that parseTokenFile accepts only one token of
// visible ASCII characters, and that its errors never have the content.
func FuzzParseTokenFile(f *testing.F) {
	for _, s := range []string{"", "tok", " tok \n", "a b", "tok\x00", "tok\né", strings.Repeat("x", 1100)} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		tok, err := parseTokenFile(b)
		if err != nil {
			if tok != "" {
				t.Fatalf("parseTokenFile returned %q and an error", tok)
			}
			// The error text does not change with the content.
			switch err.Error() {
			case "the token file is empty",
				"the token in the token file is longer than 1024 characters",
				"the token file must have one token on one line, with only visible ASCII characters":
			default:
				t.Fatalf("unexpected error: %v", err)
			}
			return
		}
		if tok == "" || len(tok) > maxTokenValue || tok != strings.TrimSpace(string(b)) {
			t.Fatalf("parseTokenFile = %q for %q", tok, b)
		}
		for i := 0; i < len(tok); i++ {
			if tok[i] <= ' ' || tok[i] >= 0x7f {
				t.Fatalf("parseTokenFile accepted the byte %#x", tok[i])
			}
		}
		if v, ok := bearerValue("Bearer " + tok); !ok || v != tok {
			t.Fatalf("the HTTP transport refuses the token %q of a token file", tok)
		}
	})
}

// TestEphemeralTokenOnEachRequest runs a command with the client of a
// temporary token on a daemon that refuses requests with no token: the
// API calls and the attach connection of the command need the token.
func TestEphemeralTokenOnEachRequest(t *testing.T) {
	fake := clienttest.New(t)
	fake.Lock()
	fake.ExecFunc = testExec
	fake.Unlock()
	fake.AddSandbox(api.Sandbox{Name: "sb", Agent: "shell", Mode: api.Mountless})
	acc := acquire(t, newClient(t, fake), AccessOptions{})
	fake.SetRequireToken(true)
	srv, err := New(Options{Client: acc.Client, Scope: acc.Scope, Tools: []string{"sandbox_exec"}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	out, err := srv.sandboxExec(context.Background(), execIn{Name: "sb", Argv: []string{"echo", "hello"}})
	if err != nil {
		t.Fatalf("sandbox_exec with the temporary token: %v", err)
	}
	if out.ExitCode == nil || *out.ExitCode != 0 {
		t.Fatalf("sandbox_exec = %+v, want exit code 0", out)
	}
	fake.Lock()
	reqs := slices.Clone(fake.Requests)
	fake.Unlock()
	n := 0
	for _, r := range reqs {
		if !strings.HasPrefix(r.Path, "/v1/sandboxes") {
			continue
		}
		n++
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sandpit_") {
			t.Errorf("%s %s has no token", r.Method, r.Path)
		}
	}
	if n == 0 {
		t.Error("the fake got no sandbox requests")
	}
}

// TestRenewAfterRefusal makes a new token at once when the daemon refuses
// the temporary token, for example after a restart of the daemon, and
// sends the request again, also a request with a body. It makes at most
// one new token in minRefusedRenewal.
func TestRenewAfterRefusal(t *testing.T) {
	fake := clienttest.New(t)
	fake.Lock()
	fake.ExecFunc = testExec
	fake.Unlock()
	fake.AddSandbox(api.Sandbox{Name: "sb", Agent: "shell", Mode: api.Mountless})
	admin := newClient(t, fake)
	acc := acquire(t, admin, AccessOptions{})
	first := acc.TokenID
	ctx := context.Background()
	// The daemon forgets the token, as after a restart.
	if err := admin.DeleteToken(ctx, first); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{Client: acc.Client, Scope: acc.Scope, Tools: []string{"sandbox_exec"}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	out, err := srv.sandboxExec(ctx, execIn{Name: "sb", Argv: []string{"echo", "hello"}})
	if err != nil {
		t.Fatalf("sandbox_exec after the refusal: %v", err)
	}
	if out.ExitCode == nil || *out.ExitCode != 0 {
		t.Fatalf("sandbox_exec = %+v, want exit code 0", out)
	}
	if n := len(fake.RequestsTo(http.MethodPost, "/v1/tokens")); n != 2 {
		t.Errorf("%d createToken requests, want 2", n)
	}
	info, err := acc.Client.SystemInfo(ctx)
	if err != nil {
		t.Fatalf("SystemInfo with the new token: %v", err)
	}
	second := deref(info.Client.TokenId)
	if second == "" || second == first {
		t.Fatalf("the client uses the token %q, want a new token", second)
	}
	// A second refusal soon after makes no new token: the caller gets the
	// error.
	if err := admin.DeleteToken(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := acc.Client.SystemInfo(ctx); !client.IsUnauthenticated(err) {
		t.Errorf("SystemInfo after a second refusal = %v, want unauthenticated", err)
	}
	if n := len(fake.RequestsTo(http.MethodPost, "/v1/tokens")); n != 2 {
		t.Errorf("%d createToken requests after a second refusal, want 2", n)
	}
	// After Close, a refusal makes no token.
	if err := acc.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	acc.lastRefused = time.Time{}
	if _, err := acc.Client.SystemInfo(ctx); !client.IsUnauthenticated(err) {
		t.Errorf("SystemInfo after Close = %v, want unauthenticated", err)
	}
	if n := len(fake.RequestsTo(http.MethodPost, "/v1/tokens")); n != 2 {
		t.Errorf("%d createToken requests after Close, want 2", n)
	}
	if toks, _ := admin.ListTokens(ctx); len(toks) != 0 {
		t.Errorf("the daemon has the tokens %+v after Close", toks)
	}
}

// TestBearerTransportRefused sends a refused request again with the new
// token when its body can be read again, and gives the 401 answer
// otherwise.
func TestBearerTransportRefused(t *testing.T) {
	type sent struct{ auth, body string }
	var got []sent
	bt := &bearerTransport{host: "sandpitd", base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var b []byte
		if r.Body != nil {
			b, _ = io.ReadAll(r.Body)
			_ = r.Body.Close()
		}
		got = append(got, sent{r.Header.Get("Authorization"), string(b)})
		status := http.StatusOK
		if r.Header.Get("Authorization") == "Bearer old" {
			status = http.StatusUnauthorized
		}
		return &http.Response{StatusCode: status, Body: http.NoBody, Request: r}, nil
	})}
	calls := 0
	bt.refused = func(h string) bool {
		calls++
		if h != "Bearer old" {
			t.Errorf("refused(%q), want the old header", h)
		}
		bt.set("new")
		return true
	}
	do := func(req *http.Request) int {
		t.Helper()
		resp, err := bt.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	bt.set("old")
	req, _ := http.NewRequest(http.MethodPost, "http://sandpitd/v1/x", strings.NewReader("payload"))
	if status := do(req); status != http.StatusOK {
		t.Errorf("status %d, want 200 after the new token", status)
	}
	want := []sent{{"Bearer old", "payload"}, {"Bearer new", "payload"}}
	if !slices.Equal(got, want) {
		t.Errorf("sent %+v, want %+v", got, want)
	}
	// A body that cannot be read again: the caller gets the 401 answer.
	got, calls = nil, 0
	bt.set("old")
	req, _ = http.NewRequest(http.MethodPost, "http://sandpitd/v1/x", io.NopCloser(strings.NewReader("once")))
	req.GetBody = nil
	if status := do(req); status != http.StatusUnauthorized || calls != 0 || len(got) != 1 {
		t.Errorf("status %d, %d refusals, %d requests; want 401, 0, 1", status, calls, len(got))
	}
	// The hook says no: the caller gets the 401 answer.
	got = nil
	bt.refused = func(string) bool { return false }
	req, _ = http.NewRequest(http.MethodGet, "http://sandpitd/v1/x", nil)
	if status := do(req); status != http.StatusUnauthorized || len(got) != 1 {
		t.Errorf("status %d, %d requests; want 401 and 1", status, len(got))
	}
}
