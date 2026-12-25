package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
)

const testDaemonID = "0123456789abcdef0123456789abcdef"

// diskDriver is the fake driver with backend.DiskMover. The disk image of
// a sandbox is disk.img in its data folder.
type diskDriver struct {
	*fakeDriver
	paths paths.Paths
}

var _ backend.DiskMover = (*diskDriver)(nil)

func (d *diskDriver) DiskFile(id string) (string, error) {
	if !validID(id) {
		return "", errors.New("bad sandbox ID")
	}
	return filepath.Join(d.paths.SandboxDataDir(id), "disk.img"), nil
}

// withDiskMover makes the driver of the manager a diskDriver.
func withDiskMover(dd **diskDriver) envOpt {
	return func(te *testEnv, o *Options) {
		d := &diskDriver{fakeDriver: te.drv, paths: te.paths}
		*dd = d
		o.Drivers = map[string]backend.Driver{"gvisor": d}
	}
}

// writeDaemonID writes the daemon ID file of te.
func writeDaemonID(t *testing.T, te *testEnv) {
	t.Helper()
	if err := os.WriteFile(te.paths.DaemonIDFile(), []byte(testDaemonID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newMoveSource returns a source host whose driver exports layers.
func newMoveSource(t *testing.T) (*testEnv, *exportDriver) {
	t.Helper()
	te, xd := newSaveEnv(t)
	writeDaemonID(t, te)
	return te, xd
}

// newMoveTarget returns a target host with enough free disk space.
func newMoveTarget(t *testing.T, opts ...envOpt) *testEnv {
	t.Helper()
	te := newTestEnv(t, opts...)
	te.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	return te
}

// moveSandbox exports the sandbox name of src and imports it into dst
// with the plan of dst. It returns the operation of the import.
func moveSandbox(t *testing.T, src, dst *testEnv, name string, o ImportOptions) (*ImportPlan, []byte, *Operation) {
	t.Helper()
	ctx := context.Background()
	man, err := src.m.ExportManifest(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := dst.m.CheckImport(ctx, man, o)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK {
		t.Fatalf("the plan has problems: %+v", plan.Problems)
	}
	var buf bytes.Buffer
	if err := src.m.Export(ctx, name, ExportOptions{Disk: plan.DiskFormat, NoTemplate: !plan.NeedsTemplate}, &buf); err != nil {
		t.Fatal(err)
	}
	op := dst.mustOp(dst.m.Import(ctx, bytes.NewReader(buf.Bytes()), o))
	return plan, buf.Bytes(), op
}

// bundleParts counts the parts of a bundle by kind.
func bundleParts(t *testing.T, data []byte) map[move.PartKind]int {
	t.Helper()
	r := move.NewReader(bytes.NewReader(data), move.Limits{})
	out := map[move.PartKind]int{}
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out[p.Kind]++
	}
}

func hasWarning(p *ImportPlan, part string) bool {
	return slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(w, part) })
}

func TestMoveLayer(t *testing.T) {
	src, xd := newMoveSource(t)
	dst := newMoveTarget(t)
	ctx := context.Background()
	sb := src.create(CreateRequest{Agent: "claude", Name: "mover",
		Labels: map[string]string{"team": "blue", "io.sandpit.env.key": "web"}, Env: map[string]string{"A": "1"}})
	xd.setLayer(reg("home/agent/notes.txt", "my notes"), reg(".sandpit/planted", "x"), reg("etc/hostname", "host"))
	if _, err := src.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"example.com:443"},
		Sandbox: "mover", Source: policy.SourceEnv}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.pol.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{"bad.example.com:443"},
		Sandbox: "mover"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.m.PublishPort(ctx, "mover", portfwd.Mapping{HostPort: 18080, GuestPort: 8080}); err != nil {
		t.Fatal(err)
	}
	if err := src.sec.Set("mover", "token", []byte("s3cret-value")); err != nil {
		t.Fatal(err)
	}

	man, err := src.m.ExportManifest(ctx, "mover")
	if err != nil {
		t.Fatal(err)
	}
	if man.Source.DaemonID != testDaemonID || !slices.Equal(man.Disk.Formats, []string{move.DiskFormatLayer}) {
		t.Fatalf("manifest source %+v, disk %+v", man.Source, man.Disk)
	}
	if !slices.Equal(man.SandboxSecrets, []string{"token"}) || len(man.Rules) != 2 || len(man.Sandbox.Ports) != 1 {
		t.Fatalf("manifest secrets %v, rules %+v, ports %+v", man.SandboxSecrets, man.Rules, man.Sandbox.Ports)
	}
	if data, _ := json.Marshal(man); bytes.Contains(data, []byte("s3cret-value")) {
		t.Fatal("the manifest has a secret value")
	}

	plan, bundle, op := moveSandbox(t, src, dst, "mover", ImportOptions{})
	if !plan.NeedsTemplate || plan.DiskFormat != move.DiskFormatLayer || plan.Mode != ModeMountless || plan.Backend != "gvisor" {
		t.Fatalf("plan %+v", plan)
	}
	for _, w := range []string{"token", "MCP servers", "environment file"} {
		if !hasWarning(plan, w) {
			t.Errorf("the plan has no warning about %q: %q", w, plan.Warnings)
		}
	}
	if bytes.Contains(bundle, []byte("s3cret-value")) {
		t.Fatal("the bundle has a secret value")
	}
	if parts := bundleParts(t, bundle); parts[move.PartTemplate] == 0 || parts[move.PartRootfs] == 0 {
		t.Fatalf("bundle parts %v", parts)
	}
	if op.Kind != OpSandboxImport || op.Sandbox == nil {
		t.Fatalf("operation %+v", op)
	}

	got := dst.get("mover")
	if got.ID == sb.ID || got.State != StateStopped || got.Mode != ModeMountless {
		t.Fatalf("imported sandbox %s state %s mode %s (source ID %s)", got.ID, got.State, got.Mode, sb.ID)
	}
	if len(got.Labels) != 1 || got.Labels["team"] != "blue" || got.Env["A"] != "1" {
		t.Fatalf("labels %v, env %v", got.Labels, got.Env)
	}
	if !strings.HasPrefix(got.Template.Ref, movedRefPrefix) {
		t.Fatalf("template ref %s", got.Template.Ref)
	}
	tpl, err := dst.tpl.Get(got.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Config.Labels[LabelMovedSandbox] != got.ID || tpl.Config.Labels[LabelMovedFrom] != testDaemonID+"/mover" {
		t.Fatalf("template labels %v", tpl.Config.Labels)
	}
	layer := layerOf(t, dst, tpl)
	if layer["home/agent/notes.txt"] != "my notes" {
		t.Fatalf("layer %v", layer)
	}
	for _, p := range []string{".sandpit/planted", "etc/hostname"} {
		if _, ok := layer[p]; ok {
			t.Errorf("the layer has %s", p)
		}
	}
	for _, tt := range dst.tpl.List() {
		for _, r := range tt.Refs {
			if strings.Contains(r, "-base:") {
				t.Errorf("the base template %s stays", r)
			}
		}
	}
	var rules []policy.Rule
	for _, r := range dst.pol.Rules("mover", false) {
		if r.Sandbox == "mover" && r.Source != policy.SourceTemplate {
			rules = append(rules, r)
		}
	}
	if len(rules) != 2 || slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Source == policy.SourceEnv }) ||
		!slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Action == policy.Deny }) {
		t.Fatalf("rules on the target %+v", rules)
	}
	if len(got.Ports) != 1 || got.Ports[0].HostPort != 18080 || got.Ports[0].GuestPort != 8080 {
		t.Fatalf("ports %+v", got.Ports)
	}
	if ents := importDirEntries(t, dst); len(ents) != 0 {
		t.Fatalf("the import folder has %v", ents)
	}
	if _, err := dst.sec.Get("mover", "token"); err == nil {
		t.Fatal("the secret moved")
	}
	src.get("mover")

	// The template of the moved sandbox goes with it.
	dst.mustOp(dst.m.Remove(ctx, "mover", false))
	if _, err := dst.tpl.Get(tpl.Digest); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("the moved template stays: %v", err)
	}
}

func TestMoveTemplateKnown(t *testing.T) {
	src, xd := newMoveSource(t)
	dst := newMoveTarget(t)
	src.create(CreateRequest{Agent: "claude", Name: "known"})
	xd.setLayer(reg("home/agent/a.txt", "a"))
	// The target has the template already.
	other := dst.create(CreateRequest{Agent: "claude", Name: "local"})
	plan, bundle, _ := moveSandbox(t, src, dst, "known", ImportOptions{Name: "known2", Start: true})
	if plan.NeedsTemplate || plan.Name != "known2" {
		t.Fatalf("plan %+v", plan)
	}
	if parts := bundleParts(t, bundle); parts[move.PartTemplate] != 0 {
		t.Fatalf("the bundle has the template: %v", parts)
	}
	got := dst.get("known2")
	if got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
	tpl, err := dst.tpl.Get(got.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Digest == other.Template.Digest || layerOf(t, dst, tpl)["home/agent/a.txt"] != "a" {
		t.Fatal("the import did not commit the layer")
	}
	// The base template stays: the other sandbox uses it.
	dst.mustOp(dst.m.Remove(context.Background(), "known2", true))
	if _, err := dst.tpl.Get(other.Template.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.tpl.Get(tpl.Digest); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("the moved template stays: %v", err)
	}
}

func TestMoveDiskImage(t *testing.T) {
	var sd, dd *diskDriver
	src := newMoveTarget(t, withDiskMover(&sd))
	writeDaemonID(t, src)
	dst := newMoveTarget(t, withDiskMover(&dd))
	sb := src.create(CreateRequest{Agent: "shell", Name: "disky"})
	p, _ := sd.DiskFile(sb.ID)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	for off, s := range map[int64]string{0: "boot", 512 << 10: "data"} {
		if _, err := f.WriteAt([]byte(s), off); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	want, _ := os.ReadFile(p)

	plan, bundle, _ := moveSandbox(t, src, dst, "disky", ImportOptions{})
	if plan.DiskFormat != move.DiskFormatImage || !plan.NeedsTemplate {
		t.Fatalf("plan %+v", plan)
	}
	// On Linux, the holes of the image are not in the bundle, so it has one
	// part for each range of data. Another system can give larger ranges.
	if parts := bundleParts(t, bundle); parts[move.PartDisk] < 1 || goruntime.GOOS == "linux" && parts[move.PartDisk] != 2 || parts[move.PartRootfs] != 0 {
		t.Fatalf("bundle parts %v", parts)
	}
	got := dst.get("disky")
	gp, _ := dd.DiskFile(got.ID)
	data, err := os.ReadFile(gp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatal("the disk image changed")
	}
	if !strings.HasPrefix(got.Template.Ref, movedRefPrefix) {
		t.Fatalf("template ref %s", got.Template.Ref)
	}
	if ents := importDirEntries(t, dst); len(ents) != 0 {
		t.Fatalf("the import folder has %v", ents)
	}
	dst.mustOp(dst.m.Remove(context.Background(), "disky", false))
	if _, err := dst.tpl.Get(got.Template.Digest); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("the moved template stays: %v", err)
	}
}

func TestMoveDiskImageTemplateKnown(t *testing.T) {
	var sd, dd *diskDriver
	src := newMoveTarget(t, withDiskMover(&sd))
	writeDaemonID(t, src)
	dst := newMoveTarget(t, withDiskMover(&dd))
	sb := src.create(CreateRequest{Agent: "shell", Name: "disky"})
	p, _ := sd.DiskFile(sb.ID)
	if err := os.WriteFile(p, bytes.Repeat([]byte{7}, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	local := dst.create(CreateRequest{Agent: "shell", Name: "local"})
	plan, _, _ := moveSandbox(t, src, dst, "disky", ImportOptions{})
	if plan.NeedsTemplate || plan.DiskFormat != move.DiskFormatImage {
		t.Fatalf("plan %+v", plan)
	}
	got := dst.get("disky")
	if got.Template.Digest != local.Template.Digest || strings.HasPrefix(got.Template.Ref, movedRefPrefix) {
		t.Fatalf("template %+v, local %+v", got.Template, local.Template)
	}
	// The template is not a moved template: it stays.
	dst.mustOp(dst.m.Remove(context.Background(), "disky", false))
	dst.mustOp(dst.m.Remove(context.Background(), "local", false))
	if _, err := dst.tpl.Get(local.Template.Digest); err != nil {
		t.Fatal(err)
	}
}

// moveReviewDriver is a diskDriver that reads the upper layer of a stopped
// sandbox.
type moveReviewDriver struct {
	*diskDriver
	rd *reviewDriver
}

func (d *moveReviewDriver) ReviewList(ctx context.Context, id string, w io.Writer) error {
	return d.rd.ReviewList(ctx, id, w)
}

func (d *moveReviewDriver) ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error {
	return d.rd.ReviewGet(ctx, id, paths, w)
}

// TestMoveDiskImageReview checks that the changes that the user discarded
// on the source do not come back on the target: the disk image still has
// them, so the bundle tells the target what the first start must remove.
func TestMoveDiskImageReview(t *testing.T) {
	var sd *diskDriver
	src := newMoveTarget(t, func(te *testEnv, o *Options) {
		sd = &diskDriver{fakeDriver: te.drv, paths: te.paths}
		o.Drivers = map[string]backend.Driver{"gvisor": &moveReviewDriver{diskDriver: sd, rd: &reviewDriver{fakeDriver: te.drv}}}
	})
	writeDaemonID(t, src)
	var dd *diskDriver
	dst := newMoveTarget(t, withDiskMover(&dd))
	sb, ws, u := reviewBox(src, "moverev")
	p, _ := sd.DiskFile(sb.ID)
	if err := os.WriteFile(p, bytes.Repeat([]byte{7}, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	u.file("a.txt", "guest\n")
	u.file("b.txt", "guest b\n")
	u.file("new.txt", "new\n")
	if _, err := src.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.m.Apply(bg, sb.Name, review.ApplyRequest{Discard: true}); err != nil {
		t.Fatal(err)
	}
	src.mustOp(src.m.Stop(bg, sb.Name, time.Second))

	man, err := src.m.ExportManifest(bg, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	if man.ReviewPrune != nil || man.ReviewChanges != 0 {
		t.Fatalf("the manifest of the check: %+v, %d changes", man.ReviewPrune, man.ReviewChanges)
	}
	plan, bundle, _ := moveSandbox(t, src, dst, sb.Name, ImportOptions{})
	if plan.DiskFormat != move.DiskFormatImage {
		t.Fatalf("plan %+v", plan)
	}
	mr := move.NewReader(bytes.NewReader(bundle), move.Limits{})
	if _, err := mr.Next(); err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, it := range mr.Manifest().ReviewPrune {
		sent = append(sent, it.Path)
	}
	want := []string{"a.txt", "b.txt", "new.txt"}
	if !slices.Equal(sent, want) {
		t.Fatalf("the prune list of the bundle: %v", sent)
	}

	got := dst.get(sb.Name)
	if got.Mode != ModeReview || got.Workspace != ws || got.Review == nil {
		t.Fatalf("the moved sandbox: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dst.paths.SandboxDataDir(got.ID), reviewStateFile)); err != nil {
		t.Fatalf("the review state file: %v", err)
	}
	g := dst.drv.guest(got.ID)
	g.setForward(reviewFeatures, nil)
	g.upper.file("a.txt", "guest\n")
	g.upper.file("b.txt", "guest b\n")
	g.upper.file("new.txt", "new\n")
	dst.mustOp(dst.m.Start(bg, sb.Name))
	if g.upper.has("a.txt") || g.upper.has("b.txt") || g.upper.has("new.txt") {
		t.Fatalf("the first start kept entries: %+v", g.upper.list())
	}
	d, err := dst.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Changes) != 0 {
		t.Fatalf("changes on the target: %v", changePaths(d))
	}
}

// TestMovedPruneLimit checks that a prune list that is too large for the
// manifest stops the move.
func TestMovedPruneLimit(t *testing.T) {
	te := newMoveTarget(t, withReviewReader)
	sb, _, _ := reviewBox(te, "many")
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	te.mi.mu.Unlock()
	// The sandbox runs: no scan puts back the review state from before.
	if err := lockReview(bg, e); err != nil {
		t.Fatal(err)
	}
	defer unlockReview(e)
	list := make([]guestproto.ReviewPrune, 0, 4000)
	for i := range cap(list) {
		list = append(list, guestproto.ReviewPrune{Path: fmt.Sprintf("%0200d", i), Type: guestproto.ReviewWhiteout})
	}
	if err := te.mi.keepMovedPrune(e, list); err != nil {
		t.Fatal(err)
	}
	if _, err := te.mi.movedPrune(e, sb); err == nil || err.Code != CodeConflict || !strings.Contains(err.Message, "4000 changes") {
		t.Fatalf("error %v", err)
	}
	if err := te.mi.keepMovedPrune(e, list[:10]); err != nil {
		t.Fatal(err)
	}
	if got, err := te.mi.movedPrune(e, sb); err != nil || len(got) != 10 {
		t.Fatalf("%d items, error %v", len(got), err)
	}
}

// baseManifest returns a valid manifest of a mountless sandbox with the
// template digest digest.
func baseManifest(digest string) *move.Manifest {
	return &move.Manifest{
		Format: move.Format,
		Source: move.Source{DaemonID: testDaemonID, Version: "test", OS: "linux", Arch: goruntime.GOARCH, Backend: "gvisor"},
		Sandbox: move.Sandbox{
			Name:      "moved",
			Agent:     "claude",
			Mode:      "mountless",
			Template:  move.TemplateRef{Ref: "example.com/claude:1", Digest: digest},
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
		},
		Disk: move.Disk{Formats: []string{move.DiskFormatLayer}, LayerBytes: 10},
	}
}

// testBundle writes a bundle with man, the template of man from store
// when store is not nil, and the layer entries of add.
func testBundle(t *testing.T, man *move.Manifest, store *templates.Store, add func(w *move.Writer) error) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := move.NewWriter(&buf)
	if err := w.Manifest(man); err != nil {
		t.Fatal(err)
	}
	if store != nil {
		err := store.ExportBlobs(context.Background(), man.Sandbox.Template.Digest, func(b templates.Blob) error {
			rc, err := b.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			return w.TemplateFile(b.Name, b.Size, rc)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if man.Disk.Has(move.DiskFormatLayer) {
		if err := w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if add != nil {
		if err := add(w); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// templateBytes returns the size of the blobs of the template digest.
func storeTemplateBytes(t *testing.T, store *templates.Store, digest string) int64 {
	t.Helper()
	var n int64
	err := store.ExportBlobs(context.Background(), digest, func(b templates.Blob) error {
		if strings.HasPrefix(b.Name, "blobs/") {
			n += b.Size
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCheckImportProblems(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		edit  func(t *testing.T, man *move.Manifest)
		opts  ImportOptions
		setup func(t *testing.T, dst *testEnv)
		code  string
		// errCode is the code of the error of Import, or "" when the
		// bundle cannot be written.
		errCode string
	}{
		{name: "name taken", code: ProblemNameTaken, errCode: CodeConflict,
			setup: func(t *testing.T, dst *testEnv) { dst.create(CreateRequest{Agent: "shell", Name: "moved"}) }},
		{name: "workspace missing", code: ProblemWorkspaceMissing, errCode: CodeInvalid,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Sandbox.Mode = "direct"
				man.Sandbox.Workspace = filepath.Join(t.TempDir(), "gone")
			}},
		{name: "workspace not a path", code: ProblemWorkspaceMissing, errCode: CodeInvalid,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Sandbox.Mode = "review"
				man.Sandbox.Workspace = `C:\work`
			}},
		{name: "workspace in use", code: ProblemWorkspaceInUse, errCode: CodeConflict,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Sandbox.Mode = "direct"
			},
			setup: func(t *testing.T, dst *testEnv) {
				ws := workspaceDir(t, "proj")
				dst.create(CreateRequest{Agent: "claude", Name: "other", Workspace: ws, Mode: ModeDirect})
			}},
		{name: "mount missing", code: ProblemMountMissing, errCode: CodeInvalid,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Sandbox.Mounts = []move.Mount{{Source: filepath.Join(t.TempDir(), "gone"), Destination: "/data"}}
			}},
		{name: "sensitive workspace", code: ProblemSensitiveFolder, errCode: CodeForbidden,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Sandbox.Mode = "direct"
				man.Sandbox.Workspace = testHome(t)
			}},
		{name: "sensitive mount", code: ProblemSensitiveFolder, errCode: CodeForbidden,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Sandbox.Mounts = []move.Mount{{Source: filepath.Join(testHome(t), ".ssh"), Destination: "/data"}}
			}},
		{name: "agent unknown", code: ProblemAgentUnknown, errCode: CodeInvalid,
			edit: func(t *testing.T, man *move.Manifest) { man.Sandbox.Agent = "nosuch" }},
		{name: "backend unavailable", code: ProblemBackendUnavailable, errCode: CodeUnavailable,
			opts: ImportOptions{Backend: "libkrun"}},
		{name: "review changes", code: ProblemReviewChanges, errCode: CodeConflict,
			edit: func(t *testing.T, man *move.Manifest) { man.ReviewChanges = 3 }},
		{name: "format", code: ProblemFormatUnknown,
			edit: func(t *testing.T, man *move.Manifest) { man.Format = "sandpit-move/9" }},
		{name: "extension", code: ProblemFormatUnknown,
			edit: func(t *testing.T, man *move.Manifest) { man.Extensions = &move.Extensions{Unknown: []string{"future"}} }},
		{name: "disk form", code: ProblemFormatUnknown, errCode: CodeInvalid,
			edit: func(t *testing.T, man *move.Manifest) {
				man.Disk = move.Disk{Formats: []string{move.DiskFormatImage}, ImageBytes: 1 << 20}
			}},
		{name: "no space", code: ProblemNoSpace, errCode: CodeUnavailable,
			setup: func(t *testing.T, dst *testEnv) {
				dst.mi.diskFree = func(string) (int64, error) { return 1 << 20, nil }
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dst := newMoveTarget(t)
			man := baseManifest("")
			if c.setup != nil {
				c.setup(t, dst)
			}
			if c.name == "workspace in use" {
				man.Sandbox.Workspace = dst.get("other").Workspace
			}
			if c.edit != nil {
				c.edit(t, man)
			}
			plan, err := dst.m.CheckImport(ctx, man, c.opts)
			if err != nil {
				t.Fatal(err)
			}
			if plan.OK || !slices.ContainsFunc(plan.Problems, func(p ImportProblem) bool { return p.Code == c.code }) {
				t.Fatalf("plan %+v, want the problem %s", plan, c.code)
			}
			for _, p := range plan.Problems {
				if p.Message == "" || !printable(p.Message) || !printable(p.Hint) {
					t.Errorf("problem %+v", p)
				}
			}
			if c.errCode == "" {
				return
			}
			_, err = dst.m.Import(ctx, bytes.NewReader(testBundle(t, man, nil, nil)), c.opts)
			wantCode(t, err, c.errCode)
			if ents := importDirEntries(t, dst); len(ents) != 0 {
				t.Fatalf("the import folder has %v", ents)
			}
		})
	}
}

// printable tells if s has no control characters.
func printable(s string) bool {
	return !strings.ContainsFunc(s, unicode.IsControl)
}

func TestCheckImportOptions(t *testing.T) {
	setHostMemory(t, 64<<30)
	ctx := context.Background()
	dst := newMoveTarget(t)

	man := baseManifest("")
	plan, err := dst.m.CheckImport(ctx, man, ImportOptions{})
	if err != nil || !plan.OK || plan.Name != "moved" || !plan.NeedsTemplate || plan.DiskFormat != move.DiskFormatLayer {
		t.Fatalf("plan %+v, %v", plan, err)
	}

	// --drop-mounts leaves out a mount that is missing.
	man = baseManifest("")
	man.Sandbox.Mounts = []move.Mount{{Source: "/nonexistent/sandpit-move", Destination: "/data"}}
	plan, err = dst.m.CheckImport(ctx, man, ImportOptions{DropMounts: true, Name: "other-name"})
	if err != nil || !plan.OK || plan.Name != "other-name" || !hasWarning(plan, "extra mounts") {
		t.Fatalf("plan %+v, %v", plan, err)
	}

	// A mount that exists moves.
	man = baseManifest("")
	man.Sandbox.Mounts = []move.Mount{{Source: t.TempDir(), Destination: "/data", ReadOnly: true}}
	if plan, err = dst.m.CheckImport(ctx, man, ImportOptions{}); err != nil || !plan.OK {
		t.Fatalf("plan %+v, %v", plan, err)
	}

	// The clone mode becomes the mode mountless.
	man = baseManifest("")
	man.Sandbox.Mode = "clone"
	man.Sandbox.Workspace = "/home/u/repo"
	man.Sandbox.Workdir = "/home/u/repo"
	plan, err = dst.m.CheckImport(ctx, man, ImportOptions{})
	if err != nil || !plan.OK || plan.Mode != ModeMountless || !hasWarning(plan, "clone mode") {
		t.Fatalf("plan %+v, %v", plan, err)
	}

	// Too many CPUs, too much memory, the Docker data, another architecture and the
	// secrets give warnings.
	man = baseManifest("")
	man.Sandbox.Resources.CPUs = goruntime.NumCPU() + 4
	man.Sandbox.Resources.MemoryBytes = 1 << 60
	man.DockerData = true
	man.Source.Arch = "other-arch"
	man.Services = []string{"openai"}
	man.CustomSecrets = []string{"MY_KEY"}
	man.Rules = []move.Rule{{ID: "r-1", Decision: "allow", Kind: "network", Hosts: []string{"a.example.com:443"}, Source: "template"}}
	plan, err = dst.m.CheckImport(ctx, man, ImportOptions{})
	if err != nil || !plan.OK {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	for _, w := range []string{"CPUs", "of memory. It gets", "Docker data", "other-arch", "openai", "MY_KEY", "1 rules"} {
		if !hasWarning(plan, w) {
			t.Errorf("no warning about %q: %q", w, plan.Warnings)
		}
	}

	mountDir := t.TempDir()
	errCases := []struct {
		name string
		edit func(man *move.Manifest)
		opts ImportOptions
		code string
	}{
		{"kits", func(man *move.Manifest) {
			man.Extensions = &move.Extensions{Kit: &move.KitExtension{Refs: []move.KitRef{{Ref: "example.com/kit:1"}}, Lock: "{}"}}
		}, ImportOptions{}, CodeInvalid},
		{"bad name", func(man *move.Manifest) { man.Sandbox.Name = "-bad-" }, ImportOptions{}, CodeInvalid},
		{"bad option name", nil, ImportOptions{Name: "a"}, CodeInvalid},
		{"workspace for mountless", nil, ImportOptions{Workspace: t.TempDir()}, CodeInvalid},
		{"bad digest", func(man *move.Manifest) { man.Sandbox.Template.Digest = "0123456789ab" }, ImportOptions{}, CodeInvalid},
		{"bad label", func(man *move.Manifest) { man.Sandbox.Labels = map[string]string{"Bad Key": "x"} }, ImportOptions{}, CodeInvalid},
		{"helper label", func(man *move.Manifest) { man.Sandbox.Labels = map[string]string{"sandpit.mcp.server": "x"} }, ImportOptions{}, CodeInvalid},
		{"bad env", func(man *move.Manifest) { man.Sandbox.Env = map[string]string{"1X": "x"} }, ImportOptions{}, CodeInvalid},
		{"relative mount destination", func(man *move.Manifest) {
			man.Sandbox.Mounts = []move.Mount{{Source: mountDir, Destination: "data"}}
		}, ImportOptions{}, CodeInvalid},
		{"invalid manifest", func(man *move.Manifest) { man.Sandbox.Agent = "" }, ImportOptions{}, CodeInvalid},
	}
	for _, c := range errCases {
		man := baseManifest("")
		if c.edit != nil {
			c.edit(man)
		}
		_, err := dst.m.CheckImport(ctx, man, c.opts)
		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		xerr := wantCode(t, err, c.code)
		if c.name == "kits" && !strings.Contains(xerr.Message, "kit lock") {
			t.Errorf("kits: %s", xerr.Message)
		}
	}
	if _, err := dst.m.CheckImport(ctx, nil, ImportOptions{}); err == nil {
		t.Fatal("no error for no manifest")
	}
}

func TestMoveCloneBecomesMountless(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	sb := src.create(CreateRequest{Agent: "claude", Name: "cloned"})
	man := baseManifest(sb.Template.Digest)
	man.Sandbox.Name = "cloned"
	man.Sandbox.Mode = "clone"
	man.Sandbox.Workspace = "/home/u/repo"
	man.Sandbox.Workdir = "/home/u/repo"
	man.TemplateBytes = storeTemplateBytes(t, src.tpl, sb.Template.Digest)
	bundle := testBundle(t, man, src.tpl, func(w *move.Writer) error {
		body := "# repo\n"
		return w.RootfsEntry(&tar.Header{Typeflag: tar.TypeReg, Name: "home/u/repo/README.md", Mode: 0o644, Size: int64(len(body))},
			strings.NewReader(body))
	})
	dst.mustOp(dst.m.Import(context.Background(), bytes.NewReader(bundle), ImportOptions{}))
	got := dst.get("cloned")
	if got.Mode != ModeMountless || got.Workdir != "/home/u/repo" || got.Clone != nil {
		t.Fatalf("mode %s workdir %s clone %+v", got.Mode, got.Workdir, got.Clone)
	}
	tpl, err := dst.tpl.Get(got.Template.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if layerOf(t, dst, tpl)["home/u/repo/README.md"] != "# repo\n" {
		t.Fatal("the clone did not move")
	}
	if tpl.Config.Labels[LabelMovedFrom] != testDaemonID+"/cloned" {
		t.Fatalf("labels %v", tpl.Config.Labels)
	}

	// A working directory with a control character is not used.
	man.Sandbox.Name = "cloned2"
	man.Sandbox.Workdir = "/home/u/re\npo"
	plan, err := dst.m.CheckImport(context.Background(), man, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if hasWarning(plan, "re\npo") || !hasWarning(plan, "the clone stays on its disk, with its history") {
		t.Fatalf("warnings %q", plan.Warnings)
	}
}

// TestMovedStartDir checks the start folder of a moved sandbox: a folder in
// the workspace of the source becomes the same folder in the workspace of
// this host.
// A move keeps credentials: false and mcp: false. A version of Sandpit that
// does not know the extension refuses the import (TestCheckImportProblems).
func TestMoveNoAccess(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	src.create(CreateRequest{Agent: "claude", Name: "closed", NoCredentials: true, NoMCP: true})
	src.create(CreateRequest{Agent: "claude", Name: "open"})
	for _, name := range []string{"closed", "open"} {
		_, bundle, _ := moveSandbox(t, src, dst, name, ImportOptions{})
		want := name == "closed"
		got := dst.get(name)
		none := got.Creds == nil || len(got.Creds.Bindings) == 0
		if got.NoCredentials != want || got.NoMCP != want || none != want {
			t.Errorf("%s: NoCredentials %v, NoMCP %v, no bindings %v", name, got.NoCredentials, got.NoMCP, none)
		}
		if bytes.Contains(bundle, []byte(`"extensions"`)) != want {
			t.Errorf("%s: the bundle has extensions: %v", name, !want)
		}
	}
}

func TestMovedStartDir(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	sb := src.create(CreateRequest{Agent: "claude", Name: "mono", Mode: ModeMountless, Workdir: "sub"})
	if man, err := src.m.ExportManifest(context.Background(), "mono"); err != nil || man.Sandbox.StartDir != sb.StartDir || sb.StartDir == "" {
		t.Fatalf("the manifest has %+v, %v", man, err)
	}
	moveSandbox(t, src, dst, "mono", ImportOptions{})
	if got := dst.get("mono"); got.WorkFolder() != sb.WorkFolder() {
		t.Fatalf("mountless: the start folder %q, want %q", got.WorkFolder(), sb.WorkFolder())
	}

	ws := workspaceDir(t, "here")
	if err := os.MkdirAll(filepath.Join(ws, "packages", "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	man := baseManifest(sb.Template.Digest)
	man.Sandbox.Mode, man.Sandbox.Workspace, man.Sandbox.Workdir = "direct", "/home/u/there", "/home/u/there"
	for _, tt := range []struct {
		dir, want string
		warn      bool
	}{
		{"/home/u/there/packages/api", "packages/api", false},
		{"/home/u/there", ".", false},
		{"/srv/tools", "/srv/tools", false},
		{"/home/u/there/gone", "", true},
		{"/home/u/there/../x", "", true},
		{"/home/u/a\nb", "", true},
	} {
		man.Sandbox.StartDir = tt.dir
		plan, spec, err := dst.mi.checkImport(context.Background(), man, ImportOptions{Workspace: ws})
		if err != nil {
			t.Fatal(err)
		}
		if spec == nil {
			t.Fatalf("%q: the plan has problems: %+v", tt.dir, plan.Problems)
		}
		if spec.req.Workdir != tt.want || hasWarning(plan, "This host does not have that folder") != tt.warn {
			t.Errorf("%q: the start folder %q, warnings %q", tt.dir, spec.req.Workdir, plan.Warnings)
		}
	}
}

func TestImportFailureRollback(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	sb := src.create(CreateRequest{Agent: "claude", Name: "broken"})
	man := baseManifest(sb.Template.Digest)
	man.Sandbox.Name = "broken"
	man.TemplateBytes = storeTemplateBytes(t, src.tpl, sb.Template.Digest)
	man.Rules = []move.Rule{{ID: "r-1", Decision: "deny", Kind: "network", Hosts: []string{"x.example.com:443"}, Sandbox: "broken", Source: "user"}}
	// An owner ID that no guest has: the bundle is valid, but the filter
	// of the import refuses the layer.
	bundle := testBundle(t, man, src.tpl, func(w *move.Writer) error {
		return w.RootfsEntry(&tar.Header{Typeflag: tar.TypeReg, Name: "home/agent/file", Mode: 0o644, Uid: 1 << 40, Size: 1},
			strings.NewReader("x"))
	})

	op, err := dst.m.Import(context.Background(), bytes.NewReader(bundle), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	o := dst.wait(op)
	if o.State != OpFailed || o.Err == nil || o.Err.Code != CodeInvalid {
		t.Fatalf("operation %+v", o)
	}
	if _, err := dst.m.Get(context.Background(), "broken"); err == nil {
		t.Fatal("the sandbox of a failed import stays")
	}
	for _, tt := range dst.tpl.List() {
		for _, r := range tt.Refs {
			if strings.HasPrefix(r, movedRefPrefix) {
				t.Errorf("the template %s of a failed import stays", r)
			}
		}
	}
	if ents := importDirEntries(t, dst); len(ents) != 0 {
		t.Fatalf("the import folder has %v", ents)
	}
	if rules := dst.pol.Rules("broken", false); slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Sandbox == "broken" }) {
		t.Fatalf("rules stay: %+v", rules)
	}
}

func TestImportRuleFailureRollback(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	sb := src.create(CreateRequest{Agent: "claude", Name: "ruled"})
	man := baseManifest(sb.Template.Digest)
	man.Sandbox.Name = "ruled"
	man.TemplateBytes = storeTemplateBytes(t, src.tpl, sb.Template.Digest)
	// The engine refuses the deny rule after the allow rule for the same
	// hosts, so the import stops after it added a rule.
	man.Rules = []move.Rule{
		{ID: "r-1", Decision: "allow", Kind: "network", Hosts: []string{"x.example.com:443"}, Sandbox: "ruled", Source: "user"},
		{ID: "r-2", Decision: "deny", Kind: "network", Hosts: []string{"x.example.com:443"}, Sandbox: "ruled", Source: "env"},
	}
	op, err := dst.m.Import(context.Background(), bytes.NewReader(testBundle(t, man, src.tpl, nil)), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	o := dst.wait(op)
	if o.State != OpFailed || o.Err == nil || o.Err.Code != CodeConflict || !strings.Contains(o.Err.Message, "deny rule") {
		t.Fatalf("operation %+v", o)
	}
	if _, err := dst.m.Get(context.Background(), "ruled"); err == nil {
		t.Fatal("the sandbox of a failed import stays")
	}
	if rules := dst.pol.Rules("ruled", false); slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Sandbox == "ruled" }) {
		t.Fatalf("rules stay: %+v", rules)
	}
	for _, tt := range dst.tpl.List() {
		for _, r := range tt.Refs {
			if strings.HasPrefix(r, movedRefPrefix) {
				t.Errorf("the template %s of a failed import stays", r)
			}
		}
	}
	if ents := importDirEntries(t, dst); len(ents) != 0 {
		t.Fatalf("the import folder has %v", ents)
	}
}

// TestMoveRules checks the rules of groups of hosts, and the rules that
// this version cannot use.
func TestMoveRules(t *testing.T) {
	src, _ := newMoveSource(t)
	dst := newMoveTarget(t)
	src.create(CreateRequest{Agent: "claude", Name: "grouped"})
	if _, err := src.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindGroup, Groups: []string{"playwright", "rust"}, Sandbox: "grouped"}); err != nil {
		t.Fatal(err)
	}
	man, err := src.m.ExportManifest(context.Background(), "grouped")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Rules) != 1 || man.Rules[0].Kind != "group" || len(man.Rules[0].Hosts) != 0 || !slices.Equal(man.Rules[0].Groups, []string{"playwright", "rust"}) {
		t.Fatalf("rules %+v", man.Rules)
	}
	moveSandbox(t, src, dst, "grouped", ImportOptions{})
	if rules := dst.pol.Rules("grouped", false); !slices.ContainsFunc(rules, func(r policy.Rule) bool {
		return r.Sandbox == "grouped" && slices.Equal(r.Groups, []string{"playwright", "rust"})
	}) {
		t.Errorf("rules on the target %+v", rules)
	}

	rule := func(kind string, hosts, groups []string) move.Rule {
		return move.Rule{Decision: "allow", Kind: kind, Hosts: hosts, Groups: groups, Source: "user"}
	}
	rules, warnings := moveRules([]move.Rule{
		rule("group", nil, []string{"rust", "later-group"}),
		rule("group", nil, []string{"other\x1b[31m"}),
		rule("network", []string{"localhost:3000"}, nil),
		rule("network", []string{"localhost", "a.example"}, nil),
		{Decision: "deny", Kind: "network", Hosts: []string{"localhost"}, Source: "user"},
		{Decision: "allow", Kind: "network", Hosts: []string{"b.example"}, Source: "template"},
	}, "sb")
	if len(rules) != 3 || !slices.Equal(rules[0].Groups, []string{"rust"}) || !slices.Equal(rules[1].Hosts, []string{"a.example"}) || rules[2].Action != policy.Deny {
		t.Errorf("rules %+v", rules)
	}
	all := strings.Join(warnings, "\n")
	if len(warnings) != 3 || !strings.Contains(all, "later-group") || !strings.Contains(all, "1 rules of the sandbox allow localhost") || strings.Contains(all, "\x1b") {
		t.Errorf("warnings %q", warnings)
	}
}

// TestImportTemplateChanged checks that the create of an import refuses a
// template reference that moved to another digest during the import.
func TestImportTemplateChanged(t *testing.T) {
	dst := newMoveTarget(t)
	ctx := context.Background()
	local := dst.create(CreateRequest{Agent: "shell", Name: "local"})
	dst.mi.mu.Lock()
	id := dst.mi.allocIDLocked()
	dst.mi.mu.Unlock()
	mv := &moveCreate{id: id, tplRef: local.Template.Ref, digest: "sha256:" + strings.Repeat("0", 64)}
	if _, err := dst.mi.createWith(ctx, CreateRequest{Agent: "shell", Name: "moved"}, mv); err != nil {
		t.Fatal(err)
	}
	if mv.e == nil || mv.plan == nil || mv.plan.move != mv {
		t.Fatalf("createWith did not set the entry and the plan: %+v", mv)
	}
	_, _, err := dst.mi.runCreate(ctx, mv.e, mv.plan, "op-test")
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "changed during the import") {
		t.Fatalf("message %q", xerr.Message)
	}
	if _, err := dst.m.Get(ctx, "moved"); err == nil {
		t.Fatal("the sandbox stays")
	}
	if got := dst.get("local"); got.Template.Digest != local.Template.Digest {
		t.Fatalf("the template of the other sandbox changed: %+v", got.Template)
	}
}

func TestImportBadStreams(t *testing.T) {
	src, xd := newMoveSource(t)
	dst := newMoveTarget(t)
	ctx := context.Background()
	src.create(CreateRequest{Agent: "claude", Name: "streamed"})
	xd.setLayer(reg("home/agent/big.txt", strings.Repeat("x", 64<<10)))
	var buf bytes.Buffer
	if err := src.m.Export(ctx, "streamed", ExportOptions{}, &buf); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()

	// A stream that ends early.
	_, err := dst.m.Import(ctx, bytes.NewReader(data[:len(data)/2]), ImportOptions{})
	wantCode(t, err, CodeInvalid)
	// A stream that is not a bundle.
	_, err = dst.m.Import(ctx, strings.NewReader("not a bundle"), ImportOptions{})
	wantCode(t, err, CodeInvalid)
	// A stream that fails: its text does not show.
	_, err = dst.m.Import(ctx, &errReader{data: data[:4096], err: errors.New("secret detail")}, ImportOptions{})
	if xerr := wantCode(t, err, CodeUnavailable); strings.Contains(xerr.Message, "secret detail") {
		t.Fatalf("the error shows the text of the stream error: %s", xerr.Message)
	}
	// A bundle with the template, for a target that has no template, but
	// without it.
	man, err := src.m.ExportManifest(ctx, "streamed")
	if err != nil {
		t.Fatal(err)
	}
	_, err = dst.m.Import(ctx, bytes.NewReader(testBundle(t, man, nil, nil)), ImportOptions{})
	wantCode(t, err, CodeInvalid)
	// A bundle with a disk form that the plan does not use.
	var dbuf bytes.Buffer
	if err := src.m.Export(ctx, "streamed", ExportOptions{Disk: move.DiskFormatImage}, &dbuf); err == nil {
		t.Fatal("the export wrote a disk form that the backend does not have")
	}
	// A closed context stops the read.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = dst.m.Import(cctx, bytes.NewReader(data), ImportOptions{})
	wantCode(t, err, CodeUnavailable)
	// No free disk space during the stream.
	dst.mi.diskFree = func(string) (int64, error) { return 1 << 20, nil }
	_, err = dst.m.Import(ctx, bytes.NewReader(data), ImportOptions{})
	wantCode(t, err, CodeUnavailable)
	dst.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }

	if ents := importDirEntries(t, dst); len(ents) != 0 {
		t.Fatalf("the import folder has %v", ents)
	}
	if list := dst.m.List(ctx, ListFilter{}); len(list) != 0 {
		t.Fatalf("sandboxes %v", list)
	}
	// The full stream works.
	dst.mustOp(dst.m.Import(ctx, bytes.NewReader(data), ImportOptions{}))
	if got := dst.get("streamed"); got.State != StateStopped {
		t.Fatalf("state %s", got.State)
	}
}

func TestExportRefusals(t *testing.T) {
	src, _ := newMoveSource(t)
	ctx := context.Background()
	src.create(CreateRequest{Agent: "claude", Name: "runner", Start: true})
	src.create(CreateRequest{Agent: "claude", Name: "idle"})

	// A sandbox that runs: the manifest works, the export does not.
	if _, err := src.m.ExportManifest(ctx, "runner"); err != nil {
		t.Fatal(err)
	}
	err := src.m.Export(ctx, "runner", ExportOptions{}, io.Discard)
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Hint, "sandpit stop runner") {
		t.Fatalf("hint %q", xerr.Hint)
	}
	wantCode(t, src.m.Export(ctx, "nosuch", ExportOptions{}, io.Discard), CodeNotFound)
	wantCode(t, src.m.Export(ctx, "idle", ExportOptions{Disk: "zip"}, io.Discard), CodeInvalid)
	wantCode(t, src.m.Export(ctx, "idle", ExportOptions{}, nil), CodeInvalid)

	set := func(f func(sb *Sandbox)) {
		e, xerr := src.mi.lookup("idle")
		if xerr != nil {
			t.Fatal(xerr)
		}
		src.mi.mu.Lock()
		f(e.sb)
		src.mi.mu.Unlock()
	}
	// A kit sandbox with no kit state cannot move.
	set(func(sb *Sandbox) { sb.Kit = &KitSummary{Refs: []string{"example.com/kit:1"}} })
	_, err = src.m.ExportManifest(ctx, "idle")
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "kit state") || !strings.Contains(xerr.Hint, "sandpit recreate idle") {
		t.Fatalf("error %q, hint %q", xerr.Message, xerr.Hint)
	}
	wantCode(t, src.m.Export(ctx, "idle", ExportOptions{}, io.Discard), CodeConflict)
	set(func(sb *Sandbox) { sb.Kit = nil; sb.Helper = &HelperInfo{Kind: HelperKindMCP, Parent: "runner"} })
	_, err = src.m.ExportManifest(ctx, "idle")
	wantCode(t, err, CodeConflict)
	set(func(sb *Sandbox) { sb.Helper = nil })

	// No daemon ID.
	if err := os.Remove(src.paths.DaemonIDFile()); err != nil {
		t.Fatal(err)
	}
	_, err = src.m.ExportManifest(ctx, "idle")
	wantCode(t, err, CodeUnavailable)
	if err := os.WriteFile(src.paths.DaemonIDFile(), []byte("not an id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = src.m.ExportManifest(ctx, "idle")
	wantCode(t, err, CodeUnavailable)
}

func TestExportStopsWithContext(t *testing.T) {
	src, xd := newMoveSource(t)
	src.create(CreateRequest{Agent: "claude", Name: "slow"})
	xd.setLayer(reg("home/agent/a", "a"), reg("home/agent/b", "b"))
	xd.block = true
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- src.m.Export(ctx, "slow", ExportOptions{}, io.Discard) }()
	<-xd.started
	cancel()
	select {
	case err := <-done:
		wantCode(t, err, CodeUnavailable)
	case <-time.After(10 * time.Second):
		t.Fatal("the export did not stop")
	}
	// The export released the operation lock.
	src.mustOp(src.m.Start(context.Background(), "slow"))
}

func TestImportDirCleanAtStart(t *testing.T) {
	dst := newMoveTarget(t)
	dir := dst.paths.ImportDir()
	for _, d := range []string{"sandbox-old/stage", "template-old"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "junk"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst.reopen()
	if ents := importDirEntries(t, dst); len(ents) != 0 {
		t.Fatalf("the import folder has %v", ents)
	}
}

func TestMovedRef(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef"
	for _, c := range []struct{ name, suffix, want string }{
		{"My_Box.1", "", "sandpit.invalid/moved-my-box-1:01234567"},
		{"web", "-base", "sandpit.invalid/moved-web-base:01234567"},
		{"---", "", "sandpit.invalid/moved-sandbox:01234567"},
		{"a..b--c", "", "sandpit.invalid/moved-a-b-c:01234567"},
	} {
		got := movedRef(c.name, c.suffix, id)
		if got != c.want {
			t.Errorf("movedRef(%q, %q) = %q, want %q", c.name, c.suffix, got, c.want)
		}
		if _, err := templates.NormaliseRef(got); err != nil {
			t.Errorf("movedRef(%q): %v", c.name, err)
		}
	}
	ref := movedRef("web", "", id)
	for _, c := range []struct {
		t    *templates.Template
		want bool
	}{
		{&templates.Template{Refs: []string{ref}}, true},
		{&templates.Template{Refs: []string{ref}, Config: templates.ImageConfig{Labels: map[string]string{LabelMovedSandbox: id}}}, true},
		{&templates.Template{Refs: []string{ref}, Config: templates.ImageConfig{Labels: map[string]string{LabelMovedSandbox: "other"}}}, false},
		{&templates.Template{Refs: []string{ref, "docker.io/library/mine:1"}}, false},
		{&templates.Template{Refs: []string{movedRef("web", "", "fedcba9876543210fedcba9876543210")}}, false},
		{&templates.Template{Config: templates.ImageConfig{Labels: map[string]string{LabelMovedSandbox: id}}}, true},
		{&templates.Template{}, false},
		{nil, false},
	} {
		if got := movedTemplate(c.t, id); got != c.want {
			t.Errorf("movedTemplate(%+v) = %v, want %v", c.t, got, c.want)
		}
	}
}

// newFuzzManager returns a manager with a fake driver and no templates,
// for the fuzz targets.
func newFuzzManager(tb testing.TB) *Manager {
	tb.Helper()
	root := tb.TempDir()
	p := paths.Paths{
		ConfigDir:  filepath.Join(root, "c"),
		DataDir:    filepath.Join(root, "d"),
		StateDir:   filepath.Join(root, "s"),
		RuntimeDir: filepath.Join(root, "r"),
	}
	if err := p.Ensure(); err != nil {
		tb.Fatal(err)
	}
	pol, err := policy.NewEngine(policy.Options{Path: p.PolicyFile()})
	if err != nil {
		tb.Fatal(err)
	}
	drv := newFakeDriver()
	tpl, err := templates.Open(p.TemplatesDir(), drv)
	if err != nil {
		tb.Fatal(err)
	}
	s := config.Defaults()
	s.Resources = config.Resources{CPUs: 1, Memory: 512 << 20, Disk: 1 << 30}
	m, err := newManagerWith(context.Background(), Options{
		Paths:     p,
		Settings:  func() config.Settings { return s },
		Drivers:   map[string]backend.Driver{"gvisor": drv},
		Templates: tpl,
		Policy:    pol,
		Secrets:   secrets.NewMemory(),
	}, func(mi *manager) {
		mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
		mi.gw = newFakeGateway()
	})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { m.Close() })
	return m
}

// fuzzBundle returns a valid bundle with a template of one image, for
// the seed corpus.
func fuzzBundle(tb testing.TB) []byte {
	tb.Helper()
	dir := filepath.Join(tb.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		tb.Fatal(err)
	}
	img := testImage(tb, nil, "")
	if err := lp.AppendImage(img); err != nil {
		tb.Fatal(err)
	}
	h, err := img.Digest()
	if err != nil {
		tb.Fatal(err)
	}
	man := baseManifest(h.String())
	man.Sandbox.Name = "fuzzbox"
	man.Sandbox.Agent = "shell"
	var files []string
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
			if strings.HasPrefix(filepath.ToSlash(rel), "blobs/") {
				fi, _ := d.Info()
				man.TemplateBytes += fi.Size()
			}
		}
		return err
	})
	if err != nil {
		tb.Fatal(err)
	}
	var buf bytes.Buffer
	w := move.NewWriter(&buf)
	if err := w.Manifest(man); err != nil {
		tb.Fatal(err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			tb.Fatal(err)
		}
		if err := w.TemplateFile(f, int64(len(data)), bytes.NewReader(data)); err != nil {
			tb.Fatal(err)
		}
	}
	body := "x"
	if err := w.RootfsEntry(&tar.Header{Typeflag: tar.TypeReg, Name: "home/agent/x", Mode: 0o644, Size: 1}, strings.NewReader(body)); err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// FuzzCheckImport checks that a manifest from another host never makes
// CheckImport panic, and that the plan has only clean text.
func FuzzCheckImport(f *testing.F) {
	m := newFuzzManager(f)
	for _, man := range []*move.Manifest{baseManifest(""), func() *move.Manifest {
		man := baseManifest("sha256:" + strings.Repeat("ab", 32))
		man.Sandbox.Mode = "clone"
		man.Sandbox.Workdir = "/home/u/r"
		man.Sandbox.Mounts = []move.Mount{{Source: "/tmp", Destination: "/data"}}
		man.Sandbox.Ports = []move.Port{{HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80}}
		man.Rules = []move.Rule{
			{ID: "r", Decision: "deny", Kind: "http", Hosts: []string{"x.example.com"}, Source: "env"},
			{ID: "g", Decision: "allow", Kind: "group", Groups: []string{"playwright", "other"}, Source: "user"},
		}
		man.Sandbox.Labels = map[string]string{"io.sandpit.env.key": "a", "team": "b"}
		man.Services = []string{"github"}
		return man
	}()} {
		data, err := move.EncodeManifest(man)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data, "", "", false)
	}
	f.Fuzz(func(t *testing.T, data []byte, name, ws string, drop bool) {
		man, err := move.ParseManifest(data)
		if err != nil {
			return
		}
		plan, err := m.CheckImport(context.Background(), man, ImportOptions{Name: name, Workspace: ws, DropMounts: drop})
		if err != nil {
			var xerr *Error
			if !errors.As(err, &xerr) || !printable(xerr.Message) {
				t.Fatalf("error %v", err)
			}
			return
		}
		if plan.OK != (len(plan.Problems) == 0) {
			t.Fatalf("plan %+v", plan)
		}
		for _, p := range plan.Problems {
			if !printable(p.Message) || !printable(p.Hint) {
				t.Fatalf("problem %+v", p)
			}
		}
		for _, w := range plan.Warnings {
			if !printable(w) {
				t.Fatalf("warning %q", w)
			}
		}
	})
}

// FuzzImportBundle checks that a bundle stream from a client never makes
// Import panic, and that the import always removes its staging folder.
func FuzzImportBundle(f *testing.F) {
	m := newFuzzManager(f)
	f.Add(fuzzBundle(f))
	f.Add(testBundleTB(f, baseManifest("")))
	f.Add([]byte("not a bundle"))
	f.Fuzz(func(t *testing.T, data []byte) {
		ctx := context.Background()
		op, err := m.Import(ctx, bytes.NewReader(data), ImportOptions{})
		if err != nil {
			var xerr *Error
			if !errors.As(err, &xerr) || !printable(xerr.Message) || !printable(xerr.Hint) {
				t.Fatalf("error %v", err)
			}
		} else {
			deadline := time.Now().Add(20 * time.Second)
			for {
				o, err := m.Operation(op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if o.State == OpSucceeded || o.State == OpFailed {
					if o.Sandbox != nil {
						if rop, err := m.Remove(ctx, o.Sandbox.ID, true); err == nil {
							waitOp(t, m, rop)
						}
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the import did not finish")
				}
				time.Sleep(time.Millisecond)
			}
		}
		ents, _ := os.ReadDir(m.impl.paths.ImportDir())
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), moveStagePrefix) {
				t.Fatalf("the staging folder %s stays", e.Name())
			}
		}
	})
}

// testBundleTB writes a bundle with man and an empty layer.
func testBundleTB(tb testing.TB, man *move.Manifest) []byte {
	tb.Helper()
	var buf bytes.Buffer
	w := move.NewWriter(&buf)
	if err := w.Manifest(man); err != nil {
		tb.Fatal(err)
	}
	if err := w.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "./"}, nil); err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// waitOp waits for an operation of m.
func waitOp(t *testing.T, m *Manager, op *Operation) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		o, err := m.Operation(op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if o.State == OpSucceeded || o.State == OpFailed {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the operation did not finish")
}

// FuzzMovedRef checks that each moved reference is a valid reference that
// movedTemplate knows.
func FuzzMovedRef(f *testing.F) {
	f.Add("web", "-base")
	f.Add("My_Box.1", "")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, name, suffix string) {
		if suffix != "" && suffix != "-base" {
			suffix = ""
		}
		id := "0123456789abcdef0123456789abcdef"
		ref := movedRef(name, suffix, id)
		norm, err := templates.NormaliseRef(ref)
		if err != nil {
			t.Fatalf("movedRef(%q) = %q: %v", name, ref, err)
		}
		if !movedTemplate(&templates.Template{Refs: []string{norm}}, id) {
			t.Fatalf("movedTemplate does not know %q", norm)
		}
	})
}
