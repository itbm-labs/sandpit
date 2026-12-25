package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPresetSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	e, err := NewEngine(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if e.PresetSaved() {
		t.Error("no file: saved")
	}
	for text, want := range map[string]bool{
		"":                    false,
		"rules: []\n":         false,
		"default:\n":          false,
		"default: balanced\n": true,
		"default: nope\n":     true,
		"{":                   true, // SetPreset gives the error.
		"- x\n":               true,
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := e.PresetSaved(); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := e.SetPreset(PresetBalanced); err != nil || !e.PresetSaved() {
		t.Errorf("after SetPreset: %v, %v", err, e.PresetSaved())
	}
	if e, err = NewEngine(Options{}); err != nil || !e.PresetSaved() {
		t.Errorf("an engine with no file: %v", err)
	}
}
