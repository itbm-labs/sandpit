package agentdef

import (
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/hosttest"
)

func TestKitFile(t *testing.T) {
	list := []Kit{
		{Ref: "ghcr.io/acme/agent:1", Args: map[string]string{"region": "eu", "flag": "true", "n": "012"}},
		{Ref: "oci-layout:" + hosttest.Path("/srv/kits/tools") + ":2"},
	}
	text, err := KitFile("acme", "Acme: an agent # 1", list)
	if err != nil {
		t.Fatal(err)
	}
	d := mustParse(t, text)
	if d.Name != "acme" || d.Description != "Acme: an agent # 1" || !reflect.DeepEqual(d.Kits, list) {
		t.Errorf("definition %+v of\n%s", d, text)
	}
	if !strings.HasPrefix(text, "version: 1\nname: acme\n") {
		t.Errorf("text:\n%s", text)
	}
	if _, err := KitFile("claude", "", list); err == nil || !strings.Contains(err.Error(), "claude") {
		t.Errorf("a kit for a built-in agent: %v", err)
	}
	if _, err := KitFile("Bad Name", "", list); err == nil {
		t.Error("a bad name: no error")
	}
}

func TestKitName(t *testing.T) {
	for ref, want := range map[string]string{
		"ghcr.io/acme/acme_agent:1.2":              "acme-agent",
		"docker.io/acme/Kit@sha256:0123456789abcd": "kit",
		"localhost:5000/kit":                       "kit",
		"oci-layout:/srv/kits/my.kit:2":            "my-kit",
		"oci-layout:/srv/kits/tools/":              "tools",
		`oci-layout:C:\srv\kits\my.kit:2`:          "my-kit",
		"kit":                                      "kit",
		"acme/--__":                                "",
		"acme/9lives":                              "",
		"acme/" + strings.Repeat("a", 40):          strings.Repeat("a", MaxName),
		"acme/" + strings.Repeat("a", 31) + "-bcd": strings.Repeat("a", 31),
		"": "",
	} {
		if got := KitName(ref); got != want {
			t.Errorf("KitName(%q) = %q, want %q", ref, got, want)
		}
	}
}
