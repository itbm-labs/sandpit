package tokens

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// FuzzParseToken checks that Parse accepts only the canonical form of a
// token value, that its errors do not show the value, and that Verify
// accepts only the exact value of a known token.
func FuzzParseToken(f *testing.F) {
	clk := newClock()
	s, err := Open("", clk.Now)
	if err != nil {
		f.Fatal(err)
	}
	tok, known, err := s.Create(CreateOptions{Name: "known", Scope: ScopeRun})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(known)
	f.Add(testValue(tok.ID, 0))
	f.Add(testValue("abcdefghijklmnop", 0xff))
	f.Add("")
	f.Add(Prefix)
	f.Add(known + "=")
	f.Add(known[:len(known)-1])
	f.Add(strings.ToUpper(known))
	f.Add("Bearer " + known)
	f.Add(Prefix + "abcdefghijklmnop_" + strings.Repeat("_", SecretLength))
	f.Add(Prefix + "abcdefghijklmnop_" + strings.Repeat("A", SecretLength-1) + "B")
	f.Add(Prefix + "abcdefghijklmnop_" + strings.Repeat("é", SecretLength/2))
	f.Fuzz(func(t *testing.T, value string) {
		id, secret, err := Parse(value)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Parse error %v does not wrap ErrInvalid", err)
			}
			if id != "" || secret != nil {
				t.Fatal("Parse gave parts with an error")
			}
			if len(value) > len(Prefix)+4 && strings.Contains(err.Error(), value[len(Prefix):]) {
				t.Fatalf("the error shows the value: %v", err)
			}
		} else {
			if len(value) != ValueLength || !validID(id) || len(secret) != secretBytes {
				t.Fatalf("Parse accepted a value with a bad form: id %q, %d secret bytes", id, len(secret))
			}
			if Prefix+id+"_"+secretEncoding.EncodeToString(secret) != value {
				t.Fatal("Parse accepted a value that is not canonical")
			}
		}
		got, err := s.Verify(value)
		switch {
		case value == known:
			if err != nil || got.ID != tok.ID {
				t.Fatalf("Verify of the known value = %+v, %v", got, err)
			}
		case err == nil:
			t.Fatal("Verify accepted a value that is not the known value")
		case !errors.Is(err, ErrInvalid):
			t.Fatalf("Verify error %v does not wrap ErrInvalid", err)
		case got.ID != "":
			t.Fatal("Verify gave a token with an error")
		}
	})
}

// FuzzLoadTokens checks that parseFile does not fail badly on any input,
// and that each file that it accepts gives the same tokens after a write
// and a new read.
func FuzzLoadTokens(f *testing.F) {
	clk := newClock()
	s, err := Open("", clk.Now)
	if err != nil {
		f.Fatal(err)
	}
	// filepath.Abs adds the drive on Windows.
	work, err := filepath.Abs("/srv/work")
	if err != nil {
		f.Fatal(err)
	}
	for _, opts := range []CreateOptions{
		{Name: "run", Scope: ScopeRun, Description: "CI", Roots: []string{work, filepath.Join(work, "src")}},
		{Name: "admin", Scope: ScopeAdmin, ExpiresIn: NoExpiry},
		{Name: "read", Scope: ScopeRead, ExpiresIn: time.Hour},
	} {
		if _, _, err := s.Create(opts); err != nil {
			f.Fatal(err)
		}
	}
	var entries []*entry
	for _, e := range s.byID {
		entries = append(entries, e)
	}
	full, err := formatFile(entries)
	if err != nil {
		f.Fatal(err)
	}
	const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	f.Add(full)
	f.Add([]byte(""))
	f.Add([]byte(`{"version":1,"tokens":[]}`))
	f.Add([]byte(`{"version":1,"tokens":null}`))
	f.Add([]byte(`{"version":2,"tokens":[]}`))
	f.Add([]byte(`{"version":1,"tokens":[{"id":"abcdefghijklmnop","name":"ci","scope":"run","created_at":"2026-01-02T03:04:05+01:00","expires_at":"2026-04-02T03:04:05.5Z","last_used_at":"2026-01-03T00:00:00Z","sha256":"` + hash + `"}]}`))
	f.Add([]byte(`{"version":1,"tokens":[{"id":"abcdefghijklmnop","name":"ci","scope":"run","created_at":"0001-01-01T00:30:00+01:00","sha256":"` + hash + `"}]}`))
	f.Add([]byte(`{"version":1,"tokens":[{"id":"abcdefghijklmnop","name":"qrstuvwxyz234567","scope":"read","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"},{"id":"qrstuvwxyz234567","name":"x","scope":"read","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"}]}`))
	f.Add([]byte(`{"version":1,"tokens":[]} trailing`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > MaxFileSize {
			return
		}
		entries, err := parseFile(data)
		if err != nil {
			return
		}
		if len(entries) > MaxTokens {
			t.Fatalf("parseFile accepted %d tokens", len(entries))
		}
		ids := map[string]bool{}
		names := map[string]bool{}
		for _, e := range entries {
			tk := e.tok
			if !validID(tk.ID) || !validName(tk.Name) || !tk.Scope.Valid() || tk.Ephemeral || tk.CreatedAt.IsZero() {
				t.Fatalf("parseFile accepted a bad token: %+v", tk)
			}
			if len(tk.Roots) > 0 && tk.Scope != ScopeRun || len(tk.Roots) > MaxRoots || len(tk.Description) > MaxDescription {
				t.Fatalf("parseFile accepted bad roots or a bad description: %+v", tk)
			}
			if ids[tk.ID] || names[tk.Name] {
				t.Fatal("parseFile accepted the same ID or name two times")
			}
			ids[tk.ID], names[tk.Name] = true, true
		}
		out, err := formatFile(entries)
		if err != nil {
			t.Fatalf("formatFile of an accepted file: %v", err)
		}
		again, err := parseFile(out)
		if err != nil {
			t.Fatalf("parseFile of a written file: %v", err)
		}
		if len(again) != len(entries) {
			t.Fatalf("the written file has %d tokens, want %d", len(again), len(entries))
		}
		byID := map[string]*entry{}
		for _, e := range again {
			byID[e.tok.ID] = e
		}
		for _, e := range entries {
			g := byID[e.tok.ID]
			if g == nil || !tokensEqual(g.tok, e.tok) || g.hash != e.hash {
				t.Fatalf("a token changed after a write and a read: %+v", e.tok)
			}
		}
	})
}
