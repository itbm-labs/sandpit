package credentials

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// putCustom gives the custom secret tok of customSetup other hosts and
// places.
func putCustom(t *testing.T, cs *CustomStore, hosts, places []string) {
	t.Helper()
	if _, err := cs.Put(Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: hosts, Places: places, Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
}

func placeRequest(t *testing.T, query, auth, body string) *http.Request {
	t.Helper()
	r, err := http.NewRequest("POST", "https://"+customHost+"/v1/x"+query, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	return r
}

// TestCustomPlaces checks that the gateway writes the value of a custom
// secret only in the places of its definition.
func TestCustomPlaces(t *testing.T) {
	sb, _, cs, inj := customSetup(t)
	p := customPlaceholder(t, sb, "tok")

	// The default is the header only.
	putCustom(t, cs, []string{customHost}, nil)
	if c, _ := cs.Get(secrets.ScopeGlobal, "tok"); !slices.Equal(c.Places, []string{PlaceHeader}) {
		t.Errorf("places = %q, want the header", c.Places)
	}
	r := placeRequest(t, "?q="+p, "Bearer "+p, `{"text":"`+p+`"}`)
	prepareOK(t, inj, r, sb, customDest)
	if got := r.Header.Get("Authorization"); got != "Bearer "+realCustom {
		t.Errorf("Authorization = %q", got)
	}
	// The other placeholders stay: a chat can have them in its text.
	if r.URL.RawQuery != "q="+p {
		t.Errorf("query = %q", r.URL.RawQuery)
	}
	if got := readBody(t, r); got != `{"text":"`+p+`"}` {
		t.Errorf("body = %q", got)
	}

	// The placeholder only in another place stops the request.
	var pe *PlaceError
	if _, err := inj.Prepare(placeRequest(t, "?q=x%2F"+p, "", ""), sb, customDest, true); !errors.As(err, &pe) || pe.Place != PlaceQuery {
		t.Errorf("query: %v", err)
	}
	r = placeRequest(t, "", "", `{"client_secret":"`+p+`"}`)
	prepareOK(t, inj, r, sb, customDest)
	b, err := io.ReadAll(r.Body)
	if !errors.As(err, &pe) || pe.Place != PlaceBody || strings.Contains(string(b), p) {
		t.Errorf("body: %q, %v", b, err)
	}
	if got, want := pe.Command(), "sandpit secret set-custom tok --in header,body --keep-value"; got != want {
		t.Errorf("command = %q, want %q", got, want)
	}
	if text := pe.Error(); strings.Contains(text, p) || strings.Contains(text, realCustom) {
		t.Errorf("the error has a value: %s", text)
	}
	r = placeRequest(t, "", "", "no placeholder")
	prepareOK(t, inj, r, sb, customDest)
	if got := readBody(t, r); got != "no placeholder" {
		t.Errorf("body = %q", got)
	}

	// The body only.
	putCustom(t, cs, []string{customHost, "**.example.org"}, []string{PlaceBody})
	r = placeRequest(t, "", "", "x="+p)
	prepareOK(t, inj, r, sb, customDest)
	if got := readBody(t, r); got != "x="+realCustom {
		t.Errorf("body = %q", got)
	}
	r = placeRequest(t, "", "Bearer "+p, "")
	r.Body = http.NoBody
	if _, err := inj.Prepare(r, sb, customDest, true); !errors.As(err, &pe) || pe.Place != PlaceHeader {
		t.Errorf("header: %v", err)
	} else if want := "sandpit secret set-custom tok --in header,body --keep-value"; pe.Command() != want {
		t.Errorf("command = %q, want %q", pe.Command(), want)
	}

	if _, err := ValidateCustom(Custom{Scope: "global", Name: "x", Hosts: []string{customHost}, Places: []string{"path"}}); err == nil {
		t.Error("the place path is valid")
	}
}

// TestCustomHosts checks that each host of a definition gets the value, and
// that no other host does.
func TestCustomHosts(t *testing.T) {
	sb, _, cs, inj := customSetup(t)
	p := customPlaceholder(t, sb, "tok")
	putCustom(t, cs, []string{"api.example.com", "*.example.net:8443", "**.amazonaws.com"}, nil)
	for host, want := range map[string]bool{
		"api.example.com:443":            true,
		"a.example.net:8443":             true,
		"a.example.net:443":              false,
		"example.net:8443":               false,
		"a.b.example.net:8443":           false,
		"sts.amazonaws.com:443":          true,
		"a.b.amazonaws.com:443":          true,
		"evil.s3.amazonaws.com:443":      false,
		"s3.amazonaws.com:443":           false,
		"evil.example.com:443":           false,
		"amazonaws.com.example.org:443":  false,
		"sts.amazonaws.com.evil.com:443": false,
	} {
		r, err := http.NewRequest("GET", "https://"+host+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Token", p)
		m, err := inj.Prepare(r, sb, host, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Header.Get("X-Token") == realCustom; got != want || got == (m != nil) {
			t.Errorf("%s: value written %v, want %v; misuse %v", host, got, want, m)
		}
		if got := inj.Bound(sb, host); got != want {
			t.Errorf("%s: bound %v, want %v", host, got, want)
		}
	}
	many := make([]string, MaxCustomHosts+1)
	for i := range many {
		many[i] = strings.Repeat("a", i+1) + ".example.com"
	}
	for _, hosts := range [][]string{nil, many, {"ok.example.com", "*.com"}} {
		if _, err := ValidateCustom(Custom{Scope: "global", Name: "x", Hosts: hosts}); err == nil {
			t.Errorf("%d hosts are valid", len(hosts))
		}
	}
}

// TestCustomFileVersions checks the custom secrets file of an older daemon,
// and what an older daemon reads in a new file.
func TestCustomFileVersions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom.json")
	old := `{"version":1,"secrets":[{"scope":"global","name":"tok","host":"api.example.com","env":["TOK"],"prefix":"x-","updated_at":"2026-01-02T03:04:05Z"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenCustomStore(path)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := s.Get("global", "tok")
	if !ok || !slices.Equal(c.Hosts, []string{"api.example.com"}) || !slices.Equal(c.Places, CustomPlaces()) {
		t.Fatalf("old definition = %+v, %v: it must keep all places", c, ok)
	}
	if _, err := s.Put(Custom{Scope: "global", Name: "new", Hosts: []string{"a.example.com", "b.example.com"}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Secrets []struct {
			Name, Host string
		}
	}
	if err := json.Unmarshal(b, &f); err != nil || len(f.Secrets) != 2 || f.Secrets[0].Name != "new" || f.Secrets[0].Host != "a.example.com" {
		t.Errorf("an older daemon reads %+v, %v", f, err)
	}
	s, err = OpenCustomStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Get("global", "new"); !slices.Equal(c.Hosts, []string{"a.example.com", "b.example.com"}) || !slices.Equal(c.Places, []string{PlaceHeader}) {
		t.Errorf("new definition = %+v", c)
	}
	if c, _ := s.Get("global", "tok"); !slices.Equal(c.Places, CustomPlaces()) {
		t.Errorf("old definition after a change = %+v", c)
	}
}
