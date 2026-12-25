package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/version"
)

func TestCheckDataLayout(t *testing.T) {
	p := testPaths(t)
	if err := os.MkdirAll(p.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := `{"layout":1,"version":"` + version.Version + `"}` + "\n"
	tests := []struct {
		name string
		// content is the layout file before the check; empty is no file.
		content string
		// refused is text of the error; empty is no error.
		refused string
		// logged is text in the log; empty is an empty log.
		logged string
	}{
		{name: "new folder"},
		{name: "same version", content: now},
		{name: "another version", content: `{"layout":1,"version":"0.0.1"}`, logged: "last=0.0.1"},
		{name: "unknown field", content: `{"layout":1,"version":"0.0.1","more":{}}`, logged: "last=0.0.1"},
		{name: "damaged", content: `{"layout":`, logged: "cannot read the layout file"},
		{name: "no layout", content: `{}`, logged: "cannot read the layout file"},
		{name: "too large", content: strings.Repeat(" ", maxLayoutFile) + now, logged: "cannot read the layout file"},
		{name: "newer layout", content: `{"layout":2,"version":"9.8.7"}`, refused: "a newer version of Sandpit (9.8.7) used the data folder " + p.DataDir},
		{name: "newer layout with a bad version", content: `{"layout":2,"version":"\u001b[31m"}`, refused: "a newer version of Sandpit (unknown version)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = os.Remove(p.LayoutFile())
			if tt.content != "" {
				if err := os.WriteFile(p.LayoutFile(), []byte(tt.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var buf bytes.Buffer
			err := checkDataLayout(p, slog.New(slog.NewTextHandler(&buf, nil)))
			got, _ := os.ReadFile(p.LayoutFile())
			if tt.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tt.refused) {
					t.Errorf("error %v, want %q", err, tt.refused)
				}
				if string(got) != tt.content {
					t.Errorf("the check changed the file of the newer version: %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != now {
				t.Errorf("layout file %q, want %q", got, now)
			}
			if !strings.Contains(buf.String(), tt.logged) || (tt.logged == "") != (buf.Len() == 0) {
				t.Errorf("log %q, want %q", buf.String(), tt.logged)
			}
		})
	}

	// The daemon can work with a file that it cannot write.
	t.Run("not writable", func(t *testing.T) {
		if err := os.RemoveAll(p.DataDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.DataDir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := checkDataLayout(p, slog.New(slog.NewTextHandler(&buf, nil))); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "cannot write the layout file") {
			t.Errorf("log %q", buf.String())
		}
	})
}

// TestRunNewerLayout checks that a daemon does not start on the data folder
// of a newer version, and that it changes nothing in the folder.
func TestRunNewerLayout(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := os.MkdirAll(p.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.LayoutFile(), []byte(`{"layout":99,"version":"9.8.7"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), Options{Paths: p})
	if err == nil || !strings.Contains(err.Error(), "a newer version of Sandpit (9.8.7)") {
		t.Fatalf("Run = %v, want an error that names the newer version", err)
	}
	files, err := filepath.Glob(filepath.Join(p.DataDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if b := filepath.Base(f); b != "layout.json" && b != "sandpitd.lock" {
			t.Errorf("the refused daemon made %s", f)
		}
	}
}
