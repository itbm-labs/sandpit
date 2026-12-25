package services

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// setHome makes a home folder for the test.
func setHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func mkdir(t *testing.T, elem ...string) string {
	t.Helper()
	p := filepath.Join(elem...)
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckFolder(t *testing.T) {
	home := setHome(t)
	project := mkdir(t, home, "src", "my project")
	mkdir(t, project, ".git")
	sub := mkdir(t, project, "web", "app")
	file := filepath.Join(home, "notes.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	ctx := context.Background()
	for _, tc := range []struct {
		in   string
		want Folder
	}{
		{"~/src/my project", Folder{Path: project, State: FolderOK, Repo: project}},
		{project + "/", Folder{Path: project, State: FolderOK, Repo: project}},
		{sub, Folder{Path: sub, State: FolderOK, Repo: project}},
		{"~", Folder{Path: home, State: FolderOK, Home: true}},
		{"~/nothing", Folder{Path: filepath.Join(home, "nothing"), State: FolderMissing}},
		{file, Folder{Path: file, State: FolderFile}},
		{"~/notes.txt/x", Folder{Path: filepath.Join(file, "x"), State: FolderMissing}},
	} {
		got, err := e.set.App.CheckFolder(ctx, tc.in)
		if err != nil || *got != tc.want {
			t.Errorf("CheckFolder(%q) = %+v, %v, want %+v", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"", "src", "./src", "~other/src", "/a\nb", "/a\u202eb", "/" + strings.Repeat("x", maxHostPath)} {
		if got, err := e.set.App.CheckFolder(ctx, in); errCode(err) != CodeInvalid {
			t.Errorf("CheckFolder(%.20q) = %+v, %v", in, got, err)
		}
	}
	if _, err := e.set.App.CheckFolder(ctx, "src"); AsError(err).Hint == "" {
		t.Error("a relative path has no hint")
	}
}

// remoteEnv is an env whose client is for a daemon on another computer. The
// daemon does not answer.
func remoteEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, func(d *Deps) {
		c, err := client.New("ssh://me@build.example.com", client.WithSSHCommand(filepath.Join(t.TempDir(), "no-ssh")))
		if err != nil {
			t.Fatal(err)
		}
		d.Client, d.Host = c, "ssh://me@build.example.com"
	})
}

func TestFoldersOfRemoteDaemon(t *testing.T) {
	setHome(t)
	e := remoteEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c := e.set.App.Computer(ctx); !c.Remote || c.Host != "ssh://me@build.example.com" || c.CPUs != 0 {
		t.Errorf("Computer = %+v", c)
	}
	// This computer cannot look at the folders of the other computer.
	if f, err := e.set.App.CheckFolder(ctx, "/srv/project"); err != nil || f.State != FolderUnknown || f.Path != "/srv/project" {
		t.Errorf("CheckFolder = %+v, %v", f, err)
	}
	for _, in := range []string{"~/project", "project"} {
		if _, err := e.set.App.CheckFolder(ctx, in); errCode(err) != CodeInvalid || !strings.Contains(AsError(err).Hint, "computer of the daemon") {
			t.Errorf("CheckFolder(%q) = %v", in, err)
		}
	}
	// The recent folders of this computer are not on the other one.
	dir := t.TempDir()
	if err := e.set.App.d.Recent.Add(dir); err != nil {
		t.Fatal(err)
	}
	if l, err := e.set.App.RecentFolders(ctx); err != nil || len(l) != 0 {
		t.Errorf("RecentFolders = %q, %v", l, err)
	}
}

// lastBody decodes the body of the last request.
func lastBody(t *testing.T, srv *clienttest.Server, method, path string, v any) {
	t.Helper()
	reqs := srv.RequestsTo(method, path)
	if len(reqs) == 0 {
		t.Fatalf("no request %s %s", method, path)
	}
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, v); err != nil {
		t.Fatal(err)
	}
}

func TestComputer(t *testing.T) {
	e := newEnv(t)
	if c := e.set.App.Computer(context.Background()); c != (Computer{CPUs: 4}) {
		t.Errorf("Computer = %+v", c)
	}
}

func TestRecentFolders(t *testing.T) {
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	ctx := context.Background()
	if l, err := e.set.App.RecentFolders(ctx); err != nil || l == nil || len(l) != 0 {
		t.Errorf("with no sandbox: %q, %v", l, err)
	}
	dir := t.TempDir()
	old, older, gone := mkdir(t, dir, "old"), mkdir(t, dir, "older"), filepath.Join(dir, "gone")
	now := time.Now()
	e.srv.Lock()
	for i, p := range []string{older, old, gone} {
		id := "0123456789a" + string(rune('0'+i))
		e.srv.Sandboxes[id] = &api.Sandbox{Id: id, Name: id, Workspace: &p, CreatedAt: now.Add(time.Duration(i) * time.Hour)}
	}
	e.srv.Unlock()
	req := claudeRequest(t)
	e.end(e.create(req).ID)
	want := []string{*req.Workspace, old, older}
	if l, err := e.set.App.RecentFolders(ctx); err != nil || !slices.Equal(l, want) {
		t.Errorf("RecentFolders = %q, %v, want %q", l, err, want)
	}
	// A request that the daemon refuses is not a recent folder.
	bad := claudeRequest(t)
	bad.Name = ptr("box")
	bad.Template = ptr("sandpit.invalid/claude-code:0123456789ab")
	if _, err := e.set.Job.CreateSandbox(ctx, bad, NetworkDefault); err == nil {
		t.Fatal("the bad request did not fail")
	}
	if l, _ := e.set.App.RecentFolders(ctx); slices.Contains(l, *bad.Workspace) {
		t.Errorf("RecentFolders = %q", l)
	}
}

func TestCreateExpandsHome(t *testing.T) {
	home := setHome(t)
	project, data := mkdir(t, home, "project"), mkdir(t, home, "data")
	e := newJobEnv(t)
	e.addTemplate(officialRef(t, "claude-code"))
	mode := api.Direct
	req := api.SandboxCreate{
		Agent: "claude", Mode: &mode, Workspace: ptr("~/project"), Start: ptr(false),
		Mounts:   &[]api.Mount{{Source: "~/data", ReadOnly: ptr(true)}, {Source: data, Destination: "/data"}},
		SshAgent: &api.SSHAgentConfig{Enabled: ptr(true), Keys: &[]string{"SHA256:abc", "~/.ssh/id_ed25519", "me@laptop"}},
	}
	j := e.end(e.create(req).ID)
	if j.State != JobSucceeded || j.Folder != project {
		t.Fatalf("job %+v", j)
	}
	var got api.SandboxCreate
	lastBody(t, e.srv, "POST", "/v1/sandboxes", &got)
	if str(got.Workspace) != project {
		t.Errorf("the workspace is %q", str(got.Workspace))
	}
	if runtime.GOOS != "windows" {
		if m := *got.Mounts; m[0].Source != data || m[0].Destination != data || m[0].ReadOnly == nil || m[1].Destination != "/data" {
			t.Errorf("the mounts are %+v", m)
		}
	}
	if k := *got.SshAgent.Keys; !slices.Equal(k, []string{"SHA256:abc", filepath.Join(home, ".ssh", "id_ed25519"), "me@laptop"}) {
		t.Errorf("the keys are %q", k)
	}
	// The values of the page stay as they are.
	if (*req.Mounts)[0].Source != "~/data" || (*req.SshAgent.Keys)[1] != "~/.ssh/id_ed25519" {
		t.Errorf("the request changed: %+v", req)
	}
	for _, bad := range []api.SandboxCreate{
		{Agent: "claude", Mode: &mode, Workspace: ptr("project")},
		{Agent: "claude", Mode: &mode, Workspace: &project, Mounts: &[]api.Mount{{Source: "data"}}},
		{Agent: "claude", Mode: &mode, Workspace: &project, Mounts: &[]api.Mount{{}}},
	} {
		if _, err := e.set.Job.CreateSandbox(context.Background(), bad, NetworkDefault); errCode(err) != CodeInvalid {
			t.Errorf("CreateSandbox(%+v) = %v", bad, err)
		}
	}
}
