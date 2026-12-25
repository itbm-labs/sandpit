package review

import "strings"

// ciDirs and ciFiles are the folders and the files at the top of a
// repository that a CI service runs after a push.
var (
	ciDirs  = []string{".github/workflows", ".github/actions", ".circleci", ".buildkite", ".woodpecker", ".gitea/workflows", ".forgejo/workflows", ".teamcity"}
	ciFiles = []string{".gitlab-ci.yml", ".travis.yml", ".drone.yml", ".woodpecker.yml", "azure-pipelines.yml", "bitbucket-pipelines.yml", "jenkinsfile", "appveyor.yml", ".appveyor.yml", ".cirrus.yml"}
)

// RunsInCI tells if a CI service can run the file at p, a path from the top
// of a repository, after a push. The match ignores case.
func RunsInCI(p string) bool {
	p = strings.ToLower(p)
	for _, d := range ciDirs {
		if strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	for _, f := range ciFiles {
		if p == f {
			return true
		}
	}
	return false
}

// RunsOnHost tells if tools of the host can run the file at p, or read it as
// configuration, as NoteHostCode tells.
func RunsOnHost(p string) bool { return hostCode(p) }
