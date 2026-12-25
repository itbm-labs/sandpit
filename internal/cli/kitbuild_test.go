package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	tckkit "github.com/docker/sandbox-kit-spec/v3/tck/kit"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit build tests use the fake builder of templates_test.go. The fake
// template import does not make kits, so each test adds the kit that the
// build makes to the fake kit store (AddKit) first.

const testKitFolderYAML = `schemaVersion: "3"
kind: workload
displayName: Hello
version: "1.0.0"
args:
  greeting:
    default: world
    buildArg: GREETING
  colour:
    default: red
  token:
    buildSecret: TOKEN
`

// kitBuildSetup makes the fake builder, a kit folder "hello" in the
// working folder and an OCI layout as the output of the builder. It
// returns the builder and the kit folder.
func kitBuildSetup(t *testing.T, h *harness) (*builder, string) {
	t.Helper()
	b, _ := buildSetup(t, h)
	dir := h.workspace("hello")
	for p, body := range map[string]string{
		"hello.yaml":       testKitFolderYAML,
		"hello.dockerfile": "FROM ghcr.io/itbm-labs/sandpit/base:1\nARG GREETING\n",
		"payload.txt":      "payload\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	archive := kitLayoutTar(t)
	h.srv.Lock()
	h.srv.Files["*:/tmp/image.tar"] = tarOf(t, ent{name: "image.tar", body: string(archive)})
	h.srv.Unlock()
	h.srv.SetDaemonID(strings.Repeat("d", 32))
	return b, dir
}

// kitLayoutTar returns a tar of an OCI layout with one kit image.
func kitLayoutTar(t *testing.T) []byte {
	t.Helper()
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	img = mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: `{"schemaVersion":"3","kind":"workload"}`}).(v1.Image)
	dir := t.TempDir()
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img); err != nil {
		t.Fatal(err)
	}
	var ents []ent
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		ents = append(ents, ent{name: filepath.ToSlash(rel), body: string(data)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tarOf(t, ents...)
}

// defaultKitRef returns the default reference of a build of dir.
func defaultKitRef(t *testing.T, dir, file, stem string, args map[string]string) string {
	t.Helper()
	d, err := kits.FolderDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return kits.BuildRef(stem, kits.BuildKey(d, file, args))
}

// builderSandboxes returns the number of sandbox creates.
func builderSandboxes(h *harness) int {
	return len(h.srv.RequestsTo("POST", "/v1/sandboxes"))
}

func TestKitBuild(t *testing.T) {
	tmp := tempDir(t)
	h := newHarness(t)
	b, dir := kitBuildSetup(t, h)
	args := map[string]string{"greeting": "there"}
	ref := defaultKitRef(t, dir, "hello.yaml", "hello", args)
	if !strings.HasPrefix(ref, "sandpit.invalid/kit/hello:") {
		t.Fatalf("default reference %q", ref)
	}
	k := h.srv.AddKit(api.Kit{Ref: ref, Kind: api.KitKindWorkload, SizeBytes: 2048})

	h.mustRun(0, "kit", "build", "--arg", "greeting=there", "./hello")
	if want := fmt.Sprintf("Built %s (workload kit %s, ", ref, k.Digest); !strings.HasPrefix(h.out(), want) {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	for _, want := range []string{
		"Building the kit " + ref + " from " + filepath.ToSlash(dir) + "/hello.yaml...",
		"Making the builder sandbox",
		"declares the build secret token",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	if r := h.srv.BuilderReleases(); len(r) != 1 {
		t.Errorf("releases of the builder sandbox: %+v", r)
	}
	// The build command: the script, the descriptor file, the frontend,
	// no storage driver for a workload kit, and the build arguments.
	for _, c := range b.commands() {
		if c[1] != "root" {
			t.Errorf("command %q runs as %s", c[2:], c[1])
		}
	}
	want := []string{"sh", "-c", kitBuildScript, "sh", "hello.yaml", kits.Frontend, "", "--build-arg", "greeting=there"}
	if sh := b.builds(); len(sh) != 1 || !slices.Equal(sh[0], want) {
		t.Errorf("build commands %q, want %q", sh, want)
	}
	h.srv.Lock()
	puts := append([]string(nil), tarNames(t, h.srv.Puts[0].Tar)...)
	h.srv.Unlock()
	if !slices.Contains(puts, "hello.yaml="+testKitFolderYAML) || !slices.Contains(puts, "payload.txt=payload\n") {
		t.Errorf("the builder got %q", puts)
	}
	imports := h.srv.Imports()
	if len(imports) != 1 || imports[0].Format != api.ImportTemplateParamsFormatOciLayout || imports[0].Tag != ref {
		t.Fatalf("imports %+v", imports)
	}
	wantEmpty(t, h, tmp)

	// The file of the builds has the build, for this daemon.
	data, err := os.ReadFile(h.paths.KitBuildsFile())
	if err != nil {
		t.Fatal(err)
	}
	var doc kitBuildsDoc
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Builds) != 1 || doc.Builds[0].Ref != ref ||
		doc.Builds[0].Digest != k.Digest || doc.Builds[0].Daemon != strings.Repeat("d", 32) {
		t.Fatalf("kit-builds.json = %s (%v)", data, err)
	}
	if strings.Contains(string(data), "there") {
		t.Errorf("kit-builds.json has an argument value: %s", data)
	}
	hosttest.CheckMode(t, h.paths.KitBuildsFile(), 0o600)

	// The same build again uses the kit of the store.
	creates := builderSandboxes(h)
	h.mustRun(0, "kit", "build", "--arg", "greeting=there", "./hello")
	if builderSandboxes(h) != creates {
		t.Error("the second build made a builder sandbox")
	}
	if !strings.HasPrefix(h.out(), "Using the earlier build of "+ref+" (") {
		t.Errorf("stdout = %q", h.out())
	}

	// --quiet prints the reference only.
	h.mustRun(0, "--quiet", "kit", "build", "--arg", "greeting=there", "./hello")
	if h.out() != ref+"\n" {
		t.Errorf("quiet stdout = %q", h.out())
	}

	// --no-cache builds again.
	h.mustRun(0, "kit", "build", "--no-cache", "--arg", "greeting=there", "./hello")
	if builderSandboxes(h) != creates+1 {
		t.Error("--no-cache did not build")
	}

	// Another daemon does not use the entry.
	h.srv.SetDaemonID(strings.Repeat("e", 32))
	h.mustRun(0, "kit", "build", "--arg", "greeting=there", "./hello")
	if builderSandboxes(h) != creates+2 {
		t.Error("the build used the entry of another daemon")
	}

	// A kit store without the kit: the build builds again.
	h.srv.SetDaemonID(strings.Repeat("d", 32))
	if code := h.run("kit", "rm", ref); code != 0 {
		t.Fatalf("kit rm: %d %s", code, h.errs())
	}
	h.srv.AddKit(api.Kit{Ref: ref, Digest: "sha256:" + strings.Repeat("12", 32)})
	h.mustRun(0, "kit", "build", "--arg", "greeting=there", "./hello")
	if builderSandboxes(h) != creates+3 {
		t.Error("the build used an entry with another digest")
	}

	// A change in the folder gives another reference. The fake does not
	// keep the import as a kit, so the build fails at the end.
	if err := os.WriteFile(filepath.Join(dir, "payload.txt"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := defaultKitRef(t, dir, "hello.yaml", "hello", args)
	if other == ref {
		t.Fatal("the reference does not change")
	}
	if code := h.run("kit", "build", "--arg", "greeting=there", "./hello"); code == 0 || !strings.Contains(h.errs(), "the daemon did not keep "+other+" as a kit") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
}

func TestKitBuildTagAndJSON(t *testing.T) {
	h := newHarness(t)
	_, dir := kitBuildSetup(t, h)
	h.srv.AddKit(api.Kit{Ref: "docker.io/library/my-kit:1", Kind: api.KitKindWorkload})
	h.mustRun(0, "--format", "json", "kit", "build", "-t", "my-kit:1", dir+"/hello.yaml")
	var k api.Kit
	if err := json.Unmarshal([]byte(h.out()), &k); err != nil || k.Ref != "docker.io/library/my-kit:1" {
		t.Fatalf("stdout %q: %v", h.out(), err)
	}
	if imports := h.srv.Imports(); len(imports) != 1 || imports[0].Tag != "docker.io/library/my-kit:1" {
		t.Errorf("imports %+v", imports)
	}
}

func TestKitBuildLayout(t *testing.T) {
	h := newHarness(t)
	_, dir := kitBuildSetup(t, h)
	ref := defaultKitRef(t, dir, "hello.yaml", "hello", map[string]string{})
	h.srv.AddKit(api.Kit{Ref: ref})
	out := filepath.Join(h.wd, "out", "hello")
	h.mustRun(0, "kit", "build", "--layout", "out/hello", "hello")
	if !strings.Contains(h.errs(), "Wrote the OCI layout "+out+" with the name "+ref+" (image sha256:") {
		t.Errorf("stderr = %q", h.errs())
	}
	for _, f := range []string{"oci-layout", "index.json"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
	// The entry of the kit has the name of the default reference.
	checkKitLayoutName(t, out, ref, ref)
	// A layout build does not use the cache, and the folder must be empty.
	creates := builderSandboxes(h)
	if code := h.run("kit", "build", "--layout", "out/hello", "hello"); code == 0 || !strings.Contains(h.errs(), "is not empty") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	if builderSandboxes(h) != creates {
		t.Error("a build with a bad layout folder made a builder sandbox")
	}

	// A builder output that is not a layout gives an error, and no import.
	setBuiltImage(t, h, `[]`)
	if code := h.run("kit", "build", "--layout", "out/bad", "hello"); code == 0 || !strings.Contains(h.errs(), "not a valid OCI layout") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	if _, err := os.Stat(filepath.Join(h.wd, "out", "bad")); err == nil {
		t.Error("the bad layout folder exists")
	}
	if n := len(h.srv.Imports()); n != 1 {
		t.Errorf("%d imports", n)
	}
}

// checkKitLayoutName checks that the OCI layout in the folder dir has one
// image, with the annotations refName and imageName, and that kit-tck
// finds the kit in the layout by refName.
func checkKitLayoutName(t *testing.T, dir, refName, imageName string) {
	t.Helper()
	p, err := layout.FromPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := p.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	m, err := idx.IndexManifest()
	if err != nil || len(m.Manifests) != 1 {
		t.Fatalf("index %+v, %v", m, err)
	}
	ann := m.Manifests[0].Annotations
	if ann[annotationRefName] != refName || ann[annotationImageName] != imageName {
		t.Errorf("annotations %v, want %s=%q and %s=%q", ann, annotationRefName, refName, annotationImageName, imageName)
	}
	arts, err := tckkit.FromLayoutAll(context.Background(), dir, refName)
	if err != nil {
		t.Fatalf("kit-tck cannot find the kit %s in the layout: %v", refName, err)
	}
	if len(arts) != 1 {
		t.Errorf("kit-tck found %d images", len(arts))
	}
}

func TestKitBuildLayoutTag(t *testing.T) {
	h := newHarness(t)
	kitBuildSetup(t, h)
	// The layout has the reference as the user gave it, and its normal
	// form for containerd and the template import.
	h.srv.AddKit(api.Kit{Ref: "docker.io/library/my-kit:1"})
	out := filepath.Join(h.wd, "out")
	h.mustRun(0, "kit", "build", "-t", "my-kit:1", "--layout", "out", "hello")
	if !strings.Contains(h.errs(), "Wrote the OCI layout "+out+" with the name my-kit:1 (image sha256:") {
		t.Errorf("stderr = %q", h.errs())
	}
	checkKitLayoutName(t, out, "my-kit:1", "docker.io/library/my-kit:1")
	// The layout selects the same image by its tag, as the template
	// import of an OCI layout does.
	raw, err := os.ReadFile(filepath.Join(out, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, named, err := selectLayoutImage(raw, "1"); err != nil || !named {
		t.Errorf("select the tag 1: named %v, %v", named, err)
	}
}

func TestSetKitLayoutName(t *testing.T) {
	name := kitLayoutName{refName: "my-kit:1", imageName: "docker.io/library/my-kit:1"}
	const entry = `"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + `","size":10`
	for _, tc := range []struct {
		name, in string
		want     map[string]string
	}{
		{"no annotations", `{"schemaVersion":2,"manifests":[{` + entry + `}]}`, nil},
		{"null annotations", `{"schemaVersion":2,"manifests":[{` + entry + `,"annotations":null}]}`, nil},
		{"other annotations stay", `{"schemaVersion":2,"manifests":[{` + entry + `,"annotations":{"a":"b"}}]}`, map[string]string{"a": "b"}},
		{"earlier names are replaced", `{"schemaVersion":2,"manifests":[{` + entry + `,"annotations":{"org.opencontainers.image.ref.name":"old","io.containerd.image.name":"old:1"}}]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := setKitLayoutName([]byte(tc.in), name)
			if err != nil {
				t.Fatal(err)
			}
			var idx struct {
				SchemaVersion int `json:"schemaVersion"`
				Manifests     []struct {
					MediaType   string            `json:"mediaType"`
					Digest      string            `json:"digest"`
					Size        int64             `json:"size"`
					Annotations map[string]string `json:"annotations"`
				} `json:"manifests"`
			}
			if err := json.Unmarshal(out, &idx); err != nil {
				t.Fatal(err)
			}
			if idx.SchemaVersion != 2 || len(idx.Manifests) != 1 {
				t.Fatalf("index %s", out)
			}
			e := idx.Manifests[0]
			if e.MediaType != "application/vnd.oci.image.manifest.v1+json" || e.Size != 10 || !strings.HasPrefix(e.Digest, "sha256:0123") {
				t.Errorf("entry %s", out)
			}
			want := map[string]string{annotationRefName: name.refName, annotationImageName: name.imageName}
			for k, v := range tc.want {
				want[k] = v
			}
			if fmt.Sprint(e.Annotations) != fmt.Sprint(want) {
				t.Errorf("annotations %v, want %v", e.Annotations, want)
			}
		})
	}
	// An unknown field of index.json stays.
	out, err := setKitLayoutName([]byte(`{"schemaVersion":2,"x-other":{"k":1},"manifests":[{`+entry+`,"x-entry":true}]}`), name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"x-other":{"k":1}`) || !strings.Contains(string(out), `"x-entry":true`) {
		t.Errorf("index %s", out)
	}
	for _, bad := range []string{
		``,
		`null`,
		`[]`,
		`{"manifests":[]}`,
		`{"manifests":[{` + entry + `},{` + entry + `}]}`,
		`{"manifests":[null]}`,
		`{"manifests":[{` + entry + `,"annotations":{"a":1}}]}`,
	} {
		if _, err := setKitLayoutName([]byte(bad), name); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestKitBuildSet(t *testing.T) {
	h := newHarness(t)
	b, _ := kitBuildSetup(t, h)
	dir := h.workspace("team")
	set := `schemaVersion: "3"
kind: set
displayName: Team
version: "1.0.0"
kits:
  - ref: example.com/kits/a:1
`
	if err := os.WriteFile(filepath.Join(dir, "team.yaml"), []byte(set), 0o644); err != nil {
		t.Fatal(err)
	}
	ref := defaultKitRef(t, dir, "team.yaml", "team", map[string]string{})
	h.srv.AddKit(api.Kit{Ref: ref})
	h.mustRun(0, "kit", "build", "./team")
	h.mustRun(0, "kit", "build", "./team")
	// A set that names a kit by tag builds each time, with the native
	// storage driver.
	builds := b.builds()
	for _, c := range builds {
		if c[6] != kitSetStorage {
			t.Errorf("storage driver %q", c[6])
		}
	}
	if len(builds) != 2 {
		t.Errorf("%d builds, want 2", len(builds))
	}
	// The cache of a set has another key, because of the storage driver.
	var create api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &create)
	if create.Builder == nil || *create.Builder.Cache != projectCache(cacheDockerNative, dir) || *create.Builder.LocalImages {
		t.Errorf("builder %+v", create.Builder)
	}
	if _, err := os.Stat(h.paths.KitBuildsFile()); err == nil {
		t.Error("the build of a set with a tag is in kit-builds.json")
	}
}

func TestKitBuildErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"BuildKit argument", []string{"--arg", "BUILDKIT_SYNTAX=evil/frontend", "./hello"}, "BUILDKIT_ change the build"},
		{"bad argument name", []string{"--arg", "a-b=s3cr3t", "./hello"}, "is not valid"},
		{"no equals", []string{"--arg", "s3cr3t", "./hello"}, "use NAME=VALUE"},
		{"twice", []string{"--arg", "greeting=a", "--arg", "greeting=s3cr3t", "./hello"}, "given twice"},
		{"NUL", []string{"--arg", "greeting=s3cr3t\x00", "./hello"}, "NUL character"},
		{"create argument", []string{"--arg", "colour=s3cr3t", "./hello"}, "is a create argument"},
		{"unknown argument", []string{"--arg", "size=s3cr3t", "./hello"}, "declares no argument size"},
		{"build secret", []string{"--arg", "token=s3cr3t", "./hello"}, "build secret"},
		{"no descriptor", []string{"./empty"}, "no kit descriptor"},
		{"missing folder", []string{"./none"}, "cannot read the kit folder"},
		{"digest tag", []string{"-t", "my-kit@sha256:" + strings.Repeat("a", 64), "./hello"}, "must not have a digest"},
		{"layout tag", []string{"-t", "oci-layout:" + hosttest.Path("/x"), "./hello"}, "registry reference"},
		{"layout is a file", []string{"--layout", "hello/payload.txt", "./hello"}, "is not a folder"},
		{"no folder", nil, "one kit folder DIR"},
		{"required secret", []string{"./secret"}, "needs the build secret token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			kitBuildSetup(t, h)
			h.workspace("empty")
			sec := h.workspace("secret")
			if err := os.WriteFile(filepath.Join(sec, "secret.yaml"), []byte("schemaVersion: \"3\"\nkind: workload\nargs:\n  token:\n    buildSecret: TOKEN\n    required: true\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			code := h.run(append([]string{"kit", "build"}, tc.args...)...)
			if code == 0 || !strings.Contains(h.errs(), tc.want) {
				t.Fatalf("exit %d, stderr %q, want %q", code, h.errs(), tc.want)
			}
			if strings.Contains(h.errs(), "s3cr3t") {
				t.Errorf("stderr shows an argument value: %q", h.errs())
			}
			if n := builderSandboxes(h); n != 0 {
				t.Errorf("%d builder sandboxes", n)
			}
		})
	}
}

func TestKitBuildFails(t *testing.T) {
	tmp := tempDir(t)
	h := newHarness(t)
	b, _ := kitBuildSetup(t, h)
	b.code = 1
	if code := h.run("kit", "build", "./hello"); code == 0 || !strings.Contains(h.errs(), "docker buildx build failed with exit code 1") {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	if !strings.Contains(h.errs(), "Use --keep") {
		t.Errorf("no hint for --keep: %q", h.errs())
	}
	if n := len(h.srv.Imports()); n != 0 {
		t.Errorf("%d imports", n)
	}
	wantReleased(t, h)
	// create has no flag --keep, so the hint names the command that has it. The
	// value of an argument stays private.
	code := h.run("create", "shell", "--name", "k1", "--no-start", "--kit", "./hello,greeting=there")
	if want := "run: sandpit kit build --keep --arg greeting=VALUE ./hello"; code == 0 || !strings.Contains(h.errs(), want) || strings.Contains(h.errs(), "Use --keep") {
		t.Errorf("exit %d, stderr %q, want %q", code, h.errs(), want)
	}
	// kit push has the flag --base, so its hint names the same base.
	o := kitBuildOpts{base: "slim"}
	o.setKeepCmd("./hello")
	if got, want := shellQuote(o.keepCmd), "sandpit kit build --keep --base slim ./hello"; got != want {
		t.Errorf("the command is %q, want %q", got, want)
	}
	if _, err := os.Stat(h.paths.KitBuildsFile()); err == nil {
		t.Error("a failed build is in kit-builds.json")
	}
	wantEmpty(t, h, tmp)
}

func TestKitBuildRemote(t *testing.T) {
	tmp := tempDir(t)
	mh := newMappedHarness(t)
	_, _ = kitBuildSetup(t, mh.harness)
	mh.srv.AddKit(api.Kit{Ref: "docker.io/library/my-kit:1"})
	mh.mustRun(0, "kit", "build", "-t", "my-kit:1", "./hello")
	if !strings.Contains(mh.errs(), "Copying the image from the server to this computer...") {
		t.Errorf("stderr = %q", mh.errs())
	}
	if imports := mh.srv.Imports(); len(imports) != 1 || imports[0].Format != api.ImportTemplateParamsFormatOciLayout {
		t.Errorf("imports %+v", imports)
	}
	wantEmpty(t, mh.harness, tmp)
}

// A kit folder in --kit builds first. The build arguments go to the build,
// the other arguments go to the daemon with the reference of the build.
func TestKitFolderInCreate(t *testing.T) {
	h := newHarness(t)
	_, dir := kitBuildSetup(t, h)
	ref := defaultKitRef(t, dir, "hello.yaml", "hello", map[string]string{"greeting": "there"})
	h.srv.AddKit(api.Kit{Ref: ref})
	h.mustRun(0, "create", "shell", "--name", "k1", "--no-start", "--kit", "./hello,greeting=there,colour=blue", "--kit", "example.com/kits/b:1")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Kits == nil || len(*req.Kits) != 2 {
		t.Fatalf("kits %+v", req.Kits)
	}
	k0, k1 := (*req.Kits)[0], (*req.Kits)[1]
	if k0.Ref != ref || k0.Args == nil || len(*k0.Args) != 1 || (*k0.Args)["colour"] != "blue" {
		t.Errorf("first kit %+v", k0)
	}
	if k1.Ref != "example.com/kits/b:1" {
		t.Errorf("second kit %+v", k1)
	}
	if !strings.Contains(h.errs(), "Building the kit "+ref) {
		t.Errorf("stderr = %q", h.errs())
	}

	// A build secret in --kit is refused before a build.
	creates := builderSandboxes(h)
	if code := h.run("create", "shell", "--name", "k2", "--no-start", "--kit", "./hello,token=s3cr3t"); code == 0 || !strings.Contains(h.errs(), "build secret") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	if strings.Contains(h.errs(), "s3cr3t") || builderSandboxes(h) != creates {
		t.Errorf("stderr %q, %d creates", h.errs(), builderSandboxes(h)-creates)
	}

	// The checks of the other values and flags come before a build.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "shell", "--name", "k3", "--no-start", "--kit", "./hello", "--kit", ",x=1"}, "bad --kit value 2"},
		{[]string{"create", "shell", "--name", "k3", "--no-start", "--kit", "./hello", "--kit-open-url-budget", "-1"}, "--kit-open-url-budget"},
		{[]string{"recreate", "k1", "--kit", "./hello", "--kit-open-url-budget", "-1"}, "--kit-open-url-budget"},
		{[]string{"kit", "inspect", "./hello", ",x=1"}, "bad kit value 2"},
	} {
		if code := h.run(tc.args...); code == 0 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q, want %q", tc.args, code, h.errs(), tc.want)
		}
		if n := builderSandboxes(h) - creates; n != 0 {
			t.Errorf("%q made %d builder sandboxes before the checks", tc.args, n)
		}
	}
}

// Run and create tell what stops them before they build a kit folder.
func TestCheapChecksBeforeKitBuild(t *testing.T) {
	h, home, _ := sensitiveHarness(t)
	h.srv.Info.Version = version.Version
	h.srv.AddSandbox(api.Sandbox{Name: "other", Agent: "claude", Mode: api.Mountless, State: api.SandboxStateStopped})
	_, dir := kitBuildSetup(t, h)
	h.srv.AddKit(api.Kit{Ref: defaultKitRef(t, dir, "hello.yaml", "hello", nil)})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "--name", "x1", "--kit", "./hello"}, "no sandbox exists for "},
		{[]string{"run", "--kit", "./hello"}, "sandpit run shell --kit REF"},
		{[]string{"run", "no-such-agent", "--kit", "./hello"}, "unknown agent"},
		{[]string{"create", "no-such-agent", "--kit", "./hello"}, "unknown agent"},
		{[]string{"create", "shell", "--kit", "./hello", "--display=big"}, "bad --display"},
		{[]string{"create", "shell", home, "--kit", "./hello"}, "is your home folder"},
		{[]string{"run", "shell", home, "--kit", "./hello"}, "is your home folder"},
		{[]string{"run", "shell", "--kit", "./hello", "--name", "0123456789ab"}, "looks like a sandbox ID"},
		{[]string{"run", "shell", "--kit", "./hello", "--name", "other"}, "exists for the agent claude"},
		{[]string{"recreate", "no-such-box", "--kit", "./hello"}, "no-such-box"},
	} {
		if code := h.run(tc.args...); code != exitSandpit || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q, want %q", tc.args, code, h.errs(), tc.want)
		}
		if n := builderSandboxes(h); n != 0 {
			t.Errorf("%q made %d builder sandboxes before the checks", tc.args, n)
		}
	}
}

// The question for a sensitive folder comes one time, before the build of a kit
// folder.
func TestSensitiveFolderBeforeKitBuild(t *testing.T) {
	h, home, _ := sensitiveHarness(t)
	_, dir := kitBuildSetup(t, h)
	h.srv.AddKit(api.Kit{Ref: defaultKitRef(t, dir, "hello.yaml", "hello", nil)})
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "create", "shell", home, "--no-start", "--kit", "./hello")
	ask, build := strings.Index(h.errs(), "[y/N]"), strings.Index(h.errs(), "Building the kit ")
	if ask < 0 || build < ask || strings.Count(h.errs(), "[y/N]") != 1 {
		t.Errorf("stderr = %q", h.errs())
	}
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.AllowSensitiveFolders == nil || !*req.AllowSensitiveFolders {
		t.Errorf("request = %+v", req)
	}

	// A daemon with no such check does not get the field. The answer and the
	// flag also count after the build.
	features := slices.DeleteFunc(slices.Clone(*h.srv.Info.Features), func(s string) bool { return s == api.FeatureSensitiveFolders })
	h.srv.Info.Features = &features
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "create", "shell", home, "--name", "two", "--no-start", "--kit", "./hello")
	if strings.Count(h.errs(), "[y/N]") != 1 {
		t.Errorf("stderr = %q", h.errs())
	}
	h.term.isTerm = false
	h.mustRun(0, "create", "shell", home, "--name", "three", "--no-start", "--kit", "./hello", "--allow-sensitive-folders")
	req = api.SandboxCreate{}
	h.body("POST", "/v1/sandboxes", &req)
	if req.AllowSensitiveFolders != nil {
		t.Errorf("request to an old daemon = %+v", req)
	}
}

// An answer before the build of a kit folder counts only for the same folders.
func TestSensitiveFolderAfterKitBuild(t *testing.T) {
	h, home, project := sensitiveHarness(t)
	a := newApp(h.deps())
	a.probes.homeFolders = h.homeFolders
	c, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(home, ".ssh")
	mounts := []api.Mount{{Source: keys, Destination: "/keys"}}
	a.sensitiveYes, _ = a.sensitiveText("", mounts)
	req := api.SandboxCreate{Workspace: &project, Mounts: &mounts}
	if err := a.allowSensitive(t.Context(), c, &req); err != nil || req.AllowSensitiveFolders == nil {
		t.Errorf("the same folders: %v, request %+v", err, req)
	}
	req = api.SandboxCreate{Workspace: &home, Mounts: &mounts}
	if err := a.allowSensitive(t.Context(), c, &req); err == nil || !strings.Contains(err.Error(), "is your home folder") {
		t.Errorf("another folder: %v", err)
	}
}

// A Git source in --kit and in kit build gives a kit whose reference has the
// commit. The Git data of the repository does not change the kit.
func TestGitKit(t *testing.T) {
	h := newHarness(t)
	_, dir := kitBuildSetup(t, h)
	commit, fetches := strings.Repeat("a", 40), 0
	old := fetchGit
	t.Cleanup(func() { fetchGit = old })
	var repos []string
	fetchGit = func(_ context.Context, src gitsource.Source, repo string) (string, string, error) {
		fetches++
		repos = append(repos, repo)
		folder := filepath.Join(repo, filepath.FromSlash(src.Path))
		if err := os.CopyFS(folder, os.DirFS(dir)); err != nil {
			return "", "", err
		}
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
			return "", "", err
		}
		return commit, folder, os.WriteFile(filepath.Join(repo, ".git", "index"), []byte(fmt.Sprint(fetches)), 0o600)
	}
	key := strings.TrimPrefix(defaultKitRef(t, dir, "hello.yaml", "hello", map[string]string{"greeting": "there"}), "sandpit.invalid/kit/hello:")
	ref := "sandpit.invalid/kit/hello:aaaaaaaaaaaa-" + key
	h.srv.AddKit(api.Kit{Ref: ref})
	h.mustRun(0, "create", "shell", "--name", "k1", "--no-start", "--kit", "https://git.example.com/acme/hello.git#ref=v1,greeting=there")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Kits == nil || (*req.Kits)[0].Ref != ref {
		t.Fatalf("kits %+v, want %s", req.Kits, ref)
	}
	if !strings.Contains(h.errs(), "from the commit "+commit) {
		t.Errorf("stderr = %q", h.errs())
	}
	if !kits.IsGitBuild(ref, commit) || kits.IsGitBuild(ref, strings.Repeat("b", 40)) {
		t.Errorf("IsGitBuild(%s) is not correct", ref)
	}
	// The second build of the same commit uses the first one.
	h.mustRun(0, "kit", "build", "--arg", "greeting=there", "https://git.example.com/acme/kits#ref=v1&path=tools/hello")
	if fetches != 2 || !strings.Contains(h.errs(), "of an earlier build") {
		t.Errorf("%d fetches, stderr = %q", fetches, h.errs())
	}
	for _, r := range repos {
		if _, err := os.Stat(filepath.Dir(r)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stays: %v", r, err)
		}
	}
	if code := h.run("kit", "build", "https://user:pw@git.example.com/x"); code == 0 || strings.Contains(h.errs(), "pw") {
		t.Errorf("a URL with a password: exit %d, %q", code, h.errs())
	}
}

func TestIsFolderKit(t *testing.T) {
	for ref, want := range map[string]bool{
		"./hello":               true,
		"../hello":              true,
		"/abs/kit":              true,
		"~/kits/hello":          true,
		"hello":                 false,
		"my-kit:1":              false,
		"oci-layout:/x":         false,
		"example.com/kits/a:1":  false,
		"docker-archive:/x.tar": false,
	} {
		if got := isFolderKit(ref); got != want {
			t.Errorf("isFolderKit(%q) = %v", ref, got)
		}
	}
}

func TestSaveKitBuildLimit(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	for i := range maxKitBuilds + 10 {
		a.saveKitBuild(fmt.Sprintf("key-%d", i), "daemon", "ref", "sha256:x")
	}
	a.saveKitBuild("key-20", "daemon", "ref", "sha256:y")
	doc := a.readKitBuilds()
	if len(doc.Builds) != maxKitBuilds {
		t.Fatalf("%d builds", len(doc.Builds))
	}
	last := doc.Builds[len(doc.Builds)-1]
	if last.Key != "key-20" || last.Digest != "sha256:y" || doc.Builds[0].Key != "key-10" {
		t.Errorf("first %+v, last %+v", doc.Builds[0], last)
	}
	// A file that is not valid gives no builds.
	if err := os.WriteFile(h.paths.KitBuildsFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if doc := a.readKitBuilds(); len(doc.Builds) != 0 {
		t.Errorf("builds %+v", doc.Builds)
	}
}
