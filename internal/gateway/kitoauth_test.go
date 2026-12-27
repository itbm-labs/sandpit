package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Addresses of the fake hosts of the kit login.
const (
	ipKitToken = "34.100.0.80"
	ipKitAPI   = "34.100.0.81"
)

// The secrets of the kit login. No answer to the guest, audit record,
// event or log line may show one of them.
const (
	kitGWAccess   = "kit-GW-REAL-ACCESS-0123456789"
	kitGWRefresh  = "kit-GW-REAL-REFRESH-0123456789"
	kitGWCode     = "kit-GW-CODE-0123456789"
	kitGWVerifier = "kit-GW-VERIFIER-0123456789abcdefghijklmnopqrstuvwxyz"
	kitGWRotated  = "kit-GW-ROTATED"
)

const kitOAuthPolicy = `default: deny-all
rules:
  - allow: network
    id: main
    hosts: ["auth.example.net", "api.example.com"]
`

// kitTokenServer is the fake upstream of the kit login: the token
// endpoint auth.example.net/oauth/token and the API host api.example.com.
type kitTokenServer struct {
	mu       sync.Mutex
	codes    []string
	refresh  []string
	apiAuth  []string
	valid    string
	rotation int
}

func (s *kitTokenServer) serve(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case host == "api.example.com":
		s.apiAuth = append(s.apiAuth, r.Header.Get("Authorization"))
		// The echo has the token, as a careless server would.
		fmt.Fprintf(w, "auth=%s", r.Header.Get("Authorization"))
	case host == "auth.example.net" && r.URL.Path == "/oauth/token":
		req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.GrantType {
		case oauth.GrantAuthorizationCode:
			s.codes = append(s.codes, req.Code)
			_ = json.NewEncoder(w).Encode(map[string]any{
				// The token expires within oauth.GuestRefreshMargin, so
				// that a refresh of the guest goes upstream.
				"access_token": kitGWAccess, "refresh_token": kitGWRefresh, "token_type": "Bearer", "expires_in": 120,
			})
		case oauth.GrantRefreshToken:
			s.refresh = append(s.refresh, req.RefreshToken)
			if req.RefreshToken != s.valid {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(oauth.RenderTokenError("invalid_grant", "no"))
				return
			}
			s.rotation++
			s.valid = fmt.Sprintf("%s-REFRESH-%04d", kitGWRotated, s.rotation)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": fmt.Sprintf("%s-ACCESS-%04d", kitGWRotated, s.rotation), "refresh_token": s.valid, "expires_in": 3600,
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// newKitOAuthHarness returns an OAuth harness whose sandbox also has the
// active kit binding acme-kit with the oauth form: the token endpoint
// auth.example.net/oauth/token and the resource host api.example.com.
func newKitOAuthHarness(t *testing.T, endpoints bool) (*oauthHarness, *kitTokenServer) {
	t.Helper()
	oh := &oauthHarness{logs: &safeBuffer{}, up: &oauthProvider{valid: oaRefresh}, logins: make(chan oauth.GuestLogin, 8)}
	oh.harness = newHarness(t, kitOAuthPolicy, func(h *harness, o *Options) {
		creds, err := credentials.NewSandbox(sandboxName, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := creds.EnsureKit([]string{"acme-kit"}); err != nil {
			t.Fatal(err)
		}
		def, err := credentials.ServiceFromKit("acme", spec.Credential{Service: "acme-kit", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{
			TokenEndpoint: &spec.TokenEndpoint{Host: "auth.example.net", Path: "/oauth/token"},
			ResourceHosts: []string{"api.example.com"},
		}}, "runtime")
		if err != nil {
			t.Fatal(err)
		}
		if err := creds.ActivateKit([]credentials.Service{def}); err != nil {
			t.Fatal(err)
		}
		h.sb.Creds = creds
		logger := newTestLogger(oh.logs)
		oh.state, err = oauth.OpenState("")
		if err != nil {
			t.Fatal(err)
		}
		oh.ref, err = oauth.NewRefresher(oauth.RefresherOptions{
			Store: h.store, HTTPClient: hostClient(h), Bus: h.bus, Logger: logger, Interval: time.Nanosecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		oh.inj = credentials.NewInjectorOptions(credentials.InjectorOptions{Store: h.store, OAuth: oauthHooks{oh.state, oh.ref}})
		o.Injector = oh.inj
		o.Logger = logger
		if endpoints {
			px, err := oauth.NewProxy(oauth.ProxyOptions{Refresher: oh.ref, State: oh.state, Bus: h.bus, Logger: logger})
			if err != nil {
				t.Fatal(err)
			}
			o.OAuth = px
		}
	})
	ks := &kitTokenServer{valid: kitGWRefresh}
	oh.upstreamTLS(ipKitToken, http.HandlerFunc(ks.serve), "auth.example.net")
	oh.upstreamTLS(ipKitAPI, http.HandlerFunc(ks.serve), "api.example.com")
	return oh, ks
}

// kitSecrets are the secrets of the kit login, for checkNoSecretAnywhere.
var kitSecrets = []string{kitGWAccess, kitGWRefresh, kitGWCode, kitGWVerifier, kitGWRotated}

// TestKitOAuthGateway checks a login of the guest through the token
// endpoint of a kit credential, the API calls with the sentinel and a
// refresh of the guest.
func TestKitOAuthGateway(t *testing.T) {
	oh, ks := newKitOAuthHarness(t, true)
	evs := collect(t, oh.bus)
	access, refresh := oauth.DefaultKitSentinels("acme-kit")
	c := oh.client(false)

	// The login: the code goes upstream, the record goes to the sandbox
	// scope, and the guest gets the sentinels.
	form := "grant_type=authorization_code&code=" + kitGWCode + "&code_verifier=" + kitGWVerifier +
		"&client_id=acme-cli&redirect_uri=http%3A%2F%2Flocalhost%3A45678%2Fcallback"
	resp, body := get(t, c, "POST", "https://auth.example.net/oauth/token", strings.NewReader(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if resp.StatusCode != 200 || !signedBy(resp, oh.gwRoots) {
		t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	checkNoOAuthSecret(t, "the login answer", body, kitSecrets...)
	var tr struct {
		Access    string `json:"access_token"`
		Refresh   string `json:"refresh_token"`
		ExpiresIn int64  `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(body), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Access != access || tr.Refresh != refresh || tr.ExpiresIn <= 0 {
		t.Fatalf("login answer %+v", tr)
	}
	ks.mu.Lock()
	codes := append([]string(nil), ks.codes...)
	ks.mu.Unlock()
	if len(codes) != 1 || codes[0] != kitGWCode {
		t.Fatalf("the token endpoint got the codes %q", codes)
	}
	v, err := oh.store.Get(sandboxName, "acme-kit")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := oauth.ParseToken(v)
	if err != nil || tok.AccessToken != kitGWAccess || tok.RefreshToken != kitGWRefresh || tok.Provider != oauth.KitProviderName {
		t.Fatalf("record %v", err)
	}
	if _, err := oh.store.Get(secrets.ScopeGlobal, "acme-kit"); err == nil {
		t.Error("the login went to the global scope")
	}

	// The API host gets the real token for the sentinel, and the echo
	// goes back to the guest with the sentinel.
	resp, body = get(t, c, "GET", "https://api.example.com/v1/me", nil, map[string]string{"Authorization": "Bearer " + access})
	if resp.StatusCode != 200 || body != "auth=Bearer "+access {
		t.Fatalf("API call: %d %q", resp.StatusCode, body)
	}
	ks.mu.Lock()
	last := ks.apiAuth[len(ks.apiAuth)-1]
	ks.mu.Unlock()
	if last != "Bearer "+kitGWAccess {
		t.Fatal("the API host did not get the real token")
	}

	// The refresh of the guest goes upstream with the real refresh token,
	// and the guest gets the sentinels again.
	rb := "grant_type=refresh_token&refresh_token=" + refresh + "&client_id=acme-cli"
	resp, body = get(t, c, "POST", "https://auth.example.net/oauth/token", strings.NewReader(rb),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if resp.StatusCode != 200 {
		t.Fatalf("refresh: %d %s", resp.StatusCode, body)
	}
	checkNoOAuthSecret(t, "the refresh answer", body, kitSecrets...)
	tr.Access, tr.Refresh = "", ""
	if err := json.Unmarshal([]byte(body), &tr); err != nil || tr.Access != access || tr.Refresh != refresh {
		t.Fatalf("refresh answer %+v %v", tr, err)
	}
	ks.mu.Lock()
	refreshes := append([]string(nil), ks.refresh...)
	ks.mu.Unlock()
	if len(refreshes) != 1 || refreshes[0] != kitGWRefresh {
		t.Fatalf("the token endpoint got %d refreshes", len(refreshes))
	}
	v, err = oh.store.Get(sandboxName, "acme-kit")
	if err != nil {
		t.Fatal(err)
	}
	if tok, err = oauth.ParseToken(v); err != nil || !strings.HasPrefix(tok.AccessToken, kitGWRotated) || !strings.HasPrefix(tok.RefreshToken, kitGWRotated) {
		t.Fatalf("the refresh did not save the new tokens: %v", err)
	}

	// The API host gets the new token.
	resp, body = get(t, c, "GET", "https://api.example.com/v1/me", nil, map[string]string{"Authorization": "Bearer " + access})
	if resp.StatusCode != 200 || body != "auth=Bearer "+access {
		t.Fatalf("API call after the refresh: %d %q", resp.StatusCode, body)
	}
	ks.mu.Lock()
	last = ks.apiAuth[len(ks.apiAuth)-1]
	ks.mu.Unlock()
	if last != "Bearer "+tok.AccessToken {
		t.Fatal("the API host did not get the new token")
	}

	oh.checkNoSecretAnywhere(t, evs(), kitSecrets...)
}

// TestKitOAuthGatewayFormats checks that a guest does not get the real tokens
// with a request for another format, for a part of the answer or from an
// answer with a content coding that the gateway cannot decode.
func TestKitOAuthGatewayFormats(t *testing.T) {
	const jsonAnswer = `{"access_token":"` + kitGWAccess + `","token_type":"Bearer","expires_in":3600,"refresh_token":"` + kitGWRefresh + `"}`
	const xmlAnswer = `<OAuth><token_type>bearer</token_type><access_token>` + kitGWAccess + `</access_token></OAuth>`
	var coded bytes.Buffer
	zw := gzip.NewWriter(&coded)
	_, _ = io.WriteString(zw, jsonAnswer+strings.Repeat(" "+jsonAnswer, 9))
	_ = zw.Close()
	for _, tt := range []struct {
		name   string
		hdr    map[string]string
		coding []string
		body   string
		status int
	}{
		{"XML", map[string]string{"Accept": "application/xml"}, nil, xmlAnswer, http.StatusBadGateway},
		{"range", map[string]string{"Range": "bytes=17-50"}, nil, jsonAnswer, http.StatusOK},
		{"unknown coding", nil, []string{"identity", "br"}, coded.String(), http.StatusBadGateway},
		{"no coding header", nil, nil, coded.String(), http.StatusBadGateway},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oh, _ := newKitOAuthHarness(t, true)
			evs := collect(t, oh.bus)
			oh.upstreamTLS(ipKitToken, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				for _, c := range tt.coding {
					w.Header().Add("Content-Encoding", c)
				}
				http.ServeContent(w, r, "", time.Time{}, strings.NewReader(tt.body))
			}), "auth.example.net")
			h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
			for k, v := range tt.hdr {
				h[k] = v
			}
			resp, body := get(t, oh.client(false), "POST", "https://auth.example.net/oauth/token",
				strings.NewReader("grant_type=authorization_code&code="+kitGWCode+"&client_id=acme-cli"), h)
			if resp.StatusCode != tt.status {
				t.Errorf("status %d, want %d: %s", resp.StatusCode, tt.status, body)
			}
			if body == tt.body {
				t.Error("the guest got the answer of the token endpoint")
			}
			checkNoOAuthSecret(t, "the answer", body, kitSecrets...)
			oh.checkNoSecretAnywhere(t, evs(), kitSecrets...)
		})
	}
}

// TestKitOAuthGatewayNoEndpoints checks that a gateway with no OAuth
// endpoints refuses the token endpoint of a kit credential.
func TestKitOAuthGatewayNoEndpoints(t *testing.T) {
	oh, ks := newKitOAuthHarness(t, false)
	c := oh.client(false)
	form := "grant_type=authorization_code&code=" + kitGWCode + "&code_verifier=" + kitGWVerifier
	resp, body := get(t, c, "POST", "https://auth.example.net/oauth/token", strings.NewReader(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "access_denied") {
		t.Fatalf("login with no OAuth endpoints: %d %s", resp.StatusCode, body)
	}
	ks.mu.Lock()
	n := len(ks.codes)
	ks.mu.Unlock()
	if n != 0 {
		t.Fatal("the code went upstream with no OAuth endpoints")
	}
	if _, err := oh.store.Get(sandboxName, "acme-kit"); err == nil {
		t.Error("a record was saved with no OAuth endpoints")
	}
	oh.checkNoSecretAnywhere(t, nil, kitSecrets...)
}
