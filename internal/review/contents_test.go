package review

import "testing"

func TestRunsInCI(t *testing.T) {
	for p, want := range map[string]bool{
		".github/workflows/ci.yml": true, ".GitHub/Workflows/ci.yml": true, ".gitlab-ci.yml": true, "Jenkinsfile": true,
		".circleci/config.yml": true, ".github/CODEOWNERS": false, "docs/.gitlab-ci.yml": false, "main.go": false, ".github/workflows": false,
	} {
		if got := RunsInCI(p); got != want {
			t.Errorf("RunsInCI(%q) = %v", p, got)
		}
	}
	if !RunsOnHost("web/package.json") || RunsOnHost("main.go") {
		t.Error("RunsOnHost does not agree with NoteHostCode")
	}
}
