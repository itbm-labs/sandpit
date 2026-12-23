//go:build !windows

package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestTokenCreate checks token create: the value goes to stdout once, and
// the request has the scope, the expiry and the roots.
func TestTokenCreate(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.env["SANDPIT_HOST"] = rh.fake.host()

	rh.mustRun(0, "token", "create", "ci", "--scope", "read", "--expires", "30d", "--description", "the CI job")
	value := strings.TrimSpace(rh.out())
	if !strings.HasPrefix(value, "sandpit_") || strings.Count(rh.out(), "\n") != 1 {
		t.Errorf("stdout %q, want the value only", rh.out())
	}
	if !strings.Contains(rh.errs(), "Made the token ci") || !strings.Contains(rh.errs(), "scope read") || strings.Contains(rh.errs(), value) {
		t.Errorf("stderr %q", rh.errs())
	}
	reqs := rh.fake.requests("POST", "/v1/tokens")
	var req api.TokenCreate
	if len(reqs) != 1 || json.Unmarshal(reqs[0].Body, &req) != nil {
		t.Fatalf("requests %+v", reqs)
	}
	if req.Name != "ci" || req.Scope != api.TokenScopeRead || req.ExpiresIn == nil || *req.ExpiresIn != 30*86400 || str(req.Description) != "the CI job" || req.Roots != nil {
		t.Errorf("request %+v", req)
	}

	// A run token with roots: a relative root is relative to the current
	// folder for the local daemon. --expires never sends 0.
	rh.mustRun(0, "-q", "token", "create", "dev", "--scope", "run", "--root", "src", "--root", "/srv/work", "--expires", "never")
	if !strings.HasPrefix(rh.out(), "sandpit_") || rh.errs() != "" {
		t.Errorf("-q: %q %q", rh.out(), rh.errs())
	}
	reqs = rh.fake.requests("POST", "/v1/tokens")
	req = api.TokenCreate{}
	if err := json.Unmarshal(reqs[1].Body, &req); err != nil {
		t.Fatal(err)
	}
	if roots := strs(req.Roots); len(roots) != 2 || roots[0] != filepath.Join(rh.wd, "src") || roots[1] != "/srv/work" || req.ExpiresIn == nil || *req.ExpiresIn != 0 {
		t.Errorf("request %+v roots %q", req, strs(req.Roots))
	}

	// JSON has the token and the value.
	rh.mustRun(0, "--format", "json", "token", "create", "j", "--scope", "admin", "--expires", "12h")
	var created api.TokenCreated
	if err := json.Unmarshal([]byte(rh.out()), &created); err != nil || created.Token.Name != "j" || !strings.HasPrefix(created.Value, "sandpit_") {
		t.Errorf("JSON: %v\n%s", err, rh.out())
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"token", "create", "x"}, "needs --scope"},
		{[]string{"token", "create", "x", "--scope", "root"}, "the token scope must be read, run or admin"},
		{[]string{"token", "create", "X Y", "--scope", "run"}, "is not valid"},
		{[]string{"token", "create", "x", "--scope", "read", "--root", "/srv"}, "only a run token can have --root"},
		{[]string{"token", "create", "x", "--scope", "read", "--expires", "0.5s"}, "from 1 second"},
		{[]string{"token", "create", "x", "--scope", "read", "--expires", "soon"}, "use a time such as"},
		{[]string{"token", "create", "x", "--scope", "read", "--expires", "40000d"}, "number of days"},
		{[]string{"token", "create"}, "takes one token name"},
	} {
		if code := rh.run(tc.args...); code != 125 || !strings.Contains(rh.errs(), tc.want) {
			t.Errorf("sandpit %s: exit %d, want %q\n%s", strings.Join(tc.args, " "), code, tc.want, rh.errs())
		}
	}
	// The daemon refuses a name that another token has.
	if code := rh.run("token", "create", "ci", "--scope", "read"); code != 125 || !strings.Contains(rh.errs(), "another token has this name") || !strings.Contains(rh.errs(), "Hint: Use another name") {
		t.Errorf("same name: exit %d\n%s", code, rh.errs())
	}
}

// TestTokenLsRm checks token ls and token rm.
func TestTokenLsRm(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.env["SANDPIT_HOST"] = rh.fake.host()
	tok, value := rh.fake.addToken("ci", api.TokenScopeRead, nil)
	rh.fake.addToken("dev", api.TokenScopeRun, []string{"/srv/a", "/srv/b"})

	rh.mustRun(0, "token", "ls")
	lines := strings.Split(strings.TrimSpace(rh.out()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[1], tok.Id) || !strings.Contains(lines[2], "/srv/a,/srv/b") || !strings.Contains(lines[1], "never") {
		t.Errorf("token ls:\n%s", rh.out())
	}
	if strings.Contains(rh.out(), value) {
		t.Error("token ls has a value")
	}
	rh.mustRun(0, "-q", "token", "ls")
	if rh.out() != "ci\ndev\n" {
		t.Errorf("token ls -q: %q", rh.out())
	}
	rh.mustRun(0, "--format", "json", "token", "ls")
	var list api.TokenList
	if err := json.Unmarshal([]byte(rh.out()), &list); err != nil || len(list.Items) != 2 {
		t.Errorf("token ls JSON: %v\n%s", err, rh.out())
	}

	rh.mustRun(0, "token", "rm", tok.Id)
	if rh.out() != tok.Id+"\n" {
		t.Errorf("token rm: %q", rh.out())
	}
	if code := rh.run("token", "rm", "nope", "dev"); code != 125 || rh.out() != "dev\n" || !strings.Contains(rh.errs(), "Error: nope: no token has this ID or name") {
		t.Errorf("token rm nope dev: exit %d %q %q", code, rh.out(), rh.errs())
	}
	if got := rh.fake.tokenNames(); len(got) != 0 {
		t.Errorf("tokens after rm: %q", got)
	}
	rh.mustRun(0, "--format", "json", "token", "ls")
	if strings.TrimSpace(rh.out()) != `{"items":[]}` && !strings.Contains(rh.out(), `"items": []`) {
		t.Errorf("empty token ls JSON: %s", rh.out())
	}
}

// TestTokenCreateRemoteRoots checks that a remote daemon needs absolute
// roots: a relative path of the client means nothing on the server.
func TestTokenCreateRemoteRoots(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	_, value := rh.fake.addToken("admin", api.TokenScopeAdmin, nil)
	rh.env["SANDPIT_HOST"] = rh.fake.sshURL()
	rh.env["SANDPIT_TOKEN"] = value
	if code := rh.run("token", "create", "dev", "--scope", "run", "--root", "src"); code != 125 || !strings.Contains(rh.errs(), "give an absolute folder on the server") {
		t.Errorf("relative root: exit %d\n%s", code, rh.errs())
	}
	rh.mustRun(0, "-q", "token", "create", "dev", "--scope", "run", "--root", "/srv/work")
	reqs := rh.fake.requests("POST", "/v1/tokens")
	var req api.TokenCreate
	if len(reqs) != 1 || json.Unmarshal(reqs[0].Body, &req) != nil || strs(req.Roots)[0] != "/srv/work" || reqs[0].Token != value {
		t.Errorf("requests %+v", reqs)
	}
}
