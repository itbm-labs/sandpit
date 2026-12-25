package envfile

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

const kitFile = `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    template: acme/tpl:1
    kits:
      - ghcr.io/acme/tools:2
      - ref: ./kits/lint
        args: {level: strict}
      - oci-layout:out/kit:1
    reject_capabilities: [clipboard@1]
`

// TestPlanKits checks the kits of an entry: the request, the plan and the
// drift.
func TestPlanKits(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, kitFile)
	it := e.plan(t, f).Item("web")
	if it.Request.Kits == nil || len(*it.Request.Kits) != 3 {
		t.Fatalf("request %+v", it.Request)
	}
	ks := *it.Request.Kits
	folder, layout := filepath.Join(e.dir, "kits", "lint"), "oci-layout:"+filepath.Join(e.dir, "out", "kit:1")
	if ks[0].Ref != "ghcr.io/acme/tools:2" || ks[1].Ref != folder || (*ks[1].Args)["level"] != "strict" || ks[2].Ref != layout {
		t.Errorf("kits %+v", ks)
	}
	if r := it.Request.RejectCapabilities; r == nil || !slices.Equal(*r, []string{"clipboard@1"}) {
		t.Errorf("reject %v", r)
	}
	if !hasText(it.Sensitive, `adds the kit "ghcr.io/acme/tools:2"`) || !hasText(it.Sensitive, "which the create builds") {
		t.Errorf("sensitive items %q", it.Sensitive)
	}
	have := func(refs ...string) *api.Sandbox {
		return &api.Sandbox{Name: "web-dev", Agent: "claude", Mode: api.Direct, Workspace: &e.dir,
			Template: api.TemplateRef{Ref: "sandpit.invalid/composed:1"},
			Kit:      &api.SandboxKitSummary{Refs: refs, AgentBase: ptr(true), AgentTemplate: ptr("docker.io/acme/tpl:1")}}
	}
	if d := drift(it.Request, it.Spec, have("ghcr.io/acme/tools:2", "sandpit.invalid/kit/lint:abc", layout)); len(d) != 0 {
		t.Errorf("drift %+v", d)
	}
	if d := drift(it.Request, it.Spec, have("ghcr.io/acme/tools:3", "sandpit.invalid/kit/lint:abc", layout)); len(d) != 1 || d[0].Field != "kits" {
		t.Errorf("drift %+v, want kits", d)
	}
}

// TestPlanDriftKitArgs checks that changed args of a kit are drift, with no
// name and no value in the text, and that a sandbox with no label of its args
// has no such drift.
func TestPlanDriftKitArgs(t *testing.T) {
	e := newTestEnv(t)
	load := func(kits string) *File {
		t.Helper()
		return e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n"+kits)
	}
	f := load("    kits: [{ref: ghcr.io/acme/a:1, args: {level: one, mode: two}}, ghcr.io/acme/b:1]\n")
	req, err := f.request(f.Lookup("web"))
	if err != nil {
		t.Fatal(err)
	}
	if got := (*req.Labels)[LabelKitArgs]; len(got) != 4 {
		t.Errorf("label %q", got)
	}
	sb := api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct, Labels: req.Labels,
		Kit: &api.SandboxKitSummary{Refs: []string{"ghcr.io/acme/a:1", "ghcr.io/acme/b:1"}, AgentBase: ptr(true)}}
	e.srv.AddSandbox(sb)
	for _, tt := range []struct{ kits, field string }{
		{"    kits: [{ref: ghcr.io/acme/a:1, args: {mode: two, level: one}}, ghcr.io/acme/b:1]\n", ""},
		{"    kits: [{ref: ghcr.io/acme/a:1, args: {level: secret-three, mode: two}}, ghcr.io/acme/b:1]\n", "kits.args"},
		{"    kits: [{ref: ghcr.io/acme/a:1, args: {level: one}}, {ref: ghcr.io/acme/b:1, args: {mode: two}}]\n", "kits.args"},
		{"    kits: [ghcr.io/acme/a:1, ghcr.io/acme/b:1]\n", "kits.args"},
		{"    kits: [ghcr.io/acme/a:2, ghcr.io/acme/b:1]\n", "kits"},
	} {
		it := e.plan(t, load(tt.kits)).Item("web")
		if got := len(it.Drift) == 1 && it.Drift[0].Field == tt.field; got != (tt.field != "") || tt.field == "" && len(it.Drift) > 0 {
			t.Errorf("%q: drift %+v", tt.kits, it.Drift)
		}
		for _, d := range it.Drift {
			if s := d.String(); strings.Contains(s, "three") || strings.Contains(s, "level") {
				t.Errorf("the drift shows an argument: %s", s)
			}
		}
	}
	// A sandbox of an earlier version has no label. An entry with no kits
	// has none either.
	old := newTestEnv(t)
	f = old.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    kits: [ghcr.io/acme/a:1, ghcr.io/acme/b:1]\n")
	sb.Workspace, sb.Labels = ptr(old.dir), &map[string]string{LabelFile: f.Path, LabelKey: "web"}
	old.srv.AddSandbox(sb)
	if it := old.plan(t, f).Item("web"); it.Sandbox == nil || len(it.Drift) != 0 {
		t.Errorf("no label: drift %+v", it.Drift)
	}
	if _, ok := (*e.plan(t, load("")).Item("web").Request.Labels)[LabelKitArgs]; ok {
		t.Error("an entry with no kits has the label")
	}
}

const gitCommit = "0123456789abcdef0123456789abcdef01234567"

// TestPlanGitKit checks that a changed commit of a Git kit is a drift.
func TestPlanGitKit(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/kits#ref=" + gitCommit + "&path=lint"
	it := e.plan(t, e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: web-dev\n    kits: [\""+url+"\"]\n")).Item("web")
	if ks := it.Request.Kits; ks == nil || len(*ks) != 1 || (*ks)[0].Ref != url {
		t.Fatalf("request %+v", it.Request)
	}
	if !hasText(it.Sensitive, "which the create builds") {
		t.Errorf("sensitive items %q", it.Sensitive)
	}
	for tag, n := range map[string]int{"0123456789ab-ffff": 0, "1123456789ab-ffff": 1, "0123456789ab": 1} {
		sb := &api.Sandbox{Name: "web-dev", Agent: "claude", Mode: api.Direct, Workspace: &e.dir,
			Kit: &api.SandboxKitSummary{Refs: []string{"sandpit.invalid/kit/lint:" + tag}, AgentBase: ptr(true)}}
		if d := drift(it.Request, it.Spec, sb); len(d) != n {
			t.Errorf("%s: drift %+v, want %d", tag, d, n)
		}
	}
}

func TestParseKitErrors(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"kits: [\"Not Valid!\"]", "kits[0].ref"},
		{"kits: [{args: {a: b}}]", "kits[0].ref"},
		{"kits: [{ref: acme/kit:1, arg: b}]", "arg"},
		{"kits: [null]", "must be a kit reference"},
		{"kits: [\"https://git.example.com/acme/kits#main\"]", "needs a full commit"},
		{"kits: [\"https://git.example.com/acme/kits#ref=" + gitCommit + "&path=../x\"]", "kits[0].ref"},
		{"reject_capabilities: [volume@1]", "needs kits"},
		{"kits: [acme/kit:1]\n    reject_capabilities: [\"NOT A TYPE\"]", "reject_capabilities"},
	} {
		_, err := Parse("/p/sandpit.yaml", []byte("version: 1\nsandboxes:\n  web:\n    "+tc.body+"\n"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", tc.body, err, tc.want)
		}
	}
}
