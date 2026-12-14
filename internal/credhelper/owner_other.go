//go:build !unix && !windows

package credhelper

// ownerRule cannot check owners on this system, so it refuses each
// helper.
type ownerRule struct{}

func defaultOwnerRule() ownerRule { return ownerRule{} }

// check refuses each path: this system has no owner checks.
func (ownerRule) check(path string, _ bool) string {
	return "credential helpers are not available on this system: the daemon cannot check the owner of " + path
}
