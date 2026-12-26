package cli

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// referenceHeader is the start of docs/cli.md. The text follows ASD-STE100.
const referenceHeader = `# CLI reference

This page lists all the commands of the ` + "`sandpit`" + ` CLI. The CLI is a thin
client of the daemon API. Each command sends API calls to ` + "`sandpitd`" + `. The CLI
adds only the output format and the terminal attach.

Do not edit this page. The command ` + "`make docs`" + ` writes it from the code.

## Global rules

- ` + "`--format json`" + ` gives stable output for scripts. The default is a table.
- ` + "`-q`" + ` gives only the names or the IDs, for list commands.
- ` + "`--no-input`" + ` never asks a question. A command that needs an answer stops,
  and it prints the command to run.
- ` + "`--host`" + ` selects the daemon. The ` + "`SANDPIT_HOST`" + ` variable does the same. With
  neither, the CLI uses the current host of ` + "`sandpit host use`" + `, else the local
  daemon. A value is one of these:
  - the name of a saved host (` + "`sandpit host add`" + `), or ` + "`local`" + ` for the local daemon;
  - ` + "`ssh://[user@]host[:port][/socket]`" + `: the CLI runs ` + "`ssh`" + ` and
    ` + "`sandpit system dial-stdio`" + ` on the server;
  - ` + "`tcp://host:port`" + `: the TLS listener of a daemon, with a client bundle;
  - ` + "`https://host[:port]`" + `: the HTTP listener of a daemon, behind a tunnel or a
    reverse proxy;
  - ` + "`http://127.0.0.1:port`" + `: the HTTP listener on this computer, or an SSH
    tunnel to it;
  - ` + "`unix:///path`" + ` on Linux and macOS, and ` + "`npipe:////./pipe/NAME`" + ` or
    ` + "`npipe://./pipe/NAME`" + ` on Windows: a local socket.
- A remote daemon needs a token. ` + "`sandpit host add`" + ` keeps it in the keychain.
  ` + "`SANDPIT_TOKEN`" + `, ` + "`SANDPIT_TLS_BUNDLE`" + `, ` + "`SANDPIT_HEADERS`" + ` and
  ` + "`SANDPIT_SSH_COMMAND`" + ` replace the saved credentials and the ssh program.
- A command for a feature that this version of Sandpit does not have stops
  with exit code 125 and the message "<feature> is not available in this
  version of Sandpit." The API gives the same message with the code
  ` + "`not_implemented`" + ` (HTTP 501).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | The command was successful. |
| 1 | The command failed on the host, or you did not confirm a question. |
| 124 | The time of ` + "`wait --timeout`" + ` is over. |
| 125 | A Sandpit error: a bad command line, an API error, no connection to the daemon, or a feature that this version does not have. |
| 126 | The command in the sandbox cannot run. |
| 127 | The command in the sandbox was not found. |
| 255 | ` + "`editor proxy`" + ` failed. ssh uses the same code for a connection error. |
| Other | ` + "`run`" + `, ` + "`attach`" + ` and ` + "`exec`" + ` give the exit code of the agent or the command. |

## Keys in an attached terminal

To detach and keep the agent session running, push Ctrl-P, then Ctrl-Q. The
setting ` + "`detach_keys`" + ` and the flag ` + "`--detach-keys`" + ` change these keys.
`

// WriteReference writes the Markdown CLI reference (docs/cli.md) for the
// command tree of root.
func WriteReference(w io.Writer, root *cobra.Command) error {
	// Cobra adds its completion command only in Execute. Add it now, so
	// that the reference lists it.
	root.InitDefaultCompletionCmd()
	bw := bufio.NewWriter(w)
	bw.WriteString(referenceHeader)

	bw.WriteString("\n## Global options\n\n")
	writeFlags(bw, root.PersistentFlags())

	groups := root.Groups()
	byGroup := map[string][]*cobra.Command{}
	for _, c := range root.Commands() {
		if !visible(c) {
			continue
		}
		byGroup[c.GroupID] = append(byGroup[c.GroupID], c)
	}
	for _, g := range groups {
		cmds := byGroup[g.ID]
		if len(cmds) == 0 {
			continue
		}
		fmt.Fprintf(bw, "\n## %s\n", strings.TrimSuffix(g.Title, ":"))
		for _, c := range cmds {
			writeCommand(bw, c)
		}
	}
	if cmds := byGroup[""]; len(cmds) > 0 {
		bw.WriteString("\n## Other commands\n")
		for _, c := range cmds {
			writeCommand(bw, c)
		}
	}
	return bw.Flush()
}

func visible(c *cobra.Command) bool {
	return c.IsAvailableCommand() || c.Name() == "help"
}

func writeCommand(w *bufio.Writer, c *cobra.Command) {
	if c.Name() == "help" {
		return
	}
	fmt.Fprintf(w, "\n### %s\n\n", c.CommandPath())
	if c.Short != "" {
		w.WriteString(sentence(c.Short) + "\n\n")
	}
	fmt.Fprintf(w, "```text\n%s\n```\n", c.UseLine())
	if len(c.Aliases) > 0 {
		fmt.Fprintf(w, "\nAliases: %s.\n", "`"+strings.Join(c.Aliases, "`, `")+"`")
	}
	if c.Long != "" {
		w.WriteString("\n" + strings.TrimSpace(c.Long) + "\n")
	}
	if c.HasAvailableLocalFlags() {
		w.WriteString("\nOptions:\n\n")
		writeFlags(w, c.LocalNonPersistentFlags())
	}
	if c.Example != "" {
		fmt.Fprintf(w, "\nExamples:\n\n```console\n%s\n```\n", exampleLines(c.Example))
	}
	for _, sub := range c.Commands() {
		if visible(sub) {
			writeCommand(w, sub)
		}
	}
}

func writeFlags(w *bufio.Writer, fs *pflag.FlagSet) {
	w.WriteString("| Option | Description |\n| --- | --- |\n")
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		name, desc := flagHelp(f)
		desc = helpURL.ReplaceAllString(desc, "$1`$2`")
		fmt.Fprintf(w, "| `%s` | %s |\n", name, strings.ReplaceAll(desc, "|", `\|`))
	})
}

// helpURL finds the URLs in the description of an option that are not in
// backticks. They are forms and examples, such as https://host[:port].
// Markdown makes a link of a URL that is not in backticks, and such a link
// goes nowhere.
var helpURL = regexp.MustCompile("(^|[^`])(https?://[^\\s`,;)]*[^\\s`,;).])")

// flagHelp returns the name of an option with its value, for example
// "-o, --output STRING", and its description.
func flagHelp(f *pflag.Flag) (name, desc string) {
	name = "--" + f.Name
	if f.Shorthand != "" {
		name = "-" + f.Shorthand + ", " + name
	}
	if t := f.Value.Type(); t != "bool" {
		name += " " + flagTypeName(t)
	}
	desc = sentence(f.Usage)
	if d := f.DefValue; d != "" && d != "false" && d != "[]" && d != "0" && d != "0s" {
		desc += fmt.Sprintf(" The default is `%s`.", d)
	}
	return name, desc
}

func flagTypeName(t string) string {
	switch t {
	case "string", "stringArray", "stringSlice":
		return "STRING"
	case "int", "uint", "int64":
		return "N"
	case "duration":
		return "DURATION"
	}
	return strings.ToUpper(t)
}

// sentence makes a help string start with a capital letter and end with a
// full stop.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// exampleLines prefixes each example command with "$ ".
func exampleLines(ex string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(ex, "\n"), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
			out = append(out, "")
		case strings.HasPrefix(l, "#"):
			out = append(out, l)
		default:
			out = append(out, "$ "+l)
		}
	}
	return strings.Join(out, "\n")
}
