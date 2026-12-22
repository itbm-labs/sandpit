package oauth

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStateMintGenerations(t *testing.T) {
	s, err := OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := LookupProvider("anthropic")
	tok := sampleToken()
	var gens []GuestTokens
	for i := 0; i < 5; i++ {
		g, err := s.Mint("sb1", "anthropic", tok, a)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(g.Access, "sk-ant-oat01-"+PlaceholderMark) || !strings.HasPrefix(g.Refresh, "sk-ant-ort01-"+PlaceholderMark) || g.ID != "" {
			t.Fatalf("Mint gave %+v", g)
		}
		if !g.ExpiresAt.Equal(tok.ExpiresAt) || !reflect.DeepEqual(g.Scopes, tok.Scopes) || g.Account != tok.Account {
			t.Fatalf("Mint did not keep the record values: %+v", g)
		}
		for _, v := range g.Placeholders() {
			if strings.Contains(v, testAccess) || strings.Contains(v, testRefresh) {
				t.Fatal("a placeholder has a real token in it")
			}
		}
		gens = append(gens, g)
	}
	cur, ok := s.Current("sb1", "anthropic")
	if !ok || !reflect.DeepEqual(cur, gens[4]) {
		t.Fatalf("Current = %+v, %v", cur, ok)
	}
	// The current generation and the 2 earlier ones are known; the older
	// ones are not.
	for i, g := range gens {
		kind, ok := s.Lookup("sb1", "anthropic", g.Access)
		if want := i >= 5-Generations; ok != want || (ok && kind != TokenAccess) {
			t.Errorf("generation %d access: Lookup = %q, %v; want %v", i, kind, ok, want)
		}
		kind, ok = s.Lookup("sb1", "anthropic", g.Refresh)
		if want := i >= 5-Generations; ok != want || (ok && kind != TokenRefresh) {
			t.Errorf("generation %d refresh: Lookup = %q, %v; want %v", i, kind, ok, want)
		}
	}
	if got := s.Known("sb1", "anthropic"); len(got) != 2*Generations {
		t.Fatalf("Known has %d placeholders", len(got))
	}
	// A placeholder works only for its own sandbox and service.
	if _, ok := s.Lookup("sb2", "anthropic", gens[4].Access); ok {
		t.Error("the placeholder of sb1 works for sb2")
	}
	if _, ok := s.Lookup("sb1", "openai", gens[4].Access); ok {
		t.Error("the placeholder of anthropic works for openai")
	}
	if _, ok := s.Lookup("sb1", "anthropic", ""); ok {
		t.Error("an empty placeholder is known")
	}
	if _, ok := s.Lookup("sb1", "anthropic", gens[4].Access[:len(gens[4].Access)-1]); ok {
		t.Error("a prefix of a placeholder is known")
	}
	if _, ok := s.Lookup("sb1", "anthropic", testAccess); ok {
		t.Error("the real token is known as a placeholder")
	}
	if _, ok := s.Current("sb2", "anthropic"); ok {
		t.Error("Current of a sandbox with no placeholders is set")
	}
}

func TestStateMintKeepRefresh(t *testing.T) {
	s, err := OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	p := mustProvider(t, ProviderGoogle)
	tok := Token{Provider: ProviderGoogle, AccessToken: "ya29.real", RefreshToken: "1//real", ExpiresAt: time.Now().Add(time.Hour)}
	g1, err := s.mint("box", "google", tok, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(g1.Access, "ya29."+PlaceholderMark) || !strings.HasPrefix(g1.Refresh, "1//"+PlaceholderMark) {
		t.Fatal("the placeholders do not have the forms of google")
	}
	g2, err := s.mint("box", "google", tok, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if g2.Refresh != g1.Refresh || g2.Access == g1.Access {
		t.Error("mint with keepRefresh must keep the refresh placeholder and make a new access placeholder")
	}
	g3, err := s.Mint("box", "google", tok, p)
	if err != nil {
		t.Fatal(err)
	}
	if g3.Refresh == g1.Refresh {
		t.Error("Mint kept the refresh placeholder")
	}
	// A record with no refresh token gets no refresh placeholder.
	g4, err := s.mint("box", "google", Token{Provider: ProviderGoogle, AccessToken: "ya29.real"}, p, true)
	if err != nil || g4.Refresh != "" {
		t.Errorf("a record with no refresh token: refresh placeholder set %v, %v", g4.Refresh != "", err)
	}
}

func TestStateJWTPlaceholders(t *testing.T) {
	s, _ := OpenState("")
	o, _ := LookupProvider("openai")
	exp := time.Now().Add(time.Hour).Truncate(time.Second).UTC()
	tok := Token{
		Provider:     "openai",
		AccessToken:  makeJWT(t, map[string]any{"exp": exp.Unix(), "scp": "x"}),
		RefreshToken: "rt_REALREFRESH",
		IDToken:      makeJWT(t, map[string]any{"email": "dev@example.com", "exp": exp.Unix()}),
		ExpiresAt:    exp,
	}
	g, err := s.Mint("sb", "openai", tok, o)
	if err != nil {
		t.Fatal(err)
	}
	if !IsPlaceholderJWT(g.Access) || !IsPlaceholderJWT(g.ID) {
		t.Fatalf("the openai placeholders are not JWTs: %+v", g)
	}
	if got, ok := JWTExpiry(g.Access); !ok || !got.Equal(exp) {
		t.Fatalf("the exp claim of the placeholder = %v, %v", got, ok)
	}
	if AccountFromIDToken(g.ID).Email != "dev@example.com" {
		t.Fatal("the ID placeholder lost the email claim")
	}
	if strings.Contains(g.Refresh, "REALREFRESH") || !strings.HasPrefix(g.Refresh, PlaceholderMark) {
		t.Fatalf("refresh placeholder = %q", g.Refresh)
	}
	if k, ok := s.Lookup("sb", "openai", g.ID); !ok || k != TokenID {
		t.Fatalf("Lookup of the ID placeholder = %q, %v", k, ok)
	}
	// An access token that is not a JWT gets a normal placeholder.
	tok.AccessToken = "opaque-access"
	g, err = s.Mint("sb", "openai", tok, o)
	if err != nil || IsPlaceholderJWT(g.Access) || !strings.HasPrefix(g.Access, PlaceholderMark) {
		t.Fatalf("opaque access token: %+v, %v", g, err)
	}
}

func TestStatePersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "oauth-placeholders.json")
	s, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("OpenState made the file before a change")
	}
	a, _ := LookupProvider("anthropic")
	o, _ := LookupProvider("openai")
	tok := sampleToken()
	g1, err := s.Mint("sb1", "anthropic", tok, a)
	if err != nil {
		t.Fatal(err)
	}
	g2, _ := s.Mint("sb1", "anthropic", tok, a)
	otok := Token{Provider: "openai", AccessToken: makeJWT(t, map[string]any{"exp": 2000000000})}
	g3, _ := s.Mint("sb2", "openai", otok, o)

	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("the state file has mode %v", st.Mode().Perm())
	}
	if dst, _ := os.Stat(filepath.Dir(path)); runtime.GOOS != "windows" && dst.Mode().Perm() != 0o700 {
		t.Fatalf("the state folder has mode %v", dst.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	for _, secret := range []string{testAccess, testRefresh} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("the state file has a real token")
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("the state folder has %d entries, want only the state file", len(entries))
	}

	s2, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if cur, ok := s2.Current("sb1", "anthropic"); !ok || !reflect.DeepEqual(cur, g2) {
		t.Fatalf("Current after reopen = %+v, want %+v", cur, g2)
	}
	if k, ok := s2.Lookup("sb1", "anthropic", g1.Refresh); !ok || k != TokenRefresh {
		t.Fatal("an earlier generation is lost after reopen")
	}
	want := append(append(g1.Placeholders(), g2.Placeholders()...), g3.Access)
	slices.Sort(want)
	if got := s2.KnownAll(); !slices.Equal(got, want) {
		t.Fatalf("KnownAll = %v, want %v", got, want)
	}
	if got := s2.KnownSandbox("sb2"); !slices.Equal(got, []string{g3.Access}) {
		t.Fatalf("KnownSandbox = %v", got)
	}
	if got := s2.Services("sb1"); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("Services = %v", got)
	}

	// ForgetService and Forget are saved.
	if err := s2.ForgetService("sb1", "anthropic"); err != nil {
		t.Fatal(err)
	}
	if err := s2.ForgetService("sb1", "anthropic"); err != nil {
		t.Fatal(err)
	}
	if err := s2.Forget("nothing"); err != nil {
		t.Fatal(err)
	}
	s3, _ := OpenState(path)
	if _, ok := s3.Current("sb1", "anthropic"); ok {
		t.Fatal("ForgetService was not saved")
	}
	if got := s3.Services("sb1"); len(got) != 0 {
		t.Fatalf("Services after ForgetService = %v", got)
	}
	if _, ok := s3.Current("sb2", "openai"); !ok {
		t.Fatal("ForgetService removed another sandbox")
	}
	if err := s3.Forget("sb2"); err != nil {
		t.Fatal(err)
	}
	s4, _ := OpenState(path)
	if got := s4.KnownAll(); len(got) != 0 {
		t.Fatalf("KnownAll after Forget = %v", got)
	}
}

func TestStateFileErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, data := range map[string]string{
		"broken.json":  `{"version":1,`,
		"version.json": `{"version":2,"sandboxes":{}}`,
		"array.json":   `[]`,
	} {
		if _, err := OpenState(write(name, data)); err == nil {
			t.Errorf("%s: OpenState passed", name)
		}
	}
	// Bad entries are left out; good ones stay.
	g := generation{Access: "ok-access", Refresh: "ok-refresh"}
	sf := stateFile{Version: stateVersion, Sandboxes: map[string]map[string][]generation{
		"good":    {"anthropic": {g, g, g, g, g}, "bad name!": {g}, "empty": {}},
		"../evil": {"anthropic": {g}},
		"badgen":  {"anthropic": {{Access: ""}, {Access: "has space"}, {Access: "x", Scopes: make([]string, maxScopes+1)}}},
	}}
	b, _ := json.Marshal(sf)
	s, err := OpenState(write("mixed.json", string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.KnownAll(); !slices.Equal(got, []string{"ok-access", "ok-refresh"}) {
		t.Fatalf("KnownAll = %v", got)
	}
	if got := s.Known("good", "anthropic"); len(got) != 2*Generations {
		t.Fatalf("Known = %d placeholders, want %d", len(got), 2*Generations)
	}
	if got := s.Services("badgen"); len(got) != 0 {
		t.Fatalf("Services of a sandbox with only bad generations = %v", got)
	}
	// An oversize file is refused.
	big := filepath.Join(dir, "big.json")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxStateFile + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := OpenState(big); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("oversize file: %v", err)
	}
}

func TestStateMintErrors(t *testing.T) {
	s, _ := OpenState("")
	a, _ := LookupProvider("anthropic")
	if _, err := s.Mint("bad name", "anthropic", sampleToken(), a); err == nil {
		t.Error("Mint with a bad sandbox name passed")
	}
	if _, err := s.Mint("sb", "", sampleToken(), a); err == nil {
		t.Error("Mint with no service passed")
	}
	if _, err := s.Mint("sb", "anthropic", Token{Provider: "anthropic"}, a); err == nil {
		t.Error("Mint of a token with no access token passed")
	}
	if got := s.KnownAll(); len(got) != 0 {
		t.Fatalf("a failed Mint changed the state: %v", got)
	}
}

func TestStateSaveErrorKeepsState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "oauth-placeholders.json")
	s, _ := OpenState(path)
	a, _ := LookupProvider("anthropic")
	g, err := s.Mint("sb", "anthropic", sampleToken(), a)
	if err != nil {
		t.Fatal(err)
	}
	// A folder with a file in it at the path of the state file makes the
	// rename fail, also for root.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mint("sb", "anthropic", sampleToken(), a); err == nil {
		t.Fatal("Mint passed when the save failed")
	}
	if _, err := s.Mint("other", "anthropic", sampleToken(), a); err == nil {
		t.Fatal("Mint of a new sandbox passed when the save failed")
	}
	if err := s.Forget("sb"); err == nil {
		t.Fatal("Forget passed when the save failed")
	}
	if err := s.ForgetService("sb", "anthropic"); err == nil {
		t.Fatal("ForgetService passed when the save failed")
	} else if strings.Contains(err.Error(), g.Access) {
		t.Fatal("the error has a placeholder")
	}
	if cur, ok := s.Current("sb", "anthropic"); !ok || !reflect.DeepEqual(cur, g) {
		t.Fatalf("a failed save changed the state: %+v", cur)
	}
	if got := s.Services("other"); len(got) != 0 {
		t.Fatalf("a failed Mint left a sandbox: %v", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("a failed save left %d entries in the folder", len(entries))
	}
}

func TestStateConcurrent(t *testing.T) {
	s, _ := OpenState(filepath.Join(t.TempDir(), "s.json"))
	a, _ := LookupProvider("anthropic")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sb := fmt.Sprintf("sb%d", i%3)
			for j := 0; j < 10; j++ {
				g, err := s.Mint(sb, "anthropic", sampleToken(), a)
				if err != nil {
					t.Error(err)
					return
				}
				s.Lookup(sb, "anthropic", g.Access)
				s.Known(sb, "anthropic")
				s.KnownAll()
				if j == 5 {
					_ = s.ForgetService(sb, "anthropic")
				}
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 3; i++ {
		if got := s.Known(fmt.Sprintf("sb%d", i), "anthropic"); len(got) > 2*Generations {
			t.Fatalf("sb%d has %d placeholders", i, len(got))
		}
	}
}
