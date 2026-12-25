//go:build !unix

package agentconfig

const openNoBlock = 0

// systemFolder tells if the user of the daemon cannot change the folder p.
// Here, only the top folder of a drive is sure.
func systemFolder(p string) bool { return isTop(p) }
