package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestSessionExchangeThroughGateway runs the API key exchange of Cursor CLI
// through the gateway: the guest gets no real token, and the server gets
// only real values.
func TestSessionExchangeThroughGateway(t *testing.T) {
	const (
		ipCursor = "34.100.0.60"
		host     = "https://api2.cursor.sh"
		key      = "crsr_GWREALKEYGWREALKEYGWREAL"
		mark     = "GWSESSIONSIGNATURE"
	)
	real := fakeJWT(map[string]any{"sub": "user_1", "exp": 4102444800}, mark)
	_, realSig, _ := strings.Cut(real[strings.IndexByte(real, '.')+1:], ".")

	creds, err := credentials.NewSandbox(sandboxName, []string{"cursor"})
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, `default: deny-all
rules:
  - allow: network
    id: main
    hosts: ["api2.cursor.sh"]
`, func(h *harness, _ *Options) {
		h.sb.Creds = creds
		if err := h.store.Set(secrets.ScopeGlobal, "cursor", []byte(key)); err != nil {
			t.Fatal(err)
		}
	})
	var mu sync.Mutex
	got := map[string]string{}
	h.upstreamTLS(ipCursor, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/auth/exchange_user_api_key" {
			_, _ = io.WriteString(w, `{"accessToken":"`+real+`","refreshToken":"`+real+`"}`)
			return
		}
		_, _ = io.WriteString(w, `{"seen":"`+r.Header.Get("Authorization")+`"}`)
	}), "api2.cursor.sh")

	for _, h2 := range []bool{false, true} {
		c := h.client(h2)
		resp, body := get(t, c, "POST", host+"/auth/exchange_user_api_key", strings.NewReader("{}"),
			map[string]string{"Authorization": "Bearer " + placeholder(h.sb, "cursor"), "Accept-Encoding": "gzip"})
		var tok struct{ AccessToken, RefreshToken string }
		if err := json.Unmarshal([]byte(body), &tok); err != nil || resp.StatusCode != 200 {
			t.Fatalf("exchange: status %d, body %s", resp.StatusCode, body)
		}
		if tok.AccessToken == "" || tok.RefreshToken == "" || strings.Contains(body, realSig) {
			t.Fatalf("the guest got %s", body)
		}
		resp, body = get(t, c, "POST", host+"/aiserver.v1.DashboardService/GetMe", strings.NewReader("{}"),
			map[string]string{"Authorization": "Bearer " + tok.AccessToken})
		if resp.StatusCode != 200 || strings.Contains(body, realSig) || !strings.Contains(body, tok.AccessToken) {
			t.Errorf("GetMe: status %d, body %s", resp.StatusCode, body)
		}
		resp, body = get(t, c, "POST", host+"/aiserver.v1.DashboardService/CreateUserApiKey", strings.NewReader("{}"),
			map[string]string{"Authorization": "Bearer " + tok.AccessToken})
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "other credentials") {
			t.Errorf("CreateUserApiKey: status %d, body %s", resp.StatusCode, body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if a := got["/auth/exchange_user_api_key"]; a != "Bearer "+key {
		t.Errorf("the exchange endpoint got %q", a)
	}
	if a := got["/aiserver.v1.DashboardService/GetMe"]; a != "Bearer "+real {
		t.Errorf("the API got %q", a)
	}
	if a, ok := got["/aiserver.v1.DashboardService/CreateUserApiKey"]; ok {
		t.Errorf("the blocked call went to the server with %q", a)
	}
}
