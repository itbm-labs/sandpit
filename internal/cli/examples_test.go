package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// shellWords splits the first simple command of a shell line into words. It
// knows quotes and the backslash, and stops at a comment, a pipe, a
// redirection or the end of the command. This is all that the documentation
// uses.
func shellWords(line string) []string {
	var out []string
	var word strings.Builder
	in := false // a word has started, maybe with an empty quoted part
	end := func() {
		if in {
			out = append(out, word.String())
			word.Reset()
			in = false
		}
	}
	var quote rune
	escaped := false
	for _, r := range line {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case quote != 0:
			switch {
			case r == quote:
				quote = 0
			case r == '\\' && quote == '"':
				escaped = true
			default:
				word.WriteRune(r)
			}
		case r == '\\':
			escaped, in = true, true
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			end()
		case r == '#' && !in, strings.ContainsRune("|<>;&)", r):
			end()
			return out
		default:
			word.WriteRune(r)
			in = true
		}
	}
	end()
	return out
}

// sandpitCommand finds "sandpit" as the first word of a command, also after
// a pipe, sudo, an assignment or a prompt.
var sandpitCommand = regexp.MustCompile(`(?:^|[|;&(]\s*|\bsudo\s+|^\$ |^PS> )(?:[A-Z_]+=\S+ )*sandpit\s`)

// placeholder is a word such as <sandbox> that the reader replaces.
var placeholder = regexp.MustCompile(`<[a-z][a-z-]*>`)

// commandLines returns the command lines with sandpit in the console blocks
// of a Markdown file, or in the scripts of a workflow.
func commandLines(text string, markdown bool) []string {
	var out []string
	in := !markdown
	text = strings.ReplaceAll(text, "\\\n", " ")
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if markdown && strings.HasPrefix(line, "```") {
			in = strings.HasPrefix(line, "```console") || strings.HasPrefix(line, "```powershell")
			continue
		}
		if !in || strings.HasPrefix(line, "#") {
			continue
		}
		if markdown && !strings.HasPrefix(line, "$ ") && !strings.HasPrefix(line, "PS> ") {
			// Output of a command.
			continue
		}
		line = strings.TrimPrefix(line, "run: ")
		for _, m := range sandpitCommand.FindAllStringIndex(line, -1) {
			i := strings.Index(line[m[0]:], "sandpit") + m[0]
			out = append(out, placeholder.ReplaceAllString(line[i:], "NAME"))
		}
	}
	return out
}

// checkCommandLine parses a command line as the CLI does, and does not run
// it.
func checkCommandLine(line string) error {
	root := NewRootCommand(Deps{})
	words := shellWords(line)
	cmd, args, err := root.Find(words[1:])
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(args); err != nil {
		return err
	}
	rest := cmd.Flags().Args()
	if cmd.HasSubCommands() && len(rest) > 0 {
		// A group command runs groupRun, which refuses each argument.
		return cobra.NoArgs(cmd, rest)
	}
	return cmd.ValidateArgs(rest)
}

// TestCheckCommandLine checks that the parser of these tests finds the
// commands and the mistakes.
func TestCheckCommandLine(t *testing.T) {
	const doc = "Text with sandpit in it.\n\n" +
		"```console\n" +
		"$ sandpit run claude \\\n    --name 'my box' -- -p \"a | b\" < /dev/null\n" +
		"sandpit is the output of a command\n" +
		"$ pass show key | sandpit secret set openai --value-stdin # a comment\n" +
		"```\n\n```yaml\n$ sandpit no command\n```\n"
	want := [][]string{
		{"sandpit", "run", "claude", "--name", "my box", "--", "-p", "a | b"},
		{"sandpit", "secret", "set", "openai", "--value-stdin"},
	}
	lines := commandLines(doc, true)
	if len(lines) != len(want) {
		t.Fatalf("command lines %q, want %d", lines, len(want))
	}
	for i, line := range lines {
		if got := shellWords(line); !slices.Equal(got, want[i]) {
			t.Errorf("words %q, want %q", got, want[i])
		}
		if err := checkCommandLine(line); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	for _, line := range []string{"sandpit rnu claude", "sandpit run claude --nmae box", "sandpit policy no-such-command", "sandpit exec box", "sandpit run claude --cpus many"} {
		if checkCommandLine(line) == nil {
			t.Errorf("%s: no error", line)
		}
	}
}

// TestDocumentedCommands parses each sandpit command line of the README, the
// documentation and the examples. A renamed command or option makes these
// texts wrong with no other sign.
func TestDocumentedCommands(t *testing.T) {
	top := filepath.Join("..", "..")
	files := []string{filepath.Join(top, "README.md")}
	for _, dir := range []string{"docs", "examples"} {
		err := filepath.WalkDir(filepath.Join(top, dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && slices.Contains([]string{".md", ".yml"}, filepath.Ext(p)) {
				files = append(files, p)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range commandLines(string(b), filepath.Ext(file) == ".md") {
			n++
			if err := checkCommandLine(line); err != nil {
				t.Errorf("%s: %s\n\t%v", file, line, err)
			}
		}
	}
	if n < 100 {
		t.Errorf("found only %d command lines", n)
	}
	t.Logf("%d command lines in %d files", n, len(files))
}
