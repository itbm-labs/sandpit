package cli

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/nearest"
)

// otherWords maps the commands of similar tools to the Sandpit command that
// does the same.
var otherWords = map[string]string{
	"build":   "template build",
	"events":  "system events",
	"images":  "template ls",
	"info":    "system info",
	"kill":    "stop",
	"login":   "secret login",
	"pause":   "stop",
	"pull":    "template pull",
	"resume":  "start",
	"rmi":     "template rm",
	"save":    "template save",
	"sh":      "run shell",
	"ssh":     "exec",
	"suspend": "stop",
	"top":     "stats",
	"unpause": "start",
}

// didYouMean returns a question with the subcommands of cmd that word
// probably means, or "". The word is a typing error, a command of a similar
// tool, or the name of an agent.
func didYouMean(cmd *cobra.Command, word string) string {
	var names []string
	for _, c := range cmd.Commands() {
		if !visible(c) {
			continue
		}
		names = append(append(names, c.Name()), c.Aliases...)
	}
	path := cmd.CommandPath() + " "
	var found []string
	if !cmd.HasParent() {
		if w := otherWords[word]; w != "" {
			found = []string{path + w}
		} else if _, ok := agents.Lookup(word); ok {
			found = []string{path + "run " + word}
		}
	}
	if found == nil {
		for _, n := range nearest.Matches(word, names) {
			// An alias and its command are one suggestion.
			if c, _, err := cmd.Find([]string{n}); err == nil && c != cmd {
				n = c.Name()
			}
			if s := path + n; !slices.Contains(found, s) {
				found = append(found, s)
			}
		}
	}
	if len(found) == 0 {
		return ""
	}
	return "Did you mean: " + strings.Join(found, " or ") + "?"
}
