package tokens

import "errors"

// Scope is the scope of a token: ScopeRead, ScopeRun or ScopeAdmin. The
// order of the scopes is read < run < admin. A token can do all that a token
// with a lower scope can do.
type Scope string

// The scopes. The values are the values of the API schema TokenScope.
const (
	// ScopeRead can read the state of the daemon, but it cannot change
	// it.
	ScopeRead Scope = "read"
	// ScopeRun can also make, start, stop and remove sandboxes, and run
	// commands in them.
	ScopeRun Scope = "run"
	// ScopeAdmin can also change the policy, the secrets, the settings
	// and the tokens.
	ScopeAdmin Scope = "admin"
)

// errScope is the error of ParseScope. It does not contain the bad value,
// because a user can give a token value by mistake.
var errScope = errors.New("the token scope must be read, run or admin")

// ParseScope returns the scope with the name s. It accepts only the exact
// lower-case names read, run and admin.
func ParseScope(s string) (Scope, error) {
	sc := Scope(s)
	if !sc.Valid() {
		return "", errScope
	}
	return sc, nil
}

// Valid tells if s is ScopeRead, ScopeRun or ScopeAdmin.
func (s Scope) Valid() bool { return s.rank() > 0 }

// Allows tells if a token with the scope s can do an operation that needs
// the scope need. It returns false when s or need is not a valid scope, so
// that an unknown value fails closed.
func (s Scope) Allows(need Scope) bool {
	have, want := s.rank(), need.rank()
	return have > 0 && want > 0 && have >= want
}

// String returns the name of the scope.
func (s Scope) String() string { return string(s) }

// rank returns the order of the scope: 1 for read, 2 for run, 3 for admin
// and 0 for a value that is not valid.
func (s Scope) rank() int {
	switch s {
	case ScopeRead:
		return 1
	case ScopeRun:
		return 2
	case ScopeAdmin:
		return 3
	}
	return 0
}
