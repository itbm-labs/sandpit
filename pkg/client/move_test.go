package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// moveSetup returns a client and a fake daemon for the source and for the
// target, each with its own daemon ID. The source has the sandbox "box" in
// the state st.
func moveSetup(t *testing.T, st api.SandboxState) (src, dst *Client, srcSrv, dstSrv *clienttest.Server, sb *api.Sandbox) {
	t.Helper()
	src, srcSrv = newTestClient(t)
	dst, dstSrv = newTestClient(t)
	srcSrv.SetDaemonID(strings.Repeat("a", 32))
	dstSrv.SetDaemonID(strings.Repeat("b", 32))
	sb = srcSrv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Mountless, State: st})
	return src, dst, srcSrv, dstSrv, sb
}

// calls returns the requests of a fake as "METHOD path", without the
// polls of the operations.
func calls(srv *clienttest.Server) []string {
	srv.Lock()
	defer srv.Unlock()
	var out []string
	for _, r := range srv.Requests {
		if r.Method == http.MethodGet && strings.HasPrefix(r.Path, "/v1/operations/") {
			continue
		}
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// sandboxState returns the state of a sandbox of a fake, or "" when the
// fake does not have it.
func sandboxState(srv *clienttest.Server, name string) api.SandboxState {
	srv.Lock()
	defer srv.Unlock()
	for _, sb := range srv.Sandboxes {
		if sb.Name == name {
			return sb.State
		}
	}
	return ""
}

// progressLog records the steps of Move.
type progressLog struct {
	mu    sync.Mutex
	steps []MoveStep
	bytes int64
}

func (p *progressLog) add(mp MoveProgress) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if mp.Step == MoveStepCopy && mp.Bytes > 0 {
		p.bytes = mp.Bytes
	}
	if n := len(p.steps); n == 0 || p.steps[n-1] != mp.Step {
		p.steps = append(p.steps, mp.Step)
	}
}

func (p *progressLog) get() []MoveStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.steps)
}

// wantUnchanged checks that a move that failed before step 5 changed
// nothing: the source has the sandbox in the state st, it got no stop and
// no export, and the target got no import.
func wantUnchanged(t *testing.T, srcSrv, dstSrv *clienttest.Server, sb *api.Sandbox, st api.SandboxState) {
	t.Helper()
	if got := sandboxState(srcSrv, "box"); got != st {
		t.Errorf("source state %q, want %q", got, st)
	}
	for _, c := range calls(srcSrv) {
		if strings.HasPrefix(c, "POST /v1/sandboxes/"+sb.Id+"/stop") || c == "GET /v1/sandboxes/"+sb.Id+"/export" ||
			strings.HasPrefix(c, "DELETE ") {
			t.Errorf("source call %s", c)
		}
	}
	if n := len(dstSrv.SandboxImports()); n != 0 {
		t.Errorf("%d imports on the target", n)
	}
}

func TestMoveRunningSandbox(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srcSrv.SetExportSize(256 << 10)
	var log progressLog
	var orderErr []string
	res, err := Move(ctx, src, dst, "box", MoveOptions{Progress: func(p MoveProgress) {
		log.add(p)
		switch p.Step {
		case MoveStepStop:
			// The target checked the manifest before the source changes.
			if len(dstSrv.RequestsTo("POST", "/v1/sandboxes/import/check")) != 1 || len(srcSrv.RequestsTo("POST", "/v1/sandboxes/"+sb.Id+"/stop")) != 0 {
				orderErr = append(orderErr, "stop before the check")
			}
		case MoveStepRemove:
			// The new sandbox is on the target before the remove.
			if sandboxState(dstSrv, "box") != api.SandboxStateRunning {
				orderErr = append(orderErr, "remove before the import")
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(orderErr) > 0 {
		t.Errorf("order: %v", orderErr)
	}
	if res.Sandbox.Name != "box" || res.Sandbox.State != api.SandboxStateRunning || res.Sandbox.Id == sb.Id || !res.SourceRemoved {
		t.Errorf("result %+v", res)
	}
	if got := sandboxState(srcSrv, "box"); got != "" {
		t.Errorf("the source sandbox is still there, in the state %q", got)
	}
	wantSteps := []MoveStep{MoveStepCheck, MoveStepStop, MoveStepCopy, MoveStepImport, MoveStepRemove}
	if got := log.get(); !slices.Equal(got, wantSteps) {
		t.Errorf("steps %v, want %v", got, wantSteps)
	}
	imports := dstSrv.SandboxImports()
	if len(imports) != 1 || !imports[0].Start || imports[0].Name != "box" || imports[0].Backend != "gvisor" || !imports[0].Template {
		t.Fatalf("imports %+v", imports)
	}
	if log.bytes != imports[0].Bytes {
		t.Errorf("progress %d bytes, the target read %d", log.bytes, imports[0].Bytes)
	}
	wantSrc := []string{
		"GET /v1/system/info",
		"GET /v1/sandboxes/box",
		"GET /v1/sandboxes/" + sb.Id + "/export/manifest",
		"POST /v1/sandboxes/" + sb.Id + "/stop",
		"GET /v1/sandboxes/" + sb.Id + "/export",
		"DELETE /v1/sandboxes/" + sb.Id,
	}
	if got := calls(srcSrv); !slices.Equal(got, wantSrc) {
		t.Errorf("source calls %q, want %q", got, wantSrc)
	}
	wantDst := []string{
		"GET /v1/system/info",
		"POST /v1/sandboxes/import/check",
		"POST /v1/sandboxes/import",
		"GET /v1/sandboxes/" + res.Sandbox.Id,
	}
	if got := calls(dstSrv); !slices.Equal(got, wantDst) {
		t.Errorf("target calls %q, want %q", got, wantDst)
	}
}

func TestMoveStoppedSandbox(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateStopped)
	ctx := context.Background()
	ws := t.TempDir()
	srcSrv.Lock()
	srcSrv.Sandboxes[sb.Id].Mode = api.Direct
	srcSrv.Sandboxes[sb.Id].Workspace = &ws
	srcSrv.Sandboxes[sb.Id].Mounts = []api.Mount{{Source: ws, Destination: ws}}
	srcSrv.Sandboxes[sb.Id].Template.Digest = ptr("sha256:" + strings.Repeat("1", 64))
	srcSrv.Unlock()
	// The target has the template, so the bundle does not.
	dstSrv.Lock()
	dstSrv.Templates = append(dstSrv.Templates, api.Template{Ref: "ghcr.io/itbm-labs/sandpit/shell:1", Digest: "sha256:" + strings.Repeat("1", 64)})
	dstSrv.Unlock()
	other := t.TempDir()
	res, err := Move(ctx, src, dst, "box", MoveOptions{Name: "copy", Workspace: other})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sandbox.Name != "copy" || res.Sandbox.State != api.SandboxStateStopped || deref(res.Sandbox.Workspace) != other || !res.SourceRemoved {
		t.Errorf("result %+v", res)
	}
	for _, c := range calls(srcSrv) {
		if strings.HasSuffix(c, "/stop") {
			t.Errorf("Move stopped a stopped sandbox: %s", c)
		}
	}
	imports := dstSrv.SandboxImports()
	if len(imports) != 1 || imports[0].Name != "copy" || imports[0].Workspace != other || imports[0].Start || imports[0].Template {
		t.Errorf("imports %+v", imports)
	}

	// Start starts the new sandbox, also when the source did not run.
	srcSrv.AddSandbox(api.Sandbox{Name: "box2", Agent: "shell", Mode: api.Mountless, State: api.SandboxStateStopped})
	res, err = Move(ctx, src, dst, "box2", MoveOptions{Start: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("state %s", res.Sandbox.State)
	}
}

func TestMoveKeep(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	srcSrv.Lock()
	srcSrv.Secrets["box/TOKEN"] = api.Secret{Name: "TOKEN", Scope: "box", Kind: "custom"}
	srcSrv.Unlock()
	res, err := Move(context.Background(), src, dst, "box", MoveOptions{Keep: true, Start: ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if res.SourceRemoved || res.Sandbox.State != api.SandboxStateStopped {
		t.Errorf("result %+v", res)
	}
	if got := sandboxState(srcSrv, "box"); got != api.SandboxStateStopped {
		t.Errorf("source state %q", got)
	}
	w := strings.Join(res.Warnings, "\n")
	if !strings.Contains(w, "Sandbox box on the source daemon is stopped.") || !strings.Contains(w, "TOKEN") {
		t.Errorf("warnings %q", w)
	}
	checkWarnings(t, res, MoveWarningSourceStopped)
	for _, c := range calls(srcSrv) {
		if strings.HasPrefix(c, "DELETE ") {
			t.Errorf("source call %s", c)
		}
	}
	if len(dstSrv.SandboxImports()) != 1 || sb.Id == res.Sandbox.Id {
		t.Errorf("imports %+v", dstSrv.SandboxImports())
	}
}

func TestMoveCheckRefused(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	ctx := context.Background()
	dstSrv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Mountless})
	dstSrv.SetImportProblems(api.ImportProblem{Code: "no_space", Message: "not enough free disk space\x1b[31m", Hint: ptr("Free some disk space.")})
	_, err := Move(ctx, src, dst, "box", MoveOptions{})
	var ce *MoveCheckError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v (%T), want a *MoveCheckError", err, err)
	}
	if ce.Sandbox != "box" || len(ce.Problems) != 2 || ce.Problems[0].Code != "name_taken" || ce.Problems[1].Code != "no_space" ||
		strings.Contains(ce.Problems[1].Message, "\x1b") || deref(ce.Problems[1].Hint) != "Free some disk space." {
		t.Errorf("problems %+v", ce.Problems)
	}
	if !strings.Contains(err.Error(), "the name box is taken") || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("error text %q", err)
	}
	wantUnchanged(t, srcSrv, dstSrv, sb, api.SandboxStateRunning)
}

func TestMoveSecretsStay(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	ctx := context.Background()
	srcSrv.Lock()
	srcSrv.Secrets["box/TOKEN"] = api.Secret{Name: "TOKEN", Scope: "box", Kind: "custom"}
	srcSrv.Secrets["box/KEY"] = api.Secret{Name: "KEY", Scope: "box", Kind: "custom"}
	srcSrv.Unlock()
	_, err := Move(ctx, src, dst, "box", MoveOptions{})
	if !errors.Is(err, ErrSecretsStay) || !strings.Contains(err.Error(), "the secrets KEY and TOKEN") {
		t.Fatalf("error %v", err)
	}
	wantUnchanged(t, srcSrv, dstSrv, sb, api.SandboxStateRunning)

	res, err := Move(ctx, src, dst, "box", MoveOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.SourceRemoved || !strings.Contains(strings.Join(res.Warnings, "\n"), "KEY, TOKEN") {
		t.Errorf("result %+v", res)
	}
}

// A move does not delete the checkpoints of a user without a word.
func TestMoveCheckpointsStay(t *testing.T) {
	manual := api.Checkpoint{Id: "cp-00000001", Reason: api.CheckpointReasonManual, Disk: &api.CheckpointDisk{Bytes: 1}}
	auto := api.Checkpoint{Id: "cp-00000002", Reason: api.CheckpointReasonApply, Workspace: &api.CheckpointWorkspace{Files: 1}}
	ctx := context.Background()

	t.Run("made by a user", func(t *testing.T) {
		src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
		srcSrv.SetCheckpoints("box", manual, auto)
		_, err := Move(ctx, src, dst, "box", MoveOptions{})
		if !errors.Is(err, ErrCheckpointsStay) || errors.Is(err, ErrSecretsStay) || !strings.Contains(err.Error(), "you made 1 checkpoint of sandbox box") {
			t.Fatalf("error %v", err)
		}
		wantUnchanged(t, srcSrv, dstSrv, sb, api.SandboxStateRunning)

		srcSrv.Lock()
		srcSrv.Secrets["box/TOKEN"] = api.Secret{Name: "TOKEN", Scope: "box", Kind: "custom"}
		srcSrv.Unlock()
		if _, err := Move(ctx, src, dst, "box", MoveOptions{}); !errors.Is(err, ErrCheckpointsStay) || !errors.Is(err, ErrSecretsStay) {
			t.Fatalf("with a secret: error %v", err)
		}
		wantUnchanged(t, srcSrv, dstSrv, sb, api.SandboxStateRunning)

		res, err := Move(ctx, src, dst, "box", MoveOptions{Force: true})
		if err != nil {
			t.Fatal(err)
		}
		if !res.SourceRemoved || !strings.Contains(strings.Join(res.Warnings, "\n"), "The remove of the sandbox on the source daemon deleted 2 checkpoints.") {
			t.Errorf("result %+v", res)
		}
	})

	t.Run("made by the daemon", func(t *testing.T) {
		src, dst, srcSrv, _, _ := moveSetup(t, api.SandboxStateRunning)
		srcSrv.SetCheckpoints("box", auto)
		res, err := Move(ctx, src, dst, "box", MoveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.SourceRemoved || !strings.Contains(strings.Join(res.Warnings, "\n"), "deleted 1 checkpoint.") {
			t.Errorf("result %+v", res)
		}
	})

	t.Run("keep", func(t *testing.T) {
		src, dst, srcSrv, _, _ := moveSetup(t, api.SandboxStateRunning)
		srcSrv.SetCheckpoints("box", manual)
		res, err := Move(ctx, src, dst, "box", MoveOptions{Keep: true})
		if err != nil {
			t.Fatal(err)
		}
		if res.SourceRemoved || strings.Contains(strings.Join(res.Warnings, "\n"), "checkpoint") || len(srcSrv.CheckpointList("box")) != 1 {
			t.Errorf("result %+v, checkpoints %v", res, srcSrv.CheckpointList("box"))
		}
	})
}

func TestSecretList(t *testing.T) {
	names := make([]string, 25)
	for i := range names {
		names[i] = string(rune('A' + i))
	}
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"A"}, "the secret A"},
		{[]string{"A", "B"}, "the secrets A and B"},
		{[]string{"A", "B", "C"}, "the secrets A, B and C"},
		{names, "the secrets A, B, C, D, E, F, G, H, I, J, K, L, M, N, O, P, Q, R, S, T and 5 more"},
		{[]string{"A\x1b[2J"}, "the secret A [2J"},
	} {
		if got := secretList(tc.in); got != tc.want {
			t.Errorf("secretList(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMoveSameDaemon(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	ctx := context.Background()
	if _, err := Move(ctx, src, src, "box", MoveOptions{}); !errors.Is(err, ErrSameDaemon) {
		t.Errorf("error %v", err)
	}
	dstSrv.SetDaemonID(strings.Repeat("a", 32))
	if _, err := Move(ctx, src, dst, "box", MoveOptions{}); !errors.Is(err, ErrSameDaemon) {
		t.Errorf("error %v", err)
	}
	// The source does not tell its ID, but its manifest has the ID of the
	// target.
	srcSrv.SetDaemonID("")
	man, err := src.ExportManifest(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	dstSrv.SetDaemonID(man.Source.DaemonId)
	if _, err := Move(ctx, src, dst, "box", MoveOptions{}); !errors.Is(err, ErrSameDaemon) {
		t.Errorf("error %v", err)
	}
	// A target with no daemon ID.
	dstSrv.SetDaemonID("")
	if _, err := Move(ctx, src, dst, "box", MoveOptions{}); err == nil || !strings.Contains(err.Error(), "does not tell its ID") {
		t.Errorf("error %v", err)
	}
	wantUnchanged(t, srcSrv, dstSrv, sb, api.SandboxStateRunning)
}

func TestMoveNeedsAdmin(t *testing.T) {
	src, _, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	_, value, err := dstSrv.AddToken("viewer", api.TokenScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := New(dstSrv.Host(), WithToken(value), WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Move(context.Background(), src, dst, "box", MoveOptions{})
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || e.Code != CodeForbidden || e.Reason != ReasonInsufficientScope ||
		!strings.Contains(e.Message, "target") || !IsForbidden(err) {
		t.Errorf("error %v", err)
	}
	wantUnchanged(t, srcSrv, dstSrv, sb, api.SandboxStateRunning)
}

func TestMoveArguments(t *testing.T) {
	src, dst, _, _, _ := moveSetup(t, api.SandboxStateRunning)
	ctx := context.Background()
	if _, err := Move(ctx, nil, dst, "box", MoveOptions{}); err == nil {
		t.Error("a move with no source client")
	}
	if _, err := Move(ctx, src, dst, "", MoveOptions{}); err == nil {
		t.Error("a move with no sandbox")
	}
	if _, err := Move(ctx, src, dst, "nobox", MoveOptions{}); !IsNotFound(err) {
		t.Errorf("error %v", err)
	}
}

// TestMoveImportFails checks that a move whose import fails starts the
// source sandbox again and does not remove it.
func TestMoveImportFails(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	dstSrv.SetFailSandboxImport(&api.Error{Code: "internal", Message: "the disk of the target broke"})
	var log progressLog
	_, err := Move(context.Background(), src, dst, "box", MoveOptions{Progress: log.add})
	if err == nil || !strings.Contains(err.Error(), "the disk of the target broke") || !strings.Contains(err.Error(), "target daemon") {
		t.Fatalf("error %v", err)
	}
	if got := sandboxState(srcSrv, "box"); got != api.SandboxStateRunning {
		t.Errorf("source state %q", got)
	}
	if got := log.get(); got[len(got)-1] != MoveStepRestore {
		t.Errorf("steps %v", got)
	}
	if got := sandboxState(dstSrv, "box"); got != "" {
		t.Errorf("target state %q", got)
	}
	for _, c := range calls(srcSrv) {
		if strings.HasPrefix(c, "DELETE ") {
			t.Errorf("source call %s", c)
		}
	}
	if !slices.Contains(calls(srcSrv), "POST /v1/sandboxes/"+sb.Id+"/start") {
		t.Errorf("source calls %q", calls(srcSrv))
	}

	// A stopped source stays stopped.
	srcSrv.Lock()
	srcSrv.Sandboxes[sb.Id].State = api.SandboxStateStopped
	srcSrv.Unlock()
	if _, err := Move(context.Background(), src, dst, "box", MoveOptions{}); err == nil {
		t.Fatal("the import did not fail")
	}
	if got := sandboxState(srcSrv, "box"); got != api.SandboxStateStopped {
		t.Errorf("source state %q", got)
	}
}

// TestMoveExportBroken checks a move whose export stream breaks.
func TestMoveExportBroken(t *testing.T) {
	src, dst, srcSrv, dstSrv, _ := moveSetup(t, api.SandboxStateRunning)
	srcSrv.SetExportSize(1 << 20)
	srcSrv.SetFailExport(64 << 10)
	_, err := Move(context.Background(), src, dst, "box", MoveOptions{})
	if err == nil || !strings.Contains(err.Error(), "source daemon") {
		t.Fatalf("error %v", err)
	}
	if got := sandboxState(srcSrv, "box"); got != api.SandboxStateRunning {
		t.Errorf("source state %q", got)
	}
	if n := len(dstSrv.SandboxImports()); n != 0 || sandboxState(dstSrv, "box") != "" {
		t.Errorf("%d imports on the target", n)
	}
}

// TestMoveRemoveFails checks that a remove that fails gives a warning,
// not an error.
func TestMoveRemoveFails(t *testing.T) {
	src, dst, srcSrv, _, sb := moveSetup(t, api.SandboxStateStopped)
	res, err := Move(context.Background(), src, dst, "box", MoveOptions{Progress: func(p MoveProgress) {
		if p.Step == MoveStepRemove {
			// The fake refuses to remove a running sandbox.
			srcSrv.Lock()
			srcSrv.Sandboxes[sb.Id].State = api.SandboxStateRunning
			srcSrv.Unlock()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(res.Warnings, "\n")
	if res.SourceRemoved || !strings.Contains(w, "Sandbox box is still on the source daemon") || res.Sandbox.Name != "box" {
		t.Errorf("result %+v", res)
	}
	checkWarnings(t, res, MoveWarningSourceStays)
}

// checkWarnings checks that the result has a warning of the kind about the
// source sandbox box, that Warnings has the same texts, and that no text
// names a command: Move does not know the --host of the source.
func checkWarnings(t *testing.T, res *MoveResult, kind MoveWarningKind) {
	t.Helper()
	found := false
	if len(res.Warnings) != len(res.WarningDetails) {
		t.Fatalf("%d warnings and %d details", len(res.Warnings), len(res.WarningDetails))
	}
	for i, w := range res.WarningDetails {
		found = found || w.Kind == kind && w.Sandbox == "box"
		if w.Message != res.Warnings[i] || w.Kind != MoveWarningTarget && strings.Contains(w.Message, "sandpit ") {
			t.Errorf("detail %+v, warning %q", w, res.Warnings[i])
		}
	}
	if !found {
		t.Errorf("no warning of the kind %s: %+v", kind, res.WarningDetails)
	}
}

// TestMoveCancel checks that a move whose context ends during the import
// cancels the import and starts the source sandbox again.
func TestMoveCancel(t *testing.T) {
	src, dst, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	dstSrv.Lock()
	dstSrv.OpPolls = 1 << 30
	dstSrv.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := Move(ctx, src, dst, "box", MoveOptions{Progress: func(p MoveProgress) {
		if p.Step == MoveStepImport {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	ops := 0
	for _, c := range calls(dstSrv) {
		if strings.HasPrefix(c, "DELETE /v1/operations/") {
			ops++
		}
	}
	if ops != 1 {
		t.Errorf("target calls %q", calls(dstSrv))
	}
	if got := sandboxState(srcSrv, "box"); got != api.SandboxStateRunning {
		t.Errorf("source state %q", got)
	}
	if !slices.Contains(calls(srcSrv), "POST /v1/sandboxes/"+sb.Id+"/start") {
		t.Errorf("source calls %q", calls(srcSrv))
	}
}

// failPolls is a transport to a fake daemon that fails each poll of an
// operation while fail is set, as a daemon that does not answer.
type failPolls struct {
	base http.RoundTripper
	fail atomic.Bool
}

func (f *failPolls) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.fail.Load() && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/operations/") {
		return nil, errors.New("the daemon does not answer")
	}
	return f.base.RoundTrip(r)
}

// TestMoveWaitFails checks that a move whose wait for the import fails,
// because the target does not answer, cancels the import and starts the
// source sandbox again, so that the target does not make a second copy.
func TestMoveWaitFails(t *testing.T) {
	src, _, srcSrv, dstSrv, sb := moveSetup(t, api.SandboxStateRunning)
	tr := &failPolls{base: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", dstSrv.Socket)
	}}}
	dst, err := New(dstSrv.Host(), WithHTTPClient(&http.Client{Transport: tr}), WithPollInterval(5*time.Millisecond, 20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Move(context.Background(), src, dst, "box", MoveOptions{Progress: func(p MoveProgress) {
		if p.Step == MoveStepImport {
			tr.fail.Store(true)
		}
	}})
	if err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("error %v", err)
	}
	var cancels []string
	for _, c := range calls(dstSrv) {
		if strings.HasPrefix(c, "DELETE /v1/operations/") {
			cancels = append(cancels, c)
		}
	}
	if len(cancels) != 1 {
		t.Errorf("target calls %q", calls(dstSrv))
	}
	dstSrv.Lock()
	for _, op := range dstSrv.Operations {
		if op.Kind == api.OperationKindSandboxImport && op.State != api.OperationStateFailed {
			t.Errorf("import operation in the state %s", op.State)
		}
	}
	dstSrv.Unlock()
	if got := sandboxState(dstSrv, "box"); got != "" {
		t.Errorf("target state %q", got)
	}
	if got := sandboxState(srcSrv, "box"); got != api.SandboxStateRunning {
		t.Errorf("source state %q", got)
	}
	if !slices.Contains(calls(srcSrv), "POST /v1/sandboxes/"+sb.Id+"/start") {
		t.Errorf("source calls %q", calls(srcSrv))
	}
}

// TestMoveIdempotencyKey checks that each request of Move has its own
// key, also when the context has a key.
func TestMoveIdempotencyKey(t *testing.T) {
	src, dst, _, dstSrv, _ := moveSetup(t, api.SandboxStateStopped)
	ctx := WithIdempotencyKey(context.Background(), "fixed-key")
	if _, err := Move(ctx, src, dst, "box", MoveOptions{}); err != nil {
		t.Fatal(err)
	}
	checks := dstSrv.RequestsTo("POST", "/v1/sandboxes/import/check")
	if len(checks) != 1 {
		t.Fatalf("%d checks", len(checks))
	}
	if k := checks[0].Header.Get("Idempotency-Key"); k == "" || k == "fixed-key" {
		t.Errorf("Idempotency-Key %q", k)
	}
}

// TestMoveManifestRoundTrip checks that a manifest does not change on its
// way through Move: the source encodes it (move.EncodeManifest), Move
// reads it as an api.SandboxBundleManifest and sends it in the body of
// CheckImport, and the target reads it with move.ParseManifest.
func TestMoveManifestRoundTrip(t *testing.T) {
	no := false
	created := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	for _, man := range []*move.Manifest{
		{
			Format: move.Format,
			Source: move.Source{DaemonID: "abc", Version: "0.4.0", OS: "linux", Arch: "amd64", Backend: "gvisor"},
			Sandbox: move.Sandbox{
				Name: "box", Agent: "shell", Mode: "direct", Workspace: "/src/box",
				Mounts:    []move.Mount{{Source: "/a", Destination: "/b", ReadOnly: true}, {Source: "/c", Destination: "/d", Review: true}},
				Shadows:   []string{"/x"},
				Workdir:   "/w",
				Template:  move.TemplateRef{Ref: "r:1", Digest: "sha256:" + strings.Repeat("a", 64)},
				Resources: move.Resources{CPUs: 2, MemoryBytes: 3 << 30, DiskBytes: 4 << 30},
				Labels:    map[string]string{"team": "a"},
				Env:       map[string]string{"E": "v"},
				AgentArgs: []string{"--x"},
				SSHAgent:  &move.SSHAgent{Enabled: true, Keys: []string{"k"}, Confirm: &no},
				Ports:     []move.Port{{HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}},
				CreatedAt: created,
			},
			Services:       []string{"anthropic"},
			CustomSecrets:  []string{"C"},
			SandboxSecrets: []string{"S"},
			Rules: []move.Rule{{ID: "r1", Decision: "allow", Kind: "http", Hosts: []string{"h"}, Methods: []string{"GET"},
				Paths: []string{"/p"}, Sandbox: "box", Source: "user"}},
			Disk:          move.Disk{Formats: []string{move.DiskFormatLayer, move.DiskFormatImage}, LayerBytes: 10, ImageBytes: 4096},
			TemplateBytes: 5,
			DockerData:    true,
			ReviewChanges: 3,
			Extensions: &move.Extensions{Kit: &move.KitExtension{Refs: []move.KitRef{{Ref: "k", Args: map[string]string{"a": "b"}}},
				Lock: "l", SurfaceSHA256: "s"}},
		},
		{
			Format:  move.Format,
			Source:  move.Source{DaemonID: "abc", Version: "0.4.0", OS: "linux", Arch: "arm64", Backend: "gvisor"},
			Sandbox: move.Sandbox{Name: "box", Agent: "shell", Mode: "mountless", Template: move.TemplateRef{Ref: "r:1"}, CreatedAt: created},
			Disk:    move.Disk{Formats: []string{move.DiskFormatLayer}},
		},
	} {
		data, err := move.EncodeManifest(man)
		if err != nil {
			t.Fatal(err)
		}
		var am api.SandboxBundleManifest
		if err := json.Unmarshal(data, &am); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(api.SandboxImportCheck{Manifest: am})
		if err != nil {
			t.Fatal(err)
		}
		var sent struct {
			Manifest json.RawMessage `json:"manifest"`
		}
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Fatal(err)
		}
		got, err := move.ParseManifest(sent.Manifest)
		if err != nil {
			t.Fatalf("%s: %v", sent.Manifest, err)
		}
		if !reflect.DeepEqual(got, man) {
			t.Errorf("the manifest changed:\n got %+v\nwant %+v", got, man)
		}
	}
}
