package secrets

import (
	"maps"
	"strings"
	"sync"
)

// Accounts.
//
// An account has another secret for a service, for example a key for the work
// and a key for private projects. The secrets of the account "work" are in
// the scope "account_work". The "_" is not possible in the name of a
// sandbox, so the scope of an account is never the scope of a sandbox. It is
// a valid scope for an older daemon, which keeps the secret and does not use
// it.
//
// The user chooses the account of a service when they make a sandbox. Each
// reader then looks in the scope of the sandbox, and then in the scope of
// the account, and never in the global scope (see LookupScopes). So the
// sandbox never uses the key of another account when the user removes the
// secret of the account.

// accountPrefix starts the scope of an account.
const accountPrefix = "account_"

// MaxAccountName is the largest length of the name of an account.
const MaxAccountName = 32

// ValidAccount tells if name can be the name of an account: 1 to 32 lower
// case letters, digits and "-", starting with a letter or a digit.
func ValidAccount(name string) bool {
	if len(name) == 0 || len(name) > MaxAccountName {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0) {
			return false
		}
	}
	return true
}

// AccountScope returns the scope of an account.
func AccountScope(name string) string { return accountPrefix + name }

// ScopeAccount returns the account of a scope. For the global scope and the
// scope of a sandbox, it returns "" and false.
func ScopeAccount(scope string) (name string, ok bool) {
	name, ok = strings.CutPrefix(scope, accountPrefix)
	if !ok || !ValidAccount(name) {
		return "", false
	}
	return name, true
}

// ScopeSandbox returns the sandbox of a scope, or "" for each other scope.
func ScopeSandbox(scope string) string {
	if scope == ScopeGlobal || scope == ScopeSystem {
		return ""
	}
	if _, ok := ScopeAccount(scope); ok {
		return ""
	}
	return scope
}

// ScopeFlag returns the option of a "sandpit secret" command for a scope,
// with a space before it, or "" for the global scope.
func ScopeFlag(scope string) string {
	if a, ok := ScopeAccount(scope); ok {
		return " --account " + a
	}
	if s := ScopeSandbox(scope); s != "" {
		return " --sandbox " + s
	}
	return ""
}

// ScopeText names a scope in a text for the user.
func ScopeText(scope string) string {
	if a, ok := ScopeAccount(scope); ok {
		return "account " + a
	}
	if s := ScopeSandbox(scope); s != "" {
		return "scope " + s
	}
	return scope + " scope"
}

// AccountStore is a Store that knows the accounts of the sandboxes. A
// HelperStore with HelperOptions.Accounts implements it.
type AccountStore interface {
	// Account returns the account of the sandbox for a service, or "".
	Account(sandbox, service string) string
}

// LookupScopes returns the scopes in which a reader looks for the secret
// name of a sandbox, in this order: the scope of the sandbox, then the scope
// of its account for the secret, or the global scope when it has no account.
// With the name of no sandbox, it returns the global scope.
func LookupScopes(s Store, sandbox, name string) []string {
	if !ValidName(sandbox) || ScopeSandbox(sandbox) == "" {
		return []string{ScopeGlobal}
	}
	if as, ok := s.(AccountStore); ok {
		if a := as.Account(sandbox, name); a != "" {
			return []string{sandbox, AccountScope(a)}
		}
	}
	return []string{sandbox, ScopeGlobal}
}

// Accounts keeps the accounts of the sandboxes: for each sandbox, the
// account of each service that does not use the global secret. The sandbox
// manager keeps it up to date. A nil *Accounts has none. It is safe for
// concurrent use.
type Accounts struct {
	mu sync.RWMutex
	m  map[string]map[string]string
}

// NewAccounts returns an empty Accounts.
func NewAccounts() *Accounts { return &Accounts{m: map[string]map[string]string{}} }

// Set sets the accounts of a sandbox: the account of each service. An empty
// map removes the sandbox.
func (x *Accounts) Set(sandbox string, accounts map[string]string) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(accounts) == 0 {
		delete(x.m, sandbox)
		return
	}
	x.m[sandbox] = maps.Clone(accounts)
}

// Get returns the account of the sandbox for a service, or "".
func (x *Accounts) Get(sandbox, service string) string {
	if x == nil {
		return ""
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.m[sandbox][service]
}
