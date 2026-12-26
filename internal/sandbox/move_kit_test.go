package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// newKitMoveSource returns a source host whose driver exports layers, with
// a kit grant store. It makes the kit sandbox name from a kit with an
// optional probe request and a volume at /data, starts it once, so that
// the kits reach the runtime phase, and stops it. It returns the kit
// reference.
func newKitMoveSource(t *testing.T, name string) (*testEnv, string) {
	t.Helper()
	var xd *exportDriver
	src := newTestEnv(t, withExporter(&xd), withKitGrants)
	src.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	writeDaemonID(t, src)
	xd.setLayer(reg("home/agent/notes.txt", "my notes"))
	ref := volumeKit(src, kitCap(t, probeKitType, true), volumeCap(t, spec.Volume{Path: "/data"}))
	sb := startVolumeBox(src, name, ref)
	if sb.Kit == nil || sb.Kit.Phase != kits.PhaseRuntime {
		t.Fatalf("source kit summary %+v", sb.Kit)
	}
	src.mustOp(src.m.Stop(bg, name, time.Second))
	return src, ref
}

// planOf returns the import plan of the sandbox name of src on dst.
func planOf(t *testing.T, src, dst *testEnv, name string) (*move.Manifest, *ImportPlan) {
	t.Helper()
	man, err := src.m.ExportManifest(bg, name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := dst.m.CheckImport(bg, man, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return man, plan
}

// problemCodes returns the codes of the problems of p.
func problemCodes(p *ImportPlan) []string {
	var out []string
	for _, pr := range p.Problems {
		out = append(out, pr.Code)
	}
	return out
}

// keepVolume makes the kit sandbox name with the kit ref on te, starts it
// so that it gets its volumes, writes data into the volume at /data, and
// removes the sandbox. The volume stays.
func keepVolume(t *testing.T, te *testEnv, name, ref string) {
	t.Helper()
	sb := startVolumeBox(te, name, ref)
	writeFile(t, filepath.Join(te.paths.VolumesDir(), volumeOwnerScope, volumeSandboxDir(name), volumeName("/data"), "old.txt"), "old data")
	te.mustOp(te.m.Remove(bg, sb.ID, true))
}

func TestMoveKitSandbox(t *testing.T) {
	const name = "kmove"
	src, ref := newKitMoveSource(t, name)
	srcState, err := src.m.KitState(name)
	if err != nil {
		t.Fatal(err)
	}

	man, err := src.m.ExportManifest(bg, name)
	if err != nil {
		t.Fatal(err)
	}
	ext := man.Extensions
	if ext == nil || ext.Kit == nil {
		t.Fatal("the manifest has no kit extension")
	}
	k := ext.Kit
	if len(k.Refs) != 1 || k.Refs[0].Ref != ref || k.Phase != kits.PhaseRuntime || len(k.Rejected) != 0 ||
		!validSurfaceSHA(k.SurfaceSHA256) || k.SurfaceSHA256 == "" {
		t.Fatalf("kit extension %+v", k)
	}
	if k.Lock != string(src.mi.kitStateOf(t, name).LockJSON) {
		t.Error("the lock of the extension is not the lock of the kit state")
	}
	if _, err := move.EncodeManifest(man); err != nil {
		t.Fatalf("the manifest does not encode: %v", err)
	}

	dst := newMoveTarget(t, withKitGrants)

	// The target does not have the kit of the OCI layout.
	_, plan := planOf(t, src, dst, name)
	if plan.OK || !slices.Equal(problemCodes(plan), []string{ProblemKitMissing}) ||
		!strings.Contains(plan.Problems[0].Hint, "sandpit kit pull "+ref) {
		t.Fatalf("plan without the kit %+v", plan)
	}
	var buf bytes.Buffer
	if err := src.m.Export(bg, name, ExportOptions{Disk: move.DiskFormatLayer}, &buf); err != nil {
		t.Fatal(err)
	}
	bundle := buf.Bytes()
	_, err = dst.m.Import(bg, bytes.NewReader(bundle), ImportOptions{})
	wantCode(t, err, CodeConflict)

	// With the kit but no grant, and approvals off.
	dst.mustOp(dst.m.PullKit(bg, ref))
	_, plan = planOf(t, src, dst, name)
	if plan.OK || !slices.Equal(problemCodes(plan), []string{ProblemKitApprovalRequired}) ||
		!strings.Contains(plan.Problems[0].Hint, "sandpit kit grant") {
		t.Fatalf("plan without a grant %+v", plan)
	}
	_, err = dst.m.Import(bg, bytes.NewReader(bundle), ImportOptions{})
	wantSandboxError(t, err, CodeForbidden, ReasonKitApprovalRequired)

	// With a grant. An earlier sandbox with the same name left a volume
	// at /data on the target.
	if _, err := dst.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		t.Fatal(err)
	}
	keepVolume(t, dst, name, ref)
	_, plan = planOf(t, src, dst, name)
	if !plan.OK {
		t.Fatalf("plan with a grant %+v", plan.Problems)
	}
	for _, w := range []string{"Kit volumes do not move", "/data", "earlier sandbox named " + name, "Kit options do not move"} {
		if !hasWarning(plan, w) {
			t.Errorf("no warning about %q: %q", w, plan.Warnings)
		}
	}
	if hasWarning(plan, "pulls these kits") || hasWarning(plan, "other permissions") {
		t.Errorf("unexpected warnings %q", plan.Warnings)
	}

	op := dst.mustOp(dst.m.Import(bg, bytes.NewReader(bundle), ImportOptions{}))
	if op.Sandbox == nil {
		t.Fatalf("operation %+v", op)
	}
	got := dst.get(name)
	if got.Kit == nil || !slices.Equal(got.Kit.Refs, []string{ref}) || got.Kit.Phase != kits.PhaseRuntime {
		t.Fatalf("kit summary on the target %+v", got.Kit)
	}
	if got.Docker == nil || *got.Docker {
		t.Errorf("the moved kit sandbox has the Docker Engine: %v", got.Docker)
	}
	if !slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.Contains(w, "kept volumes of an earlier sandbox") }) {
		t.Errorf("no warning about the kept volume: %q", got.Warnings)
	}
	st, err := dst.m.KitState(name)
	if err != nil {
		t.Fatal(err)
	}
	if st.SandboxID != got.ID || !slices.Contains(st.Surface.Services, probeKitType) ||
		surfaceSHA256(dst.mi.kitStateOf(t, name).Surface) != k.SurfaceSHA256 {
		t.Errorf("kit state on the target %+v", st)
	}
	var srcLock, dstLock struct {
		Kits []struct{ Digest string } `json:"kits"`
	}
	if json.Unmarshal(srcState.LockJSON, &srcLock) != nil || json.Unmarshal(st.LockJSON, &dstLock) != nil ||
		len(dstLock.Kits) != 1 || dstLock.Kits[0].Digest != srcLock.Kits[0].Digest {
		t.Errorf("lock on the target %s, on the source %s", st.LockJSON, srcState.LockJSON)
	}
	if calls := probe.callsOf(got.ID); !slices.Equal(calls, []string{"prepare"}) {
		t.Errorf("handler calls of the import %q", calls)
	}
	if !strings.HasPrefix(got.Template.Ref, movedRefPrefix) {
		t.Errorf("template %+v", got.Template)
	}
	vols, err := dst.m.RetainedVolumes(name)
	if err != nil {
		t.Fatal(err)
	}
	if len(vols) != 1 || vols[0].Path != "/data" || vols[0].Name != volumeName("/data") || vols[0].UsedBytes != int64(len("old data")) {
		t.Errorf("retained volumes %+v", vols)
	}

	// The moved sandbox starts in the runtime phase: no install.
	g := dst.setKitGuest(got.ID, nil)
	dst.mustOp(dst.m.Start(bg, name))
	if n := len(g.ops(guestproto.OpKitInstall)); n != 0 {
		t.Errorf("the start after the move ran the install phase %d times", n)
	}
}

// TestMoveTemplateHeld checks that an import keeps the template that the
// target has, when a prune that began before the import ends during it: the
// bundle does not have the template.
func TestMoveTemplateHeld(t *testing.T) {
	const name = "khold"
	src, ref := newKitMoveSource(t, name)
	dst := newMoveTarget(t, withKitGrants)
	enableApprovals(dst)
	asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce}}
	dst.mi.askKit = asker.ask
	dst.mi.opHook = func(kind, _, _ string) {
		if kind == OpSandboxImport {
			if _, err := dst.tpl.PruneComposed(nil); err != nil {
				t.Error(err)
			}
		}
	}
	dst.mustOp(dst.m.PullKit(bg, ref))
	startVolumeBox(dst, "other", ref)
	plan, _, _ := moveSandbox(t, src, dst, name, ImportOptions{})
	if plan.NeedsTemplate {
		t.Fatal("the target does not have the template before the import")
	}
}

func TestMoveKitApproval(t *testing.T) {
	const name = "kask"
	src, ref := newKitMoveSource(t, name)
	var buf bytes.Buffer
	if err := src.m.Export(bg, name, ExportOptions{Disk: move.DiskFormatLayer}, &buf); err != nil {
		t.Fatal(err)
	}
	bundle := buf.Bytes()

	newTarget := func(t *testing.T, answer approvals.KitAnswer) (*testEnv, *fakeKitAsker) {
		dst := newMoveTarget(t, withKitGrants)
		enableApprovals(dst)
		asker := &fakeKitAsker{answer: answer}
		dst.mi.askKit = asker.ask
		dst.mustOp(dst.m.PullKit(bg, ref))
		return dst, asker
	}

	t.Run("allowed", func(t *testing.T) {
		dst, asker := newTarget(t, approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce, Reject: []string{probeKitType}})
		_, plan := planOf(t, src, dst, name)
		if !plan.OK || !hasWarning(plan, "asks you to approve") {
			t.Fatalf("plan %+v", plan)
		}
		dst.mustOp(dst.m.Import(bg, bytes.NewReader(bundle), ImportOptions{}))
		if asker.count() != 1 {
			t.Fatalf("%d kit approvals", asker.count())
		}
		req := asker.reqs[0]
		if req.Sandbox != name || req.Kit == nil || len(req.Kit.Widenings) == 0 {
			t.Errorf("approval request %+v", req)
		}
		// The answer turned the probe type off: the surface is not the
		// surface of the source, so the install phase runs again.
		st, err := dst.m.KitState(name)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(st.Rejected, []string{probeKitType}) || st.Phase != "" {
			t.Errorf("kit state rejected %q, phase %q", st.Rejected, st.Phase)
		}
	})

	t.Run("kept volume in the approval", func(t *testing.T) {
		dst, asker := newTarget(t, approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce})
		keepVolume(t, dst, name, ref)
		n := asker.count()
		dst.mustOp(dst.m.Import(bg, bytes.NewReader(bundle), ImportOptions{}))
		if asker.count() != n+1 {
			t.Fatalf("%d kit approvals, want %d", asker.count(), n+1)
		}
		kept := asker.reqs[n].Kit.Retained
		if len(kept) != 1 || kept[0].Path != "/data" || kept[0].Name != volumeName("/data") || kept[0].UsedBytes != int64(len("old data")) {
			t.Errorf("kept volumes of the approval %+v", kept)
		}
	})

	t.Run("denied", func(t *testing.T) {
		dst, _ := newTarget(t, approvals.KitAnswer{Decision: policy.Deny})
		op, err := dst.m.Import(bg, bytes.NewReader(bundle), ImportOptions{})
		dst.wantOpFailed(op, err, CodeForbidden, ReasonKitApprovalRequired)
		if _, err := dst.m.Get(bg, name); err == nil {
			t.Error("the denied import left the sandbox")
		}
		for _, tt := range dst.tpl.List() {
			if strings.HasPrefix(tt.Ref, movedRefPrefix) {
				t.Errorf("the denied import left the template %s", tt.Ref)
			}
		}
	})
}

// kitStateOf returns the full kit state of the sandbox name, with the
// argument values.
func (m *manager) kitStateOf(t *testing.T, name string) *kits.KitState {
	t.Helper()
	e, xerr := m.lookup(name)
	if xerr != nil {
		t.Fatal(xerr)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.kit == nil {
		t.Fatalf("sandbox %s has no kit state", name)
	}
	return e.kit
}

// kitManifest returns a manifest of a mountless sandbox with the kit
// extension ext.
func kitManifest(ext *move.KitExtension) *move.Manifest {
	man := baseManifest("")
	man.Extensions = &move.Extensions{Kit: ext}
	return man
}

// testLock returns a lock with one kit.
func testLock(t testing.TB, ref, digest string, args map[string]string) string {
	type lockedKit struct {
		Reference string            `json:"reference"`
		Digest    string            `json:"digest"`
		Image     string            `json:"image"`
		Kind      string            `json:"kind"`
		Args      map[string]string `json:"args,omitempty"`
	}
	data, err := json.Marshal(struct {
		Version int         `json:"version"`
		Kits    []lockedKit `json:"kits"`
	}{1, []lockedKit{{Reference: ref, Digest: digest, Image: "example.com/img@" + digest, Kind: "workload", Args: args}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMoveKitPlanChecks(t *testing.T) {
	te := newMoveTarget(t, withKitGrants)
	d1 := "sha256:" + strings.Repeat("1", 64)
	d2 := "sha256:" + strings.Repeat("2", 64)
	const reg = "example.com/kits/agent:1"
	ok := func() *move.KitExtension {
		return &move.KitExtension{Refs: []move.KitRef{{Ref: reg}}, Lock: testLock(t, reg, d1, nil), Phase: kits.PhaseRuntime}
	}

	// A registry kit that the store does not have: the import pulls it
	// by the digest of the lock, so the plan cannot check the grant yet.
	plan, err := te.m.CheckImport(bg, kitManifest(ok()), ImportOptions{})
	if err != nil || !plan.OK {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	for _, w := range []string{"keep the version of the source host", "example.com/kits/agent@" + d1, "pulls these kits by digest"} {
		if !hasWarning(plan, w) {
			t.Errorf("no warning about %q: %q", w, plan.Warnings)
		}
	}
	_, spec, err := te.mi.checkImport(bg, kitManifest(ok()), ImportOptions{})
	if err != nil || spec == nil || spec.kit == nil {
		t.Fatalf("spec %+v, %v", spec, err)
	}
	if ks := spec.kit; !slices.Equal(ks.pull, []string{"example.com/kits/agent@" + d1}) || ks.refs[0].Ref != ks.pull[0] ||
		ks.phase != kits.PhaseRuntime || !slices.Equal(ks.digests, []string{d1}) {
		t.Errorf("kit spec %+v", ks)
	}

	// A kit that the source built is not on this host.
	built := kits.BuildRepository + "/mykit:dev"
	ext := ok()
	ext.Refs[0].Ref, ext.Lock = built, testLock(t, built, d1, nil)
	if plan, err := te.m.CheckImport(bg, kitManifest(ext), ImportOptions{}); err != nil || plan.OK ||
		!slices.Equal(problemCodes(plan), []string{ProblemKitMissing}) || !strings.Contains(plan.Problems[0].Hint, "sandpit kit build") {
		t.Errorf("plan for a built kit %+v, %v", plan, err)
	}

	// An argument value never goes into a problem or a warning.
	const secret = "s3cret-arg-value"
	layoutRef := kits.PrefixLayout + "/srv/kits/" + secret
	ext = ok()
	ext.Refs = []move.KitRef{{Ref: layoutRef, Args: map[string]string{"token": secret}}}
	ext.Lock = testLock(t, layoutRef, d1, map[string]string{"token": secret})
	plan, err = te.m.CheckImport(bg, kitManifest(ext), ImportOptions{})
	if err != nil || plan.OK || !slices.Equal(problemCodes(plan), []string{ProblemKitMissing}) {
		t.Fatalf("plan for a layout kit %+v, %v", plan, err)
	}

	cases := []struct {
		name string
		edit func(e *move.KitExtension)
		code string
	}{
		{"lock not valid", func(e *move.KitExtension) { e.Lock = "{" + secret }, CodeInvalid},
		{"lock of another kit", func(e *move.KitExtension) { e.Lock = testLock(t, "example.com/other:1", d1, nil) }, CodeInvalid},
		{"lock digest not valid", func(e *move.KitExtension) { e.Lock = testLock(t, reg, "sha256:XYZ", nil) }, CodeInvalid},
		{"digest of the reference", func(e *move.KitExtension) {
			e.Refs[0].Ref = "example.com/kits/agent@" + d2
			e.Lock = testLock(t, e.Refs[0].Ref, d1, nil)
		}, CodeInvalid},
		{"phase", func(e *move.KitExtension) { e.Phase = "later" }, CodeInvalid},
		{"surface digest", func(e *move.KitExtension) { e.SurfaceSHA256 = "abc" }, CodeInvalid},
		{"folder", func(e *move.KitExtension) {
			e.Refs[0].Ref = "./kit"
			e.Lock = testLock(t, "./kit", d1, nil)
		}, CodeInvalid},
		{"rejected type", func(e *move.KitExtension) { e.Rejected = []string{"not a type"} }, CodeInvalid},
	}
	for _, c := range cases {
		ext := ok()
		ext.Refs[0].Args = map[string]string{"token": secret}
		c.edit(ext)
		_, err := te.m.CheckImport(bg, kitManifest(ext), ImportOptions{})
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		xerr := wantCode(t, err, c.code)
		if strings.Contains(xerr.Message+xerr.Hint, secret) {
			t.Errorf("%s: the error has an argument value: %s", c.name, xerr.Message)
		}
	}
}

// TestMoveKitPlanNoBackend checks that a plan with no backend has the
// problem of the backend, and no error from the grant check. The kit asks
// for a capability that only a backend can allow.
func TestMoveKitPlanNoBackend(t *testing.T) {
	te := newMoveTarget(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "privileged@1", false))
	te.mustOp(te.m.PullKit(bg, ref))
	kr, xerr := checkKitRequest(te.mi.orgConstraints(), []kits.RefArgs{{Ref: ref}}, nil, nil)
	if xerr != nil {
		t.Fatal(xerr)
	}
	norm := kr.refs[0].Ref
	kt, err := te.tpl.FindKit(norm)
	if err != nil {
		t.Fatal(err)
	}
	ext := &move.KitExtension{Refs: []move.KitRef{{Ref: norm}}, Lock: testLock(t, norm, kitRefDigest(kt, norm), nil)}
	plan, err := te.m.CheckImport(bg, kitManifest(ext), ImportOptions{Backend: "nosuch"})
	if err != nil {
		t.Fatalf("plan error %v", err)
	}
	if plan.OK || !slices.Equal(problemCodes(plan), []string{ProblemBackendUnavailable}) {
		t.Errorf("plan %+v", plan)
	}
}

// TestMoveSecretNamesKit checks that the export gives the name of the
// secret of a kit credential, which is the name to set on the target.
func TestMoveSecretNamesKit(t *testing.T) {
	te := newTestEnv(t)
	sb := &Sandbox{Name: "box", Creds: &credentials.Sandbox{Bindings: []credentials.Binding{
		{Service: "kit:github", Kit: &credentials.KitBinding{Secret: "github"}},
		{Service: "anthropic"},
	}}}
	services, _, _, xerr := te.mi.secretNames(sb)
	if xerr != nil {
		t.Fatal(xerr)
	}
	if !slices.Equal(services, []string{"anthropic", "github"}) {
		t.Errorf("services %q", services)
	}
}

func TestMoveKitImportRefusesKitTemplate(t *testing.T) {
	te := newMoveTarget(t)
	ref := writeGrantKitLayout(t)
	dir := strings.TrimSuffix(strings.TrimPrefix(ref, kits.PrefixLayout), ":1.0")
	_, _, _, err := te.mi.importTemplates(bg, &importSpec{req: CreateRequest{Name: "box"}, format: move.DiskFormatImage},
		&moveStaged{template: dir}, "0123456789ab", "sandpit.invalid/moved-box:01234567", func(string) {})
	if xerr := wantCode(t, err, CodeInvalid); !strings.Contains(xerr.Message, "is a kit") {
		t.Fatalf("error %q", xerr.Message)
	}
	if list := te.m.Kits(); len(list) != 0 {
		t.Errorf("the store keeps the kit of the bundle: %+v", list)
	}
}

func TestRetainedVolumes(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	const secret = "s3cret-path"
	volumeMu.Lock()
	for _, p := range []string{"/data", "/home/" + secret} {
		if _, err := te.mi.ensureVolume(bg, "box", kits.VolumeRequest{Path: p}, time.Now().Add(-time.Hour)); err != nil {
			volumeMu.Unlock()
			t.Fatal(err)
		}
	}
	volumeMu.Unlock()
	writeFile(t, filepath.Join(te.paths.VolumesDir(), volumeOwnerScope, volumeSandboxDir("box"), volumeName("/data"), "f"), "12345")

	got := te.mi.retainedVolumes("box", []string{"/home/" + secret, "/data", "/data", "/none", "relative", spec.DockerStoragePath}, []string{secret})
	if len(got) != 2 || got[0].Path != "/data" || got[0].UsedBytes != 5 || got[1].Path != "/home/"+RedactedValue || got[1].UsedBytes != 0 {
		t.Fatalf("retained volumes %+v", got)
	}
	if v := te.mi.retainedBefore("box", []string{"/data"}, nil, time.Now().Add(-2*time.Hour)); len(v) != 0 {
		t.Errorf("volumes made before a time before them: %+v", v)
	}
	if v := te.mi.retainedVolumes("-bad-", []string{"/data"}, nil); v != nil {
		t.Errorf("volumes of a bad name: %+v", v)
	}
	if v := te.mi.retainedVolumes("other", []string{"/data"}, nil); len(v) != 0 {
		t.Errorf("volumes of another name: %+v", v)
	}

	// A sandbox with no kits.
	te.create(CreateRequest{Agent: "shell", Name: "plain"})
	_, err := te.m.RetainedVolumes("plain")
	wantCode(t, err, CodeNotFound)
	_, err = te.m.RetainedVolumes("nosuch")
	wantCode(t, err, CodeNotFound)

	// The approval of a new kit sandbox lists the kept volume, and the
	// sandbox gets a warning.
	enableApprovals(te)
	asker := &fakeKitAsker{answer: approvals.KitAnswer{Decision: policy.Allow, Scope: approvals.ScopeOnce}}
	te.mi.askKit = asker.ask
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, probeKitType, false), volumeCap(t, spec.Volume{Path: "/data"}))
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Kits: []kits.RefArgs{{Ref: ref}}})
	if asker.count() != 1 {
		t.Fatalf("%d kit approvals", asker.count())
	}
	kept := asker.reqs[0].Kit.Retained
	if len(kept) != 1 || kept[0].Path != "/data" || kept[0].UsedBytes != 5 {
		t.Errorf("kept volumes of the approval %+v", kept)
	}
	if !slices.ContainsFunc(sb.Warnings, func(w string) bool {
		return strings.Contains(w, "earlier sandbox named box") && strings.Contains(w, "/data (5 B)")
	}) {
		t.Errorf("warnings %q", sb.Warnings)
	}
	vols, err := te.m.RetainedVolumes("box")
	if err != nil || len(vols) != 1 || vols[0].Path != "/data" {
		t.Errorf("retained volumes %+v, %v", vols, err)
	}

	// A kit sandbox with no kit state.
	e, xerr := te.mi.lookup("box")
	if xerr != nil {
		t.Fatal(xerr)
	}
	te.mi.mu.Lock()
	st := e.kit
	e.kit = nil
	te.mi.mu.Unlock()
	_, err = te.m.RetainedVolumes("box")
	wantCode(t, err, CodeConflict)
	te.mi.mu.Lock()
	e.kit = st
	te.mi.mu.Unlock()
}

func TestValidKitDigest(t *testing.T) {
	for d, want := range map[string]bool{
		"sha256:" + strings.Repeat("a", 64):  true,
		"sha512:" + strings.Repeat("0", 128): true,
		"sha256:" + strings.Repeat("A", 64):  false,
		"sha256:" + strings.Repeat("a", 63):  false,
		"sha512:" + strings.Repeat("0", 64):  false,
		"md5:" + strings.Repeat("a", 32):     false,
		"":                                   false,
	} {
		if got := validKitDigest(d); got != want {
			t.Errorf("validKitDigest(%q) = %v", d, got)
		}
	}
	if !validSurfaceSHA("") || !validSurfaceSHA(strings.Repeat("f", 64)) || validSurfaceSHA(strings.Repeat("F", 64)) {
		t.Error("validSurfaceSHA")
	}
}

// FuzzPlanKits checks the plan of a kit extension from an untrusted
// manifest: no panic, and no argument value in a problem, a warning or an
// error.
func FuzzPlanKits(f *testing.F) {
	d := "sha256:" + strings.Repeat("1", 64)
	f.Add("example.com/kits/agent:1", "arg-value-1", testLock(f, "example.com/kits/agent:1", d, map[string]string{"a": "arg-value-1"}), "runtime", "", "")
	f.Add("oci-layout:/srv/kit-arg-value-2:v1", "arg-value-2", testLock(f, "oci-layout:/srv/kit-arg-value-2:v1", d, nil), "", strings.Repeat("a", 64), "port@1")
	f.Add(kits.BuildRepository+"/k:dev", "arg-value-3", testLock(f, kits.BuildRepository+"/k:dev", d, nil), "install", "", "")
	f.Add("example.com/kits/agent@"+d, "arg-value-4", "{\"version\":1,\"kits\":[]}", "x", "", "")
	m := newFuzzManager(f)
	f.Fuzz(func(t *testing.T, ref, arg, lock, phase, surface, reject string) {
		// The prefix keeps the value out of the fixed text of a message.
		// The reference, the lock and the other fields are not private.
		arg = "private-" + arg
		if strings.Contains(strings.Join([]string{ref, lock, phase, surface, reject}, "\n"), arg) {
			return
		}
		ext := &move.KitExtension{Refs: []move.KitRef{{Ref: ref, Args: map[string]string{"a": arg}}},
			Lock: lock, Phase: phase, SurfaceSHA256: surface}
		if reject != "" {
			ext.Rejected = []string{reject}
		}
		man := kitManifest(ext)
		if man.Validate() != nil {
			return
		}
		plan, err := m.CheckImport(context.Background(), man, ImportOptions{})
		var text []string
		if err != nil {
			text = append(text, err.Error())
			if xerr, ok := err.(*Error); ok {
				text = append(text, xerr.Hint)
			}
		} else {
			text = append(text, plan.Warnings...)
			for _, p := range plan.Problems {
				text = append(text, p.Message, p.Hint)
			}
		}
		if all := strings.Join(text, "\n"); strings.Contains(all, arg) {
			t.Fatalf("an argument value is in the plan: %q", all)
		}
	})
}
