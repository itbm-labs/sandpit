package credentials

import (
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

func TestServicesForHost(t *testing.T) {
	for _, c := range []struct {
		host string
		port uint16
		want []string
	}{
		{"openrouter.ai", 443, []string{"openrouter"}},
		{"openrouter.ai", 8443, []string{"openrouter"}},
		{"openrouter.ai.example.com", 443, nil},
		{"models.example.com", 443, nil},
	} {
		if got := ServicesForHost(c.host, c.port); !slices.Equal(got, c.want) {
			t.Errorf("ServicesForHost(%s, %d) = %q, want %q", c.host, c.port, got, c.want)
		}
	}
}

func TestCustomForHost(t *testing.T) {
	store, err := OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Custom{
		{Scope: secrets.ScopeGlobal, Name: "b", Hosts: []string{"models.example.com"}},
		{Scope: secrets.ScopeGlobal, Name: "a", Hosts: []string{"models.example.com:443"}},
		{Scope: "box", Name: "z", Hosts: []string{"models.example.com"}},
		{Scope: "other", Name: "o", Hosts: []string{"models.example.com"}},
		{Scope: secrets.ScopeGlobal, Name: "x", Hosts: []string{"x.example.com"}},
	} {
		if _, err := store.Put(c); err != nil {
			t.Fatal(err)
		}
	}
	names := func(sandbox, host string, port uint16) []string {
		var out []string
		for _, c := range CustomForHost(store, sandbox, host, port) {
			out = append(out, c.Name)
		}
		return out
	}
	for _, c := range []struct {
		sandbox, host string
		port          uint16
		want          []string
	}{
		{"box", "models.example.com", 443, []string{"z", "a", "b"}},
		{"box", "models.example.com", 8443, []string{"z", "b"}},
		{"", "models.example.com", 443, []string{"a", "b"}},
		{"box", "none.example.com", 443, nil},
	} {
		if got := names(c.sandbox, c.host, c.port); !slices.Equal(got, c.want) {
			t.Errorf("%q %s:%d: %q, want %q", c.sandbox, c.host, c.port, got, c.want)
		}
	}
	if got := CustomForHost(nil, "box", "models.example.com", 443); got != nil {
		t.Errorf("no store: %v", got)
	}
}
