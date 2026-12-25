package review

// IsGitPath tells if a name of the slash path p is ".git", or a name that a
// host can read as ".git". A daemon never writes such a path of a sandbox to
// the host.
func IsGitPath(p string) bool { return gitPath(p) }
