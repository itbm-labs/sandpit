package policy

import (
	"strings"
	"testing"
)

func TestParseGitHubRepo(t *testing.T) {
	for s, want := range map[string]string{
		"octo-org/octo.app":                          "octo-org/octo.app",
		"Octo/App.git":                               "Octo/App",
		"https://github.com/octo/app":                "octo/app",
		"https://github.com/octo/app.git/":           "octo/app",
		"https://jo:hunter2@github.com/octo/app.git": "octo/app",
		"git@github.com:octo/app.git":                "octo/app",
		"github.com:octo/app":                        "octo/app",
		"ssh://git@ssh.github.com:443/octo/app.git":  "octo/app",
	} {
		if r, err := ParseGitHubRepo(s); err != nil || r.String() != want {
			t.Errorf("%q: %v, %v", s, r, err)
		}
	}
	for _, s := range []string{"", "octo", "octo/", "/app", "octo/app/pulls", "octo/..", "octo/.git", "octo/*", "**/app", "octo/a b", "octo/a?b", "octo/a%2fb",
		"-octo/app", "https://gitlab.com/octo/app", "git@gitlab.com:octo/app", "https://jo:hunter2@example.com/octo/app", "https://hunter2@github.com/octo", "octo/" + strings.Repeat("a", 101)} {
		if r, err := ParseGitHubRepo(s); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: %v, %v", s, r, err)
		}
	}
}

// The rules allow the requests of Git and of the REST API for the
// repository, and no request for another one, with each preset.
func TestGitHubRepoRules(t *testing.T) {
	type req struct {
		method, host, path string
		// write and read tell if the rules allow the request, with and
		// without the right to push.
		write, read bool
	}
	reqs := []req{
		{"GET", "github.com", "/octo/app.git/info/refs?service=git-upload-pack", true, true},
		{"POST", "github.com", "/octo/app.git/git-upload-pack", true, true},
		{"POST", "github.com", "/octo/app/git-upload-pack", true, true},
		{"POST", "github.com", "/octo/app.git/git-receive-pack", true, false},
		{"POST", "github.com", "/octo/app/git-receive-pack", true, false},
		{"POST", "github.com", "/octo/app.git/info/lfs/objects/batch", true, true},
		{"POST", "github.com", "/octo/app.git/info/lfs/locks", true, false},
		{"GET", "github.com", "/octo/app/releases/download/v1/app.tar.gz", true, true},
		{"GET", "api.github.com", "/repos/octo/app", true, true},
		{"POST", "api.github.com", "/repos/octo/app/pulls", true, false},
		{"POST", "uploads.github.com", "/repos/octo/app/releases/1/assets?name=x", true, false},
		{"GET", "raw.githubusercontent.com", "/octo/app/main/README.md", true, true},
		{"GET", "codeload.github.com", "/octo/app/tar.gz/refs/heads/main", true, true},
		{"GET", "release-assets.githubusercontent.com", "/github-production-release-asset/1", true, true},

		{"GET", "github.com", "/octo/app2.git/info/refs?service=git-upload-pack", false, false},
		{"GET", "github.com", "/octo/app.git/../other.git/info/refs", false, false},
		{"GET", "github.com", "/octo/app.git/%2e%2e/other.git/info/refs", false, false},
		{"POST", "github.com", "/evil/app.git/git-receive-pack", false, false},
		{"POST", "github.com", "/login/oauth/access_token", false, false},
		{"GET", "api.github.com", "/user/repos", false, false},
		{"GET", "api.github.com", "/repos/octo/app2", false, false},
		{"POST", "api.github.com", "/gists", false, false},
		{"POST", "api.github.com", "/graphql", false, false},
		{"GET", "raw.githubusercontent.com", "/evil/app/main/x", false, false},
		{"GET", "codeload.github.com", "/evil/app/tar.gz/main", false, false},
	}
	for _, preset := range []Preset{PresetBalanced, PresetDenyAll, PresetAllowAll} {
		for _, readOnly := range []bool{false, true} {
			e := newTestEngine(t, "default: "+string(preset)+"\n", Options{})
			for _, r := range (GitHubRepo{Owner: "octo", Name: "app", ReadOnly: readOnly}).Rules() {
				r.Sandbox, r.Source = "box", SourceUser
				if _, _, err := e.PutRule(r); err != nil {
					t.Fatal(err)
				}
			}
			for _, r := range reqs {
				want := r.write
				if readOnly {
					want = r.read
				}
				d := e.Decide(t.Context(), Request{Sandbox: "box", Host: r.host, Port: 443, Phase: PhaseHTTP, Method: r.method, Path: r.path})
				if (d.Action == Allow) != want {
					t.Errorf("%s, read only %v: %s %s%s: %s (%s)", preset, readOnly, r.method, r.host, r.path, d.Action, d.Reason)
				}
			}
			// The gateway must look at each request, so SSH does not work.
			for _, h := range GitHubRepoHosts {
				if d := e.Decide(t.Context(), Request{Sandbox: "box", Host: h, Port: 443}); d.Action != Allow || !d.HTTPRules {
					t.Errorf("%s: connection to %s: %+v", preset, h, d)
				}
			}
			if d := e.Decide(t.Context(), Request{Sandbox: "box", Host: "github.com", Port: 22}); d.Action == Allow && !d.HTTPRules {
				t.Errorf("%s: SSH to github.com: %+v", preset, d)
			}
			// Another sandbox keeps its access.
			if d := e.Decide(t.Context(), Request{Sandbox: "other", Host: "github.com", Port: 443, Phase: PhaseHTTP, Method: "GET", Path: "/x/y"}); (d.Action == Allow) != (preset != PresetDenyAll) {
				t.Errorf("%s: another sandbox: %+v", preset, d)
			}
		}
	}
}
