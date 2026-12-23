package tokens

import (
	"strings"
	"testing"
)

func TestParseScope(t *testing.T) {
	for _, s := range []Scope{ScopeRead, ScopeRun, ScopeAdmin} {
		got, err := ParseScope(string(s))
		if err != nil || got != s {
			t.Errorf("ParseScope(%q) = %q, %v; want %q", s, got, err, s)
		}
		if !s.Valid() || s.String() != string(s) {
			t.Errorf("scope %q: Valid or String is wrong", s)
		}
	}
	for _, s := range []string{"", "Read", "ADMIN", " run", "run ", "write", "root", "admin\x00", Prefix + strings.Repeat("a", 60)} {
		got, err := ParseScope(s)
		if err == nil {
			t.Errorf("ParseScope(%q) = %q, want an error", s, got)
			continue
		}
		if len(s) > 8 && strings.Contains(err.Error(), s[8:]) {
			t.Errorf("ParseScope(%q): the error shows the input: %v", s, err)
		}
		if Scope(s).Valid() {
			t.Errorf("Scope(%q).Valid() = true", s)
		}
	}
}

func TestScopeAllows(t *testing.T) {
	order := []Scope{ScopeRead, ScopeRun, ScopeAdmin}
	for i, have := range order {
		for j, need := range order {
			if got, want := have.Allows(need), i >= j; got != want {
				t.Errorf("%s.Allows(%s) = %v, want %v", have, need, got, want)
			}
		}
		// An unknown scope fails closed in both places.
		if have.Allows("") || have.Allows("owner") {
			t.Errorf("%s allows an unknown scope", have)
		}
		if Scope("").Allows(have) || Scope("owner").Allows(have) || Scope("Admin").Allows(have) {
			t.Errorf("an unknown scope allows %s", have)
		}
	}
}
