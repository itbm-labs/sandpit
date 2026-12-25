package credentials

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"golang.org/x/net/http/httpguts"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	// realCustom is the value of the test custom secret. It has
	// characters that JSON, forms and queries escape.
	realCustom = `cs-REAL "quote" \slash& a+b=c/d`
	// customHost is the host of the test custom secret.
	customHost = "api.example.com"
	customDest = customHost + ":443"
)

var customPlaceholderRE = regexp.MustCompile(`^sandpit-cs-[A-Za-z0-9]{32}$`)

// customSetup returns a sandbox with the phase 1 services and the custom
// secret tok for customHost, with the value realCustom, in all places.
func customSetup(t *testing.T) (*Sandbox, secrets.Store, *CustomStore, *Injector) {
	t.Helper()
	store := newTestStore(t, allSecrets())
	cs, err := OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: []string{customHost}, Places: CustomPlaces(), Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(secrets.ScopeGlobal, "tok", []byte(realCustom)); err != nil {
		t.Fatal(err)
	}
	sb := newTestSandbox(t)
	if !sb.EnsureCustom(cs) {
		t.Fatal("EnsureCustom added no binding")
	}
	return sb, store, cs, NewInjectorWith(store, cs)
}

func customPlaceholder(t *testing.T, sb *Sandbox, name string) string {
	t.Helper()
	for _, b := range sb.Bindings {
		if b.Custom && b.Service == name {
			return b.Placeholder
		}
	}
	t.Fatalf("no custom binding %s", name)
	return ""
}

// prepareOK runs Prepare and fails on a misuse or an error.
func prepareOK(t *testing.T, inj *Injector, r *http.Request, sb *Sandbox, host string) {
	t.Helper()
	m, err := inj.Prepare(r, sb, host, true)
	if err != nil || m != nil {
		t.Fatalf("Prepare: misuse %v, err %v", m, err)
	}
}

func readBody(t *testing.T, r *http.Request) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestValidateCustom(t *testing.T) {
	base := Custom{Scope: secrets.ScopeGlobal, Name: "tok", Hosts: []string{customHost}, Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}
	hosts := map[string]string{
		"api.example.com":         "api.example.com",
		"API.Example.COM.":        "api.example.com",
		"api.example.com:8443":    "api.example.com:8443",
		"localhost":               "localhost",
		"my_host.internal":        "my_host.internal",
		"192.0.2.1":               "192.0.2.1",
		"192.0.2.1:8443":          "192.0.2.1:8443",
		"::1":                     "::1",
		"[2001:db8::1]":           "2001:db8::1",
		"[2001:DB8::1]:443":       "[2001:db8::1]:443",
		"[::ffff:192.0.2.1]:443":  "192.0.2.1:443",
		"xn--bcher-kva.example":   "xn--bcher-kva.example",
		"*.Example.com":           "*.example.com",
		"**.example.com:8443":     "**.example.com:8443",
		"**.corp.internal":        "**.corp.internal",
		"*.name.github.io":        "*.name.github.io",
		strings.Repeat("a.", 120): strings.Repeat("a.", 119) + "a",
	}
	for in, want := range hosts {
		c := base
		c.Hosts = []string{in}
		got, err := ValidateCustom(c)
		if err != nil || !slices.Equal(got.Hosts, []string{want}) {
			t.Errorf("host %q: got %q, %v; want %q", in, got.Hosts, err, want)
		}
	}
	for _, in := range []string{
		"", "*", "**", "*.", "**.", "*example.com", "*.*.example.com", "***.example.com", "api.*.example.com",
		"*.com", "**.co.uk", "*.github.io", "**.internal", "*.localhost", "*.192.0.2.1", "*.[2001:db8::1]:443",
		"example.com:0", "example.com:65536", "example.com:x", "example.com:",
		"https://example.com", "example.com/path", "user@example.com",
		"a..b", ".example.com", "exa mple.com", "a.com,b.com", "a.com b.com",
		"[::1", "[example.com]:443", "fe80::1%eth0", "[fe80::1%25eth0]:443",
		"example.com:443:1", "ex\x00ample.com", "bücher.example",
		strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 130) + "com",
		"SECRETXYZ*.example.com",
	} {
		c := base
		c.Hosts = []string{in}
		_, err := ValidateCustom(c)
		if err == nil {
			t.Errorf("host %q is valid", in)
			continue
		}
		if strings.Contains(err.Error(), "SECRETXYZ") {
			t.Errorf("host %q: the error quotes the host: %v", in, err)
		}
	}

	for _, env := range [][]string{{"TOK"}, {"_X"}, {"A1", "B_2"}, {"STRIPE_API_KEY"}, {"OPENAI_API_KEY"}, {"PATHX"}, {"XLD_A"}} {
		c := base
		c.Env = env
		if got, err := ValidateCustom(c); err != nil || !slices.Equal(got.Env, env) {
			t.Errorf("env %q: %v, %v", env, got.Env, err)
		}
	}
	c := base
	c.Env = []string{"A", "B", "A"}
	if got, err := ValidateCustom(c); err != nil || !slices.Equal(got.Env, []string{"A", "B"}) {
		t.Errorf("duplicate env: %v, %v", got.Env, err)
	}
	for _, env := range []string{
		"", "tok", "1A", "A-B", "A.B", "A B", "PATH", "HOME", "SSH_AUTH_SOCK",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "SSL_CERT_FILE",
		"SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE",
		"GIT_SSL_CAINFO", "SANDPIT", "SANDPIT_SANDBOX", "SANDPITX", "LD_PRELOAD",
		"LD_", strings.Repeat("A", 129), "SECRETXYZé",
	} {
		c := base
		c.Env = []string{"OK", env}
		_, err := ValidateCustom(c)
		if err == nil {
			t.Errorf("env %q is valid", env)
			continue
		}
		if strings.Contains(err.Error(), "SECRETXYZ") {
			t.Errorf("env %q: the error quotes the variable: %v", env, err)
		}
		if !strings.Contains(err.Error(), "guest variable 2") {
			t.Errorf("env %q: the error does not give the position: %v", env, err)
		}
	}
	c = base
	c.Env = make([]string, MaxCustomEnv+1)
	for i := range c.Env {
		c.Env[i] = "V" + strconv.Itoa(i)
	}
	if _, err := ValidateCustom(c); err == nil {
		t.Error("too many variables are valid")
	}

	// With no variables, the name gives the variable.
	for name, want := range map[string]string{"tok": "TOK", "stripe-key": "STRIPE_KEY", "a.b_c": "A_B_C"} {
		c := base
		c.Name, c.Env = name, nil
		if got, err := ValidateCustom(c); err != nil || !slices.Equal(got.Env, []string{want}) {
			t.Errorf("name %q: env %v, %v; want %s", name, got.Env, err, want)
		}
	}
	for _, name := range []string{"1tok", "path", "sandpit-x", "ld_preload"} {
		c := base
		c.Name, c.Env = name, nil
		if _, err := ValidateCustom(c); err == nil {
			t.Errorf("name %q with no variables is valid", name)
		}
	}

	for _, p := range []string{"", "sk_live_", "a.b~c-d_", strings.Repeat("x", MaxCustomPrefix)} {
		c := base
		c.Prefix = p
		if got, err := ValidateCustom(c); err != nil || got.Prefix != p {
			t.Errorf("prefix %q: %q, %v", p, got.Prefix, err)
		}
	}
	for _, p := range []string{strings.Repeat("x", MaxCustomPrefix+1), "a/b", "a b", "a%b", "a+b", "a\"b", "é", "SECRETXYZ="} {
		c := base
		c.Prefix = p
		_, err := ValidateCustom(c)
		if err == nil {
			t.Errorf("prefix %q is valid", p)
		} else if strings.Contains(err.Error(), "SECRETXYZ") {
			t.Errorf("prefix %q: the error quotes it: %v", p, err)
		}
	}

	for _, n := range []string{"", "bad name", "-x", "anthropic", "aws", "github", strings.Repeat("n", 129)} {
		c := base
		c.Name = n
		if _, err := ValidateCustom(c); err == nil {
			t.Errorf("name %q is valid", n)
		}
	}
	for _, s := range []string{"", "system", "bad scope"} {
		c := base
		c.Scope = s
		if _, err := ValidateCustom(c); err == nil {
			t.Errorf("scope %q is valid", s)
		}
	}
	c = base
	c.Scope = "my-sandbox"
	if _, err := ValidateCustom(c); err != nil {
		t.Errorf("sandbox scope: %v", err)
	}
}

func TestValidateCustomValue(t *testing.T) {
	for _, v := range []string{"", "1234567", "  1234567 \n", "\t\t\t\t\t\t\t\t\t"} {
		err := ValidateCustomValue([]byte(v))
		if err == nil {
			t.Errorf("value %q is valid", v)
		} else if v != "" && strings.TrimSpace(v) != "" && strings.Contains(err.Error(), strings.TrimSpace(v)) {
			t.Errorf("the error quotes the value: %v", err)
		}
	}
	for _, v := range []string{"12345678", " 12345678\n", realCustom} {
		if err := ValidateCustomValue([]byte(v)); err != nil {
			t.Errorf("value %q: %v", v, err)
		}
	}
}

func TestCustomStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "custom-secrets.json")
	s, err := OpenCustomStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 0 {
		t.Fatal("a new store has definitions")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open made the file: %v", err)
	}
	put := func(c Custom) Custom {
		t.Helper()
		got, err := s.Put(c)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	a := put(Custom{Scope: "global", Name: "tok", Hosts: []string{"API.example.com"}, Prefix: DefaultCustomPrefix})
	if !slices.Equal(a.Hosts, []string{"api.example.com"}) || !slices.Equal(a.Env, []string{"TOK"}) || a.UpdatedAt.IsZero() {
		t.Errorf("Put = %+v", a)
	}
	put(Custom{Scope: "my-sandbox", Name: "tok", Hosts: []string{"other.example.com"}, Env: []string{"TOK"}})
	put(Custom{Scope: "my-sandbox", Name: "db", Hosts: []string{"192.0.2.1:5432"}, Env: []string{"DB_PASS"}})
	put(Custom{Scope: "other", Name: "x", Hosts: []string{"x.example.com"}})

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", fi.Mode().Perm())
	}
	if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
		t.Errorf("folder mode %v, want 0700", di.Mode().Perm())
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Errorf("the folder has %d files, want only the file: a temporary file stays", len(ents))
	}

	got, ok := s.Get("my-sandbox", "tok")
	if !ok || !slices.Equal(got.Hosts, []string{"other.example.com"}) {
		t.Errorf("Get = %+v, %v", got, ok)
	}
	// Get returns a copy.
	got.Env[0] = "CHANGED"
	if again, _ := s.Get("my-sandbox", "tok"); again.Env[0] != "TOK" {
		t.Error("a change of the result of Get changed the store")
	}
	if _, ok := s.Get("global", "db"); ok {
		t.Error("Get found a definition of another scope")
	}
	var names []string
	for _, c := range s.List() {
		names = append(names, c.Scope+"/"+c.Name)
	}
	if want := []string{"global/tok", "my-sandbox/db", "my-sandbox/tok", "other/x"}; !slices.Equal(names, want) {
		t.Errorf("List = %v, want %v", names, want)
	}

	// A variable of another definition in the same scope.
	if _, err := s.Put(Custom{Scope: "my-sandbox", Name: "db2", Hosts: []string{"h.example"}, Env: []string{"X", "DB_PASS"}}); err == nil || !strings.Contains(err.Error(), "guest variable 2") {
		t.Errorf("Put with a variable of the same scope: %v", err)
	}
	// The same variable in another scope, and a new definition of the
	// same name, are allowed.
	put(Custom{Scope: "global", Name: "db2", Hosts: []string{"h.example"}, Env: []string{"DB_PASS"}})
	put(Custom{Scope: "my-sandbox", Name: "db", Hosts: []string{"192.0.2.1:5433"}, Env: []string{"DB_PASS", "PGPASSWORD"}})
	// A definition that is not valid does not change the store.
	before := s.List()
	if _, err := s.Put(Custom{Scope: "global", Name: "tok", Hosts: []string{"*.com"}}); err == nil {
		t.Error("Put with a host that is not valid works")
	}
	if !slices.EqualFunc(before, s.List(), customEqual) {
		t.Error("a refused Put changed the store")
	}

	// The file has the definitions in their normal form, and opens again.
	s2, err := OpenCustomStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(s.List(), s2.List(), customEqual) {
		t.Errorf("the file gives %+v, want %+v", s2.List(), s.List())
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"version": 1`) || strings.Contains(string(raw), "value") {
		t.Errorf("file:\n%s", raw)
	}

	if ok, err := s.Delete("global", "tok"); !ok || err != nil {
		t.Errorf("Delete = %v, %v", ok, err)
	}
	if ok, err := s.Delete("global", "tok"); ok || err != nil {
		t.Errorf("Delete again = %v, %v", ok, err)
	}
	if n, err := s.DeleteScope("my-sandbox"); n != 2 || err != nil {
		t.Errorf("DeleteScope = %d, %v", n, err)
	}
	if n, err := s.DeleteScope("my-sandbox"); n != 0 || err != nil {
		t.Errorf("DeleteScope again = %d, %v", n, err)
	}
	s3, err := OpenCustomStore(path)
	if err != nil {
		t.Fatal(err)
	}
	names = names[:0]
	for _, c := range s3.List() {
		names = append(names, c.Scope+"/"+c.Name)
	}
	if want := []string{"global/db2", "other/x"}; !slices.Equal(names, want) {
		t.Errorf("after the deletes the file has %v, want %v", names, want)
	}

	// A nil store has no definitions.
	var nilStore *CustomStore
	if nilStore.List() != nil {
		t.Error("nil List")
	}
	if _, ok := nilStore.Get("global", "tok"); ok {
		t.Error("nil Get")
	}
	if _, err := nilStore.Put(a); err == nil {
		t.Error("nil Put works")
	}
	if ok, err := nilStore.Delete("global", "tok"); ok || err != nil {
		t.Error("nil Delete")
	}
	if n, err := nilStore.DeleteScope("global"); n != 0 || err != nil {
		t.Error("nil DeleteScope")
	}
	// The zero value works in memory.
	var zero CustomStore
	if _, err := zero.Put(a); err != nil {
		t.Errorf("zero value Put: %v", err)
	}
}

func customEqual(a, b Custom) bool {
	return a.Scope == b.Scope && a.Name == b.Name && slices.Equal(a.Hosts, b.Hosts) && slices.Equal(a.Places, b.Places) && slices.Equal(a.Env, b.Env) &&
		a.Prefix == b.Prefix && a.UpdatedAt.Equal(b.UpdatedAt)
}

func TestCustomStoreLimit(t *testing.T) {
	s, _ := OpenCustomStore("")
	for i := range MaxCustomSecrets {
		if _, err := s.Put(Custom{Scope: "global", Name: "s" + strconv.Itoa(i), Hosts: []string{"h.example"}, Env: []string{"V" + strconv.Itoa(i)}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Put(Custom{Scope: "global", Name: "one-more", Hosts: []string{"h.example"}, Env: []string{"X"}}); err == nil {
		t.Error("Put over the limit works")
	}
	// A new definition of a name that exists is not over the limit.
	if _, err := s.Put(Custom{Scope: "global", Name: "s0", Hosts: []string{"h2.example"}, Env: []string{"V0"}}); err != nil {
		t.Error(err)
	}
}

func TestCustomStoreDamagedFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, data := range map[string]string{
		"syntax":  `{"version":1,"secrets":[{"scope":"global","name":"SECRETXYZ"`,
		"type":    `{"version":1,"secrets":"SECRETXYZ"}`,
		"version": `{"version":2,"secrets":[]}`,
		"empty":   ``,
	} {
		p := write(name, data, 0o600)
		_, err := OpenCustomStore(p)
		if err == nil {
			t.Errorf("%s: a damaged file opens", name)
		} else if strings.Contains(err.Error(), "SECRETXYZ") {
			t.Errorf("%s: the error quotes the file: %v", name, err)
		}
	}

	// Definitions that are not valid are ignored. A mode that is too
	// wide is corrected.
	p := write("mixed", `{"version":1,"secrets":[
		{"scope":"global","name":"ok","host":"api.example.com","env":["OK"],"prefix":"p-"},
		{"scope":"global","name":"wild","host":"**","env":["W"]},
		{"scope":"global","name":"anthropic","host":"a.example","env":["A"]},
		{"scope":"global","name":"badenv","host":"a.example","env":["PATH"]},
		{"scope":"system","name":"sys","host":"a.example","env":["S"]},
		{"scope":"global","name":"pre","host":"a.example","env":["P"],"prefix":"a/b"}
	]}`, 0o644)
	s, err := OpenCustomStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if list := s.List(); len(list) != 1 || list[0].Name != "ok" || list[0].Prefix != "p-" {
		t.Errorf("List = %+v", list)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}

	// A folder, and a file that is too large.
	if _, err := OpenCustomStore(dir); err == nil {
		t.Error("a folder opens")
	}
	big := filepath.Join(dir, "big")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxCustomFile + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := OpenCustomStore(big); err == nil {
		t.Error("a file that is too large opens")
	}
}

func TestEnsureCustom(t *testing.T) {
	cs, _ := OpenCustomStore("")
	put := func(c Custom) {
		t.Helper()
		if _, err := cs.Put(c); err != nil {
			t.Fatal(err)
		}
	}
	put(Custom{Scope: "global", Name: "tok", Hosts: []string{customHost}, Prefix: DefaultCustomPrefix})
	put(Custom{Scope: "global", Name: "both", Hosts: []string{"global.example"}, Env: []string{"BOTH"}, Prefix: "g-"})
	put(Custom{Scope: "my-sandbox", Name: "both", Hosts: []string{"local.example"}, Env: []string{"BOTH"}, Prefix: "l-"})
	put(Custom{Scope: "my-sandbox", Name: "mine", Hosts: []string{"mine.example"}, Prefix: ""})
	put(Custom{Scope: "other", Name: "theirs", Hosts: []string{"theirs.example"}})

	sb := newTestSandbox(t)
	services := slices.Clone(sb.Bindings)
	if !sb.EnsureCustom(cs) {
		t.Fatal("EnsureCustom added nothing")
	}
	if !slices.EqualFunc(sb.Bindings[:len(services)], services, bindingEqual) {
		t.Error("EnsureCustom changed a service binding")
	}
	got := map[string]string{}
	for _, b := range sb.Bindings[len(services):] {
		if !b.Custom || b.Vars != nil {
			t.Errorf("binding %+v", b)
		}
		got[b.Service] = b.Placeholder
	}
	if len(got) != 3 || got["theirs"] != "" {
		t.Fatalf("custom bindings %v, want tok, both and mine", got)
	}
	if !customPlaceholderRE.MatchString(got["tok"]) {
		t.Errorf("tok placeholder %q", got["tok"])
	}
	// The definition of the sandbox scope wins.
	if !regexp.MustCompile(`^l-[A-Za-z0-9]{32}$`).MatchString(got["both"]) {
		t.Errorf("both placeholder %q, want the prefix of the sandbox scope", got["both"])
	}
	if !regexp.MustCompile(`^[A-Za-z0-9]{32}$`).MatchString(got["mine"]) {
		t.Errorf("mine placeholder %q", got["mine"])
	}

	// A second call adds nothing and keeps the placeholders.
	before := slices.Clone(sb.Bindings)
	if sb.EnsureCustom(cs) {
		t.Error("the second EnsureCustom changed the bindings")
	}
	if !slices.EqualFunc(before, sb.Bindings, bindingEqual) {
		t.Error("the second EnsureCustom changed a placeholder")
	}

	// A new definition with the same prefix keeps the placeholder. A new
	// prefix gives a new placeholder, in a copy of the slice.
	put(Custom{Scope: "global", Name: "tok", Hosts: []string{"new.example.com"}, Prefix: DefaultCustomPrefix})
	if sb.EnsureCustom(cs) {
		t.Error("a new host changed the bindings")
	}
	put(Custom{Scope: "global", Name: "tok", Hosts: []string{customHost}, Prefix: "sk_live_"})
	shared := sb.Bindings
	if !sb.EnsureCustom(cs) {
		t.Error("a new prefix did not change the binding")
	}
	if p := customPlaceholder(t, sb, "tok"); !regexp.MustCompile(`^sk_live_[A-Za-z0-9]{32}$`).MatchString(p) {
		t.Errorf("new placeholder %q", p)
	}
	if !slices.EqualFunc(shared, before, bindingEqual) {
		t.Error("EnsureCustom changed the slice of the caller")
	}
	if customPlaceholder(t, sb, "mine") != got["mine"] {
		t.Error("the new prefix changed another placeholder")
	}

	// A removed definition keeps its binding.
	if _, err := cs.Delete("my-sandbox", "mine"); err != nil {
		t.Fatal(err)
	}
	if sb.EnsureCustom(cs) || customPlaceholder(t, sb, "mine") != got["mine"] {
		t.Error("a removed definition changed the bindings")
	}

	// Other sandboxes and other cases.
	other := &Sandbox{Name: "other"}
	other.EnsureCustom(cs)
	var names []string
	for _, b := range other.Bindings {
		names = append(names, b.Service)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"both", "theirs", "tok"}) {
		t.Errorf("other sandbox bindings %v", names)
	}
	if sb.EnsureCustom(nil) || (*Sandbox)(nil).EnsureCustom(cs) {
		t.Error("EnsureCustom with nil changed something")
	}
	// The custom bindings never show in the service functions.
	store := newTestStore(t, allSecrets())
	_ = store.Set("global", "tok", []byte(realCustom))
	if slices.Contains(sb.Services(store), "tok") {
		t.Error("Services lists a custom secret")
	}
	if _, ok := sb.Env(store)["TOK"]; ok {
		t.Error("Env has a custom variable")
	}
	if sb.EnsureServices([]string{"tok"}) {
		t.Error("EnsureServices added an unknown service")
	}
}

func bindingEqual(a, b Binding) bool {
	if a.Service != b.Service || a.Placeholder != b.Placeholder || a.Custom != b.Custom || len(a.Vars) != len(b.Vars) {
		return false
	}
	for k, v := range a.Vars {
		if b.Vars[k] != v {
			return false
		}
	}
	return true
}

func TestEnvWith(t *testing.T) {
	sb, store, cs, _ := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	env := sb.EnvWith(store, cs)
	if env["TOK"] != ph {
		t.Errorf("TOK = %q, want the placeholder", env["TOK"])
	}
	for k, v := range sb.Env(store) {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if got := sb.EnvWith(store, nil); len(got) != len(sb.Env(store)) {
		t.Error("EnvWith with no lookup has other variables")
	}

	// A custom variable wins over a service variable. The sandbox scope
	// wins over the global scope.
	put := func(c Custom, value string) {
		t.Helper()
		if _, err := cs.Put(c); err != nil {
			t.Fatal(err)
		}
		if err := store.Set(c.Scope, c.Name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	put(Custom{Scope: "global", Name: "oai", Hosts: []string{"proxy.example"}, Env: []string{"OPENAI_API_KEY", "SHARED"}, Prefix: "g-"}, "global-value-123")
	put(Custom{Scope: "my-sandbox", Name: "zz", Hosts: []string{"proxy.example"}, Env: []string{"SHARED"}, Prefix: "l-"}, "local-value-123")
	sb.EnsureCustom(cs)
	env = sb.EnvWith(store, cs)
	if env["OPENAI_API_KEY"] != customPlaceholder(t, sb, "oai") {
		t.Error("the service variable wins over the custom variable")
	}
	if env["SHARED"] != customPlaceholder(t, sb, "zz") {
		t.Error("the global scope wins over the sandbox scope")
	}

	// No value, or a value that is too short: no variable.
	_ = store.Delete("my-sandbox", "zz")
	if env := sb.EnvWith(store, cs); env["SHARED"] != customPlaceholder(t, sb, "oai") {
		t.Errorf("SHARED = %q with no value of zz", env["SHARED"])
	}
	_ = store.Set("global", "tok", []byte(" 1234567 \n"))
	if _, ok := sb.EnvWith(store, cs)["TOK"]; ok {
		t.Error("a short value gives a variable")
	}
}

func TestCustomReplaceHeaders(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	req := guestRequest(t, "GET", "/v1/x", [][2]string{
		{"Host", customHost},
		{"Authorization", "Bearer " + ph},
		{"X-Key", "a " + ph + " b " + ph},
		{"X-Key", "second " + ph},
		{"X-Other", "no placeholder"},
	}, "", customDest)
	prepareOK(t, inj, req, sb, customDest)
	want := map[string][]string{
		"Authorization": {"Bearer " + realCustom},
		"X-Key":         {"a " + realCustom + " b " + realCustom, "second " + realCustom},
		"X-Other":       {"no placeholder"},
	}
	for k, v := range want {
		if !slices.Equal(req.Header[k], v) {
			t.Errorf("%s = %q, want %q", k, req.Header[k], v)
		}
	}

	// Basic auth: in the decoded credentials, with the case of the
	// scheme name kept.
	for _, scheme := range []string{"Basic", "basic"} {
		req = guestRequest(t, "GET", "/", [][2]string{
			{"Authorization", scheme + " " + base64.StdEncoding.EncodeToString([]byte("user:"+ph))},
		}, "", customDest)
		prepareOK(t, inj, req, sb, customDest)
		got := req.Header.Get("Authorization")
		if !strings.HasPrefix(got, scheme+" ") {
			t.Errorf("Authorization %q lost the scheme", got)
			continue
		}
		dec, err := base64.StdEncoding.DecodeString(got[len(scheme)+1:])
		if err != nil || string(dec) != "user:"+realCustom {
			t.Errorf("Basic credentials %q, %v", dec, err)
		}
	}
	// A Basic value that is not valid base64 changes as plain text.
	req = guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Basic !" + ph}}, "", customDest)
	prepareOK(t, inj, req, sb, customDest)
	if got := req.Header.Get("Authorization"); got != "Basic !"+realCustom {
		t.Errorf("Authorization %q", got)
	}
}

func TestCustomHeaderNotValid(t *testing.T) {
	sb, store, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	const bad = "value-with\x01control"
	_ = store.Set("global", "tok", []byte(bad))
	req := guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", customDest)
	m, err := inj.Prepare(req, sb, customDest, true)
	if err == nil || m != nil {
		t.Fatalf("Prepare: misuse %v, err %v", m, err)
	}
	if strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "custom secret tok") {
		t.Errorf("error %v", err)
	}
	// The body can have the value.
	req = guestRequest(t, "POST", "/", [][2]string{{"Content-Type", "text/plain"}}, "k="+ph, customDest)
	prepareOK(t, inj, req, sb, customDest)
	if got := readBody(t, req); got != "k="+bad {
		t.Errorf("body %q", got)
	}
}

func TestCustomReplaceQuery(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	esc := url.QueryEscape(realCustom)
	for _, tc := range []struct{ in, want string }{
		{"key=" + ph, "key=" + esc},
		{"a=1&key=" + ph + "&b=x%20y", "a=1&key=" + esc + "&b=x%20y"},
		{"key=pre:" + ph + ":post/x", "key=pre:" + esc + ":post/x"},
		{"key=" + ph + "&key=" + ph, "key=" + esc + "&key=" + esc},
		// An escaped form is decoded, changed and escaped again.
		{"key=%73" + ph[1:] + "&b=x%20y", "key=" + esc + "&b=x%20y"},
		{"key=a+b+" + ph, "key=a+b+" + esc},
		// A key, and a part with no "=".
		{ph + "=v", esc + "=v"},
		{ph, esc},
		// A bad escape does not change.
		{"key=%zz" + ph, "key=%zz" + ph},
		{"a=b", "a=b"},
	} {
		req := guestRequest(t, "GET", "/p?"+tc.in, nil, "", customDest)
		prepareOK(t, inj, req, sb, customDest)
		if req.URL.RawQuery != tc.want {
			t.Errorf("query %q: got %q, want %q", tc.in, req.URL.RawQuery, tc.want)
		}
		if req.URL.Path != "/p" {
			t.Errorf("path %q", req.URL.Path)
		}
	}
	// The server gets the value.
	req := guestRequest(t, "GET", "/p?key="+ph, nil, "", customDest)
	prepareOK(t, inj, req, sb, customDest)
	if got := req.URL.Query().Get("key"); got != realCustom {
		t.Errorf("decoded key %q", got)
	}
}

func TestCustomPathNotChanged(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	req := guestRequest(t, "GET", "/v1/"+ph+"/x", nil, "", customDest)
	prepareOK(t, inj, req, sb, customDest)
	if req.URL.Path != "/v1/"+ph+"/x" {
		t.Errorf("path %q", req.URL.Path)
	}
}

func TestCustomReplaceBody(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	jsonValue := `cs-REAL \"quote\" \\slash& a+b=c/d`
	formValue := url.QueryEscape(realCustom)
	for _, tc := range []struct{ ct, want string }{
		{"application/json", `{"k":"` + jsonValue + `"}`},
		{"application/json; charset=utf-8", `{"k":"` + jsonValue + `"}`},
		{"Application/JSON", `{"k":"` + jsonValue + `"}`},
		{"application/vnd.api+json", `{"k":"` + jsonValue + `"}`},
		{"application/x-www-form-urlencoded", `{"k":"` + formValue + `"}`},
		{"text/plain", `{"k":"` + realCustom + `"}`},
		{"multipart/form-data; boundary=x", `{"k":"` + realCustom + `"}`},
		{"", `{"k":"` + realCustom + `"}`},
		{"application/json; bad=", `{"k":"` + jsonValue + `"}`},
	} {
		body := `{"k":"` + ph + `"}`
		var hdr [][2]string
		if tc.ct != "" {
			hdr = append(hdr, [2]string{"Content-Type", tc.ct})
		}
		req := guestRequest(t, "POST", "/", hdr, body, customDest)
		prepareOK(t, inj, req, sb, customDest)
		if req.ContentLength != int64(len(tc.want)) {
			t.Errorf("%s: ContentLength %d, want %d", tc.ct, req.ContentLength, len(tc.want))
		}
		if got := req.Header.Get("Content-Length"); got != strconv.Itoa(len(tc.want)) {
			t.Errorf("%s: Content-Length header %q", tc.ct, got)
		}
		if got := readBody(t, req); got != tc.want {
			t.Errorf("%s: body %q, want %q", tc.ct, got, tc.want)
		}
		// GetBody gives the same body again.
		if req.GetBody == nil {
			t.Errorf("%s: no GetBody", tc.ct)
			continue
		}
		b, _ := req.GetBody()
		if again, _ := io.ReadAll(b); string(again) != tc.want {
			t.Errorf("%s: GetBody %q", tc.ct, again)
		}
	}

	// The body of a request with an escape in it parses.
	req := guestRequest(t, "POST", "/", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}}, "a=1&k="+ph, customDest)
	prepareOK(t, inj, req, sb, customDest)
	if err := req.ParseForm(); err != nil || req.PostForm.Get("k") != realCustom {
		t.Errorf("form k = %q, %v", req.PostForm.Get("k"), err)
	}

	// A compressed body does not change.
	for _, ce := range []string{"gzip", "identity, br", "x-custom"} {
		req = guestRequest(t, "POST", "/", [][2]string{{"Content-Encoding", ce}}, "k="+ph, customDest)
		prepareOK(t, inj, req, sb, customDest)
		if got := readBody(t, req); got != "k="+ph || req.ContentLength != int64(len("k="+ph)) {
			t.Errorf("%s: body %q, length %d", ce, got, req.ContentLength)
		}
	}
	req = guestRequest(t, "POST", "/", [][2]string{{"Content-Encoding", "identity"}}, "k="+ph, customDest)
	prepareOK(t, inj, req, sb, customDest)
	if got := readBody(t, req); got != "k="+realCustom {
		t.Errorf("identity body %q", got)
	}
}

func TestCustomLargeBody(t *testing.T) {
	sb, store, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	// The placeholder crosses the read size of the stream.
	body := strings.Repeat("x", maxReplaceBuffer-10) + ph + strings.Repeat("y", readSize) + ph
	want := strings.Repeat("x", maxReplaceBuffer-10) + realCustom + strings.Repeat("y", readSize) + realCustom
	req := guestRequest(t, "POST", "/", [][2]string{{"Content-Type", "text/plain"}}, body, customDest)
	req.Body = io.NopCloser(iotest.HalfReader(req.Body))
	prepareOK(t, inj, req, sb, customDest)
	if req.ContentLength != -1 || req.Header.Get("Content-Length") != "" {
		t.Errorf("ContentLength %d, header %q; want an unknown length", req.ContentLength, req.Header.Get("Content-Length"))
	}
	if got := readBody(t, req); got != want {
		t.Errorf("large body: %d bytes, want %d", len(got), len(want))
	}
	if n := inj.replace.inUse(sb.Name); n != 0 {
		t.Errorf("a streamed body holds %d bytes", n)
	}

	// A value with the length of the placeholder keeps the length.
	same := strings.Repeat("S", len(ph))
	_ = store.Set("global", "tok", []byte(same))
	req = guestRequest(t, "POST", "/", nil, body, customDest)
	prepareOK(t, inj, req, sb, customDest)
	if req.ContentLength != int64(len(body)) {
		t.Errorf("same length: ContentLength %d, want %d", req.ContentLength, len(body))
	}
	if got := readBody(t, req); got != strings.ReplaceAll(body, ph, same) {
		t.Error("same length: body not replaced")
	}
	_ = store.Set("global", "tok", []byte(realCustom))

	// An unknown length.
	req = guestRequest(t, "POST", "/", nil, "", customDest)
	req.Body = io.NopCloser(strings.NewReader("a " + ph))
	req.ContentLength = -1
	prepareOK(t, inj, req, sb, customDest)
	if req.ContentLength != -1 {
		t.Errorf("unknown length: ContentLength %d", req.ContentLength)
	}
	if got := readBody(t, req); got != "a "+realCustom {
		t.Errorf("unknown length: body %q", got)
	}
}

func TestCustomBodyBudget(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	body := "k=" + ph
	want := "k=" + realCustom

	// A buffered body holds its room until the request ends.
	ctx, cancel := context.WithCancel(context.Background())
	req := guestRequest(t, "POST", "/", nil, body, customDest).WithContext(ctx)
	prepareOK(t, inj, req, sb, customDest)
	if n := inj.replace.inUse(sb.Name); n != int64(len(want)) {
		t.Errorf("%d bytes in use, want %d", n, len(want))
	}
	cancel()
	deadline := testDeadline(t)
	for inj.replace.inUse(sb.Name) != 0 {
		deadline()
	}

	// With no room left, the body is streamed.
	got := inj.replace.take(sb.Name, maxSandboxReplaceBody)
	if got != maxSandboxReplaceBody {
		t.Fatalf("took %d", got)
	}
	req = guestRequest(t, "POST", "/", nil, body, customDest)
	prepareOK(t, inj, req, sb, customDest)
	if req.ContentLength != -1 {
		t.Errorf("ContentLength %d with no room", req.ContentLength)
	}
	if b := readBody(t, req); b != want {
		t.Errorf("body %q", b)
	}
	inj.replace.give(sb.Name, got)

	// With no end of the context, the room comes back when the body is
	// closed.
	req = guestRequest(t, "POST", "/", nil, body, customDest)
	prepareOK(t, inj, req, sb, customDest)
	if n := inj.replace.inUse(sb.Name); n == 0 {
		t.Error("no room in use")
	}
	_ = readBody(t, req)
	req.Body.Close()
	if n := inj.replace.inUse(sb.Name); n != 0 {
		t.Errorf("%d bytes in use after Close", n)
	}

	// A body that ends early is an error, and gives its room back.
	req = guestRequest(t, "POST", "/", nil, body, customDest)
	req.Body = io.NopCloser(strings.NewReader(body[:5]))
	if _, err := inj.Prepare(req, sb, customDest, true); err == nil {
		t.Error("a short body works")
	}
	// A body that is longer than its length is streamed.
	req = guestRequest(t, "POST", "/", nil, body, customDest)
	req.Body = io.NopCloser(strings.NewReader(body + body))
	prepareOK(t, inj, req, sb, customDest)
	if b := readBody(t, req); b != want+want {
		t.Errorf("long body %q", b)
	}
	req.Body.Close()
	if n := inj.replace.inUse(sb.Name); n != 0 {
		t.Errorf("%d bytes in use after the errors", n)
	}
}

func testDeadline(t *testing.T) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5e9)
	t.Cleanup(cancel)
	return func() {
		select {
		case <-ctx.Done():
			t.Fatal("timeout")
		default:
		}
	}
}

// TestCustomThroughTransport sends changed requests to a real server, and
// checks the length and the body that the server gets.
func TestCustomThroughTransport(t *testing.T) {
	type got struct {
		length int64
		te     []string
		body   string
		query  string
		auth   string
	}
	ch := make(chan got, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- got{r.ContentLength, r.TransferEncoding, string(b), r.URL.Query().Get("key"), r.Header.Get("Authorization")}
		w.Write([]byte("echo " + string(b)))
	}))
	defer srv.Close()

	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	for _, size := range []int{10, maxReplaceBuffer + 1} {
		body := strings.Repeat("b", size) + ph
		want := strings.Repeat("b", size) + realCustom
		req, err := http.NewRequest("POST", srv.URL+"/?key="+ph, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+ph)
		prepareOK(t, inj, req, sb, customDest)
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		vals, _ := inj.Load(sb)
		vals.ScrubResponse(resp)
		echo, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		g := <-ch
		if g.body != want || g.query != realCustom || g.auth != "Bearer "+realCustom {
			t.Errorf("size %d: the server got a body of %d bytes, query %q, auth %q", size, len(g.body), g.query, g.auth)
		}
		if size <= maxReplaceBuffer && (g.length != int64(len(want)) || g.te != nil) {
			t.Errorf("size %d: length %d, transfer encoding %v; want the exact length", size, g.length, g.te)
		}
		if size > maxReplaceBuffer && (g.length != -1 || !slices.Equal(g.te, []string{"chunked"})) {
			t.Errorf("size %d: length %d, transfer encoding %v; want chunked", size, g.length, g.te)
		}
		// The echo of the server is scrubbed.
		if string(echo) != "echo "+body {
			t.Errorf("size %d: the echo was not scrubbed", size)
		}
	}
}

func TestCustomMisuse(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	check := func(name string, r *http.Request, host string, tls, real bool, where string) {
		t.Helper()
		m, err := inj.Prepare(r, sb, host, tls)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if m == nil && where == "body" {
			_, err := io.ReadAll(r.Body)
			if !errors.As(err, &m) {
				t.Fatalf("%s: body read error %v, want a misuse", name, err)
			}
		}
		if m == nil {
			t.Fatalf("%s: no misuse", name)
		}
		if m.Service != "tok" || !m.Custom || m.Real != real || m.Where != where {
			t.Errorf("%s: misuse %+v", name, m)
		}
		msg := m.Error()
		if !strings.Contains(msg, "custom secret tok") || strings.Contains(msg, ph) || strings.Contains(msg, realCustom) {
			t.Errorf("%s: error %q", name, msg)
		}
	}
	const other = "example.net:443"
	check("header", guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", other), other, true, false, "header")
	check("basic", guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("u:"+ph))}}, "", other), other, true, false, "header")
	check("query", guestRequest(t, "GET", "/?k="+ph, nil, "", other), other, true, false, "query")
	check("path", guestRequest(t, "GET", "/"+ph, nil, "", other), other, true, false, "url")
	check("body", guestRequest(t, "POST", "/", nil, "k="+ph, other), other, true, false, "body")
	check("real value", guestRequest(t, "GET", "/", [][2]string{{"X-Key", "Bearer " + realCustom}}, "", other), other, true, true, "header")
	check("real value in the body", guestRequest(t, "POST", "/", nil, realCustom, other), other, true, true, "body")
	// A built-in service host.
	check("service host", guestRequest(t, "POST", "/v1/messages", [][2]string{{"X-Key", ph}}, "", "api.anthropic.com:443"), "api.anthropic.com:443", true, false, "header")
	// Plain HTTP to the host of the secret: no value goes in clear text.
	check("plain HTTP", guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", customHost+":80"), customHost+":80", false, false, "header")
	// A subdomain is another host.
	check("subdomain", guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", "x."+customHost+":443"), "x."+customHost+":443", true, false, "header")

	// The placeholders of the services are misuse at the custom host.
	req := guestRequest(t, "GET", "/", [][2]string{{"X-Key", placeholder(sb, "openai")}}, "", customDest)
	if m, err := inj.Prepare(req, sb, customDest, true); err != nil || m == nil || m.Service != "openai" || m.Custom {
		t.Errorf("service placeholder at the custom host: %+v, %v", m, err)
	}
}

func TestCustomPort(t *testing.T) {
	sb, _, cs, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	if _, err := cs.Put(Custom{Scope: "global", Name: "tok", Hosts: []string{customHost + ":8443"}, Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	req := guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", customHost+":8443")
	prepareOK(t, inj, req, sb, customHost+":8443")
	if req.Header.Get("X-Key") != realCustom {
		t.Error("the port of the host did not get the value")
	}
	req = guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", customDest)
	if m, err := inj.Prepare(req, sb, customDest, true); err != nil || m == nil || !m.Custom {
		t.Errorf("another port: %+v, %v", m, err)
	}
	if !inj.Bound(sb, customHost+":8443") || inj.Bound(sb, customDest) {
		t.Error("Bound does not follow the port")
	}
}

func TestCustomBoundAndLookup(t *testing.T) {
	sb, store, cs, inj := customSetup(t)
	if !inj.Bound(sb, customDest) {
		t.Error("the custom host is not bound")
	}
	if inj.Bound(sb, "example.net:443") {
		t.Error("another host is bound")
	}
	if NewInjector(store).Bound(sb, customDest) {
		t.Error("an injector with no lookup binds the custom host")
	}
	if NewInjectorWith(store, (*CustomStore)(nil)).Bound(sb, customDest) {
		t.Error("an injector with a nil store binds the custom host")
	}
	// A new host has an effect at once.
	if _, err := cs.Put(Custom{Scope: "global", Name: "tok", Hosts: []string{"new.example"}, Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	if inj.Bound(sb, customDest) || !inj.Bound(sb, "new.example:443") {
		t.Error("the new host has no effect")
	}
	// A new value has an effect at once.
	ph := customPlaceholder(t, sb, "tok")
	_ = store.Set("global", "tok", []byte("second-value-123"))
	req := guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", "new.example:443")
	prepareOK(t, inj, req, sb, "new.example:443")
	if req.Header.Get("X-Key") != "second-value-123" {
		t.Errorf("X-Key %q", req.Header.Get("X-Key"))
	}
	// No value: not bound, and the request does not change.
	_ = store.Delete("global", "tok")
	if inj.Bound(sb, "new.example:443") {
		t.Error("bound with no value")
	}
	req = guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", "new.example:443")
	prepareOK(t, inj, req, sb, "new.example:443")
	if req.Header.Get("X-Key") != ph {
		t.Error("the request changed with no value")
	}
	// A store error.
	if !NewInjectorWith(failStore{}, cs).Bound(sb, "new.example:443") {
		t.Error("a store error does not decrypt")
	}
	if _, err := NewInjectorWith(failStore{}, cs).Load(&Sandbox{Name: "x", Bindings: []Binding{{Service: "tok", Placeholder: ph, Custom: true}}}); err == nil {
		t.Error("Load with a store error works")
	}
	// A sandbox scope definition wins over the global one, with the
	// value of its own scope.
	if _, err := cs.Put(Custom{Scope: "my-sandbox", Name: "tok", Hosts: []string{"local.example"}, Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	_ = store.Set("global", "tok", []byte(realCustom))
	if inj.Bound(sb, "local.example:443") {
		t.Error("the sandbox definition is bound with the global value")
	}
	_ = store.Set("my-sandbox", "tok", []byte("local-value-123"))
	if !inj.Bound(sb, "local.example:443") || inj.Bound(sb, "new.example:443") {
		t.Error("the sandbox definition does not win")
	}
}

// fakeLookup returns definitions that the store would refuse.
type fakeLookup []Custom

func (f fakeLookup) Get(scope, name string) (Custom, bool) {
	for _, c := range f {
		if c.Scope == scope && c.Name == name {
			return c, true
		}
	}
	return Custom{}, false
}

func (f fakeLookup) List() []Custom { return f }

// TestCustomLookupNotValid checks that a definition that is not valid
// never binds a host, also when it does not come from a CustomStore.
func TestCustomLookupNotValid(t *testing.T) {
	store := newTestStore(t, map[string]string{"wild": realCustom, "ok": realCustom})
	look := fakeLookup{
		{Scope: "global", Name: "wild", Hosts: []string{"**"}, Env: []string{"WILD"}},
		{Scope: "global", Name: "ok", Hosts: []string{customHost}, Env: []string{"OK", "PATH"}},
		{Scope: "global", Name: "anthropic", Hosts: []string{customHost}, Env: []string{"A"}},
	}
	sb := &Sandbox{Name: "s1"}
	if sb.EnsureCustom(look) || len(sb.Bindings) != 0 {
		t.Errorf("bindings for definitions that are not valid: %+v", sb.Bindings)
	}
	sb.Bindings = []Binding{{Service: "wild", Placeholder: "sandpit-cs-x", Custom: true}, {Service: "ok", Placeholder: "sandpit-cs-y", Custom: true}}
	inj := NewInjectorWith(store, look)
	for _, h := range []string{"evil.example:443", customDest} {
		if inj.Bound(sb, h) {
			t.Errorf("%s is bound", h)
		}
	}
	if env := sb.EnvWith(store, look); len(env) != 0 {
		t.Errorf("env %v", env)
	}

	// A definition of the sandbox scope that is not valid does not hide
	// the valid definition of the global scope.
	look = fakeLookup{
		{Scope: "global", Name: "both", Hosts: []string{customHost}, Env: []string{"BOTH"}, Prefix: "g-"},
		{Scope: "s1", Name: "both", Hosts: []string{"**"}, Env: []string{"BOTH"}, Prefix: "l-"},
	}
	if err := store.Set("global", "both", []byte(realCustom)); err != nil {
		t.Fatal(err)
	}
	sb = &Sandbox{Name: "s1"}
	if !sb.EnsureCustom(look) || len(sb.Bindings) != 1 || !strings.HasPrefix(sb.Bindings[0].Placeholder, "g-") {
		t.Errorf("bindings %+v, want the binding of the global definition", sb.Bindings)
	}
	inj = NewInjectorWith(store, look)
	if !inj.Bound(sb, customDest) || inj.Bound(sb, "evil.example:443") {
		t.Error("the global definition does not bind its host")
	}
}

func TestCustomScrubAndRedact(t *testing.T) {
	sb, _, _, inj := customSetup(t)
	ph := customPlaceholder(t, sb, "tok")
	vals, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	body := "a " + realCustom + " b"
	resp := &http.Response{
		StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"X-Echo": {realCustom}},
		Body:          io.NopCloser(iotest.OneByteReader(strings.NewReader(body))),
		ContentLength: int64(len(body)),
	}
	vals.ScrubResponse(resp)
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "a "+ph+" b" || resp.Header.Get("X-Echo") != ph {
		t.Errorf("scrubbed body %q, header %q", got, resp.Header.Get("X-Echo"))
	}
	// The escaped forms that the proxy writes are scrubbed too.
	jsonForm, formForm := string(escapeValue([]byte(realCustom), escapeJSON)), url.QueryEscape(realCustom)
	body = `{"j":"` + jsonForm + `","f":"` + formForm + `"}`
	resp = &http.Response{StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
	vals.ScrubResponse(resp)
	got, _ = io.ReadAll(resp.Body)
	if string(got) != `{"j":"`+ph+`","f":"`+ph+`"}` {
		t.Errorf("escaped forms: scrubbed body %q", got)
	}
	// They are misuse at other hosts.
	for _, f := range []string{jsonForm, formForm} {
		r := guestRequest(t, "GET", "/", [][2]string{{"X-Leak", f}}, "", "example.net:443")
		if m, err := inj.Prepare(r, sb, "example.net:443", true); err != nil || m == nil || !m.Real || !m.Custom {
			t.Errorf("escaped form to another host: %+v, %v", m, err)
		}
	}
	for _, s := range []string{"x " + ph + " y", "x " + realCustom + " y", "x " + strings.ToUpper(ph), "x " + jsonForm, "x " + formForm} {
		if r := vals.Redact(s); strings.Contains(r, ph) || strings.Contains(r, realCustom) || !strings.Contains(r, Redacted) {
			t.Errorf("Redact = %q", r)
		}
	}
	if r := inj.Redact(sb, "host "+ph+".example"); strings.Contains(r, ph) {
		t.Errorf("Redact = %q", r)
	}
}

// TestCustomBeforeSigV4 checks the order of Prepare: the custom
// replacement changes the body first, and the signature covers the
// changed body.
func TestCustomBeforeSigV4(t *testing.T) {
	sb, store := awsSandbox(t, awsToken)
	cs, _ := OpenCustomStore("")
	if _, err := cs.Put(Custom{Scope: "global", Name: "tok", Hosts: []string{awsHost}, Places: CustomPlaces(), Env: []string{"TOK"}, Prefix: DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	_ = store.Set("global", "tok", []byte(realCustom))
	sb.EnsureCustom(cs)
	ph := customPlaceholder(t, sb, "tok")
	inj := NewInjectorWith(store, cs)
	b := awsBinding(t, sb)
	req := bedrockRequest(t, context.Background(), b, `{"k":"`+ph+`"}`)
	prepareOK(t, inj, req, sb, awsDest)
	w := wire(t, req)
	if err := verifySigV4Wire(w, awsSecret); err != nil {
		t.Error(err)
	}
	r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(w)))
	if err != nil {
		t.Fatal(err)
	}
	if got := readBody(t, r); got != `{"k":"cs-REAL \"quote\" \\slash& a+b=c/d"}` {
		t.Errorf("signed body %q", got)
	}
	// A placeholder of another binding is still a misuse.
	req = bedrockRequest(t, context.Background(), b, `{"k":"`+ph+`","o":"`+placeholder(sb, "anthropic")+`"}`)
	if m, err := inj.Prepare(req, sb, awsDest, true); err != nil || m == nil || m.Service != "anthropic" {
		t.Errorf("Prepare: misuse %v, err %v", m, err)
	}
}

// TestCustomWithServiceOwner checks a custom secret for the host of a
// built-in service: the service writes its header first, and the custom
// secret replaces its placeholder in the other places.
func TestCustomWithServiceOwner(t *testing.T) {
	store := newTestStore(t, allSecrets())
	cs, _ := OpenCustomStore("")
	if _, err := cs.Put(Custom{Scope: "global", Name: "org", Hosts: []string{"api.openai.com"}, Places: CustomPlaces(), Env: []string{"OPENAI_ORG"}, Prefix: "org-"}); err != nil {
		t.Fatal(err)
	}
	_ = store.Set("global", "org", []byte("org-REALORGANISATION"))
	sb := newTestSandbox(t)
	sb.EnsureCustom(cs)
	ph := customPlaceholder(t, sb, "org")
	inj := NewInjectorWith(store, cs)
	req := guestRequest(t, "POST", "/v1/chat", [][2]string{
		{"Authorization", "Bearer " + placeholder(sb, "openai")},
		{"OpenAI-Organization", ph},
		{"Content-Type", "application/json"},
	}, `{"user":"`+ph+`"}`, "api.openai.com:443")
	prepareOK(t, inj, req, sb, "api.openai.com:443")
	if req.Header.Get("Authorization") != "Bearer "+realOpenAI || req.Header.Get("OpenAI-Organization") != "org-REALORGANISATION" {
		t.Errorf("headers %v", req.Header)
	}
	if got := readBody(t, req); got != `{"user":"org-REALORGANISATION"}` {
		t.Errorf("body %q", got)
	}
}

func FuzzReplaceQuery(f *testing.F) {
	const ph = "sandpit-cs-PPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPP"
	f.Add("key="+ph, realCustom)
	f.Add("a=1&key="+ph+"&b=x%20y", "plain-value")
	f.Add("key=%73andpit-cs-PPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPP+x", "a b")
	f.Add(ph+"&"+ph+"=", "k=v&x")
	f.Add("key=%zz"+ph+";x=1", "%41")
	f.Add("&&="+ph+"==", "\x00\xff")
	f.Fuzz(func(t *testing.T, raw, real string) {
		// A real value is never empty: it has at least MinCustomValue
		// bytes.
		if real == "" || strings.Contains(real, ph) || len(raw) > 4096 || len(real) > 256 {
			return
		}
		m := newMatcher([]string{ph})
		repl := [][]byte{[]byte(real)}
		out := replaceQuery(raw, m, repl)

		in := strings.Split(raw, "&")
		got := strings.Split(out, "&")
		if len(in) != len(got) {
			t.Fatalf("the query has %d parts, want %d", len(got), len(in))
		}
		for i, part := range in {
			k, v, eq := strings.Cut(part, "=")
			has := func(s string) bool {
				d, err := url.QueryUnescape(s)
				return err == nil && strings.Contains(d, ph)
			}
			if !has(k) && !has(v) && got[i] != part {
				t.Fatalf("part %d changed with no placeholder: %q to %q", i, part, got[i])
			}
			// Each key and value that decodes decodes to the input with
			// the placeholder replaced.
			gk, gv, geq := strings.Cut(got[i], "=")
			if eq != geq {
				t.Fatalf("part %d: the '=' changed: %q to %q", i, part, got[i])
			}
			for _, x := range [][2]string{{k, gk}, {v, gv}} {
				d, err := url.QueryUnescape(x[0])
				if err != nil {
					if x[0] != x[1] {
						t.Fatalf("part %d: a text that does not decode changed: %q to %q", i, x[0], x[1])
					}
					continue
				}
				gd, err := url.QueryUnescape(x[1])
				if err != nil || gd != strings.ReplaceAll(d, ph, real) {
					t.Fatalf("part %d: %q decodes to %q, %v; want %q", i, x[1], gd, err, strings.ReplaceAll(d, ph, real))
				}
			}
		}
		// The decoded query is the decoded input with the placeholder
		// replaced. The test reads the parts in order, because two keys
		// can be the same after the replacement, and their values must
		// then stay in the order of the query.
		if _, err := url.ParseQuery(raw); err != nil {
			return
		}
		want := map[string][]string{}
		for _, part := range strings.Split(raw, "&") {
			if part == "" {
				continue
			}
			k, v, _ := strings.Cut(part, "=")
			dk, err := url.QueryUnescape(k)
			if err != nil {
				t.Fatal(err)
			}
			dv, err := url.QueryUnescape(v)
			if err != nil {
				t.Fatal(err)
			}
			nk := strings.ReplaceAll(dk, ph, real)
			want[nk] = append(want[nk], strings.ReplaceAll(dv, ph, real))
		}
		have, err := url.ParseQuery(out)
		if err != nil {
			t.Fatalf("the changed query does not parse: %v", err)
		}
		if len(have) != len(want) {
			t.Fatalf("decoded %v, want %v", have, want)
		}
		for k, vs := range want {
			if !slices.Equal(have[k], vs) {
				t.Fatalf("key %q: %q, want %q", k, have[k], vs)
			}
		}
	})
}

func FuzzReplaceHeader(f *testing.F) {
	const ph = "sandpit-cs-PPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPP"
	f.Add("Bearer "+ph, realCustom)
	f.Add("Basic "+base64.StdEncoding.EncodeToString([]byte("u:"+ph)), "value-12345")
	f.Add("basic !!"+ph, "x\r\ny")
	f.Add(ph+ph, "")
	f.Add("BASIC  "+base64.StdEncoding.EncodeToString([]byte(ph))+" ", "\x00")
	f.Add(ph+"\x0e", "a")
	f.Fuzz(func(t *testing.T, hv, real string) {
		if len(hv) > 4096 || len(real) > 256 {
			return
		}
		m := newMatcher([]string{ph})
		h := http.Header{"X": {hv}}
		err := replaceHeader(h, m, [][]byte{[]byte(real)}, func(string) string { return "tok" })
		got := h.Get("X")
		if dec := basicAuth(hv); strings.Contains(dec, ph) {
			// The Basic path: the decoded credentials change.
			if err != nil || !strings.HasPrefix(got, hv[:6]) {
				t.Fatalf("Basic %q: %q, %v", hv, got, err)
			}
			nd, derr := base64.StdEncoding.DecodeString(got[6:])
			if derr != nil || string(nd) != strings.ReplaceAll(dec, ph, real) {
				t.Fatalf("Basic %q: decoded %q, %v", hv, nd, derr)
			}
			return
		}
		want := strings.ReplaceAll(hv, ph, real)
		if !httpguts.ValidHeaderFieldValue(want) && want != hv {
			if err == nil {
				t.Fatalf("no error for a value that is not valid: %q", want)
			}
			if got != hv {
				t.Fatalf("the value changed on an error: %q", got)
			}
			if len(real) >= MinCustomValue && strings.Contains(err.Error(), real) {
				t.Fatal("the error has the value")
			}
			return
		}
		if err != nil || got != want {
			t.Fatalf("%q: %q, %v; want %q", hv, got, err, want)
		}
	})
}
