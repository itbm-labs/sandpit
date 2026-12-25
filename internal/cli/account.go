package cli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The option --account of run and create.
//
// An account has another secret for a service, for example a key for the
// work (see package secrets). A sandbox names the account of each service, so
// "--account work" becomes the list of the services that the account has now.

// accountsRequest returns the accounts of a create request from the values of
// --account, or nil. A value is ACCOUNT or SERVICE=ACCOUNT. SERVICE=ACCOUNT
// wins over ACCOUNT.
func (a *app) accountsRequest(cmd *cobra.Command, c *client.Client, values []string) (*map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	one, all := map[string]string{}, []string{}
	for _, v := range splitList(values) {
		service, account, ok := strings.Cut(v, "=")
		if !ok {
			service, account = "", v
		}
		if !secrets.ValidAccount(account) || ok && service == "" {
			return nil, usagef(cmd, "bad --account %q: use ACCOUNT or SERVICE=ACCOUNT. An account has 1 to %d lower case letters, digits and \"-\"", v, secrets.MaxAccountName)
		}
		if !ok {
			all = append(all, account)
			continue
		}
		if old, ok := one[service]; ok && old != account {
			return nil, usagef(cmd, "--account names two accounts for %s: %s and %s", service, old, account)
		}
		one[service] = account
	}
	if len(all) == 0 && len(one) == 0 {
		return nil, usagef(cmd, "--account needs the name of an account, for example work")
	}
	out := map[string]string{}
	if len(all) > 0 {
		list, err := c.ListSecrets(cmd.Context())
		if err != nil {
			return nil, err
		}
		for _, account := range all {
			n := 0
			for _, s := range list {
				if s.Scope != secrets.AccountScope(account) {
					continue
				}
				n++
				if old, ok := out[s.Name]; ok && old != account && one[s.Name] == "" {
					return nil, &cmdError{
						msg:  fmt.Sprintf("the accounts %s and %s both have a secret %s", old, account, clean(s.Name)),
						hint: fmt.Sprintf("Name the account for the service: --account %s=%s", s.Name, account),
					}
				}
				out[s.Name] = account
			}
			if n == 0 {
				return nil, &cmdError{
					msg:  fmt.Sprintf("the account %s has no secret", account),
					hint: fmt.Sprintf("Set one with: sandpit secret set SERVICE --account %s. To see the accounts, run: sandpit secret ls", account),
				}
			}
		}
	}
	maps.Copy(out, one)
	return &out, nil
}

// sameAccounts checks that the sandbox that run found uses the accounts of
// the command. With other accounts, the agent would work with the wrong
// keys, so this is an error and not a warning.
func sameAccounts(sb *api.Sandbox, want *map[string]string) error {
	if sb == nil || want == nil {
		return nil
	}
	have := map[string]string{}
	if sb.Accounts != nil {
		have = *sb.Accounts
	}
	for _, service := range slices.Sorted(maps.Keys(*want)) {
		if account := (*want)[service]; have[service] != account {
			return &cmdError{
				msg:  fmt.Sprintf("sandbox %s exists, and it does not use the account %s for %s", clean(sb.Name), account, clean(service)),
				hint: "The accounts are fixed when the sandbox is made. To use this sandbox as it is, give no --account. To make another sandbox, give another --name.",
			}
		}
	}
	return nil
}

// accountsText lists accounts as "anthropic=work, github=work".
func accountsText(accounts map[string]string) string {
	out := make([]string, 0, len(accounts))
	for _, s := range slices.Sorted(maps.Keys(accounts)) {
		out = append(out, s+"="+accounts[s])
	}
	return strings.Join(out, ", ")
}
