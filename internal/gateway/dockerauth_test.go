package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
)

// Addresses of the fake hosts of docker-auth@1.
const (
	ipDockerRegistry = "34.100.0.90"
	ipDockerAuth     = "34.100.0.91"
	ipDockerCDN      = "34.100.0.92"
)

// The real values of the registry login. No answer to the guest, audit
// record, event or log line may show one of them.
const (
	gwDockerUser  = "gw-REAL-docker-user"
	gwDockerPass  = "gw-REAL-docker-pass-0123"
	gwDockerToken = "gw-REAL-docker-token-4567"
	gwDockerSig   = "gw-REAL-docker-signature"
)

var gwDockerSecrets = []string{gwDockerUser, gwDockerPass, gwDockerToken, gwDockerSig}

const dockerAuthPolicy = `default: deny-all
rules:
  - allow: network
    id: main
    hosts: ["ghcr.io", "auth.ghcr.test", "cdn.ghcr.test"]
`

// fakeDockerRegistry is a registry with a token service and a blob store
// with signed URLs.
type fakeDockerRegistry struct {
	mu sync.Mutex
	// auth is the Authorization header of each request, by host and path.
	auth []string
	// sigs are the signatures that the blob store got.
	sigs []string
}

func (s *fakeDockerRegistry) serve(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	s.mu.Lock()
	s.auth = append(s.auth, host+r.URL.Path+" "+r.Header.Get("Authorization"))
	s.mu.Unlock()
	switch {
	case host == "ghcr.io" && strings.HasPrefix(r.URL.Path, "/v2/"):
		if r.Header.Get("Authorization") != "Bearer "+gwDockerToken {
			w.Header().Set("Www-Authenticate", `Bearer realm="https://auth.ghcr.test/token",service="ghcr.io",scope="repository:acme/app:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.Path, "/blobs/") {
			w.Header().Set("Location", "https://cdn.ghcr.test/blob?sig="+gwDockerSig)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		// A careless registry echoes the token.
		w.Header().Set("X-Echo", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte("{}"))
	case host == "auth.ghcr.test" && r.URL.Path == "/token":
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(gwDockerUser+":"+gwDockerPass))
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"details":"bad login ` + r.Header.Get("Authorization") + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session="+gwDockerToken)
		_, _ = fmt.Fprintf(w, `{"token":%q,"access_token":%q,"expires_in":300}`, gwDockerToken, gwDockerToken)
	case host == "cdn.ghcr.test" && r.URL.Path == "/blob":
		s.mu.Lock()
		s.sigs = append(s.sigs, r.URL.Query().Get("sig"))
		s.mu.Unlock()
		_, _ = w.Write([]byte("blob"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *fakeDockerRegistry) lastAuth() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auth[len(s.auth)-1]
}

// TestDockerAuthGateway checks the registry logins of docker-auth@1
// through the gateway: the challenge, the token request with the
// placeholder login, the API call with the token placeholder, the opaque
// location of a signed blob URL, and the end of the run.
func TestDockerAuthGateway(t *testing.T) {
	logs := &safeBuffer{}
	h := newHarness(t, dockerAuthPolicy, func(h *harness, o *Options) { o.Logger = newTestLogger(logs) })
	evs := collect(t, h.bus)
	reg := &fakeDockerRegistry{}
	h.upstreamTLS(ipDockerRegistry, http.HandlerFunc(reg.serve), "ghcr.io")
	h.upstreamTLS(ipDockerAuth, http.HandlerFunc(reg.serve), "auth.ghcr.test")
	h.upstreamTLS(ipDockerCDN, http.HandlerFunc(reg.serve), "cdn.ghcr.test")

	d, err := credentials.NewDockerAuth(map[string]credentials.DockerLogin{"ghcr.io": {Username: gwDockerUser, Password: gwDockerPass}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	credentials.SetDockerAuth(h.sb.ID, d)
	t.Cleanup(func() { credentials.EndDockerAuth(h.sb.ID) })
	ph := d.Placeholders()["ghcr.io"]
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(ph.Username+":"+ph.Password))
	c := h.client(false)

	// The registry names its token service.
	resp, _ := get(t, c, "GET", "https://ghcr.io/v2/", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("Www-Authenticate"), "auth.ghcr.test") {
		t.Fatalf("challenge: %d %v", resp.StatusCode, resp.Header)
	}

	// The token service gets the real login, and the guest gets a token
	// placeholder.
	resp, body := get(t, c, "GET", "https://auth.ghcr.test/token?service=ghcr.io&scope=repository:acme/app:pull", nil, map[string]string{"Authorization": basic})
	if resp.StatusCode != 200 || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("token: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	checkNoOAuthSecret(t, "the token answer", body, gwDockerSecrets...)
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &tok); err != nil || !strings.HasPrefix(tok.Token, credentials.DockerPlaceholderPrefix) {
		t.Fatalf("token answer %q", body)
	}

	// The API gets the real token for the placeholder, and the echo does
	// not reach the guest.
	resp, body = get(t, c, "GET", "https://ghcr.io/v2/acme/app/manifests/1", nil, map[string]string{"Authorization": "Bearer " + tok.Token})
	if resp.StatusCode != 200 || body != "{}" || resp.Header.Get("X-Echo") != "" {
		t.Fatalf("manifest: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if got := reg.lastAuth(); got != "ghcr.io/v2/acme/app/manifests/1 Bearer "+gwDockerToken {
		t.Fatalf("the registry got %q", got)
	}

	// A signed blob URL becomes an opaque location; the blob store gets
	// the signature, and the guest never sees it.
	resp, body = get(t, c, "GET", "https://ghcr.io/v2/acme/app/blobs/sha256:abc", nil, map[string]string{"Authorization": "Bearer " + tok.Token})
	if resp.StatusCode != 200 || body != "blob" {
		t.Fatalf("blob: %d %q", resp.StatusCode, body)
	}
	if u := resp.Request.URL.String(); strings.Contains(u, gwDockerSig) || !strings.Contains(u, credentials.DockerLocationParam) {
		t.Fatalf("the guest followed %q", u)
	}
	reg.mu.Lock()
	sigs := append([]string(nil), reg.sigs...)
	reg.mu.Unlock()
	if len(sigs) != 1 || sigs[0] != gwDockerSig {
		t.Fatalf("the blob store got %q", sigs)
	}
	if strings.HasSuffix(reg.lastAuth(), gwDockerToken) {
		t.Fatal("the blob store got the token")
	}

	// The registry asked for a Bearer token, so the placeholder login does
	// not go to its API as a Basic login.
	resp, _ = get(t, c, "GET", "https://ghcr.io/v2/acme/app/manifests/1", nil, map[string]string{"Authorization": basic})
	if got := reg.lastAuth(); resp.StatusCode != http.StatusUnauthorized || got != "ghcr.io/v2/acme/app/manifests/1 " {
		t.Fatalf("Basic login to the API: %d", resp.StatusCode)
	}

	// An unknown placeholder and a login of the guest fail closed.
	for _, auth := range []string{"Bearer sandpit-docker-token-00000000000000000000000000000000", "Bearer guest-token", "Basic Z3Vlc3Q6b3du"} {
		resp, _ = get(t, c, "GET", "https://ghcr.io/v2/acme/app/manifests/1", nil, map[string]string{"Authorization": auth})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%.30s: status %d", auth, resp.StatusCode)
		}
		if got := reg.lastAuth(); got != "ghcr.io/v2/acme/app/manifests/1 " {
			t.Errorf("%.30s: the registry got %q", auth, got)
		}
	}

	// An opaque location that is not known is refused.
	resp, body = get(t, c, "GET", "https://ghcr.io/v2/x?"+credentials.DockerLocationParam+"=00000000000000000000000000000000", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Sandpit gateway") {
		t.Fatalf("unknown location: %d %q", resp.StatusCode, body)
	}

	// The end of the run withdraws the placeholders.
	credentials.EndDockerAuth(h.sb.ID)
	c2 := h.client(false)
	resp, _ = get(t, c2, "GET", "https://ghcr.io/v2/acme/app/manifests/1", nil, map[string]string{"Authorization": "Bearer " + tok.Token})
	if resp.StatusCode != http.StatusUnauthorized || strings.HasSuffix(reg.lastAuth(), gwDockerToken) {
		t.Fatalf("a token placeholder works after the end: %d", resp.StatusCode)
	}

	file, err := os.ReadFile(filepath.Join(h.dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	checkNoOAuthSecret(t, "the audit file", string(file), gwDockerSecrets...)
	for _, e := range evs() {
		checkNoOAuthSecret(t, "an event", e, gwDockerSecrets...)
	}
	checkNoOAuthSecret(t, "the log", logs.String(), gwDockerSecrets...)
}
