package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpoints(t *testing.T) {
	for _, c := range []struct {
		in        string
		run, appl bool
		keep      int
		err       string
	}{
		{"", false, true, 10, ""},
		{"checkpoints: {}\n", false, true, 10, ""},
		{"checkpoints: {before_run: true, before_apply: false, keep: 3}\n", true, false, 3, ""},
		{"checkpoints: {keep: 100}\n", false, true, 100, ""},
		{"checkpoints: {keep: 0}\n", false, true, 10, "checkpoints.keep must be from 1 to 100, not 0"},
		{"checkpoints: {keep: 101}\n", false, true, 10, "checkpoints.keep must be from 1 to 100, not 101"},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(c.in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%q: error %v, want %q", c.in, err, c.err)
		}
		if s.Checkpoints.BeforeRun != c.run || s.CheckpointBeforeApply() != c.appl || s.KeepCheckpoints() != c.keep {
			t.Errorf("%q: before run %t, before apply %t, keep %d", c.in, s.Checkpoints.BeforeRun, s.CheckpointBeforeApply(), s.KeepCheckpoints())
		}
	}
	if n := (Settings{}).KeepCheckpoints(); n != DefaultKeepCheckpoints {
		t.Errorf("zero settings keep %d", n)
	}
}
