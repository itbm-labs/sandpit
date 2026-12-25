// Package errorindex checks docs/error-messages.md against the source: each
// message of the page must still be in a string of the program. When the test
// fails after a change of a message, change the page too.
package errorindex

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const page = "docs/error-messages.md"

// gap stands for a part of a string that the program fills in.
const gap = "\x00"

var (
	// rowMessage matches the first column of a table: one message in code
	// format.
	rowMessage = regexp.MustCompile("^\\| `([^`]+)` \\|")

	formatVerb = regexp.MustCompile(`%[-+# 0]*(\[\d+\])?[0-9*]*(\.[0-9*]+)?[a-zA-Z]`)
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// pageMessages returns the messages of the tables of a page.
func pageMessages(text string) []string {
	var out []string
	for line := range strings.Lines(text) {
		if m := rowMessage.FindStringSubmatch(line); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// sourceStrings adds the strings of the Go file src to out. It joins the
// parts of a "+" expression, and puts a gap in the place of a part that is not
// a literal and of a format verb.
func sourceStrings(t *testing.T, name string, src []byte, out []string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				if s, has := joined(x); has {
					out = append(out, formatVerb.ReplaceAllString(s, gap))
				}
			}
		case *ast.BasicLit:
			if s, has := joined(x); has {
				out = append(out, formatVerb.ReplaceAllString(s, gap))
			}
		}
		return true
	})
	return out
}

// joined returns the text of a string expression, and tells if it has a
// literal.
func joined(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return joined(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, hasA := joined(x.X)
			b, hasB := joined(x.Y)
			return a + b, hasA || hasB
		}
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if s, err := strconv.Unquote(x.Value); err == nil {
				return s, true
			}
		}
	}
	return gap, false
}

// pattern makes the pattern of a message of the page: "..." stands for a part
// that changes.
func pattern(message string) *regexp.Regexp {
	var parts []string
	for p := range strings.SplitSeq(message, "...") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, regexp.QuoteMeta(p))
		}
	}
	return regexp.MustCompile("(?s)" + strings.Join(parts, ".*"+gap+".*"))
}

func TestMessagesAreInSource(t *testing.T) {
	root := repoRoot(t)
	text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(page)))
	if err != nil {
		t.Fatal(err)
	}
	messages := pageMessages(string(text))
	if len(messages) < 40 {
		t.Fatalf("%s has only %d messages; does the first column of its tables still have the form `message`?", page, len(messages))
	}

	var source []string
	for _, dir := range []string{"cmd", "internal", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			source = sourceStrings(t, path, src, source)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	seen := map[string]bool{}
	for _, m := range messages {
		if seen[m] {
			t.Errorf("%s has the message %q two times", page, m)
		}
		seen[m] = true
		if fixed := strings.ReplaceAll(m, "...", ""); len(strings.TrimSpace(fixed)) < 10 {
			t.Errorf("the message %q of %s has too few fixed letters to find it", m, page)
		}
		if !found(m, source) {
			t.Errorf("%s has the message %q, but no string of the source has it. Did the message change? Then change the page too", page, m)
		}
	}
}

// found tells if one string of the source has the message.
func found(message string, source []string) bool {
	return slices.ContainsFunc(source, pattern(message).MatchString)
}

func TestSourceStrings(t *testing.T) {
	const src = `package p

import "fmt"

var a = fmt.Errorf("sandbox %s is " + "running", name)
var b = "no agent " + name + " in " + "the list"
// sandbox %s is asleep
`
	got := sourceStrings(t, "p.go", []byte(src), nil)
	for message, want := range map[string]bool{
		"sandbox ... is running":  true,
		"no agent ... in the":     true,
		"sandbox is running":      false,
		"sandbox ... is asleep":   false,
		"no agent ... is running": false,
	} {
		if has := found(message, got); has != want {
			t.Errorf("found(%q) = %v, want %v in %q", message, has, want, got)
		}
	}
	if got := pageMessages("| Message | A |\n| --- | --- |\n| `x ... y` | `z` |\n"); len(got) != 1 || got[0] != "x ... y" {
		t.Errorf("pageMessages = %q", got)
	}
}
