package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// requestAs returns a request with the principal p.
func requestAs(p principal) *http.Request {
	r := httptest.NewRequest("GET", "/v1/system/health", nil)
	return r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
}

func runPrincipal(roots ...string) principal {
	return principal{scope: "run", transport: TransportSSH, token: true, tokenID: "abcdefghijklmnop", tokenName: "ci", roots: roots}
}

func TestScopeOf(t *testing.T) {
	r := httptest.NewRequest("GET", "/v1/health", nil)
	if got := scopeOf(r); got != "admin" {
		t.Errorf("scope with no principal %q, want admin", got)
	}
	for _, sc := range []string{"read", "run", "admin"} {
		r := r.WithContext(withPrincipalScope(context.Background(), sc))
		if got := scopeOf(r); got != sc {
			t.Errorf("scope %q, want %q", got, sc)
		}
	}
	if !rootsAllow(r, "/home/u/proj") {
		t.Error("rootsAllow refused a path with no token")
	}
	if rootsAllow(r.WithContext(withPrincipalScope(context.Background(), "run")), "/home/u/proj") {
		t.Error("rootsAllow gave a path to a run token with no roots")
	}
	if rootsAllow(r.WithContext(withPrincipalScope(context.Background(), "read")), "/home/u/proj") {
		t.Error("rootsAllow gave a path to a read token")
	}
}

func TestTokensHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})

	rec.expect(t, "authorizeCreate", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj"}, nil)
	})
	rec.expect(t, "authorizePublish", func() {
		var p api.Port
		h.expect(http.StatusCreated, "POST", "/v1/sandboxes/box/ports", map[string]any{"host_port": 8080, "guest_port": 3000}, &p)
		if deref(p.HostIp) != "127.0.0.1" || p.HostPort != 8080 {
			t.Errorf("port %+v", p)
		}
	})
	var pull api.Operation
	rec.expect(t, "authorizePull", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/templates/pull", map[string]any{"ref": "ubuntu:24.04"}, &pull)
	})
	rec.expect(t, "redactOperation", func() {
		var op api.Operation
		h.expect(http.StatusOK, "GET", "/v1/operations/"+pull.Id, nil, &op)
		if op.Id != pull.Id || deref(op.Target) != "ubuntu:24.04" {
			t.Errorf("operation %+v", op)
		}
	})
	rec.expect(t, "redactEvent", func() {
		_, ch, _ := openEvents(t, h, "")
		e := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "disk-limit", Message: "full"}})
		m := nextEvent(t, ch)
		if m.event != "alert" || m.id == "" || e.Seq == 0 {
			t.Errorf("event %+v", m)
		}
	})
	rec.expect(t, "redactApproval", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = h.appr.AskSignature(ctx, approvals.Request{Sandbox: "box", SSH: &approvals.SSHSign{KeyFingerprint: "SHA256:key", Purpose: "ssh-auth"}})
		}()
		list := h.waitApprovals(1)
		if list[0].Sandbox != "box" || list[0].Ssh == nil {
			t.Errorf("approval %+v", list[0])
		}
		cancel()
		<-done
	})
	rec.expect(t, "fillSystemInfoRemote", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.DaemonId != nil || info.Client == nil || *info.Client != (api.ClientAccess{Scope: "admin", Transport: "local"}) {
			t.Errorf("system info remote fields %v %+v", info.DaemonId, info.Client)
		}
	})
}

func TestTokenHandlers(t *testing.T) {
	th := newTokenHarness(t)
	var list api.TokenList
	th.expect(http.StatusOK, "GET", "/v1/tokens", nil, &list)
	if len(list.Items) != 0 {
		t.Fatalf("tokens %+v", list.Items)
	}
	root := t.TempDir()
	var created api.TokenCreated
	th.expect(http.StatusCreated, "POST", "/v1/tokens", map[string]any{
		"name": "laptop", "scope": "run", "description": "my laptop", "expires_in": 3600, "roots": []string{root},
	}, &created)
	tok := created.Token
	if !strings.HasPrefix(created.Value, tokens.Prefix+tok.Id+"_") || tok.Name != "laptop" || tok.Scope != "run" ||
		deref(tok.Description) != "my laptop" || tok.ExpiresAt == nil || tok.ExpiresAt.Sub(tok.CreatedAt) != time.Hour ||
		tok.Roots == nil || (*tok.Roots)[0] != root || tok.Ephemeral != nil {
		t.Errorf("created %+v", tok)
	}
	var eph api.TokenCreated
	th.expect(http.StatusCreated, "POST", "/v1/tokens", map[string]any{"name": "mcp", "scope": "read", "ephemeral": true, "expires_in": 0}, &eph)
	if !deref(eph.Token.Ephemeral) || eph.Token.ExpiresAt != nil {
		t.Errorf("ephemeral %+v", eph.Token)
	}
	resp, body := th.do("GET", "/v1/tokens", nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), created.Value) || strings.Contains(string(body), eph.Value) {
		t.Errorf("list: status %d, or it holds a token value", resp.StatusCode)
	}
	th.expect(http.StatusOK, "GET", "/v1/tokens", nil, &list)
	if len(list.Items) != 2 || list.Items[0].Name != "laptop" || list.Items[1].Name != "mcp" {
		t.Errorf("list %+v", list.Items)
	}
	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"bad scope", map[string]any{"name": "x", "scope": "root"}, http.StatusBadRequest, "invalid_argument"},
		{"bad name", map[string]any{"name": "Bad Name", "scope": "read"}, http.StatusBadRequest, "invalid_argument"},
		{"roots on admin", map[string]any{"name": "x", "scope": "admin", "roots": []string{root}}, http.StatusBadRequest, "invalid_argument"},
		{"relative root", map[string]any{"name": "x", "scope": "run", "roots": []string{"rel"}}, http.StatusBadRequest, "invalid_argument"},
		{"negative expiry", map[string]any{"name": "x", "scope": "read", "expires_in": -1}, http.StatusBadRequest, "invalid_argument"},
		{"unknown field", map[string]any{"name": "x", "scope": "read", "value": "v"}, http.StatusBadRequest, "invalid_argument"},
		{"name taken", map[string]any{"name": "laptop", "scope": "read"}, http.StatusConflict, "conflict"},
	} {
		e := th.expectError(tc.status, tc.code, "POST", "/v1/tokens", tc.body)
		if e.Message == "" {
			t.Errorf("%s: %+v", tc.name, e)
		}
	}
	th.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/tokens/nosuchtoken", nil)
	e := th.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/tokens/"+created.Value, nil)
	if strings.Contains(e.Message, created.Value) {
		t.Error("the error quotes a token value")
	}
	th.expect(http.StatusNoContent, "DELETE", "/v1/tokens/laptop", nil, nil)
	th.expect(http.StatusNoContent, "DELETE", "/v1/tokens/"+eph.Token.Id, nil, nil)
	th.expect(http.StatusOK, "GET", "/v1/tokens", nil, &list)
	if len(list.Items) != 0 {
		t.Errorf("tokens after the revoke %+v", list.Items)
	}
	logs := th.logs.String()
	if strings.Contains(logs, created.Value) || strings.Contains(logs, eph.Value) {
		t.Error("the log holds a token value")
	}
	if !strings.Contains(logs, "created an API token") || !strings.Contains(logs, "revoked an API token") {
		t.Error("no log line for the token changes")
	}
}

func TestInsideRoots(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	out := filepath.Join(base, "out")
	for _, d := range []string{filepath.Join(root, "a"), out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustLink := func(target, link string) {
		t.Helper()
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
	}
	mustLink(out, filepath.Join(root, "escape"))
	mustLink(filepath.Join(root, "a"), filepath.Join(root, "inner"))
	mustLink(filepath.Join(base, "nothing"), filepath.Join(root, "broken"))
	mustLink(root, filepath.Join(base, "rootlink"))
	sep := string(filepath.Separator)
	for _, tc := range []struct {
		name  string
		roots []string
		path  string
		want  bool
	}{
		{"root", []string{root}, root, true},
		{"in root", []string{root}, filepath.Join(root, "a"), true},
		{"new folder", []string{root}, filepath.Join(root, "new", "deep"), true},
		{"link in root", []string{root}, filepath.Join(root, "inner"), true},
		{"link out of root", []string{root}, filepath.Join(root, "escape"), false},
		{"under a link out of root", []string{root}, filepath.Join(root, "escape", "x"), false},
		{"broken link", []string{root}, filepath.Join(root, "broken"), false},
		{"under a broken link", []string{root}, filepath.Join(root, "broken", "x"), false},
		{"dot dot", []string{root}, root + sep + ".." + sep + "out", false},
		{"prefix", []string{root}, root + "x", false},
		{"outside", []string{root}, out, false},
		{"no roots", nil, filepath.Join(root, "a"), false},
		{"relative", []string{root}, "a", false},
		{"NUL", []string{root}, root + sep + "a\x00b", false},
		{"root is a link", []string{filepath.Join(base, "rootlink")}, filepath.Join(base, "rootlink", "a"), true},
		{"real path of a link root", []string{filepath.Join(base, "rootlink")}, filepath.Join(root, "a"), false},
		{"second root", []string{out, root}, filepath.Join(root, "a"), true},
	} {
		if got := insideRoots(tc.roots, tc.path); got != tc.want {
			t.Errorf("%s: insideRoots(%v, %q) = %v, want %v", tc.name, tc.roots, tc.path, got, tc.want)
		}
	}
}

func TestAuthorizeCreate(t *testing.T) {
	s := &server{}
	root := t.TempDir()
	ws := filepath.Join(root, "proj")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	admin := requestAs(principal{scope: "admin", transport: TransportSSH, token: true})
	run := requestAs(runPrincipal(root))
	noRoots := requestAs(runPrincipal())
	read := requestAs(principal{scope: "read", transport: TransportSSH, token: true})
	str := func(s string) *string { return &s }
	yes := true
	npm, all, project := &[]api.PackageCacheName{"npm"}, api.PackageCacheScopeAll, api.PackageCacheScopeProject
	for _, tc := range []struct {
		name    string
		r       *http.Request
		body    api.SandboxCreate
		status  int
		reason  string
		message string
	}{
		{"admin any path", admin, api.SandboxCreate{Workspace: str(other), SshAgent: &api.SSHAgentConfig{Enabled: &yes}}, 0, "", ""},
		{"run in root", run, api.SandboxCreate{Workspace: str(ws), Mounts: &[]api.Mount{{Source: root, Destination: "/data"}}}, 0, "", ""},
		{"run loopback port", noRoots, api.SandboxCreate{Ports: &[]api.Port{{GuestPort: 80}, {HostIp: str("::1"), GuestPort: 80}}}, 0, "", ""},
		{"run open port", noRoots, api.SandboxCreate{Ports: &[]api.Port{{GuestPort: 80}, {HostIp: str("0.0.0.0"), GuestPort: 80}}}, 403, reasonInsufficientScope, ""},
		{"admin open port", admin, api.SandboxCreate{Ports: &[]api.Port{{HostIp: str("0.0.0.0"), GuestPort: 80}}}, 0, "", ""},
		{"run deny rule", noRoots, api.SandboxCreate{DenyNetwork: &[]string{"a.example"}}, 0, "", ""},
		{"run allow rule", noRoots, api.SandboxCreate{AllowNetwork: &[]string{"a.example"}}, 403, reasonInsufficientScope, ""},
		{"admin allow rule", admin, api.SandboxCreate{AllowNetwork: &[]string{"a.example"}}, 0, "", ""},
		{"run mountless", noRoots, api.SandboxCreate{Template: str("ubuntu:24.04")}, 0, "", ""},
		{"run outside", run, api.SandboxCreate{Workspace: str(other)}, 403, "", "the workspace is not in the roots of the token"},
		{"run mount outside", run, api.SandboxCreate{Workspace: str(ws), Mounts: &[]api.Mount{{Source: root, Destination: "/a"}, {Source: other, Destination: "/b"}}}, 403, "", "mounts[1].source is not in the roots of the token"},
		{"run no roots", noRoots, api.SandboxCreate{Workspace: str(ws)}, 403, "", "the workspace is a host folder, and the token has no roots"},
		{"read", read, api.SandboxCreate{Workspace: str(ws)}, 403, reasonInsufficientScope, "this request needs the run scope; the token has the read scope"},
		{"admin caches of all projects", admin, api.SandboxCreate{Caches: npm, CacheScope: &all}, 0, "", ""},
		{"caches of all projects", noRoots, api.SandboxCreate{Caches: npm, CacheScope: &all}, 403, reasonInsufficientScope, "this request needs the admin scope; the token has the run scope"},
		{"caches of the project", run, api.SandboxCreate{Workspace: str(ws), Caches: npm, CacheScope: &project}, 0, "", ""},
		{"ssh agent", run, api.SandboxCreate{SshAgent: &api.SSHAgentConfig{Enabled: &yes}}, 403, reasonInsufficientScope, "this request needs the admin scope; the token has the run scope"},
		{"ssh agent off", run, api.SandboxCreate{SshAgent: &api.SSHAgentConfig{}}, 0, "", ""},
		{"sensitive folder", run, api.SandboxCreate{Workspace: str(ws), AllowSensitiveFolders: &yes}, 403, reasonInsufficientScope, ""},
		{"agent config", run, api.SandboxCreate{Workspace: str(ws), AgentConfig: &yes}, 403, reasonInsufficientScope, ""},
		{"agent configuration", run, api.SandboxCreate{Workspace: str(ws), AgentConfig: &yes}, 403, reasonInsufficientScope, ""},
		{"layout template", run, api.SandboxCreate{Template: str(" oci-layout:/srv/img")}, 403, reasonInsufficientScope, ""},
		{"archive template", run, api.SandboxCreate{Template: str("docker-archive:/srv/img.tar")}, 403, reasonInsufficientScope, ""},
		{"layout kit", run, api.SandboxCreate{Kits: &[]api.KitRefArgs{{Ref: "docker.io/acme/kit:1"}, {Ref: "oci-layout:/srv/kit"}}}, 403, reasonInsufficientScope, ""},
		{"kit host path", run, api.SandboxCreate{KitOptions: &api.KitOptions{SshKnownHosts: str("/home/u/.ssh/known_hosts")}}, 403, reasonInsufficientScope, ""},
		{"kit skills store", run, api.SandboxCreate{KitOptions: &api.KitOptions{SkillsHostStore: str("/srv/skills")}}, 403, reasonInsufficientScope, ""},
		{"kit git off", run, api.SandboxCreate{KitOptions: &api.KitOptions{GitIdentityConfig: str("off"), ClipboardIsolated: &yes}}, 0, "", ""},
		{"model of the settings", run, api.SandboxCreate{Model: &api.ModelServer{Name: str("a")}}, 0, "", ""},
		{"no model server", run, api.SandboxCreate{Model: &api.ModelServer{Provider: str("none")}}, 0, "", ""},
		{"OpenRouter", run, api.SandboxCreate{Model: &api.ModelServer{Provider: str("openrouter"), Name: str("a")}}, 0, "", ""},
		{"OpenRouter at another URL", run, api.SandboxCreate{Model: &api.ModelServer{Provider: str("openrouter"), BaseUrl: str("http://10.0.0.1")}}, 403, reasonInsufficientScope, ""},
		{"model server on the host", run, api.SandboxCreate{Model: &api.ModelServer{Provider: str("ollama")}}, 403, reasonInsufficientScope, ""},
		{"base URL", run, api.SandboxCreate{Model: &api.ModelServer{BaseUrl: str("http://localhost:1")}}, 403, reasonInsufficientScope, ""},
		{"model server for an admin", admin, api.SandboxCreate{Model: &api.ModelServer{Provider: str("ollama")}}, 0, "", ""},
		{"kit git file", run, api.SandboxCreate{KitOptions: &api.KitOptions{GitIdentityConfig: str("/home/u/.gitconfig")}}, 403, reasonInsufficientScope, ""},
	} {
		e := s.authorizeCreate(tc.r, &tc.body)
		switch {
		case tc.status == 0 && e != nil:
			t.Errorf("%s: %+v", tc.name, e)
		case tc.status == 0:
		case e == nil:
			t.Errorf("%s: no error", tc.name)
		case e.Status != tc.status || e.Reason != tc.reason || tc.message != "" && e.Message != tc.message || e.Hint == "":
			t.Errorf("%s: %+v", tc.name, e)
		}
	}
}

// writeTestFile writes a file and its folders.
func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeInRoots(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	common := filepath.Join(repo, ".git")
	writeTestFile(t, filepath.Join(common, "HEAD"), "ref: refs/heads/main\n")
	// A linked worktree of the branch feat in the folder next to the
	// repository, and one of the branch far outside it.
	writeTestFile(t, filepath.Join(common, "worktrees", "feat", "HEAD"), "ref: refs/heads/feat\n")
	writeTestFile(t, filepath.Join(common, "worktrees", "feat", "gitdir"), filepath.Join(repo+".worktrees", "feat", ".git")+"\n")
	far := t.TempDir()
	writeTestFile(t, filepath.Join(common, "worktrees", "far", "HEAD"), "ref: refs/heads/far\n")
	writeTestFile(t, filepath.Join(common, "worktrees", "far", "gitdir"), filepath.Join(far, "far", ".git")+"\n")
	// A linked worktree as the workspace.
	linked := filepath.Join(repo+".worktrees", "feat")
	writeTestFile(t, filepath.Join(linked, ".git"), "gitdir: "+filepath.Join(common, "worktrees", "feat")+"\n")
	writeTestFile(t, filepath.Join(common, "worktrees", "feat", "commondir"), "../..\n")
	// A linked worktree in another folder: a new worktree goes next to the
	// main work tree, not next to the linked one.
	other := t.TempDir()
	away := filepath.Join(other, "away")
	writeTestFile(t, filepath.Join(common, "worktrees", "away", "HEAD"), "ref: refs/heads/away\n")
	writeTestFile(t, filepath.Join(common, "worktrees", "away", "gitdir"), filepath.Join(away, ".git")+"\n")
	writeTestFile(t, filepath.Join(common, "worktrees", "away", "commondir"), "../..\n")
	writeTestFile(t, filepath.Join(away, ".git"), "gitdir: "+filepath.Join(common, "worktrees", "away")+"\n")
	sub := filepath.Join(repo, "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(base, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		roots  []string
		ws     string
		branch string
		want   bool
	}{
		{"new branch", []string{base}, repo, "new", true},
		{"from a sub folder", []string{base}, sub, "new", true},
		{"root is the repository", []string{repo}, repo, "new", false},
		{"two roots", []string{repo, repo + ".worktrees"}, repo, "new", true},
		{"existing worktree in roots", []string{base}, repo, "feat", true},
		{"existing worktree outside", []string{base}, repo, "far", false},
		{"existing worktree in a second root", []string{base, far}, repo, "far", true},
		{"linked worktree as workspace", []string{base}, linked, "new", true},
		{"main work tree outside", []string{other, common}, away, "new", false},
		{"main work tree in a second root", []string{other, base}, away, "new", true},
		{"not a repository", []string{base}, plain, "new", false},
	} {
		if got := worktreeInRoots(tc.roots, tc.ws, tc.branch); got != tc.want {
			t.Errorf("%s: worktreeInRoots = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A symbolic link in the path of a root, of the workspace, or of the
	// path that Git records.
	links := t.TempDir()
	link := func(name, target string) string {
		t.Helper()
		l := filepath.Join(links, name)
		if err := os.Symlink(target, l); err != nil {
			t.Skipf("cannot make a symbolic link: %v", err)
		}
		return l
	}
	lbase, lrepo, lfar := link("base", base), link("repo", repo), link("far", far)
	broken := link("broken", filepath.Join(links, "none"))
	linkedGitdir := func(branch, tree string) {
		t.Helper()
		writeTestFile(t, filepath.Join(common, "worktrees", branch, "HEAD"), "ref: refs/heads/"+branch+"\n")
		writeTestFile(t, filepath.Join(common, "worktrees", branch, "gitdir"), filepath.Join(tree, ".git")+"\n")
	}
	linkedGitdir("vialink", filepath.Join(lbase, "repo.worktrees", "vialink"))
	linkedGitdir("escape", filepath.Join(link("escape", far), "tree"))
	linkedGitdir("dangling", filepath.Join(broken, "tree"))
	// Two linked worktrees whose .git files have a path with a link. Git
	// resolves the link, so the new worktree is next to the real repository,
	// in the root.
	recorded := func(name, repo string) string {
		tree := filepath.Join(base, name)
		linkedGitdir(name, tree)
		writeTestFile(t, filepath.Join(common, "worktrees", name, "commondir"), "../..\n")
		writeTestFile(t, filepath.Join(tree, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", name)+"\n")
		return tree
	}
	inRoot, nextToLink := recorded("inroot", filepath.Join(lbase, "repo")), recorded("nexttolink", lrepo)
	// The folder of the worktrees is a link out of the root.
	base2 := t.TempDir()
	repo2 := filepath.Join(base2, "repo")
	writeTestFile(t, filepath.Join(repo2, ".git", "HEAD"), "ref: refs/heads/main\n")
	if err := os.Symlink(far, repo2+".worktrees"); err != nil {
		t.Fatal(err)
	}
	lbase2 := link("base2", base2)
	// The .git file of a linked worktree has a path with a link.
	viagit := filepath.Join(repo+".worktrees", "viagit")
	writeTestFile(t, filepath.Join(viagit, ".git"), "gitdir: "+filepath.Join(lrepo, ".git", "worktrees", "feat")+"\n")
	// A part of the branch name is a link out of the root.
	if err := os.Symlink(far, filepath.Join(repo+".worktrees", "out")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		roots  []string
		ws     string
		branch string
		want   bool
	}{
		{"root with a link", []string{lbase}, filepath.Join(lbase, "repo"), "new", true},
		{"root with a link, existing worktree", []string{lbase}, filepath.Join(lbase, "repo"), "feat", true},
		{"root with a link, worktree outside", []string{lbase}, filepath.Join(lbase, "repo"), "far", false},
		{"second root with a link", []string{lbase, lfar}, filepath.Join(lbase, "repo"), "far", true},
		{"root with a link is the repository", []string{lrepo}, lrepo, "new", false},
		{"workspace not in the root as given", []string{lbase}, repo, "new", false},
		{"link to the workspace not in a root", []string{base}, lrepo, "new", false},
		{"Git records a path with a link", []string{base}, repo, "vialink", true},
		{"Git records a path with a link in a linked worktree", []string{base}, viagit, "new", true},
		{"Git records the main work tree in a link to the root", []string{base}, inRoot, "new", true},
		{"Git records a link to the main work tree", []string{base}, nextToLink, "new", true},
		{"Git records a link out of the root", []string{base, links}, repo, "escape", false},
		{"Git records a broken link", []string{base, links}, repo, "dangling", false},
		{"worktrees folder is a link out of the root", []string{lbase2}, filepath.Join(lbase2, "repo"), "new", false},
		{"branch folder is a link out of the root", []string{base}, repo, "out/new", false},
		{"branch folder is a link to a second root", []string{base, far}, repo, "out/new", false},
		{"broken root", []string{broken}, repo, "new", false},
		{"broken root and a good root", []string{broken, lbase}, filepath.Join(lbase, "repo"), "new", true},
		{"relative root", []string{"."}, repo, "new", false},
	} {
		if got := worktreeInRoots(tc.roots, tc.ws, tc.branch); got != tc.want {
			t.Errorf("%s: worktreeInRoots = %v, want %v", tc.name, got, tc.want)
		}
	}
	// The create check uses it.
	s := &server{}
	str := func(s string) *string { return &s }
	r := requestAs(runPrincipal(repo))
	e := s.authorizeCreate(r, &api.SandboxCreate{Workspace: str(repo), Worktree: str("new")})
	if e == nil || e.Status != http.StatusForbidden || e.Message != "the worktree folder is not in the roots of the token" {
		t.Errorf("create with a worktree: %+v", e)
	}
	// A linked worktree as the workspace: the manager also gives the
	// sandbox its main Git directory, so that folder must be in a root.
	for _, tc := range []struct {
		name  string
		roots []string
		want  string
	}{
		{"main Git directory outside the roots", []string{repo + ".worktrees"}, "the workspace is a linked Git worktree, and its main Git directory is not in the roots of the token"},
		{"main Git directory in a root", []string{repo + ".worktrees", common}, ""},
		{"one root for both", []string{base}, ""},
		{"one root with a link for both", []string{lbase}, ""},
		{"root with a link, main Git directory outside", []string{link("trees", repo+".worktrees")}, "the workspace is a linked Git worktree, and its main Git directory is not in the roots of the token"},
	} {
		ws := linked
		switch tc.roots[0] {
		case lbase:
			ws = filepath.Join(lbase, "repo.worktrees", "feat")
		case filepath.Join(links, "trees"):
			ws = filepath.Join(links, "trees", "feat")
		}
		e := s.authorizeCreate(requestAs(runPrincipal(tc.roots...)), &api.SandboxCreate{Workspace: str(ws)})
		switch {
		case tc.want == "" && e != nil:
			t.Errorf("%s: %+v", tc.name, e)
		case tc.want != "" && (e == nil || e.Status != http.StatusForbidden || e.Message != tc.want || e.Hint == ""):
			t.Errorf("%s: %+v, want 403 %q", tc.name, e, tc.want)
		}
	}
	admin := requestAs(principal{scope: "admin", transport: TransportSSH, token: true})
	if e := s.authorizeCreate(admin, &api.SandboxCreate{Workspace: str(linked)}); e != nil {
		t.Errorf("admin with a linked worktree: %+v", e)
	}
}

// TestWorktreeCheck checks the folder that Git gives for a worktree. The
// create of a run token has the check, and the create of an admin has none.
func TestWorktreeCheck(t *testing.T) {
	base, far, links := t.TempDir(), t.TempDir(), t.TempDir()
	root := filepath.Join(links, "root")
	if err := os.Symlink(base, root); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	escape := filepath.Join(base, "escape")
	if err := os.Symlink(far, escape); err != nil {
		t.Fatal(err)
	}
	tree, common := filepath.Join(base, "tree"), filepath.Join(base, "repo", ".git")
	if worktreeCheck(requestAs(principal{scope: "admin"})) != nil {
		t.Error("the admin scope has a check")
	}
	for _, tc := range []struct {
		name  string
		roots []string
		ws    workspace.Info
		want  bool
	}{
		{"in the root", []string{base}, workspace.Info{RealPath: tree, CommonDir: common}, true},
		{"root with a link", []string{root}, workspace.Info{RealPath: tree, CommonDir: common}, true},
		{"no main Git directory", []string{base}, workspace.Info{RealPath: tree}, true},
		{"outside", []string{base}, workspace.Info{RealPath: far, CommonDir: common}, false},
		{"link out of the root", []string{base}, workspace.Info{RealPath: escape, CommonDir: common}, false},
		{"main Git directory outside", []string{base}, workspace.Info{RealPath: tree, CommonDir: far}, false},
		{"no roots", nil, workspace.Info{RealPath: tree}, false},
		{"no path", []string{base}, workspace.Info{}, false},
	} {
		if got := worktreeCheck(requestAs(runPrincipal(tc.roots...)))(tc.ws); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	// The create handler gives the check to the manager.
	th := newTokenHarness(t)
	mgr := th.withFakeManager()
	repo := filepath.Join(base, "repo")
	writeTestFile(t, filepath.Join(common, "HEAD"), "ref: refs/heads/main\n")
	_, value := th.token("ci", tokens.ScopeRun, base)
	body := map[string]any{"agent": "claude", "workspace": repo, "worktree": "new"}
	if ans := th.send(TransportSSH, "POST", "/v1/sandboxes", value, body); ans.status != http.StatusAccepted {
		t.Fatalf("create with a run token: %d %s", ans.status, ans.body)
	}
	if f := mgr.lastReq.WorktreeAllowed; f == nil || f(workspace.Info{RealPath: far}) || !f(workspace.Info{RealPath: tree}) {
		t.Error("the request of a run token has no correct worktree check")
	}
	th.expect(http.StatusAccepted, "POST", "/v1/sandboxes", body, nil)
	if mgr.lastReq.WorktreeAllowed != nil {
		t.Error("the request of an admin has a worktree check")
	}
}

func TestAuthorizePublishAndPull(t *testing.T) {
	s := &server{}
	run := requestAs(runPrincipal())
	admin := requestAs(principal{scope: "admin"})
	for _, tc := range []struct {
		ip   *string
		want bool
	}{
		{nil, true},
		{ptr("127.0.0.1"), true},
		{ptr("127.1.2.3"), true},
		{ptr("::1"), true},
		{ptr("::ffff:127.0.0.1"), true},
		{ptr("0.0.0.0"), false},
		{ptr("::"), false},
		{ptr("192.0.2.10"), false},
	} {
		e := s.authorizePublish(run, &api.Port{HostIp: tc.ip, HostPort: 8080, GuestPort: 80})
		if (e == nil) != tc.want {
			t.Errorf("publish on %v: %+v", deref(tc.ip), e)
		}
		if e != nil && (e.Status != http.StatusForbidden || e.Reason != reasonInsufficientScope) {
			t.Errorf("publish on %v: %+v", deref(tc.ip), e)
		}
		if e := s.authorizePublish(admin, &api.Port{HostIp: tc.ip}); e != nil {
			t.Errorf("admin publish on %v: %+v", deref(tc.ip), e)
		}
	}
	for ref, want := range map[string]bool{
		"ubuntu:24.04":              true,
		"ghcr.io/acme/img:1":        true,
		"oci-layout:/srv/img":       false,
		"docker-archive:/srv/i.tar": false,
	} {
		if e := s.authorizePull(run, ref); (e == nil) != want {
			t.Errorf("pull %q: %+v", ref, e)
		}
		if e := s.authorizePull(admin, ref); e != nil {
			t.Errorf("admin pull %q: %+v", ref, e)
		}
	}
}

func TestAuthorizeTemplateImport(t *testing.T) {
	th := newTokenHarness(t)
	th.withFakeManager()
	if err := os.WriteFile(th.paths.SettingsFile(), []byte("agents:\n  opencode: acme/opencode-tpl:2\n  kiro: docker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := th.live.Reload(); err != nil {
		t.Fatal(err)
	}
	_, run := th.token("ci", tokens.ScopeRun)
	_, admin := th.token("root", tokens.ScopeAdmin)
	base := th.live.Get().BaseImage()
	for _, tc := range []struct {
		query  string
		token  string
		denied bool
	}{
		{"format=docker-archive", run, true},
		{"format=docker-archive&tag=sandpit.invalid/opencode:1", run, true},
		{"format=docker-archive&tag=" + base, run, true},
		{"format=docker-archive&tag=docker.io/acme/opencode-tpl:2", run, true},
		{"format=docker-archive&tag=ghcr.io/itbm-labs/sandpit/base:1", run, true},
		{"format=docker-archive&tag=ghcr.io/itbm-labs/sandpit/base:1-docker", run, true},
		{"format=docker-archive&tag=docker:latest", run, false},
		{"format=docker-archive&tag=my-template:1", run, false},
		{"format=docker-archive", admin, false},
		{"format=docker-archive&tag=" + base, admin, false},
	} {
		a := th.send(TransportSSH, "POST", "/v1/templates/import?"+tc.query, tc.token, []byte("tar"), "Content-Type", "application/x-tar")
		denied := a.status == http.StatusForbidden
		if denied != tc.denied {
			t.Errorf("%s: status %d %s", tc.query, a.status, a.body)
		}
		if denied && deref(a.apiError(t).Reason) != reasonInsufficientScope {
			t.Errorf("%s: %s", tc.query, a.body)
		}
	}
}

func TestRedaction(t *testing.T) {
	s := &server{}
	run := requestAs(runPrincipal())
	admin := requestAs(principal{scope: "admin"})
	const full = "https://user:pass@auth.example.test/authorize?client_id=c&state=SECRET-STATE#frag"
	ob := events.OAuthBrowser{Sandbox: "box", Decision: events.OAuthBrowserNotOpened, Reason: "why", Host: "auth.example.test",
		Path: "/authorize", Login: true, RedirectPort: 4567, URL: full}
	for _, data := range []any{ob, &ob} {
		e := events.Event{Type: events.TypeOAuthBrowser, Data: data}
		if !s.redactEvent(run, &e) {
			t.Fatal("the event was dropped")
		}
		got, ok := e.Data.(events.OAuthBrowser)
		if !ok || got != (events.OAuthBrowser{Sandbox: "box", Decision: events.OAuthBrowserNotOpened, Host: "auth.example.test", Login: true}) {
			t.Errorf("redacted event %+v", e.Data)
		}
		e = events.Event{Type: events.TypeOAuthBrowser, Data: data}
		s.redactEvent(admin, &e)
		if e.Data != data {
			t.Errorf("admin event %+v", e.Data)
		}
	}
	if ob.URL != full || ob.Reason != "why" {
		t.Error("the redaction changed the shared data")
	}
	p := approvals.Pending{ID: "a1", Kind: approvals.KindBrowser, Sandbox: "box",
		Browser: &approvals.BrowserRequest{URL: full, Host: "auth.example.test", Path: "/authorize", Login: true}}
	for _, data := range []any{p, &p} {
		e := events.Event{Type: events.TypeApprovalRequested, Data: data}
		s.redactEvent(run, &e)
		got, ok := e.Data.(approvals.Pending)
		if !ok || got.Browser == nil || got.Browser.URL != "https://auth.example.test/authorize" || got.Browser.Host != "auth.example.test" || got.ID != "a1" {
			t.Errorf("redacted approval event %+v", e.Data)
		}
	}
	if p.Browser.URL != full {
		t.Error("the redaction changed the shared approval")
	}
	a := api.Approval{Id: "a1", Browser: &api.BrowserApproval{Url: full, Host: "auth.example.test", Path: "/authorize"}}
	shared := a.Browser
	s.redactApproval(run, &a)
	if a.Browser.Url != "https://auth.example.test/authorize" || shared.Url != full {
		t.Errorf("approval %+v", a.Browser)
	}
	a.Browser = shared
	s.redactApproval(admin, &a)
	if a.Browser.Url != full {
		t.Errorf("admin approval %+v", a.Browser)
	}
	op := api.Operation{Id: "op1", Login: &api.SecretLogin{}}
	s.redactOperation(admin, &op)
	if op.Login == nil {
		t.Error("admin lost the login")
	}
	s.redactOperation(run, &op)
	if op.Login != nil {
		t.Error("the run token sees the login")
	}
	if urlWithoutQuery("%zz") != "" {
		t.Error("a bad URL was kept")
	}
}

func TestRedactedEventStream(t *testing.T) {
	th := newTokenHarness(t)
	_, value := th.token("viewer", tokens.ScopeRead)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", th.ssh.URL+"/v1/events?types=oauth.browser", nil)
	req.Header.Set("Authorization", "Bearer "+value)
	resp, err := th.ssh.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ch := readSSE(resp.Body)
	th.bus.Publish(events.Event{Type: events.TypeOAuthBrowser, Sandbox: "box", Data: events.OAuthBrowser{
		Sandbox: "box", Decision: events.OAuthBrowserNotOpened, Host: "auth.example.test", Path: "/authorize",
		Login: true, URL: "https://auth.example.test/authorize?state=SECRET-STATE",
	}})
	m := nextEvent(t, ch)
	if m.event != events.TypeOAuthBrowser || strings.Contains(m.data, "SECRET-STATE") || strings.Contains(m.data, "/authorize") ||
		!strings.Contains(m.data, "auth.example.test") {
		t.Errorf("event %+v", m)
	}
}

func TestCancelLoginNeedsAdmin(t *testing.T) {
	th := newTokenHarness(t)
	mgr := th.withFakeManager()
	block := make(chan struct{})
	defer close(block)
	op, err := mgr.RunHostOp(sandbox.OpSecretLogin, "global/anthropic", func(ctx context.Context, _ *sandbox.Operation) error {
		select {
		case <-ctx.Done():
		case <-block:
		}
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	login := &oauth.HostLogin{ID: op.ID, Method: oauth.LoginManual, AuthorizeURL: "https://auth.example.test/a?state=S"}
	if err := mgr.SetOperationLogin(op.ID, login); err != nil {
		t.Fatal(err)
	}
	_, run := th.token("ci", tokens.ScopeRun)
	_, admin := th.token("root", tokens.ScopeAdmin)
	a := th.send(TransportSSH, "GET", "/v1/operations/"+op.ID, admin, nil)
	if a.status != http.StatusOK || !strings.Contains(string(a.body), "auth.example.test") {
		t.Errorf("admin get: status %d %s", a.status, a.body)
	}
	a = th.send(TransportSSH, "GET", "/v1/operations/"+op.ID, run, nil)
	if a.status != http.StatusOK || strings.Contains(string(a.body), "auth.example.test") {
		t.Errorf("run get: status %d %s", a.status, a.body)
	}
	a = th.send(TransportSSH, "DELETE", "/v1/operations/"+op.ID, run, nil)
	if e := a.apiError(t); a.status != http.StatusForbidden || deref(e.Reason) != reasonInsufficientScope {
		t.Errorf("run cancel: status %d %+v", a.status, e)
	}
	a = th.send(TransportSSH, "DELETE", "/v1/operations/"+op.ID, admin, nil)
	if a.status != http.StatusAccepted {
		t.Errorf("admin cancel: status %d %s", a.status, a.body)
	}
}
