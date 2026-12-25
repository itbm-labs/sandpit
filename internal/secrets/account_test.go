package secrets

import (
	"slices"
	"strings"
	"testing"
)

func TestAccountScopes(t *testing.T) {
	for _, n := range []string{"work", "a", "0", "team-b", strings.Repeat("a", MaxAccountName)} {
		if !ValidAccount(n) {
			t.Errorf("account %q is not valid", n)
		}
		s := AccountScope(n)
		if got, ok := ScopeAccount(s); !ok || got != n || !ValidName(s) || ScopeSandbox(s) != "" {
			t.Errorf("scope %q gives the account %q, %v", s, got, ok)
		}
		if ScopeFlag(s) != " --account "+n || ScopeText(s) != "account "+n {
			t.Errorf("scope %q: %q, %q", s, ScopeFlag(s), ScopeText(s))
		}
	}
	for _, n := range []string{"", "-a", "Work", "a_b", "a.b", "a b", "a/b", strings.Repeat("a", MaxAccountName+1)} {
		if ValidAccount(n) {
			t.Errorf("account %q is valid", n)
		}
		if a, ok := ScopeAccount(AccountScope(n)); ok || a != "" {
			t.Errorf("the scope of the account %q is valid", n)
		}
	}
	for scope, want := range map[string][3]string{
		ScopeGlobal:  {"", "", "global scope"},
		ScopeSystem:  {"", "", "system scope"},
		"my-sandbox": {"my-sandbox", " --sandbox my-sandbox", "scope my-sandbox"},
	} {
		if a, ok := ScopeAccount(scope); ok || a != "" {
			t.Errorf("scope %s gives the account %q, %v", scope, a, ok)
		}
		if got := [3]string{ScopeSandbox(scope), ScopeFlag(scope), ScopeText(scope)}; got != want {
			t.Errorf("scope %s: %q, want %q", scope, got, want)
		}
	}
}

func TestLookupScopes(t *testing.T) {
	x := NewAccounts()
	in := map[string]string{"github": "work"}
	x.Set("box", in)
	in["github"] = "changed"
	s := NewHelperStore(NewMemory(), HelperOptions{Runner: &fakeRunner{}, Accounts: x})
	check := func(sandbox, name string, want ...string) {
		t.Helper()
		if got := LookupScopes(s, sandbox, name); !slices.Equal(got, want) {
			t.Errorf("%s/%s: scopes %q, want %q", sandbox, name, got, want)
		}
	}
	check("box", "github", "box", "account_work")
	check("box", "anthropic", "box", "global")
	check("other", "github", "other", "global")
	check("global", "github", "global")
	check("system", "github", "global")
	check("account_work", "github", "global")
	check("", "github", "global")
	x.Set("box", nil)
	check("box", "github", "box", "global")
	if got := LookupScopes(NewMemory(), "box", "github"); !slices.Equal(got, []string{"box", "global"}) {
		t.Errorf("a store with no accounts: %q", got)
	}
}
