package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The tokens of the remove tests. The test checks that no log line has
// them.
const (
	rmAccess  = "rm-access-SECRET-0001"
	rmRefresh = "rm-refresh-SECRET-0002"
)

// revokeServer is a fake revoke endpoint. It keeps the requests.
type revokeServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []map[string]string
	types  []string
	status int
	gate   chan struct{}
}

func newRevokeServer(t *testing.T) *revokeServer {
	t.Helper()
	s := &revokeServer{status: http.StatusOK}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		s.mu.Lock()
		gate := s.gate
		m := map[string]string{}
		if strings.HasPrefix(r.Header.Get("Content-Type"), ContentTypeJSON) {
			_ = json.Unmarshal(b, &m)
		} else if q, err := url.ParseQuery(string(b)); err == nil {
			for k := range q {
				m[k] = q.Get(k)
			}
		}
		s.bodies = append(s.bodies, m)
		s.types = append(s.types, r.Header.Get("Content-Type"))
		status := s.status
		s.mu.Unlock()
		if gate != nil {
			<-gate
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *revokeServer) requests() ([]map[string]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]string(nil), s.bodies...), append([]string(nil), s.types...)
}

// newRemoveFixture returns a Manager whose openai provider revokes at the
// fake revoke endpoint.
func newRemoveFixture(t *testing.T) (*hostFixture, *revokeServer) {
	t.Helper()
	rv := newRevokeServer(t)
	fx := newHostFixture(t, func(o *Options) {
		for i := range o.Providers {
			if o.Providers[i].Name == ProviderOpenAI {
				o.Providers[i].RevokeURL = rv.srv.URL + "/oauth/revoke"
			}
		}
	})
	return fx, rv
}

// putRecord saves an OAuth record of the provider.
func putRecord(t *testing.T, store secrets.Store, scope, service, provider string, tok Token) {
	t.Helper()
	tok.Provider = provider
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(scope, service, b); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveRecordRevokes(t *testing.T) {
	fx, rv := newRemoveFixture(t)
	putRecord(t, fx.store, "global", "openai", ProviderOpenAI, Token{AccessToken: rmAccess, RefreshToken: rmRefresh, ClientID: "client-of-record", ExpiresAt: time.Now().Add(time.Hour)})
	if err := fx.m.RemoveRecord(context.Background(), "global", "openai"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.store.Get("global", "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("the record is still there: %v", err)
	}
	bodies, types := rv.requests()
	if len(bodies) != 1 {
		t.Fatalf("%d revoke requests, want 1", len(bodies))
	}
	want := map[string]string{"token": rmRefresh, "token_type_hint": "refresh_token", "client_id": "client-of-record"}
	for k, v := range want {
		if bodies[0][k] != v {
			t.Errorf("revoke field %s = %q, want %q", k, bodies[0][k], v)
		}
	}
	if len(bodies[0]) != len(want) {
		t.Errorf("revoke body %v has other fields", bodies[0])
	}
	if !strings.HasPrefix(types[0], ContentTypeJSON) {
		t.Errorf("revoke content type %q, want JSON (the refresh encoding of openai)", types[0])
	}
	if !strings.Contains(fx.logs.String(), "revoked the removed login") {
		t.Errorf("no log line of the revoke: %s", fx.logs.String())
	}
	checkRemoveLog(t, fx)
}

// A record with no refresh token sends the access token, and a record with
// no client ID sends the client ID of the provider.
func TestRemoveRecordRevokesAccessToken(t *testing.T) {
	fx, rv := newRemoveFixture(t)
	putRecord(t, fx.store, "box1", "openai", ProviderOpenAI, Token{AccessToken: rmAccess})
	if err := fx.m.RemoveRecord(context.Background(), "box1", "openai"); err != nil {
		t.Fatal(err)
	}
	bodies, _ := rv.requests()
	if len(bodies) != 1 {
		t.Fatalf("%d revoke requests, want 1", len(bodies))
	}
	p := mustProvider(t, ProviderOpenAI)
	if bodies[0]["token"] != rmAccess || bodies[0]["token_type_hint"] != "access_token" || bodies[0]["client_id"] != p.ClientID {
		t.Errorf("revoke body %v", bodies[0])
	}
	checkRemoveLog(t, fx)
}

// A provider with no revoke endpoint, an API key and a record of another
// service get no revoke. The secret goes in each case.
func TestRemoveRecordNoRevoke(t *testing.T) {
	fx, rv := newRemoveFixture(t)
	putRecord(t, fx.store, "global", "anthropic", ProviderAnthropic, Token{AccessToken: rmAccess, RefreshToken: rmRefresh})
	if err := fx.store.Set("global", "openai", []byte("sk-api-key-SECRET")); err != nil {
		t.Fatal(err)
	}
	// An openai record in the secret of another service.
	putRecord(t, fx.store, "global", "github", ProviderOpenAI, Token{AccessToken: rmAccess})
	for _, svc := range []string{"anthropic", "openai", "github"} {
		if err := fx.m.RemoveRecord(context.Background(), "global", svc); err != nil {
			t.Fatalf("%s: %v", svc, err)
		}
		if _, err := fx.store.Get("global", svc); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s: the secret is still there: %v", svc, err)
		}
	}
	if bodies, _ := rv.requests(); len(bodies) != 0 {
		t.Errorf("%d revoke requests, want none", len(bodies))
	}
	checkRemoveLog(t, fx, "sk-api-key-SECRET")
}

func TestRemoveRecordErrors(t *testing.T) {
	fx, rv := newRemoveFixture(t)
	if err := fx.m.RemoveRecord(context.Background(), "global", "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("missing secret: error %v, want ErrNotFound", err)
	}
	for _, scope := range []string{"", "system", "../x"} {
		if err := fx.m.RemoveRecord(context.Background(), scope, "openai"); err == nil {
			t.Errorf("scope %q: no error", scope)
		}
	}
	if err := fx.m.RemoveRecord(context.Background(), "global", "bad name"); err == nil {
		t.Error("bad service name: no error")
	}

	// The provider refuses the revoke: the record is gone, and the log
	// tells it with no token.
	rv.mu.Lock()
	rv.status = http.StatusBadRequest
	rv.mu.Unlock()
	putRecord(t, fx.store, "global", "openai", ProviderOpenAI, Token{AccessToken: rmAccess, RefreshToken: rmRefresh})
	if err := fx.m.RemoveRecord(context.Background(), "global", "openai"); err != nil {
		t.Fatalf("a refused revoke gives an error: %v", err)
	}
	if _, err := fx.store.Get("global", "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("the record is still there: %v", err)
	}
	if !strings.Contains(fx.logs.String(), "HTTP status 400") {
		t.Errorf("the log does not tell the refused revoke: %s", fx.logs.String())
	}

	// The revoke endpoint cannot be reached.
	rv.srv.Close()
	putRecord(t, fx.store, "global", "openai", ProviderOpenAI, Token{AccessToken: rmAccess, RefreshToken: rmRefresh})
	if err := fx.m.RemoveRecord(context.Background(), "global", "openai"); err != nil {
		t.Fatalf("a failed revoke gives an error: %v", err)
	}
	checkRemoveLog(t, fx)
}

// The revoke goes on when the context of the caller ends.
func TestRemoveRecordContext(t *testing.T) {
	fx, rv := newRemoveFixture(t)
	rv.mu.Lock()
	rv.gate = make(chan struct{})
	rv.mu.Unlock()
	putRecord(t, fx.store, "global", "openai", ProviderOpenAI, Token{AccessToken: rmAccess, RefreshToken: rmRefresh})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- fx.m.RemoveRecord(ctx, "global", "openai") }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, _ := rv.requests(); len(b) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no revoke request")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
	close(rv.gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fx.logs.String(), "revoked the removed login") {
		t.Errorf("the revoke stopped with the context: %s", fx.logs.String())
	}
}

func checkRemoveLog(t *testing.T, fx *hostFixture, extra ...string) {
	t.Helper()
	log := fx.logs.String()
	for _, s := range append([]string{rmAccess, rmRefresh}, extra...) {
		if strings.Contains(log, s) {
			t.Errorf("the log has the secret %q: %s", s, log)
		}
	}
}
