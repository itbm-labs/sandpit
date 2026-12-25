package sandbox

import (
	"maps"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The accounts of a sandbox.
//
// Sandbox.Accounts gives the account of each credential service that does
// not use the global secret of the host (see secrets.LookupScopes). The
// accounts are fixed at create. The manager keeps Options.Accounts up to
// date, and each reader of the secret store finds the account there. So the
// gateway, the OAuth logins, the MCP gateway and the kit credentials use the
// same secret.

// maxAccounts is the largest number of accounts of a sandbox.
const maxAccounts = 32

// checkAccounts checks the accounts of a create request. Each service must
// be a built-in service of this version. With exist, the secret store must
// have the secret of each account: a wrong name would give a sandbox with no
// credential.
func (m *manager) checkAccounts(accounts map[string]string, exist bool) (map[string]string, *Error) {
	if len(accounts) == 0 {
		return nil, nil
	}
	if len(accounts) > maxAccounts {
		return nil, errInvalid("", "too many accounts: %d (the limit is %d)", len(accounts), maxAccounts)
	}
	have := map[[2]string]bool{}
	if exist && m.sec != nil {
		list, err := m.sec.List()
		if err != nil {
			return nil, newError(CodeUnavailable, "Run: sandpit doctor", "cannot list the secrets: %s", cleanText(err.Error(), maxErrText))
		}
		for _, en := range list {
			have[[2]string{en.Scope, en.Name}] = true
		}
	}
	for _, service := range slices.Sorted(maps.Keys(accounts)) {
		account := accounts[service]
		if svc, ok := credentials.LookupService(service); !ok || !svc.Available() {
			return nil, errInvalid("List the services with: sandpit services", "%q is not a credential service, so it cannot have an account", cleanText(service, 80))
		}
		if !secrets.ValidAccount(account) {
			return nil, errInvalid("", "the account name %q must have 1 to %d lower case letters, digits and hyphens, and start with a letter or a digit", cleanText(account, 80), secrets.MaxAccountName)
		}
		if exist && !have[[2]string{secrets.AccountScope(account), service}] {
			return nil, errInvalid("Set it with: sandpit secret set "+service+" --account "+account, "the account %s has no secret %s", account, service)
		}
	}
	return maps.Clone(accounts), nil
}

// checkReuseAccounts checks the accounts of a create request against the
// sandbox that the request finds. The accounts are fixed at create.
func checkReuseAccounts(sb *Sandbox, want map[string]string) *Error {
	same := true
	for service, account := range want {
		same = same && sb.Accounts[service] == account
	}
	if same {
		return nil
	}
	return newError(CodeConflict,
		"The accounts are fixed at create. Give another name, or remove the sandbox (sandpit rm "+sb.Name+") and make it again. A secret of the sandbox itself also works: sandpit secret set SERVICE --sandbox "+sb.Name,
		"sandbox %s exists with other accounts (%s)", sb.Name, accountsText(sb.Accounts))
}

// accountsText lists accounts as "github=work, anthropic=work".
func accountsText(accounts map[string]string) string {
	if len(accounts) == 0 {
		return "none"
	}
	out := make([]string, 0, len(accounts))
	for _, s := range slices.Sorted(maps.Keys(accounts)) {
		out = append(out, s+"="+accounts[s])
	}
	return strings.Join(out, ", ")
}
