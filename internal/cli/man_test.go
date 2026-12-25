package cli

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// manPages writes the man pages of root and returns their texts by file name.
func manPages(t *testing.T, root *cobra.Command) map[string]string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "man1")
	if err := WriteManPages(dir, root, "1.2.3", time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{}
	for _, e := range files {
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		z, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(z)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if !z.ModTime.IsZero() || z.Name != "" {
			t.Errorf("%s has the time %v and the name %q in its header", e.Name(), z.ModTime, z.Name)
		}
		pages[e.Name()] = string(b)
	}
	return pages
}

// TestManPages checks that each command has a page, and that the top page has
// the commands, the global options and the exit codes.
func TestManPages(t *testing.T) {
	root := NewRootCommand(Deps{})
	pages := manPages(t, root)
	n := 0
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		n++
		name := strings.ReplaceAll(c.CommandPath(), " ", "-") + ".1.gz"
		if !strings.Contains(pages[name], "\n.SH NAME\n") {
			t.Errorf("%s has no page %s", c.CommandPath(), name)
		}
		for _, sub := range c.Commands() {
			if visible(sub) && sub.Name() != "help" {
				walk(sub)
			}
		}
	}
	walk(root)
	if len(pages) != n {
		t.Errorf("%d pages for %d commands", len(pages), n)
	}
	top := pages["sandpit.1.gz"]
	for _, want := range []string{
		`.TH SANDPIT 1 "2023-11-14" "Sandpit 1.2.3" "Sandpit Manual"`,
		`\fBsandpit\-run\fR(1)`, `.B \-\-format STRING`, ".SH EXIT STATUS\n.TP\n.B 0\n", ".B 125\nA Sandpit error",
	} {
		if !strings.Contains(top, want) {
			t.Errorf("sandpit.1 does not have %q", want)
		}
	}
	if logs := pages["sandpit-logs.1.gz"]; !strings.Contains(logs, "$ sandpit logs claude\\-my\\-app\n") ||
		!strings.Contains(logs, ".nf\n  agent   the output of the agent session") {
		t.Errorf("sandpit-logs.1:\n%s", logs)
	}
}

// TestManPageText checks that a text cannot become a command of troff.
func TestManPageText(t *testing.T) {
	c := &cobra.Command{
		Use: "tool", Short: "Do a thing", Run: func(*cobra.Command, []string) {},
		Long: "First line\n.so /etc/passwd\n'quoted' C:\\new\n\n- one\n- two",
	}
	c.CompletionOptions.DisableDefaultCmd = true
	c.Flags().String("dir", `C:\tmp`, "the `folder`")
	page := manPages(t, c)["tool.1.gz"]
	for _, want := range []string{"\n\\&.so /etc/passwd\n\\&'quoted' C:\\enew\n.PP\n.nf\n\\- one\n\\- two\n.fi\n"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not have %q:\n%s", want, page)
		}
	}
	for l := range strings.Lines(page) {
		if strings.HasPrefix(l, ".so") {
			t.Errorf("a line of the text is a command: %q", l)
		}
	}
}
