package officialtemplates

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

// A lock file that the recipe cannot install is an error.
func TestLockErrors(t *testing.T) {
	tp, _ := Lookup("pi")
	fl, err := tp.Files()
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSuffix(tp.Dockerfile(), "Dockerfile") + lockName
	if _, ok := fl[name]; !ok {
		t.Fatalf("no file %s in %v", name, fl)
	}
	const main = lockModules + "@earendil-works/pi-coding-agent"
	for what, change := range map[string]func(lf map[string]any, pkgs map[string]any){
		"another format":  func(lf, _ map[string]any) { lf["lockfileVersion"] = 2 },
		"no main package": func(_, pkgs map[string]any) { delete(pkgs, main) },
		"another version": func(_, pkgs map[string]any) { pkgs[main].(map[string]any)["version"] = "0.0.1" },
		"other checksum": func(_, pkgs map[string]any) {
			pkgs[main].(map[string]any)["integrity"] = "sha512-" + strings.Repeat("A", 86) + "=="
		},
		"another registry": func(_, pkgs map[string]any) { pkgs[main].(map[string]any)["resolved"] = "https://example.com/x.tgz" },
		"for one system":   func(_, pkgs map[string]any) { pkgs[main].(map[string]any)["os"] = []string{"darwin"} },
		"a link":           func(_, pkgs map[string]any) { pkgs[lockModules+"x"] = map[string]any{"link": true, "resolved": "../x"} },
		"outside":          func(_, pkgs map[string]any) { pkgs["../"+lockModules+"x"] = pkgs[main] },
	} {
		var lf map[string]any
		if err := json.Unmarshal(fl[name], &lf); err != nil {
			t.Fatal(err)
		}
		change(lf, lf["packages"].(map[string]any))
		b, err := json.Marshal(lf)
		if err != nil {
			t.Fatal(err)
		}
		m := maps.Clone(fl)
		m[name] = b
		if l, err := makeLayer(tp, Platform{Arch: "amd64"}, m); err == nil {
			t.Errorf("%s: %d downloads, no error", what, len(l.Downloads))
		}
	}
	if _, err := makeLayer(tp, Platform{Arch: "amd64"}, fl); err != nil {
		t.Error(err)
	}
}
