package guestproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateTOMLKeys(t *testing.T) {
	one := func(name, value string) []TOMLKeys {
		return []TOMLKeys{{Path: ".codex/config.toml", Set: map[string]json.RawMessage{name: json.RawMessage(value)}}}
	}
	for _, v := range []string{`"text"`, `""`, `5`, `-5`, `true`, `false`, ` "a" `} {
		if err := ValidateTOMLKeys(one("model", v)); err != nil {
			t.Errorf("the value %s: %v", v, err)
		}
	}
	for _, v := range []string{``, `null`, `1.5`, `{}`, `[]`, `"a`, `1 2`, `99999999999999999999`, "\"\xff\"", `"` + strings.Repeat("a", MaxTOMLValue) + `"`} {
		if err := ValidateTOMLKeys(one("model", v)); err == nil || strings.Contains(err.Error(), "1.5") {
			t.Errorf("the value %.20q: %v", v, err)
		}
	}
	for _, name := range []string{"", "a.b", "a b", "[a]", "a=1", strings.Repeat("a", 200)} {
		if ValidateTOMLKeys(one(name, `1`)) == nil {
			t.Errorf("the key %.20q is valid", name)
		}
	}
	if ValidateTOMLKeys([]TOMLKeys{{Path: "a"}}) == nil {
		t.Error("an item with no keys is valid")
	}
	if ValidateTOMLKeys([]TOMLKeys{{Path: "../a", Set: one("a", `1`)[0].Set}}) == nil {
		t.Error("a path out of the home folder is valid")
	}
	if ValidateTOMLKeys(append(one("a", `1`), one("b", `1`)...)) == nil {
		t.Error("two items with one path are valid")
	}
	if ValidateTOMLKeys(make([]TOMLKeys, MaxTOMLKeyFiles+1)) == nil {
		t.Error("too many items are valid")
	}
}
