package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// moveFakes sets up the daemon of the CLI (the source, h.srv) with the
// sandbox "box" in the state st, and a second fake (the target). Each has
// its own daemon ID.
func moveFakes(t *testing.T, h *harness, st api.SandboxState) (dst *clienttest.Server, sb *api.Sandbox) {
	t.Helper()
	dst = clienttest.New(t)
	h.srv.SetDaemonID(strings.Repeat("a", 32))
	dst.SetDaemonID(strings.Repeat("b", 32))
	sb = h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Mountless, State: st})
	return dst, sb
}

// stateOf returns the state of the sandbox name of a fake, or "" when the
// fake does not have it.
func stateOf(srv *clienttest.Server, name string) api.SandboxState {
	srv.Lock()
	defer srv.Unlock()
	for _, sb := range srv.Sandboxes {
		if sb.Name == name {
			return sb.State
		}
	}
	return ""
}

// changed tells if the source got a stop, an export or a remove.
func changed(srv *clienttest.Server, sb *api.Sandbox) bool {
	srv.Lock()
	defer srv.Unlock()
	for _, r := range srv.Requests {
		if r.Path == "/v1/sandboxes/"+sb.Id+"/stop" || r.Path == "/v1/sandboxes/"+sb.Id+"/export" || r.Method == http.MethodDelete && strings.HasPrefix(r.Path, "/v1/sandboxes/") {
			return true
		}
	}
	return false
}

func TestMove(t *testing.T) {
	h := newHarness(t)
	dst, _ := moveFakes(t, h, api.SandboxStateRunning)
	h.mustRun(0, "move", "box", dst.Host())
	if want := "Sandbox box moved to " + dst.Host() + " (running).\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	for _, want := range []string{
		"Moving sandbox box to " + dst.Host() + "...\n",
		"Checking the sandbox on the target...\n",
		"Stopping the sandbox on the source...\n",
		"Copying the sandbox to the target...\n",
		"Removing the sandbox on the source...\n",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	if got := stateOf(h.srv, "box"); got != "" {
		t.Errorf("the source has the sandbox: %q", got)
	}
	if got := stateOf(dst, "box"); got != api.SandboxStateRunning {
		t.Errorf("target state %q", got)
	}
	imports := dst.SandboxImports()
	if len(imports) != 1 || imports[0].Name != "box" || !imports[0].Start || imports[0].Workspace != "" {
		t.Errorf("imports %+v", imports)
	}
}

func TestMoveOptions(t *testing.T) {
	h := newHarness(t)
	dst, _ := moveFakes(t, h, api.SandboxStateRunning)
	h.mustRun(0, "--format", "json", "move", "box", dst.Host(), "--name", "box2", "--keep", "--no-start", "--drop-mounts", "--allow-sensitive-folders")
	var out movedJSON
	if err := json.Unmarshal([]byte(h.out()), &out); err != nil {
		t.Fatalf("stdout %q: %v", h.out(), err)
	}
	if out.Sandbox.Name != "box2" || out.Target != dst.Host() || out.SourceRemoved || len(out.Warnings) == 0 {
		t.Errorf("json %+v", out)
	}
	if got := stateOf(h.srv, "box"); got != api.SandboxStateStopped {
		t.Errorf("source state %q", got)
	}
	if got := stateOf(dst, "box2"); got != api.SandboxStateStopped {
		t.Errorf("target state %q", got)
	}
	imports := dst.SandboxImports()
	if len(imports) != 1 || imports[0].Name != "box2" || imports[0].Start || !imports[0].DropMounts || !imports[0].AllowSensitive {
		t.Errorf("imports %+v", imports)
	}

	// -q prints the name, and the warnings go to stderr.
	h.mustRun(0, "-q", "move", "box", dst.Host(), "--name", "box3", "--keep")
	if h.out() != "box3\n" || !strings.Contains(h.errs(), "Warning: ") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
	// The source was stopped, so the target does not start the sandbox;
	// --start starts it.
	if got := stateOf(dst, "box3"); got != api.SandboxStateStopped {
		t.Errorf("box3 state %q", got)
	}
	h.mustRun(0, "move", "box", dst.Host(), "--name", "box4", "--start")
	if got := stateOf(dst, "box4"); got != api.SandboxStateRunning {
		t.Errorf("box4 state %q", got)
	}
}

func TestMoveWorkspace(t *testing.T) {
	h := newHarness(t)
	dst := clienttest.New(t)
	h.srv.SetDaemonID(strings.Repeat("a", 32))
	dst.SetDaemonID(strings.Repeat("b", 32))
	old := h.workspace("old")
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Direct, Workspace: &old, State: api.SandboxStateStopped})
	h.wd = h.workspace("new")
	// A local target: the CLI makes a relative path absolute.
	h.mustRun(0, "move", "box", dst.Host(), "--workspace", ".", "--keep")
	if imports := dst.SandboxImports(); len(imports) != 1 || imports[0].Workspace != h.wd {
		t.Errorf("imports %+v", imports)
	}
}

func TestMoveCheckProblems(t *testing.T) {
	h := newHarness(t)
	dst, sb := moveFakes(t, h, api.SandboxStateRunning)
	dst.SetImportProblems(api.ImportProblem{Code: "no_space", Message: "the disk of the target has 1 GiB free", Hint: ptr("Free some space on the target.")})
	code := h.run("move", "box", dst.Host())
	if code != 125 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	for _, want := range []string{
		"Problem: the disk of the target has 1 GiB free (no_space)\n",
		"  Hint: Free some space on the target.\n",
		"Error: host " + dst.Host() + " cannot take sandbox box, so nothing moved",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	if changed(h.srv, sb) || stateOf(h.srv, "box") != api.SandboxStateRunning || len(dst.SandboxImports()) != 0 {
		t.Errorf("the move changed something")
	}
}

func TestMoveImportFailsRestarts(t *testing.T) {
	h := newHarness(t)
	dst, _ := moveFakes(t, h, api.SandboxStateRunning)
	dst.SetFailSandboxImport(&api.Error{Code: "internal", Message: "the disk of the target broke"})
	if code := h.run("move", "box", dst.Host()); code == 0 || !strings.Contains(h.errs(), "the disk of the target broke") {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	if !strings.Contains(h.errs(), "The move failed. Starting the sandbox on the source again...") {
		t.Errorf("stderr = %q", h.errs())
	}
	if got := stateOf(h.srv, "box"); got != api.SandboxStateRunning {
		t.Errorf("source state %q", got)
	}
	if got := stateOf(dst, "box"); got != "" {
		t.Errorf("target state %q", got)
	}
}

// A sandbox with secrets in its own scope: these secrets stay on the
// source, and the remove deletes them, so move asks first.
func TestMoveSecretsStay(t *testing.T) {
	const value = "sandbox-secret-value-0123456789"
	setup := func(t *testing.T) (*harness, *clienttest.Server, *api.Sandbox) {
		h := newHarness(t)
		dst, sb := moveFakes(t, h, api.SandboxStateRunning)
		h.srv.Lock()
		h.srv.Secrets["box/TOKEN"] = api.Secret{Name: "TOKEN", Scope: "box", Kind: "custom"}
		h.srv.SecretValues["box/TOKEN"] = value
		h.srv.Unlock()
		return h, dst, sb
	}
	noSecret := func(t *testing.T, h *harness, dst *clienttest.Server) {
		t.Helper()
		if strings.Contains(h.out(), value) || strings.Contains(h.errs(), value) {
			t.Errorf("the secret value is in the output")
		}
		dst.Lock()
		defer dst.Unlock()
		for _, r := range dst.Requests {
			if strings.Contains(string(r.Body), value) {
				t.Errorf("the secret value went to the target in %s %s", r.Method, r.Path)
			}
		}
	}

	t.Run("no input", func(t *testing.T) {
		h, dst, sb := setup(t)
		code := h.run("--no-input", "move", "box", dst.Host(), "--name", "box2")
		if code != 125 {
			t.Fatalf("exit %d, stderr %q", code, h.errs())
		}
		for _, want := range []string{
			"Warning: ", "TOKEN",
			"Error: this command needs a confirmation",
			"Hint: Run: sandpit move box " + dst.Host() + " --name box2 --force",
		} {
			if !strings.Contains(h.errs(), want) {
				t.Errorf("stderr has no %q:\n%s", want, h.errs())
			}
		}
		if changed(h.srv, sb) || len(dst.SandboxImports()) != 0 {
			t.Errorf("the move changed something")
		}
		noSecret(t, h, dst)
	})

	t.Run("answer yes", func(t *testing.T) {
		h, dst, _ := setup(t)
		h.term.isTerm = true
		h.stdin = strings.NewReader("y\n")
		h.mustRun(0, "move", "box", dst.Host())
		if !strings.Contains(h.errs(), "These secrets stay here and are removed with the sandbox. Move anyway? [y/N] ") {
			t.Errorf("stderr = %q", h.errs())
		}
		if stateOf(h.srv, "box") != "" || stateOf(dst, "box") != api.SandboxStateRunning {
			t.Errorf("the sandbox did not move")
		}
		noSecret(t, h, dst)
	})

	t.Run("answer no", func(t *testing.T) {
		h, dst, sb := setup(t)
		h.term.isTerm = true
		h.stdin = strings.NewReader("n\n")
		if code := h.run("move", "box", dst.Host()); code != 1 || !strings.Contains(h.errs(), "Error: cancelled") {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
		if changed(h.srv, sb) || len(dst.SandboxImports()) != 0 {
			t.Errorf("the move changed something")
		}
	})

	t.Run("force", func(t *testing.T) {
		h, dst, _ := setup(t)
		h.term.isTerm = true
		h.mustRun(0, "move", "box", dst.Host(), "--force")
		if strings.Contains(h.errs(), "Move anyway?") {
			t.Errorf("stderr = %q", h.errs())
		}
		if stateOf(h.srv, "box") != "" || stateOf(dst, "box") != api.SandboxStateRunning {
			t.Errorf("the sandbox did not move")
		}
		noSecret(t, h, dst)
	})

	t.Run("keep", func(t *testing.T) {
		// With --keep, the source keeps its secrets: no question.
		h, dst, _ := setup(t)
		h.mustRun(0, "move", "box", dst.Host(), "--keep")
		if stateOf(h.srv, "box") != api.SandboxStateStopped {
			t.Errorf("source state %q", stateOf(h.srv, "box"))
		}
	})
}

func TestMoveCheckpointsStay(t *testing.T) {
	cp := api.Checkpoint{Id: "cp-00000001", Reason: api.CheckpointReasonManual, Disk: &api.CheckpointDisk{Bytes: 1}}
	h := newHarness(t)
	dst, sb := moveFakes(t, h, api.SandboxStateRunning)
	h.srv.SetCheckpoints("box", cp)
	if code := h.run("--no-input", "move", "box", dst.Host()); code != 125 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	wantTexts(t, "no input", h.errs(), "Warning: ", "you made 1 checkpoint of sandbox box", "Hint: Run: sandpit move box "+dst.Host()+" --force")
	if changed(h.srv, sb) || len(dst.SandboxImports()) != 0 {
		t.Errorf("the move changed something")
	}

	h.srv.Lock()
	h.srv.Secrets["box/TOKEN"] = api.Secret{Name: "TOKEN", Scope: "box", Kind: "custom"}
	h.srv.Unlock()
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "move", "box", dst.Host())
	wantTexts(t, "answer yes", h.errs(), "TOKEN", "you made 1 checkpoint of sandbox box",
		"These secrets and checkpoints stay here and are removed with the sandbox. Move anyway? [y/N] ",
		"The remove of the sandbox on the source daemon deleted 1 checkpoint.")
	if n := strings.Count(h.errs(), "Move anyway?"); n != 1 {
		t.Errorf("%d questions, want 1:\n%s", n, h.errs())
	}
	if stateOf(h.srv, "box") != "" || stateOf(dst, "box") != api.SandboxStateRunning {
		t.Errorf("the sandbox did not move")
	}
}

func TestMoveErrors(t *testing.T) {
	h := newHarness(t)
	dst, sb := moveFakes(t, h, api.SandboxStateRunning)
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"move", "box"}, exitSandpit, "takes a sandbox NAME and a target HOST"},
		{[]string{"move", "box", dst.Host(), "--start", "--no-start"}, exitSandpit, "give --start or --no-start, not both"},
		{[]string{"move", "box", " "}, exitSandpit, "neither can be empty"},
		{[]string{"move", "box", dst.Host(), "--name", "my_box"}, exitSandpit, "the sandbox name \"my_box\" is not valid"},
		{[]string{"move", "box", dst.Host(), "--name", "0123456789ab"}, exitSandpit, "looks like a sandbox ID"},
		{[]string{"move", "box", "nosuch"}, exitSandpit, `no saved host has the name "nosuch"`},
		{[]string{"move", "box", "ftp://x"}, exitSandpit, "target host ftp://x: "},
		{[]string{"move", "nosuch", dst.Host()}, exitSandpit, `source daemon: sandbox "nosuch" not found`},
	} {
		if code := h.run(tc.args...); code != tc.code || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, code, h.errs())
		}
	}

	// The same daemon.
	if code := h.run("move", "box", h.srv.Host()); code != 125 || !strings.Contains(h.errs(), "sandbox box is on the daemon of "+h.srv.Host()+" already") {
		t.Errorf("same daemon: exit %d, stderr %q", code, h.errs())
	}
	if changed(h.srv, sb) || len(dst.SandboxImports()) != 0 {
		t.Errorf("an error changed something")
	}
}

// A cancelled move tells if the source sandbox started again. The second
// error has the form of the error of client.Move when the start fails.
func TestMoveCancelHint(t *testing.T) {
	a := newApp(newHarness(t).deps())
	a.host = "build"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("target daemon: %w", context.Canceled), "it started it again on the source"},
		{fmt.Errorf("target daemon: %w; sandbox box did not start again on the source daemon: no disk", context.Canceled),
			"The sandbox did not start again on the source. Start it with: sandpit --host build start box"},
	} {
		var ce *stopError
		if err := a.moveError(tc.err, "box", "other"); !errors.As(err, &ce) || ce.code != exitInterrupted || ce.msg != "the move was cancelled" || !strings.Contains(ce.hint, tc.want) {
			t.Errorf("%v: got %#v", tc.err, err)
		}
	}
}

// The next step of a warning about the source sandbox goes to the source
// daemon, not to the local daemon.
func TestMoveSourceHints(t *testing.T) {
	h := newHarness(t)
	dst, _ := moveFakes(t, h, api.SandboxStateRunning)
	source := h.srv.Host()
	h.mustRun(0, "--host", source, "move", "box", dst.Host(), "--keep")
	if want := "Warning: Sandbox box on the source daemon is stopped. Start it with: sandpit --host " + source + " start box\n"; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr has no %q:\n%s", want, h.errs())
	}

	a := newApp(h.deps())
	res := &client.MoveResult{WarningDetails: []client.MoveWarning{
		{Kind: client.MoveWarningTarget, Message: "Port 80 changed."},
		{Kind: client.MoveWarningSourceStays, Message: "Sandbox box is still on the source daemon (busy).", Sandbox: "box"},
	}}
	for _, tc := range []struct{ host, want string }{
		{"", "Sandbox box is still on the source daemon (busy). Remove it there with: sandpit rm box"},
		{"build", "Sandbox box is still on the source daemon (busy). Remove it there with: sandpit --host build rm box"},
	} {
		a.host = tc.host
		if got := a.moveWarnings(res); len(got) != 2 || got[0] != "Port 80 changed." || got[1] != tc.want {
			t.Errorf("host %q: warnings %q, want %q", tc.host, got, tc.want)
		}
	}
	err := a.moveError(errors.New("target daemon: no space; sandbox box did not start again on the source daemon: no disk"), "box", "other")
	var se *sandpitError
	if !errors.As(err, &se) || se.hint != "Start the sandbox on the source with: sandpit --host build start box" {
		t.Errorf("got %#v", err)
	}
}

// SANDPIT_TOKEN is for the source daemon. The target gets only its own
// saved credentials.
func TestMoveCredentials(t *testing.T) {
	const srcToken, dstToken = "sandpit_sourcetoken0123456789", "sandpit_targettoken0123456789"
	mh := newMappedHarness(t)
	mh.env["SANDPIT_TOKEN"] = srcToken
	dst := clienttest.New(t)
	mh.srv.SetDaemonID(strings.Repeat("a", 32))
	dst.SetDaemonID(strings.Repeat("b", 32))
	const other = "ssh://me@other.example"
	mh.mapHost(other, dst)
	ws := mh.workspace("app")
	mh.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Direct, Workspace: &ws, State: api.SandboxStateRunning})

	// A remote target takes only an absolute path on the server.
	if code := mh.run("move", "box", other, "--workspace", "app"); code != exitSandpit || !strings.Contains(mh.errs(), "is not an absolute path on the server") {
		t.Fatalf("relative workspace: exit %d, stderr %q", code, mh.errs())
	}

	// A remote target with no saved credentials gets no token.
	mh.mustRun(0, "move", "box", other, "--keep", "--name", "b1")
	wantAuth := func(srv *clienttest.Server, want string) {
		t.Helper()
		srv.Lock()
		defer srv.Unlock()
		if len(srv.Requests) == 0 {
			t.Fatal("no requests")
		}
		for _, r := range srv.Requests {
			if got := r.Header.Get("Authorization"); got != want {
				t.Fatalf("%s %s: Authorization %q, want %q", r.Method, r.Path, got, want)
			}
		}
	}
	wantAuth(mh.srv, "Bearer "+srcToken)
	wantAuth(dst, "")

	// A saved host: the target gets its own token, by the name or by the
	// URL of the host.
	mh.saveHost("other", other, dstToken)
	ws2, ws3 := mh.workspace("app2"), mh.workspace("app3")
	mh.mustRun(0, "move", "box", "other", "--keep", "--name", "b2", "--workspace", ws2)
	mh.mustRun(0, "move", "box", other, "--keep", "--name", "b3", "--workspace", ws3)
	dst.Lock()
	var auth []string
	for _, r := range dst.Requests {
		if a := r.Header.Get("Authorization"); !slices.Contains(auth, a) {
			auth = append(auth, a)
		}
	}
	dst.Unlock()
	if !slices.Equal(auth, []string{"", "Bearer " + dstToken}) {
		t.Errorf("target Authorization headers %q", auth)
	}
	wantAuth(mh.srv, "Bearer "+srcToken)
	if imports := dst.SandboxImports(); len(imports) != 3 || imports[0].Workspace != "" || imports[1].Workspace != ws2 || imports[2].Workspace != ws3 {
		t.Errorf("imports %+v", imports)
	}
	for _, s := range []string{srcToken, dstToken} {
		if strings.Contains(mh.out(), s) || strings.Contains(mh.errs(), s) {
			t.Errorf("a token is in the output")
		}
	}
}

func TestMoveCommandLine(t *testing.T) {
	a := newApp(newHarness(t).deps())
	a.host = "build"
	got := a.moveCommand("box", "ssh://me@x", moveOpts{name: "new name", workspace: "/srv/a", backend: "microvm", dropMounts: true, allowSensitive: true, keep: true, noStart: true})
	want := "sandpit --host build move box ssh://me@x --name " + shellQuoted("new name") + " --workspace /srv/a --backend microvm --drop-mounts --allow-sensitive-folders --keep --no-start"
	if got != want {
		t.Errorf("command\n%s\nwant\n%s", got, want)
	}
}
