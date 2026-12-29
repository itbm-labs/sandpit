package gateway

import (
	"crypto/tls"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestCustomSecretPlace checks the block of a request that has the
// placeholder of a custom secret only in a place that the definition does
// not have: the page and the record name the place and the command.
func TestCustomSecretPlace(t *testing.T) {
	const real = "real-value-of-tok"
	cs, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: []string{"api.anthropic.com"}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.Injector = credentials.NewInjectorWith(h.store, cs)
	})
	if err := h.store.Set(secrets.ScopeGlobal, "tok", []byte(real)); err != nil {
		t.Fatal(err)
	}
	h.sb.Creds.EnsureCustom(cs)
	p := h.sb.Creds.EnvWith(h.store, cs)["TOK"]
	if p == "" {
		t.Fatal("no placeholder")
	}
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, r.Header.Get("X-Tok")+"|"+r.URL.RawQuery+"|"+string(b))
	}), "api.anthropic.com")
	c := h.client(false)

	resp, body := get(t, c, "POST", "https://api.anthropic.com/a?q="+p, strings.NewReader("t="+p), map[string]string{"X-Tok": p})
	if want := p + "|q=" + p + "|t=" + p; resp.StatusCode != 200 || body != want {
		// The scrub gives the placeholder back for the value.
		t.Errorf("with the header: %d %q, want %q", resp.StatusCode, body, want)
	}
	for _, tt := range []struct{ name, url, body, in string }{
		{"query", "https://api.anthropic.com/query?q=" + p, "", "header,query"},
		{"body", "https://api.anthropic.com/body", `{"client_secret":"` + p + `"}`, "header,body"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := get(t, c, "POST", tt.url, strings.NewReader(tt.body), nil)
			if resp.StatusCode != 403 || resp.Header.Get(blockedHeader) != policy.RuleCredentialPlace {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}
			for _, want := range []string{
				"Reason: The request has the placeholder of the custom secret tok in the " + tt.name + ", but the gateway writes the value only in the header.",
				"  sandpit secret set-custom tok --in " + tt.in + " --keep-value\n",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("the page has no %q:\n%s", want, body)
				}
			}
			if strings.Contains(body, p) || strings.Contains(body, real) {
				t.Errorf("the page has a value:\n%s", body)
			}
			rec := h.waitRecord(tt.name, func(r audit.Record) bool { return r.Path == "/"+tt.name })
			if rec.Decision != "deny" || rec.RuleID != policy.RuleCredentialPlace || !strings.Contains(rec.Reason, "in the "+tt.name) {
				t.Errorf("record %+v", rec)
			}
		})
	}
}

// TestCustomSecretHosts checks a custom secret with two hosts: each host gets
// the value, and the page of the block for a third host does not say that
// the secret has only one host.
func TestCustomSecretHosts(t *testing.T) {
	const real = "real-value-of-tok"
	cs, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: []string{"api.anthropic.com", "plain.example"}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.Injector = credentials.NewInjectorWith(h.store, cs)
	})
	if err := h.store.Set(secrets.ScopeGlobal, "tok", []byte(real)); err != nil {
		t.Fatal(err)
	}
	h.sb.Creds.EnsureCustom(cs)
	p := h.sb.Creds.EnvWith(h.store, cs)["TOK"]
	seen := make(chan string, 3)
	server := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen <- r.Header.Get("X-Tok") })
	h.upstreamTLS(ipAnthropic, server, "api.anthropic.com")
	h.upstreamTLS(ipPlain, server, "plain.example")
	h.upstreamTLS(ipAllowed, server, "allowed.example")
	c := h.client(false)
	for _, host := range []string{"api.anthropic.com", "plain.example"} {
		if resp, body := get(t, c, "GET", "https://"+host+"/", nil, map[string]string{"X-Tok": p}); resp.StatusCode != 200 {
			t.Fatalf("%s: %d %q", host, resp.StatusCode, body)
		}
		if got := <-seen; got != real {
			t.Errorf("%s got %q", host, got)
		}
	}
	resp, body := get(t, c, "GET", "http://allowed.example/", nil, map[string]string{"X-Tok": p})
	if resp.StatusCode != 403 || resp.Header.Get(blockedHeader) != ruleCredentialMisuse {
		t.Fatalf("a third host: %d %q", resp.StatusCode, body)
	}
	if !strings.Contains(body, "only into HTTPS requests to the\nhosts of the secret. \"sandpit secret ls\" shows the hosts.") || strings.Contains(body, "one host") {
		t.Errorf("the page:\n%s", body)
	}
}

// TestCustomSecretAddress checks a custom secret for an IP address: the
// gateway decrypts the connection with a certificate for the address, in the
// tunnel of the proxy and on the transparent path, and writes the value. It
// leaves another port of the address alone, and it checks the certificate of
// the server.
func TestCustomSecretAddress(t *testing.T) {
	const real, ip, other = "real-value-of-tok", "34.100.0.90", "34.100.0.91"
	cs, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: []string{ip + ":8443", other}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: main\n    hosts: [\"34.100.0.0/24\"]\n", func(h *harness, o *Options) {
		o.Injector = credentials.NewInjectorWith(h.store, cs)
	})
	if err := h.store.Set(secrets.ScopeGlobal, "tok", []byte(real)); err != nil {
		t.Fatal(err)
	}
	h.sb.Creds.EnsureCustom(cs)
	p := h.sb.Creds.EnvWith(h.store, cs)["TOK"]
	seen := make(chan string, 10)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen <- r.Header.Get("X-Tok") }))
	cfg, err := h.upCA.ServerConfig(ip, true)
	if err != nil {
		t.Fatal(err)
	}
	// A client of an address sends no server name, and crypto/tls then takes
	// the first certificate.
	cert, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{*cert}}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	for _, addr := range []string{ip + ":8443", ip + ":443", other + ":443"} {
		h.route(addr, srv.Listener.Addr().String())
	}
	for name, c := range map[string]*http.Client{"proxy": h.proxyClient(), "transparent": h.client(true)} {
		t.Run(name, func(t *testing.T) {
			resp, body := get(t, c, "GET", "https://"+ip+":8443/", nil, map[string]string{"X-Tok": p})
			if resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) {
				t.Fatalf("%d %q, decrypted: %v", resp.StatusCode, body, signedBy(resp, h.gwRoots))
			}
			if got := <-seen; got != real {
				t.Errorf("the server got %q, want the value", got)
			}
			// The secret is not for this port.
			resp, body = get(t, c, "GET", "https://"+ip+"/", nil, map[string]string{"X-Tok": p})
			if resp.StatusCode != 200 || signedBy(resp, h.gwRoots) {
				t.Fatalf("another port: %d %q, decrypted: %v", resp.StatusCode, body, signedBy(resp, h.gwRoots))
			}
			if got := <-seen; got != p {
				t.Errorf("another port: the server got %q, want the placeholder", got)
			}
			// The certificate of the server is for another address.
			resp, body = get(t, c, "GET", "https://"+other+"/", nil, map[string]string{"X-Tok": p})
			if resp.StatusCode != http.StatusBadGateway {
				t.Errorf("a wrong certificate: %d %q", resp.StatusCode, body)
			}
			if len(seen) > 0 {
				t.Errorf("a wrong certificate: the server got %q", <-seen)
			}
		})
	}
}

func TestSentence(t *testing.T) {
	for in, want := range map[string]string{
		"":                    "",
		"a":                   "A.",
		"the helper x failed": "The helper x failed.",
	} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
}
