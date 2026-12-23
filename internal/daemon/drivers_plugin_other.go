//go:build !unix

package daemon

// checkPluginProgram checks who can change the program of a driver
// plug-in. On Windows, the daemon does not read the access list of the
// program: only the check of the SHA-256 digest applies. Keep the program
// in a folder that only administrators and the daemon user can change.
func checkPluginProgram(string) error { return nil }
