//go:build !unix && !windows

package policy

// hookOwner cannot check owners on this system, so it refuses each hook
// program.
type hookOwner struct{}

func defaultHookOwner() hookOwner { return hookOwner{} }

// check refuses each path: this system has no owner checks.
func (hookOwner) check(path string, _ bool) string {
	return "hooks are not available on this system: the daemon cannot check the owner of " + path
}
