package policy

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// GitHubRepo is a repository on github.com that a sandbox can use, with no
// other repository. Rules makes normal rules from it: the policy file has
// the rules and does not know the repository.
type GitHubRepo struct {
	Owner string
	Name  string
	// ReadOnly means that the sandbox can clone and read, and cannot push.
	ReadOnly bool
}

// GitHubRepoHosts are the hosts on which the rules of a GitHubRepo allow only
// the paths of the repository.
var GitHubRepoHosts = []string{"github.com", "api.github.com", "uploads.github.com", "raw.githubusercontent.com", "codeload.github.com"}

// githubFileHosts are the hosts to which GitHub sends the downloads of
// releases and of archives. The URLs are signed and have no name of a
// repository, so no path rule can limit them.
var githubFileHosts = []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com"}

var (
	githubOwner = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_-]{0,38})$`)
	githubName  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	// githubSSH is the short form of an SSH URL.
	githubSSH = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?([A-Za-z0-9.-]+):([^/].*)$`)
)

// errGitHubRepo does not repeat the text, because a URL can have a token.
var errGitHubRepo = errors.New("give the repository as OWNER/NAME, for example octo-org/octo-app")

// ParseGitHubRepo reads OWNER/NAME, or the URL of a repository on github.com
// in one of the forms that Git accepts. An error does not hold the text.
func ParseGitHubRepo(s string) (GitHubRepo, error) {
	s = strings.TrimSpace(s)
	host, path := "", s
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" {
			return GitHubRepo{}, errGitHubRepo
		}
		host, path = u.Hostname(), strings.TrimPrefix(u.Path, "/")
	} else if m := githubSSH.FindStringSubmatch(s); m != nil {
		host, path = m[1], m[2]
	}
	switch strings.ToLower(host) {
	case "", "github.com", "www.github.com", "ssh.github.com":
	default:
		return GitHubRepo{}, errors.New("the repository is not on github.com, so these rules cannot limit it; use sandpit policy allow http HOST --path /OWNER/NAME/**")
	}
	owner, name, _ := strings.Cut(strings.TrimSuffix(path, "/"), "/")
	name = strings.TrimSuffix(name, ".git")
	if !githubOwner.MatchString(owner) || !githubName.MatchString(name) || name == "." || name == ".." {
		return GitHubRepo{}, errGitHubRepo
	}
	return GitHubRepo{Owner: owner, Name: name}, nil
}

// String returns OWNER/NAME.
func (r GitHubRepo) String() string { return r.Owner + "/" + r.Name }

// Rules returns the rules for the repository, with no ID, scope and source.
// The HTTP rules come first and the network rule comes last, so that a
// caller that adds them one by one never opens a host completely.
//
// The HTTP rules have no port, so that they also stop Git over SSH to
// github.com: SSH shows no name of a repository.
func (r GitHubRepo) Rules() []Rule {
	repo, api := "/"+r.String(), "/repos/"+r.String()
	pages := []string{repo, repo + "/**", repo + ".git", repo + ".git/**"}
	read := []string{"GET", "HEAD"}
	http := func(hosts, methods, paths []string) Rule {
		return Rule{Action: Allow, Kind: KindHTTP, Hosts: hosts, Methods: methods, Paths: paths}
	}
	var out []Rule
	var apiMethods []string
	if r.ReadOnly {
		// A fetch is a POST too. A push is a POST to git-receive-pack.
		// Git LFS asks for the URLs of its files with a POST.
		apiMethods = read
		out = append(out, http([]string{"github.com"}, read, pages),
			http([]string{"github.com"}, []string{"POST"}, []string{repo + "/git-upload-pack", repo + ".git/git-upload-pack",
				repo + "/info/lfs/objects/batch", repo + ".git/info/lfs/objects/batch"}))
	} else {
		out = append(out, http([]string{"github.com"}, nil, pages))
	}
	out = append(out,
		http([]string{"api.github.com", "uploads.github.com"}, apiMethods, []string{api, api + "/**"}),
		http([]string{"raw.githubusercontent.com", "codeload.github.com"}, read, []string{repo + "/**"}))
	var hosts []string
	for _, h := range append(append([]string{}, GitHubRepoHosts...), githubFileHosts...) {
		hosts = append(hosts, h+":443")
	}
	return append(out, Rule{Action: Allow, Kind: KindNetwork, Hosts: hosts})
}
