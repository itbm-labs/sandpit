package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// scopeRuleTexts returns the user rules of the scope name, for example
// "deny api.example".
func scopeRuleTexts(te *testEnv, name string) []string {
	var out []string
	for _, r := range te.pol.Rules(name, false) {
		if r.Sandbox == name && r.Source == policy.SourceUser {
			out = append(out, string(r.Action)+" "+strings.Join(r.Hosts, ","))
		}
	}
	slices.Sort(out)
	return out
}

func TestCreateNetworkRules(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	ws := workspaceDir(t, "rules")
	req := CreateRequest{Agent: "claude", Workspace: ws,
		AllowNetwork: []string{"api.example.com", " 10.1.2.3:22 "}, DenyNetwork: []string{"*.tracker.example"}}
	sb := te.create(req)
	want := []string{"allow 10.1.2.3:22", "allow api.example.com", "deny *.tracker.example"}
	if got := scopeRuleTexts(te, sb.Name); !slices.Equal(got, want) {
		t.Fatalf("rules %q, want %q", got, want)
	}
	// The rules apply to this sandbox only.
	if got := scopeRuleTexts(te, "claude-other"); len(got) != 0 {
		t.Fatalf("rules of another sandbox: %q", got)
	}

	// A request for the same sandbox adds the rules that are missing.
	req.AllowNetwork = append(req.AllowNetwork, "new.example")
	te.create(req)
	want = []string{"allow 10.1.2.3:22", "allow api.example.com", "allow new.example", "deny *.tracker.example"}
	if got := scopeRuleTexts(te, sb.Name); !slices.Equal(got, want) {
		t.Fatalf("rules after the second create %q, want %q", got, want)
	}

	// A rule against a rule that exists fails, and changes nothing.
	req.AllowNetwork, req.DenyNetwork = []string{"other.example"}, []string{"new.example"}
	o, err := te.m.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if o = te.wait(o); o.State != OpFailed || o.Err.Code != CodeConflict {
		t.Fatalf("the operation %+v", o)
	}
	if got := scopeRuleTexts(te, sb.Name); !slices.Equal(got, want) {
		t.Fatalf("rules after a conflict %q, want %q", got, want)
	}
}

// TestCreateNetworkRulesFail checks that a create that fails leaves no rule
// of its own, and keeps the rules that the user added before.
func TestCreateNetworkRulesFail(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"before.example"}, Sandbox: "box", Source: policy.SourceUser}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name        string
		allow, deny []string
		code, text  string
	}{
		{"both decisions", []string{"a.example"}, []string{"b.example", "a.example"}, CodeConflict, "already denies"},
		{"a rule of before", nil, []string{"b.example", "before.example"}, CodeConflict, "already allows"},
		{"a bad pattern", []string{"http://a.example/x"}, []string{"b.example"}, CodeInvalid, "bad host pattern"},
		{"an empty pattern", []string{" "}, nil, CodeInvalid, "bad host pattern"},
		{"too many", make([]string, maxCreateRules+1), nil, CodeInvalid, "too many network rules"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := te.m.Create(ctx, CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, AllowNetwork: tt.allow, DenyNetwork: tt.deny})
			if xerr := wantCode(t, err, tt.code); !strings.Contains(xerr.Message, tt.text) {
				t.Fatalf("message %q", xerr.Message)
			}
			if got := scopeRuleTexts(te, "box"); !slices.Equal(got, []string{"allow before.example"}) {
				t.Fatalf("rules %q", got)
			}
			if _, err := te.m.Get(ctx, "box"); err == nil {
				t.Fatal("the sandbox exists")
			}
		})
	}

	// The template does not exist: the rollback removes the rules.
	o, err := te.m.Create(ctx, CreateRequest{Agent: "claude", Name: "gone", Mode: ModeMountless,
		Template: "oci-layout:" + te.layout + ":nosuch", DenyNetwork: []string{"b.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if o = te.wait(o); o.State != OpFailed {
		t.Fatalf("the operation %+v", o)
	}
	if got := scopeRuleTexts(te, "gone"); len(got) != 0 {
		t.Fatalf("rules after a rollback %q", got)
	}
}

func TestStartDir(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	ws := workspaceDir(t, "mono")
	extra := workspaceDir(t, "lib")
	for _, d := range []string{filepath.Join(ws, "packages", "api"), filepath.Join(extra, "src")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/", filepath.Join(ws, "out")); err != nil {
		t.Fatal(err)
	}
	guest := guestPath(ws)
	for i, tt := range []struct {
		dir   string
		want  string
		makes bool
	}{
		{"packages/api", guest + "/packages/api", false},
		{"./packages/", guest + "/packages", false},
		{".", guest, false},
		{guest + "/packages/api", guest + "/packages/api", false},
		{"/srv/tools", "/srv/tools", true},
		{"/lib-src/src", "/lib-src/src", false},
		{"node_modules/x", guest + "/node_modules/x", false}, // a shadow folder
	} {
		sb := te.create(CreateRequest{Agent: "claude", Name: "box" + string(rune('a'+i)), Workspace: ws, Workdir: tt.dir, Start: true,
			Shadows: []string{"node_modules"}, Mounts: []backend.Mount{{Source: extra, Destination: "/lib-src"}}})
		if sb.WorkFolder() != tt.want || sb.Workdir != guest {
			t.Errorf("%q: the start folder %q and the workspace %q", tt.dir, sb.WorkFolder(), sb.Workdir)
		}
		if g := te.drv.spec(sb.ID).Guest; g.StartDir != tt.want || g.Workdir != guest || g.MakeStartDir != tt.makes {
			t.Errorf("%q: the guest gets the start folder %q (make %v) and the workdir %q", tt.dir, g.StartDir, g.MakeStartDir, g.Workdir)
		}
		te.mustOp(te.m.Remove(ctx, sb.Name, true))
	}
	for _, tt := range []struct{ dir, text string }{
		{"packages/web", "packages/web does not exist in " + ws},
		{guest + "/nope", "nope does not exist"},
		{"/lib-src/nope", "nope does not exist in " + extra},
		{"out/etc", "does not exist"},
		{"../other", "is not in the workspace"},
		{"later.env", "later.env does not exist"}, // a shadow file
		{"a\nb", "is not valid"},
		{strings.Repeat("a", maxGuestPath+1), "is not valid"},
	} {
		_, err := te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: ws, Workdir: tt.dir, Shadows: []string{"later.env:file"},
			Mounts: []backend.Mount{{Source: extra, Destination: "/lib-src"}}})
		if xerr := wantCode(t, err, CodeInvalid); !strings.Contains(xerr.Message, tt.text) || xerr.Hint == "" {
			t.Errorf("%.40q: %q, hint %q", tt.dir, xerr.Message, xerr.Hint)
		}
	}
}

// TestStartDirMountless checks a start folder that begins at the working
// folder of the template, and that it stays over a restart of the daemon.
func TestStartDirMountless(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Name: "box", Mode: ModeMountless, Workdir: "sub", Start: true})
	const want = "/home/agent/project/sub"
	if sb.WorkFolder() != want || sb.Workdir != "/home/agent/project" {
		t.Fatalf("the start folder %q, the workdir %q", sb.WorkFolder(), sb.Workdir)
	}
	if g := te.drv.spec(sb.ID).Guest; g.StartDir != want || !g.MakeStartDir {
		t.Fatalf("the guest gets %q (make %v)", g.StartDir, g.MakeStartDir)
	}
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	te.reopen()
	if sb = te.get("box"); sb.WorkFolder() != want {
		t.Fatalf("the start folder after a restart %q", sb.WorkFolder())
	}
	if other := te.create(CreateRequest{Agent: "shell", Name: "plain", Mode: ModeMountless}); other.WorkFolder() != other.Workdir || other.StartDir != "" {
		t.Fatalf("no start folder: %q", other.StartDir)
	}
}

func TestPullPolicy(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	n := 0
	create := func(p PullPolicy) *Operation {
		t.Helper()
		n++
		op, err := te.m.Create(ctx, CreateRequest{Agent: "claude", Name: "box" + string(rune('a'+n)), Mode: ModeMountless, Pull: p})
		if err != nil {
			t.Fatal(err)
		}
		return te.wait(op)
	}
	digest := func(o *Operation) string {
		t.Helper()
		if o.State != OpSucceeded {
			t.Fatalf("the create failed: %+v", o.Err)
		}
		return o.Sandbox.Template.Digest
	}

	// The store does not have the template.
	if o := create(PullNever); o.State != OpFailed || o.Err.Code != CodeNotFound || !strings.Contains(o.Err.Hint, "sandpit template pull") {
		t.Fatalf("never with no template: %+v", o.Err)
	}
	first := digest(create(""))
	if got := digest(create(PullNever)); got != first {
		t.Fatalf("never: %s, want %s", got, first)
	}

	// The tag moves to another image.
	if err := os.RemoveAll(te.layout); err != nil {
		t.Fatal(err)
	}
	lp, err := layout.Write(te.layout, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(testImage(t, map[string]string{"new": "1"}, "/new"), layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "claude"})); err != nil {
		t.Fatal(err)
	}
	if got := digest(create(PullMissing)); got != first {
		t.Fatalf("missing: %s, want the template of the host %s", got, first)
	}
	second := digest(create(PullAlways))
	if second == first {
		t.Fatal("always did not pull the new template")
	}

	// A pull that fails fails the create, also with a template on the host.
	if err := os.RemoveAll(te.layout); err != nil {
		t.Fatal(err)
	}
	if o := create(PullAlways); o.State != OpFailed || o.Err.Code != CodeNotFound {
		t.Fatalf("always with no source: %+v", o.Err)
	}
	if got := digest(create("")); got != second {
		t.Fatalf("missing after always: %s, want %s", got, second)
	}

	_, err = te.m.Create(ctx, CreateRequest{Agent: "claude", Mode: ModeMountless, Pull: "sometimes"})
	if xerr := wantCode(t, err, CodeInvalid); !strings.Contains(xerr.Hint, "always, missing or never") {
		t.Fatalf("hint %q", xerr.Hint)
	}
}
