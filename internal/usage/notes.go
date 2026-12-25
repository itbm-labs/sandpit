package usage

import (
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// maxNoteNames is the largest number of names in one note.
const maxNoteNames = 5

// Notes tells in sentences what the numbers of a report do not have. The
// terminal programs show them under the table. A name in a note can come from
// a remote daemon, so the caller cleans the text.
func Notes(rep *api.UsageReport) []string {
	var out []string
	t := rep.Total
	if t.CostUsd != nil {
		s := "The costs are estimates, not an invoice."
		if rep.PricesDate != nil {
			s += " The price table of Sandpit is from " + *rep.PricesDate + "."
		}
		out = append(out, s)
	}
	if t.UnpricedModels != nil && len(*t.UnpricedModels) > 0 {
		var names []string
		for _, m := range *t.UnpricedModels {
			if m != "" {
				names = append(names, m)
			}
		}
		if len(names) == 0 {
			names = []string{"a model with no name"}
		}
		out = append(out, "Sandpit has no price for "+list(names)+". To see a cost, add the prices to usage.prices in settings.yaml.")
	}
	if t.SubscriptionTokens > 0 {
		out = append(out, fmt.Sprintf("A subscription paid for %s tokens. They have no price of their own.", FormatTokens(t.SubscriptionTokens)))
	}
	if t.IncompleteRequests > 0 {
		out = append(out, fmt.Sprintf("%d of %d requests did not give all their numbers, for example because the agent stopped the answer. The real use is higher.", t.IncompleteRequests, t.Requests))
	}
	hidden, unknown := map[string][]string{}, map[string][]string{}
	for _, u := range rep.Unread {
		m := hidden
		if !Reads(u.Provider) {
			m = unknown
		}
		if !slices.Contains(m[u.Provider], u.Sandbox) {
			m[u.Provider] = append(m[u.Provider], u.Sandbox)
		}
	}
	for _, p := range sortedKeys(hidden) {
		out = append(out, fmt.Sprintf("The traffic of %s to %s is missing. Sandpit reads it only when it holds the credential: see \"sandpit secret set %s\".", list(hidden[p]), p, p))
	}
	for _, p := range sortedKeys(unknown) {
		out = append(out, fmt.Sprintf("The traffic of %s to %s is missing. The answers of %s have no numbers that Sandpit can read.", list(unknown[p]), p, p))
	}
	return out
}

func sortedKeys(m map[string][]string) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// list writes names with commas, and only the number of the last ones.
func list(names []string) string {
	if n := len(names) - maxNoteNames; n > 0 {
		names = append(slices.Clone(names[:maxNoteNames]), fmt.Sprintf("%d more", n))
	}
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return strings.Join(names, "")
}
