package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReference checks that docs/cli.md agrees with the command tree. Set
// SANDPIT_UPDATE_DOCS=1 to write the file again (make docs).
func TestReference(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteReference(&buf, NewRootCommand(Deps{})); err != nil {
		t.Fatal(err)
	}
	// A URL of an option is a form or an example, and not a link.
	for line := range strings.Lines(buf.String()) {
		if strings.HasPrefix(line, "| `--") && strings.Contains(line, " https://host[") {
			t.Errorf("the page has a link to a host that does not exist: %s", line)
		}
	}
	path := filepath.Join("..", "..", "docs", "cli.md")
	if os.Getenv("SANDPIT_UPDATE_DOCS") == "1" {
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run make docs)", path, err)
	}
	if !bytes.Equal(got, buf.Bytes()) {
		t.Fatalf("%s is out of date: run make docs", path)
	}
}
