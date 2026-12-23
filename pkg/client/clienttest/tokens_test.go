package clienttest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// tokenClient returns a client of srv that sends the token value.
func tokenClient(t *testing.T, srv *Server, value string) *client.Client {
	t.Helper()
	c, err := client.New(srv.Host(), client.WithToken(value), client.WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// unixClient returns an HTTP client that sends each request to the Unix
// socket.
func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}}
}

// expectAPIError checks that err is a *client.Error with the status and
// the code.
func expectAPIError(t *testing.T, err error, status int, code string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T), want a *client.Error", err, err)
	}
	if e.Status != status || e.Code != code {
		t.Fatalf("error %+v, want %d %s", e, status, code)
	}
	return e
}

// hostRoot returns the absolute form of the slash path p on this system,
// for example D:\srv on Windows: a token root must be an absolute path.
func hostRoot(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestTokens(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	list, err := c.ListTokens(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("ListTokens = %v, %v; want an empty list", list, err)
	}
	root := hostRoot(t, "/srv/work")
	created, err := c.CreateToken(ctx, api.TokenCreate{Name: "ci", Scope: api.TokenScopeRun, Roots: &[]string{root}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.Value, "sandpit_") || created.Token.Name != "ci" || created.Token.Scope != api.TokenScopeRun ||
		created.Token.Roots == nil || (*created.Token.Roots)[0] != root || created.Token.ExpiresAt == nil {
		t.Errorf("CreateToken = %+v", created.Token)
	}
	list, err = c.ListTokens(ctx)
	if err != nil || len(list) != 1 || list[0].Id != created.Token.Id {
		t.Fatalf("ListTokens = %+v, %v", list, err)
	}

	// The errors of the store.
	_, err = c.CreateToken(ctx, api.TokenCreate{Name: "ci", Scope: api.TokenScopeRead})
	expectAPIError(t, err, http.StatusConflict, client.CodeConflict)
	_, err = c.CreateToken(ctx, api.TokenCreate{Name: "x", Scope: "root"})
	expectAPIError(t, err, http.StatusBadRequest, client.CodeInvalid)
	_, err = c.CreateToken(ctx, api.TokenCreate{Name: "x", Scope: api.TokenScopeRead, ExpiresIn: ptr(int64(-1))})
	expectAPIError(t, err, http.StatusBadRequest, client.CodeInvalid)
	err = c.DeleteToken(ctx, "nothing")
	expectAPIError(t, err, http.StatusNotFound, client.CodeNotFound)

	// The new token works, and a revoke stops it.
	tc := tokenClient(t, srv, created.Value)
	if _, err := tc.ListSandboxes(ctx, nil); err != nil {
		t.Fatalf("ListSandboxes with the run token: %v", err)
	}
	if err := c.DeleteToken(ctx, "ci"); err != nil {
		t.Fatal(err)
	}
	_, err = tc.ListSandboxes(ctx, nil)
	e := expectAPIError(t, err, http.StatusUnauthorized, client.CodeUnauthenticated)
	if e.Message != "the token is not valid or revoked" {
		t.Errorf("message %q", e.Message)
	}
	if list, err := c.ListTokens(ctx); err != nil || len(list) != 0 {
		t.Errorf("ListTokens after revoke = %+v, %v", list, err)
	}
}

func TestTokenScopes(t *testing.T) {
	_, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, readValue, err := srv.AddToken("viewer", api.TokenScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runTok, runValue, err := srv.AddToken("runner", api.TokenScopeRun, hostRoot(t, "/srv"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.AddToken("bad", "root"); err == nil {
		t.Error("AddToken accepts the scope root")
	}

	rc := tokenClient(t, srv, readValue)
	if _, err := rc.ListSandboxes(ctx, nil); err != nil {
		t.Fatalf("ListSandboxes with a read token: %v", err)
	}
	_, err = rc.CreateToken(ctx, api.TokenCreate{Name: "x", Scope: api.TokenScopeRead})
	e := expectAPIError(t, err, http.StatusForbidden, client.CodeForbidden)
	if !client.IsForbidden(err) || e.Reason != client.ReasonInsufficientScope ||
		e.Message != "this request needs the admin scope; the token has the read scope" ||
		!strings.Contains(e.Hint, "sandpit token create NAME --scope admin") {
		t.Errorf("error %+v", e)
	}

	runc := tokenClient(t, srv, runValue)
	_, err = runc.UpdatePolicy(ctx, api.PolicyUpdate{})
	e = expectAPIError(t, err, http.StatusForbidden, client.CodeForbidden)
	if e.Message != "this request needs the admin scope; the token has the run scope" {
		t.Errorf("message %q", e.Message)
	}
	info, err := runc.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Client == nil || info.Client.Scope != api.TokenScopeRun || info.Client.Transport != api.ClientAccessTransportLocal ||
		info.Client.TokenId == nil || *info.Client.TokenId != runTok.Id || info.Client.TokenName == nil || *info.Client.TokenName != "runner" {
		t.Errorf("client %+v", info.Client)
	}

	// The record has the refused requests too.
	if got := srv.RequestsTo("PUT", "/v1/policy"); len(got) == 0 {
		t.Error("the record has no policy request")
	}
}

func TestTokenAuthentication(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// With no token, the client is local and has the admin scope.
	info, err := c.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Client == nil || info.Client.Scope != api.TokenScopeAdmin || info.Client.Transport != api.ClientAccessTransportLocal ||
		info.Client.TokenId != nil {
		t.Errorf("client %+v", info.Client)
	}

	// A token that the fake did not make gets the admin scope.
	other := "sandpit_abcdefghijklmnop_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	oc := tokenClient(t, srv, other)
	if _, err := oc.UpdatePolicy(ctx, api.PolicyUpdate{}); client.IsUnauthenticated(err) || client.IsForbidden(err) {
		t.Fatalf("UpdatePolicy with an unknown token: %v", err)
	}

	// A header that is not Bearer, and two headers, get 401.
	for _, hs := range [][]string{{"Basic dXNlcjpwYXNz"}, {"Bearer a b"}, {"Bearer x", "Bearer y"}} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sandpitd/v1/system/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hs {
			req.Header.Add("Authorization", h)
		}
		resp, err := unixClient(srv.Socket).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Bearer realm="sandpit"` {
			t.Errorf("headers %q: status %d, WWW-Authenticate %q", hs, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}

	// With SetRequireToken, each request needs a token of the fake.
	srv.SetRequireToken(true)
	_, err = c.SystemInfo(ctx)
	e := expectAPIError(t, err, http.StatusUnauthorized, client.CodeUnauthenticated)
	if e.Message != "this connection needs an API token" {
		t.Errorf("message %q", e.Message)
	}
	_, err = oc.SystemInfo(ctx)
	expectAPIError(t, err, http.StatusUnauthorized, client.CodeUnauthenticated)
	_, adminValue, err := srv.AddToken("admin", api.TokenScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tokenClient(t, srv, adminValue).UpdatePolicy(ctx, api.PolicyUpdate{}); client.IsUnauthenticated(err) || client.IsForbidden(err) {
		t.Fatalf("UpdatePolicy with an admin token: %v", err)
	}
	srv.SetRequireToken(false)
	if _, err := c.SystemInfo(ctx); err != nil {
		t.Fatalf("SystemInfo after SetRequireToken(false): %v", err)
	}
}
