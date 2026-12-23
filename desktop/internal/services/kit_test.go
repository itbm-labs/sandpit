package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// recordEmitter records all events.
type recordEmitter struct {
	mu     sync.Mutex
	events []recorded
}

type recorded struct {
	name string
	data any
}

func (r *recordEmitter) Emit(name string, data any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recorded{name, data})
}

func (r *recordEmitter) all() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func TestKitServiceStore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddKit(api.Kit{Ref: "docker.io/acme/tools:1", Kind: api.KitKindWorkload, Capabilities: []string{"com.docker.sandbox/network-policy@2"}})

	list, err := e.set.Kit.List(ctx)
	if err != nil || len(list) != 1 || list[0].Ref != "docker.io/acme/tools:1" {
		t.Fatalf("List = %+v, %v", list, err)
	}

	op, err := e.set.Kit.Pull(ctx, "docker.io/acme/new:2")
	if err != nil || op == nil || op.Id == "" {
		t.Fatalf("Pull = %+v, %v", op, err)
	}
	if got := e.srv.KitPulls(); !slices.Equal(got, []string{"docker.io/acme/new:2"}) {
		t.Errorf("pulls = %q", got)
	}
	for _, ref := range []string{"", "-x", "a\nb", "a\u202eb", strings.Repeat("a", maxKitRef+1)} {
		if _, err := e.set.Kit.Pull(ctx, ref); errCode(err) != CodeInvalid {
			t.Errorf("Pull(%q) = %v, want invalid_argument", ref, err)
		}
	}

	if err := e.set.Kit.Remove(ctx, "docker.io/acme/tools:1"); err != nil {
		t.Fatal(err)
	}
	if err := e.set.Kit.Remove(ctx, "docker.io/acme/tools:1"); errCode(err) != CodeNotFound {
		t.Errorf("Remove of a removed kit = %v", err)
	}
	if err := e.set.Kit.Remove(ctx, "--all"); errCode(err) != CodeInvalid {
		t.Errorf("Remove(--all) = %v", err)
	}
}

func TestKitServiceInspect(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddKit(api.Kit{Ref: "docker.io/acme/tools:1", Kind: api.KitKindWorkload})
	detail := "*.example.com\x1b[31m"
	e.srv.SetKitInspection(&api.KitInspection{
		Kits: []api.Kit{{Ref: "docker.io/acme/tools:1"}},
		Capabilities: []api.KitCapability{{
			Type: "com.docker.sandbox/network-policy@2", Claimed: true, Name: ptr("web\u202e"),
			Decision: &api.KitCapabilityDecision{Accepted: false, Message: ptr("not\nnow")},
		}},
		Widenings: []api.KitWidening{{Kind: "new capability", Type: "com.docker.sandbox/network-policy@2", Detail: &detail, Warning: ptr("wildcard")}},
		Surface: map[string]any{
			"network": map[string]any{"allow": []any{"example.com"}},
			"mounts":  []any{"/a", map[string]any{"path": "/b"}},
			"empty":   map[string]any{},
			"off":     false,
			"on":      true,
			"name":    "x\ty",
		},
		Unsupported: &[]string{"com.docker.sandbox/dockerd@1"},
		Warnings:    &[]string{"line\none"},
	})
	ins, err := e.set.Kit.Inspect(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/tools:1", Args: &map[string]string{"greeting": "hello"}}}})
	if err != nil {
		t.Fatal(err)
	}
	wantSurface := []string{
		`mounts: /a, {"path":"/b"}`,
		"name: x y",
		`network: {"allow":["example.com"]}`,
		"on: true",
	}
	if !slices.Equal(ins.Surface, wantSurface) {
		t.Errorf("surface = %q, want %q", ins.Surface, wantSurface)
	}
	if len(ins.Widenings) != 1 || *ins.Widenings[0].Detail != "*.example.com [31m" {
		t.Errorf("widenings = %+v", ins.Widenings)
	}
	c := ins.Capabilities[0]
	if *c.Name != "web" || c.Decision == nil || *c.Decision.Message != "not now" {
		t.Errorf("capability = %+v, decision %+v", c, c.Decision)
	}
	if !slices.Equal(ins.Warnings, []string{"line one"}) || !slices.Equal(ins.Unsupported, []string{"com.docker.sandbox/dockerd@1"}) {
		t.Errorf("warnings %q, unsupported %q", ins.Warnings, ins.Unsupported)
	}

	// Bad requests. An error never quotes the value of an argument.
	secret := "s3cret-value"
	bad := []api.KitInspectRequest{
		{},
		{Kits: make([]api.KitRefArgs, MaxKitRefs+1)},
		{Kits: []api.KitRefArgs{{Ref: ""}}},
		{Kits: []api.KitRefArgs{{Ref: "a", Args: &map[string]string{"1bad": secret}}}},
		{Kits: []api.KitRefArgs{{Ref: "a", Args: &map[string]string{"good": secret + "\x00"}}}},
		{Kits: []api.KitRefArgs{{Ref: "a", Args: &map[string]string{"good": strings.Repeat(secret, 1000)}}}},
		{Kits: []api.KitRefArgs{{Ref: "a"}}, RejectCapabilities: &[]string{"bad type"}},
		{Kits: []api.KitRefArgs{{Ref: "a"}}, RejectCapabilities: ptr(manyTypes(MaxKitRejects + 1))},
	}
	for i, req := range bad {
		_, err := e.set.Kit.Inspect(ctx, req)
		if errCode(err) != CodeInvalid {
			t.Errorf("request %d: %v, want invalid_argument", i, err)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("request %d: the error has the value: %v", i, err)
		}
	}

	// The fake answers 404 for a kit that is not in the store.
	e.srv.SetKitInspection(nil)
	if _, err := e.set.Kit.Inspect(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: "docker.io/acme/none:1"}}}); errCode(err) != CodeNotFound {
		t.Errorf("Inspect of an unknown kit = %v", err)
	}
}

func TestKitServiceGrants(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	approved := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	e.srv.SetKitGrants(api.KitGrant{
		Id: "0123456789abcdef", Identity: "docker.io/acme/tools", ApprovedAt: approved,
		Rejected: &[]string{"volume@1"},
		Surface:  map[string]any{"network": []any{"example.com", "\u202eevil"}},
	})
	grants, err := e.set.Kit.Grants(ctx)
	if err != nil || len(grants) != 1 {
		t.Fatalf("Grants = %+v, %v", grants, err)
	}
	g := grants[0]
	if g.Identity != "docker.io/acme/tools" || !g.ApprovedAt.Equal(approved) || !slices.Equal(g.Rejected, []string{"volume@1"}) {
		t.Errorf("grant = %+v", g)
	}
	if !slices.Equal(g.Surface, []string{"network: example.com,  evil"}) {
		t.Errorf("surface = %q", g.Surface)
	}

	kits := []api.KitRefArgs{{Ref: "docker.io/acme/web:1"}}
	// A grant must list the types that the user saw.
	if _, err := e.set.Kit.Grant(ctx, api.KitGrantRequest{Kits: kits}); errCode(err) != CodeInvalid {
		t.Errorf("Grant with no accept list = %v", err)
	}
	e.srv.SetKitCapabilities("docker.io/acme/web:1", "com.docker.sandbox/network-policy@2", "com.docker.sandbox/volume@1")
	if _, err := e.set.Kit.Grant(ctx, api.KitGrantRequest{Kits: kits, Accept: &[]string{"network-policy@2"}}); errCode(err) != CodeConflict {
		t.Errorf("Grant with a type that the user did not see = %v", err)
	}
	ng, err := e.set.Kit.Grant(ctx, api.KitGrantRequest{Kits: kits, Accept: &[]string{"network-policy@2"}, RejectCapabilities: &[]string{"volume@1"}})
	if err != nil || ng.ID == "" || !slices.Equal(ng.Rejected, []string{"volume@1"}) {
		t.Fatalf("Grant = %+v, %v", ng, err)
	}
	reqs := e.srv.KitGrantRequests()
	if len(reqs) != 2 || reqs[1].Accept == nil {
		t.Errorf("grant requests = %+v", reqs)
	}
	if err := e.set.Kit.Revoke(ctx, ng.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.set.Kit.Revoke(ctx, ""); errCode(err) != CodeInvalid {
		t.Errorf("Revoke of no ID = %v", err)
	}
	if _, err := e.set.Kit.Grant(ctx, api.KitGrantRequest{Kits: kits, Accept: &[]string{"a\nb"}}); errCode(err) != CodeInvalid {
		t.Errorf("Grant with a bad type = %v", err)
	}
	// The API takes at most MaxKitRejects accepted types.
	if _, err := e.set.Kit.Grant(ctx, api.KitGrantRequest{Kits: kits, Accept: ptr(manyTypes(MaxKitRejects + 1))}); errCode(err) != CodeInvalid {
		t.Errorf("Grant with %d accepted types = %v", MaxKitRejects+1, err)
	}
}

// manyTypes returns n different capability types.
func manyTypes(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("type-%d@1", i)
	}
	return out
}

func TestKitServiceStorage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const name = "0123456789abcdef"
	e.srv.AddVolume(api.Volume{Name: name, Path: "/home/agent/.cache", Sandbox: "dev", Storage: api.VolumeStorageBlock, UsedBytes: ptr(int64(4096))})
	e.srv.AddVolume(api.Volume{Name: name, Path: "/home/agent/.cache", Sandbox: "other", Storage: api.VolumeStorageBlock})
	vols, err := e.set.Kit.Volumes(ctx, "")
	if err != nil || len(vols) != 2 {
		t.Fatalf("Volumes = %+v, %v", vols, err)
	}
	vols, err = e.set.Kit.Volumes(ctx, "dev")
	if err != nil || len(vols) != 1 || vols[0].Sandbox != "dev" {
		t.Fatalf("Volumes(dev) = %+v, %v", vols, err)
	}
	if _, err := e.set.Kit.Volumes(ctx, "bad\x00"); errCode(err) != CodeInvalid {
		t.Errorf("Volumes of a bad sandbox = %v", err)
	}
	if err := e.set.Kit.RemoveVolume(ctx, name, "dev"); err != nil {
		t.Fatal(err)
	}
	if got := e.srv.Volumes(); len(got) != 1 || got[0].Sandbox != "other" {
		t.Errorf("volumes after remove = %+v", got)
	}
	if err := e.set.Kit.RemoveVolume(ctx, "", ""); errCode(err) != CodeInvalid {
		t.Errorf("RemoveVolume of no name = %v", err)
	}

	h := e.srv.AddHostMount(api.HostMount{Identity: "docker.io/acme/tools", Path: "/home/agent/work", HostPath: "/srv/x"})
	mounts, err := e.set.Kit.HostMounts(ctx, "")
	if err != nil || len(mounts) != 1 || mounts[0].Id != h.Id {
		t.Fatalf("HostMounts = %+v, %v", mounts, err)
	}
	if _, err := e.set.Kit.HostMounts(ctx, "-x"); errCode(err) != CodeInvalid {
		t.Errorf("HostMounts of a bad reference = %v", err)
	}
	if err := e.set.Kit.RemoveHostMount(ctx, h.Id); err != nil {
		t.Fatal(err)
	}
	if got := e.srv.HostMounts(); len(got) != 0 {
		t.Errorf("host mounts after remove = %+v", got)
	}
}

func TestKitServiceSandboxKit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c, err := client.New(e.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Name: ptr("kitbox"),
		Kits: &[]api.KitRefArgs{{Ref: "docker.io/acme/tools:1", Args: &map[string]string{"token": "private"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	k, err := e.set.Kit.SandboxKit(ctx, "kitbox")
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Refs) != 1 || !strings.Contains(k.Refs[0], "acme/tools") || k.Phase == "" {
		t.Errorf("SandboxKit = %+v", k)
	}
	if k.RetainedVolumes == nil || k.Surface == nil {
		t.Errorf("SandboxKit has nil lists: %+v", k)
	}
	if _, err := e.set.Kit.SandboxKit(ctx, "nope"); errCode(err) != CodeNotFound {
		t.Errorf("SandboxKit of an unknown sandbox = %v", err)
	}
	if _, err := e.set.Kit.SandboxKit(ctx, ""); errCode(err) != CodeInvalid {
		t.Errorf("SandboxKit of no sandbox = %v", err)
	}
}

func TestKitBuildArgs(t *testing.T) {
	dir := t.TempDir()
	desc := filepath.Join(dir, "hello.yaml")
	if err := os.WriteFile(desc, []byte("kind: workload\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &KitService{builds: newBuildsFor(nil, nopEmitter{}, "", EventKitBuild, "kit-build-")}
	good := []struct {
		req  KitBuildRequest
		want []string
	}{
		{KitBuildRequest{Folder: dir}, []string{"--no-input", "kit", "build", "--", dir}},
		{KitBuildRequest{Folder: desc}, []string{"--no-input", "kit", "build", "--", desc}},
		{
			KitBuildRequest{Folder: dir, Tag: "my-kit:1", NoCache: true, BuildArgs: []string{"greeting=hi=there", "EMPTY="}},
			[]string{"--no-input", "kit", "build", "--tag=my-kit:1", "--no-cache", "--arg=greeting=hi=there", "--arg=EMPTY=", "--", dir},
		},
	}
	for _, c := range good {
		got, err := s.kitBuildArgs(c.req)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("kitBuildArgs(%+v) = %q, %v; want %q", c.req, got, err, c.want)
		}
	}
	secret := "s3cret"
	many := make([]string, maxKitArgs+1)
	for i := range many {
		many[i] = "A" + strings.Repeat("x", i) + "=1"
	}
	bad := []KitBuildRequest{
		{},
		{Folder: "relative"},
		{Folder: dir + "/../x"},
		{Folder: "--help"},
		{Folder: filepath.Join(dir, "nope")},
		{Folder: dir, Tag: "--x"},
		{Folder: dir, Tag: "Bad Tag"},
		{Folder: dir, BuildArgs: []string{secret}},
		{Folder: dir, BuildArgs: []string{"1A=" + secret}},
		{Folder: dir, BuildArgs: []string{"BUILDKIT_SYNTAX=" + secret}},
		{Folder: dir, BuildArgs: []string{"buildkit_x=" + secret}},
		{Folder: dir, BuildArgs: []string{"A=" + secret, "A=" + secret}},
		{Folder: dir, BuildArgs: []string{"A=" + secret + "\x00"}},
		{Folder: dir, BuildArgs: []string{"A=" + secret + "\xff"}},
		{Folder: dir, BuildArgs: []string{"A=" + strings.Repeat(secret, 1000)}},
		{Folder: dir, BuildArgs: many},
	}
	for _, req := range bad {
		got, err := s.kitBuildArgs(req)
		if errCode(err) != CodeInvalid {
			t.Errorf("kitBuildArgs(%+v) = %q, %v; want invalid_argument", req.Folder, got, err)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("the error has the value: %v", err)
		}
	}
}

func TestKitBuildRun(t *testing.T) {
	rec := &recordEmitter{}
	e := newEnv(t, func(d *Deps) { d.Emitter = rec })
	t.Cleanup(func() { _ = e.set.Kit.ServiceShutdown() })
	dir := t.TempDir()
	proc := newFakeProcess()
	var gotArgs []string
	e.cli.start = func(args []string, line func(string)) (Process, error) {
		gotArgs = args
		go func() {
			line("#1 building \x1b[1mkit\x1b[0m")
			proc.end(0)
		}()
		return proc, nil
	}
	ctx := context.Background()
	id, err := e.set.Kit.Build(ctx, KitBuildRequest{Folder: dir, BuildArgs: []string{"token=private-value"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, "kit-build-") || !slices.Contains(gotArgs, "--arg=token=private-value") {
		t.Fatalf("id %q, args %q", id, gotArgs)
	}
	waitFor(t, "the end of the kit build", func() bool {
		for _, ev := range rec.all() {
			if b, ok := ev.data.(BuildEvent); ok && b.ID == id && b.Done {
				return true
			}
		}
		return false
	})
	var lines []string
	for _, ev := range rec.all() {
		if ev.name != EventKitBuild {
			t.Errorf("event %q, want %q", ev.name, EventKitBuild)
		}
		if b, ok := ev.data.(BuildEvent); ok {
			lines = append(lines, b.Lines...)
		}
	}
	if !slices.Equal(lines, []string{"#1 building kit"}) {
		t.Errorf("lines = %q", lines)
	}
	builds := e.set.Kit.Builds(ctx)
	if len(builds) != 1 || builds[0].ID != id || !slices.Equal(builds[0].Request.BuildArgs, []string{"token"}) {
		t.Errorf("Builds = %+v", builds)
	}
	if log, err := e.set.Kit.BuildLog(ctx, id); err != nil || len(log.Lines) != 1 {
		t.Errorf("BuildLog = %+v, %v", log, err)
	}
	if err := e.set.Kit.CancelBuild(ctx, "kit-build-99"); errCode(err) != CodeNotFound {
		t.Errorf("CancelBuild of an unknown build = %v", err)
	}
	// The template builds are separate.
	if got := e.set.Template.Builds(ctx); len(got) != 0 {
		t.Errorf("template builds = %+v", got)
	}
}

// kitApproval returns a kit approval as the fake daemon holds it.
func kitApproval(id string) api.Approval {
	kind := api.ApprovalKindKit
	return api.Approval{
		Id: id, Kind: &kind, Sandbox: "dev", State: api.ApprovalStatePending,
		Kit: &api.KitApproval{
			Identity: "docker.io/acme/tools", Refs: &[]string{"docker.io/acme/tools:1"},
			Widenings: []api.KitWidening{{Kind: "new capability", Type: "com.docker.sandbox/volume@1"}},
			Optional:  &[]api.KitCapability{{Type: "com.docker.sandbox/volume@1", Optional: ptr(true), Claimed: true}},
		},
	}
}

func TestAnswerKit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.Lock()
	e.srv.Approvals = append(e.srv.Approvals, kitApproval("k1"), kitApproval("k2"), kitApproval("k3"))
	e.srv.Unlock()

	bad := []struct {
		decision, scope string
		reject          []string
	}{
		{"allow", "sandbox", nil},
		{"deny", "always", nil},
		{"deny", "once", []string{"volume@1"}},
		{"maybe", "once", nil},
		{"allow", "forever", nil},
		{"allow", "once", []string{"bad type"}},
		{"allow", "once", make([]string, MaxKitRejects+1)},
	}
	for _, c := range bad {
		if _, err := e.set.Approval.AnswerKit(ctx, "k1", c.decision, c.scope, c.reject); errCode(err) != CodeInvalid {
			t.Errorf("AnswerKit(%s, %s, %q) = %v, want invalid_argument", c.decision, c.scope, c.reject, err)
		}
	}
	out, err := e.set.Approval.AnswerKit(ctx, "k1", "allow", "always", []string{"com.docker.sandbox/volume@1"})
	if err != nil || out.State != api.ApprovalStateAllowed {
		t.Fatalf("AnswerKit = %+v, %v", out, err)
	}
	e.srv.Lock()
	a := e.srv.Answers["k1"]
	e.srv.Unlock()
	if a.Reject == nil || !slices.Equal(*a.Reject, []string{"com.docker.sandbox/volume@1"}) || *a.Scope != api.ApprovalAnswerScopeAlways {
		t.Errorf("answer = %+v", a)
	}
	if g := e.srv.KitGrants(); len(g) != 1 {
		t.Errorf("grants after always = %+v", g)
	}
	// A type that is not optional: the daemon refuses it.
	if _, err := e.set.Approval.AnswerKit(ctx, "k2", "allow", "once", []string{"network-policy@2"}); errCode(err) != CodeInvalid {
		t.Errorf("reject of a type that is not optional = %v", err)
	}
	if _, err := e.set.Approval.AnswerKit(ctx, "k2", "deny", "", nil); err != nil {
		t.Fatal(err)
	}

	// With the queue: the kind must be kit, sandbox is refused, and an
	// allow waits for the arm delay.
	fq := &fakeQueue{kinds: map[string]string{"k3": ItemKit, "net": ItemNetwork}, urls: map[string]string{}}
	UseApprovalQueue(e.set.Approval, fq)
	if _, err := e.set.Approval.AnswerKit(ctx, "net", "deny", "", nil); errCode(err) != CodeInvalid {
		t.Errorf("AnswerKit of a network approval = %v", err)
	}
	if _, err := e.set.Approval.Answer(ctx, "k3", "allow", "sandbox"); errCode(err) != CodeInvalid {
		t.Errorf("Answer sandbox for a kit approval = %v", err)
	}
	if _, err := e.set.Approval.AnswerKit(ctx, "k3", "allow", "once", nil); errCode(err) != CodeConflict {
		t.Errorf("early allow = %v", err)
	}
	fq.ready = true
	if _, err := e.set.Approval.AnswerKit(ctx, "k3", "allow", "once", nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fq.answered, []string{"k3"}) {
		t.Errorf("answered = %q", fq.answered)
	}
}

func TestItemForKitApproval(t *testing.T) {
	a := kitApproval("k")
	ws := make([]api.KitWidening, MaxKitWidenings+10)
	for i := range ws {
		ws[i] = api.KitWidening{Kind: "new", Type: "t", Detail: ptr("line\nbreak")}
	}
	a.Kit.Widenings = ws
	a.Kit.RetainedVolumes = &[]api.KitRetainedVolume{{Name: "c", Path: "/c", UsedBytes: ptr(int64(-1))}, {Name: "d", Path: "/d", UsedBytes: ptr(int64(5))}}
	(*a.Kit.Optional)[0].Decision = &api.KitCapabilityDecision{Accepted: true}
	it := ItemForApproval(a)
	if it.Kind != ItemKit || it.KitMore != 10 {
		t.Fatalf("item kind %q, more %d", it.Kind, it.KitMore)
	}
	k := it.Approval.Kit
	if len(k.Widenings) != MaxKitWidenings || *k.Widenings[0].Detail != "line break" {
		t.Errorf("widenings = %d, first %+v", len(k.Widenings), k.Widenings[0])
	}
	if v := *k.RetainedVolumes; v[0].UsedBytes != nil || *v[1].UsedBytes != 5 {
		t.Errorf("kept volumes = %+v", v)
	}
	if (*k.Optional)[0].Decision != nil {
		t.Error("the item has the decision of the daemon")
	}
	// The input does not change.
	if *a.Kit.Widenings[0].Detail != "line\nbreak" || len(a.Kit.Widenings) != MaxKitWidenings+10 || (*a.Kit.RetainedVolumes)[0].UsedBytes == nil {
		t.Error("ItemForApproval changed its input")
	}
}

func TestCleanKitApprovalBudget(t *testing.T) {
	ws := make([]api.KitWidening, 200)
	for i := range ws {
		ws[i] = api.KitWidening{Kind: "new", Type: "t", Detail: ptr(strings.Repeat("d", 2*maxKitDetail))}
	}
	out, more := CleanKitApproval(&api.KitApproval{Identity: "id", Widenings: ws})
	total := len(out.Identity)
	for _, w := range out.Widenings {
		total += len(w.Kind) + len(w.Type) + len(*w.Detail)
	}
	if total > MaxKitText || more == 0 || len(out.Widenings)+more != 200 {
		t.Errorf("total %d, kept %d, more %d", total, len(out.Widenings), more)
	}
	if out, more := CleanKitApproval(nil); out != nil || more != 0 {
		t.Errorf("CleanKitApproval(nil) = %+v, %d", out, more)
	}
}

func TestKitApprovalText(t *testing.T) {
	cases := []struct {
		sandbox string
		kit     *api.KitApproval
		want    string
	}{
		{"dev", &api.KitApproval{Identity: "docker.io/acme/tools", DisplayName: ptr("Acme\ntools"), Widenings: make([]api.KitWidening, 1)},
			"Sandbox dev wants to use the kits Acme tools with 1 new permission. Open Sandpit to see them."},
		{"dev", &api.KitApproval{Identity: "x", Refs: &[]string{"a:1", "b:2"}, Widenings: make([]api.KitWidening, 3),
			RetainedVolumes: &[]api.KitRetainedVolume{{Name: "c", Path: "/c"}}},
			"Sandbox dev wants to use the kits a:1 and 1 more with 3 new permissions. It gets 1 kept volume with data of an earlier sandbox. Open Sandpit to see them."},
		{"", nil, "Sandbox ? wants to use the kits ? with 0 new permissions. Open Sandpit to see them."},
	}
	for _, c := range cases {
		if got := KitApprovalText(c.sandbox, c.kit); got != c.want {
			t.Errorf("KitApprovalText = %q, want %q", got, c.want)
		}
	}
	long := KitApprovalText(strings.Repeat("s", 500), &api.KitApproval{Identity: strings.Repeat("i", 5000)})
	if len(long) > MaxKitSummary+3 || strings.Contains(long, strings.Repeat("s", kitSummaryName+1)) {
		t.Errorf("long summary = %d bytes: %q", len(long), long)
	}
}

func TestKitText(t *testing.T) {
	// A cut before a character of two bytes: a second cut gives the same
	// text.
	c := kitText(strings.Repeat("a", 9)+"\u00e9\u00e9", 10)
	if c != "aaaaaaaaa..." || kitText(c, 10) != c {
		t.Errorf("kitText = %q, again %q", c, kitText(c, 10))
	}
	if got := kitText(" a\x00b\u202e ", 10); got != "a b" {
		t.Errorf("kitText = %q", got)
	}
}
