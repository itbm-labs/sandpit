package cli

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The man pages of the packages: sandpit(1), and one page for each command,
// for example sandpit-secret-set(1). They have the texts of the help and of
// docs/cli.md, so no text is only here.

// WriteManPages writes the man pages for the command tree of root into the
// folder dir, compressed with gzip. version and date go into the footer of
// each page. The same input always gives the same files.
func WriteManPages(dir string, root *cobra.Command, version string, date time.Time) error {
	// As in WriteReference.
	root.InitDefaultCompletionCmd()
	var walk func(c *cobra.Command) error
	walk = func(c *cobra.Command) error {
		var page bytes.Buffer
		if err := writeManPage(&page, c, version, date); err != nil {
			return err
		}
		if err := WriteManPage(dir, manName(c)+".1", page.String()); err != nil {
			return err
		}
		for _, sub := range manCommands(c) {
			if err := walk(sub); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root)
}

// WriteManPage writes the man page text with the file name name, for example
// sandpit.1, into the folder dir. The file gets the suffix .gz. The gzip
// header has no name and no time.
func WriteManPage(dir, name, text string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	z, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(z, text); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name+".gz"), buf.Bytes(), 0o644)
}

// manName is the name of the man page of a command, for example
// sandpit-secret-set.
func manName(c *cobra.Command) string {
	return strings.ReplaceAll(c.CommandPath(), " ", "-")
}

// manCommands returns the commands below c that have a man page.
func manCommands(c *cobra.Command) []*cobra.Command {
	var out []*cobra.Command
	for _, sub := range c.Commands() {
		if visible(sub) && sub.Name() != "help" {
			out = append(out, sub)
		}
	}
	return out
}

func writeManPage(w io.Writer, c *cobra.Command, version string, date time.Time) error {
	bw := bufio.NewWriter(w)
	name := manName(c)
	fmt.Fprintf(bw, ".TH %s 1 %q %q %q\n", manEscape(strings.ToUpper(name)), date.UTC().Format("2006-01-02"), "Sandpit "+version, "Sandpit Manual")
	// Without hyphenation and with a ragged right margin, a user can copy the
	// names and the options.
	bw.WriteString(".nh\n.ad l\n")

	bw.WriteString(".SH NAME\n")
	fmt.Fprintf(bw, "%s \\- %s\n", manEscape(name), manEscape(strings.TrimSuffix(c.Short, ".")))

	bw.WriteString(".SH SYNOPSIS\n")
	if c.HasParent() {
		fmt.Fprintf(bw, ".B %s\n", manEscape(c.UseLine()))
	} else {
		fmt.Fprintf(bw, ".B %s\n[OPTIONS] COMMAND [ARG...]\n", manEscape(c.Name()))
	}
	if len(c.Aliases) > 0 {
		fmt.Fprintf(bw, ".PP\nAliases: %s.\n", manEscape(strings.Join(c.Aliases, ", ")))
	}

	bw.WriteString(".SH DESCRIPTION\n")
	if long := strings.TrimSpace(c.Long); long != "" {
		writeManText(bw, long)
	} else {
		bw.WriteString(manLine(sentence(c.Short)) + "\n")
	}

	subs := manCommands(c)
	if c.HasParent() {
		writeManCommands(bw, "COMMANDS", subs)
	} else {
		// The top page lists the commands in the groups of the help.
		bw.WriteString(".SH COMMANDS\n")
		for _, g := range c.Groups() {
			writeManCommands(bw, strings.TrimSuffix(g.Title, ":"), inGroup(subs, g.ID))
		}
		writeManCommands(bw, "Other commands", inGroup(subs, ""))
	}

	if c.HasParent() {
		writeManFlags(bw, "OPTIONS", c.LocalNonPersistentFlags())
	} else {
		writeManFlags(bw, "OPTIONS", c.PersistentFlags())
		bw.WriteString(".SH EXIT STATUS\n")
		for _, row := range exitCodeRows() {
			fmt.Fprintf(bw, ".TP\n.B %s\n%s\n", manEscape(row[0]), manLine(row[1]))
		}
	}

	if c.Example != "" {
		bw.WriteString(".SH EXAMPLES\n.nf\n")
		for l := range strings.Lines(exampleLines(c.Example)) {
			bw.WriteString(manLine(strings.TrimSuffix(l, "\n")) + "\n")
		}
		bw.WriteString(".fi\n")
	}

	bw.WriteString(".SH SEE ALSO\n")
	if c.HasParent() {
		see := []string{manRef(c.Root())}
		if p := c.Parent(); p.HasParent() {
			see = append(see, manRef(p))
		}
		bw.WriteString(strings.Join(see, ",\n") + "\n")
		bw.WriteString(".PP\nThe options of sandpit(1) also work with this command.\n")
	} else {
		bw.WriteString(".UR https://github.com/itbm\\-labs/sandpit\n.UE\n")
	}
	return bw.Flush()
}

// inGroup returns the commands of cmds in the group id of the help.
func inGroup(cmds []*cobra.Command, id string) []*cobra.Command {
	var out []*cobra.Command
	for _, c := range cmds {
		if c.GroupID == id {
			out = append(out, c)
		}
	}
	return out
}

// manRef is a reference to the man page of c, in bold type.
func manRef(c *cobra.Command) string {
	return "\\fB" + manEscape(manName(c)) + "\\fR(1)"
}

// writeManCommands writes a list of commands. The title in capital letters
// starts a section, and another title starts a part of the section.
func writeManCommands(w *bufio.Writer, title string, cmds []*cobra.Command) {
	if len(cmds) == 0 {
		return
	}
	macro := ".SS"
	if title == strings.ToUpper(title) {
		macro = ".SH"
	}
	fmt.Fprintf(w, "%s %s\n", macro, manEscape(title))
	for _, c := range cmds {
		fmt.Fprintf(w, ".TP\n%s\n%s\n", manRef(c), manLine(sentence(c.Short)))
	}
}

// writeManFlags writes the options, as writeFlags does for docs/cli.md.
func writeManFlags(w *bufio.Writer, title string, fs *pflag.FlagSet) {
	first := true
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		if first {
			fmt.Fprintf(w, ".SH %s\n", title)
			first = false
		}
		name, desc := flagHelp(f)
		// The usage texts mark a value with backticks only for the help.
		fmt.Fprintf(w, ".TP\n.B %s\n%s\n", manEscape(name), manLine(strings.ReplaceAll(desc, "`", "")))
	})
}

// writeManText writes a help text. An empty line starts a new paragraph. A
// paragraph that starts with spaces, and a list, keep their lines.
func writeManText(w *bufio.Writer, text string) {
	for i, para := range strings.Split(text, "\n\n") {
		para = strings.Trim(para, "\n")
		if para == "" {
			continue
		}
		if i > 0 {
			w.WriteString(".PP\n")
		}
		fixed := false
		for l := range strings.Lines(para) {
			fixed = fixed || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "- ")
		}
		if fixed {
			w.WriteString(".nf\n")
		}
		for l := range strings.Lines(para) {
			w.WriteString(manLine(strings.TrimSuffix(l, "\n")) + "\n")
		}
		if fixed {
			w.WriteString(".fi\n")
		}
	}
}

// manEscape makes s literal text for troff: a backslash is no escape, and a
// "-" stays a minus sign that a user can copy.
var manEscape = strings.NewReplacer(`\`, `\e`, "-", `\-`, "\t", "        ", "\r", "", "\n", " ").Replace

// manLine is manEscape for a line of text. A line that starts with a "." or a
// "'" is a command of troff, so it gets an empty character in front.
func manLine(s string) string {
	s = manEscape(s)
	if strings.HasPrefix(s, ".") || strings.HasPrefix(s, "'") {
		return `\&` + s
	}
	return s
}

// tableRow matches a row of a Markdown table with two columns.
var tableRow = regexp.MustCompile(`(?m)^\| ([^|]+) \| (.+) \|$`)

// exitCodeRows returns the exit codes and their meanings from the table in
// referenceHeader.
func exitCodeRows() [][2]string {
	_, table, _ := strings.Cut(referenceHeader, "\n## Exit codes\n")
	table, _, _ = strings.Cut(table, "\n## ")
	var rows [][2]string
	for _, m := range tableRow.FindAllStringSubmatch(table, -1) {
		if m[1] == "Code" || strings.HasPrefix(m[1], "---") {
			continue
		}
		rows = append(rows, [2]string{m[1], strings.ReplaceAll(m[2], "`", "")})
	}
	return rows
}
