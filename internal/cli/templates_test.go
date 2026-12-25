package cli

import (
	"archive/tar"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// builder is a fake builder sandbox: it records the commands, and "sh"
// (docker build and docker save) returns code.
type builder struct {
	mu   sync.Mutex
	cmds [][]string
	code int
	// fail is the error output for a code that is not 0.
	fail string
}

func (b *builder) exec(x *clienttest.ExecIO) int {
	b.mu.Lock()
	b.cmds = append(b.cmds, append([]string{x.Exec.Sandbox, *x.Exec.Request.User}, x.Cmd...))
	code, fail := b.code, cmp.Or(b.fail, "ERROR: failed to solve")
	b.mu.Unlock()
	if len(x.Cmd) > 0 && x.Cmd[0] == "sh" {
		fmt.Fprintln(x.Stdout, "Step 1/2 : FROM ghcr.io/itbm-labs/sandpit/base:1")
		if code != 0 {
			fmt.Fprintln(x.Stderr, fail)
		}
		return code
	}
	return 0
}

func (b *builder) commands() [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([][]string(nil), b.cmds...)
}

// builds returns the arguments of the build commands, with no sandbox and
// user.
func (b *builder) builds() [][]string {
	var out [][]string
	for _, c := range b.commands() {
		if len(c) > 4 && c[2] == "sh" && c[4] != builderTidyScript {
			out = append(out, c[2:])
		}
	}
	return out
}

func buildSetup(t *testing.T, h *harness) (*builder, string) {
	t.Helper()
	b := &builder{}
	h.srv.Lock()
	h.srv.ExecFunc = b.exec
	h.srv.Templates = nil
	h.srv.Unlock()
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["sandpit-build:latest"],"Layers":[]}]`)
	ctx := h.workspace("app")
	for p, body := range map[string]string{"Dockerfile": "FROM ghcr.io/itbm-labs/sandpit/base:1\n", "main.go": "package main\n"} {
		if err := os.WriteFile(filepath.Join(ctx, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return b, ctx
}

// setBuiltImage sets the image archive that the fake builder makes: a
// Docker archive with only this manifest.json.
func setBuiltImage(t *testing.T, h *harness, manifest string) {
	t.Helper()
	archive := tarOf(t, ent{name: "manifest.json", body: manifest})
	h.srv.Lock()
	h.srv.Files["*:/tmp/image.tar"] = tarOf(t, ent{name: "image.tar", body: string(archive)})
	h.srv.Unlock()
}

func TestTemplateBuild(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "--build-arg", "GO=1.27", "app")

	var create api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &create)
	// The daemon gives a builder sandbox its name and its mode, and no
	// credentials.
	bc := create.Builder
	if create.Agent != "shell" || create.Template == nil || *create.Template != officialtemplates.BuilderImage("") ||
		create.Name != nil || create.Workspace != nil || bc == nil {
		t.Fatalf("builder body = %+v", create)
	}
	if !strings.HasPrefix(*bc.Cache, "docker-") || !*bc.LocalImages || bc.LeaseSeconds != 60 || len(bc.LeaseId) != 32 {
		t.Errorf("builder = %+v", bc)
	}
	name := builderName(t, h)

	// The inputs of an earlier build go first. After the build, the inputs
	// and the oldest part of the build cache go.
	cmds := b.commands()
	if len(cmds) != 4 {
		t.Fatalf("commands = %q", cmds)
	}
	if got := strings.Join(cmds[0], " "); got != name+" root rm -rf /work /tmp/sandpit-build /tmp/image.tar" {
		t.Errorf("first command = %q", got)
	}
	if strings.Join(cmds[1], " ") != name+" root mkdir -p /work /tmp/sandpit-build" {
		t.Errorf("second command = %q", cmds[1])
	}
	if got := cmds[3]; got[4] != builderTidyScript || got[6] != strconv.Itoa(12<<30) {
		t.Errorf("last command = %q", got)
	}
	sh := cmds[2]
	if sh[0] != name || sh[1] != "root" || sh[2] != "sh" || sh[3] != "-c" || strings.Join(sh[5:], " ") != "sh my-tools:1 /work/Dockerfile --build-arg GO=1.27" {
		t.Errorf("build command = %q", sh)
	}
	if !strings.Contains(sh[4], `docker build -t "$tag" -f "$file" "$@" /work`) || strings.Contains(sh[4], "my-tools") {
		t.Errorf("script = %q", sh[4])
	}

	h.srv.Lock()
	puts := append([]clienttest.PutFiles(nil), h.srv.Puts...)
	pulls := len(h.srv.Pulls)
	left := len(h.srv.Sandboxes)
	h.srv.Unlock()
	if len(puts) != 1 || puts[0].Path != "/work" || strings.Join(tarNames(t, puts[0].Tar), ",") != "Dockerfile=FROM ghcr.io/itbm-labs/sandpit/base:1\n,main.go=package main\n" {
		t.Errorf("puts = %+v", puts)
	}
	// The CLI sends the image to the daemon with a template import, not
	// with a pull of a file of the host.
	imports := h.srv.Imports()
	if pulls != 0 || len(imports) != 1 || imports[0].Format != api.ImportTemplateParamsFormatDockerArchive || imports[0].Tag != "my-tools:1" || imports[0].Bytes == 0 {
		t.Fatalf("pulls %d, imports %+v", pulls, imports)
	}
	// The daemon keeps the builder sandbox with the build cache.
	if left != 1 {
		t.Errorf("%d sandboxes stay, want the builder", left)
	}
	if dels := h.srv.RequestsTo("DELETE", "/v1/sandboxes/"+name); len(dels) != 0 {
		t.Errorf("delete requests = %+v", dels)
	}
	if !strings.HasPrefix(h.out(), "Built my-tools:1 (template 000000000001, sha256:") {
		t.Errorf("output = %q", h.out())
	}
	if !strings.Contains(h.errs(), "Step 1/2 : FROM ghcr.io/itbm-labs/sandpit/base:1") {
		t.Errorf("the build output is not on stderr: %q", h.errs())
	}
}

// A daemon of an earlier version has no builder sandboxes. The CLI then
// makes an ordinary sandbox with no credentials, and removes it.
func TestTemplateBuildNoLease(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	h.srv.Lock()
	h.srv.UnknownFields = []string{"builder"}
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")

	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) != 2 {
		t.Fatalf("%d create requests, want 2", len(reqs))
	}
	var create api.SandboxCreate
	if err := json.Unmarshal(reqs[1].Body, &create); err != nil {
		t.Fatal(err)
	}
	if create.Agent != "shell" || create.Mode == nil || *create.Mode != api.Mountless || create.Template == nil || *create.Template != officialtemplates.BuilderImage("") ||
		create.Name == nil || !strings.HasPrefix(*create.Name, "sandpit-build-") || create.Workspace != nil || create.Builder != nil {
		t.Fatalf("builder body = %+v", create)
	}
	if create.Credentials == nil || *create.Credentials {
		t.Error("the builder sandbox gets the credentials of the user")
	}
	name := *create.Name
	if cmds := b.commands(); len(cmds) != 2 || strings.Join(cmds[0], " ") != name+" root mkdir -p /work /tmp/sandpit-build" {
		t.Errorf("commands = %q", cmds)
	}
	dels := h.srv.RequestsTo("DELETE", "/v1/sandboxes/"+name)
	if len(dels) != 1 || !strings.Contains(dels[0].Query, "force=true") {
		t.Errorf("delete requests = %+v", dels)
	}
	h.srv.Lock()
	left := len(h.srv.Sandboxes)
	h.srv.Unlock()
	if left != 0 {
		t.Error("the builder sandbox stays")
	}
}

// A daemon of a still earlier version does not know the field credentials of
// a create. The build works, as with a CLI of that version.
func TestTemplateBuildOldDaemon(t *testing.T) {
	h := newHarness(t)
	buildSetup(t, h)
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	h.srv.Lock()
	h.srv.UnknownFields = []string{"builder", "credentials"}
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) != 3 {
		t.Fatalf("%d create requests, want 3", len(reqs))
	}
	if strings.Contains(string(reqs[2].Body), "credentials") {
		t.Errorf("last create request: %s", reqs[2].Body)
	}
}

func TestTemplateBuildDockerfileOutsideContext(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	other := h.workspace("docker")
	if err := os.WriteFile(filepath.Join(other, "Dockerfile.agent"), []byte("FROM x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "-q", "template", "build", "-f", "docker/Dockerfile.agent", "--base", "ghcr.io/me/base:2", "app")
	if h.out() != "sandpit-build:latest\n" {
		t.Errorf("-q output = %q", h.out())
	}
	cmds := b.commands()
	if len(cmds) != 4 || cmds[2][6] != "sandpit-build:latest" || cmds[2][7] != "/tmp/sandpit-build/Dockerfile" {
		t.Errorf("commands = %q", cmds)
	}
	h.srv.Lock()
	puts := append([]clienttest.PutFiles(nil), h.srv.Puts...)
	h.srv.Unlock()
	if len(puts) != 2 || puts[1].Path != "/tmp/sandpit-build" || strings.Join(tarNames(t, puts[1].Tar), ",") != "Dockerfile=FROM x\n" {
		t.Errorf("puts = %+v", puts)
	}
	var create api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &create)
	if *create.Template != "ghcr.io/me/base:2" {
		t.Errorf("base = %q", *create.Template)
	}
}

// The builder sandbox is not trusted. The import records each tag of the
// archive as a template reference, so an archive with another tag, or
// with more than one image, is not imported.
func TestTemplateBuildForeignTags(t *testing.T) {
	h := newHarness(t)
	buildSetup(t, h)
	for _, manifest := range []string{
		`[{"Config":"c.json","RepoTags":["my-tools:1","ghcr.io/itbm-labs/sandpit/base:1"],"Layers":[]}]`,
		`[{"Config":"c.json","RepoTags":["ghcr.io/itbm-labs/sandpit/base:1"],"Layers":[]}]`,
		`[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]},{"Config":"d.json","RepoTags":["ubuntu:latest"],"Layers":[]}]`,
		`[{"Config":"c.json","RepoTags":[],"Layers":[]}]`,
		`[{"Config":"c.json","RepoTags":["my-tools@sha256:` + strings.Repeat("a", 64) + `"],"Layers":[]}]`,
		`not json`,
	} {
		setBuiltImage(t, h, manifest)
		if code := h.run("template", "build", "-t", "my-tools:1", "app"); code != exitSandpit || !strings.Contains(h.errs(), "archive of the builder") {
			t.Errorf("%s: exit %d, stderr %q", manifest, code, h.errs())
		}
	}
	if n := len(h.srv.Imports()); n != 0 {
		t.Fatalf("%d imports of a foreign archive", n)
	}
	// The same tag in another form is the tag of the build.
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["docker.io/library/my-tools:1"],"Layers":[]}]`)
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
}

// A Dockerfile can start from a base template that the registry does not have
// yet. The hint tells which base template to use then.
func TestTemplateBuildNoBase(t *testing.T) {
	// The last line of a real build with Docker 29.10 and BuildKit. The text
	// comes from client/llb/sourceresolver of BuildKit.
	const text = "ERROR: failed to build: failed to solve: %[1]s: failed to resolve source metadata for %[1]s: %[1]s: not found"
	full, _ := officialtemplates.LookupBase(officialtemplates.BaseFull)
	docker, _ := officialtemplates.LookupBase(officialtemplates.BaseDocker)
	for _, tc := range []struct {
		name, fail string
		want       bool
	}{
		{"not there", fmt.Sprintf(text, docker.Ref), true},
		{"after much output", strings.Repeat("#5 0.1 a line\n", 9000) + fmt.Sprintf(text, docker.Ref) + "\n" + strings.Repeat("-", 200), true},
		{"the full one", fmt.Sprintf(text, full.Ref), false},
		{"another image", fmt.Sprintf(text, "docker.io/acme/base:1-docker"), false},
		{"no network", "failed to resolve source metadata for " + docker.Ref + ": dial tcp: i/o timeout", false},
	} {
		h := newHarness(t)
		b, _ := buildSetup(t, h)
		b.code, b.fail = 1, tc.fail
		if code := h.run("template", "build", "app"); code != exitSandpit {
			t.Errorf("%s: exit %d", tc.name, code)
		}
		_, hint, _ := strings.Cut(h.errs(), "Hint: ")
		if got := strings.Contains(hint, "The registry does not have the base template "+docker.Ref) && strings.Contains(hint, "FROM "+full.Ref); got != tc.want {
			t.Errorf("%s: hint %q", tc.name, hint)
		}
	}
}

// A release pins the base templates, and a registry mirror can still have only
// the full one.
func TestNoBaseHintPinned(t *testing.T) {
	const image = "ghcr.io/itbm-labs/sandpit/base:1"
	var pins []string
	for _, n := range officialtemplates.BaseNames() {
		for _, arch := range []string{"amd64", "arm64"} {
			pins = append(pins, n+"/"+arch+"=sha256:"+strings.Repeat("a", 64))
		}
	}
	restore, err := officialtemplates.ReplaceBases(image, strings.Join(pins, ","))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	hint := noBaseHint([]byte("failed to resolve source metadata for " + image + "-slim: " + image + "-slim: not found\n"))
	if !strings.Contains(hint, "FROM "+image+".") || strings.Contains(hint, "release") {
		t.Errorf("hint %q", hint)
	}
}

func TestTemplateBuildFails(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	b.code = 2
	code := h.run("template", "build", "app")
	if code != 125 || !strings.Contains(h.errs(), "Error: docker build failed with exit code 2") || !strings.Contains(h.errs(), "--keep") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	// The builder stays with the steps that worked, for the next build.
	rel := h.srv.BuilderReleases()
	if imports := len(h.srv.Imports()); len(rel) != 1 || rel[0].Keep || imports != 0 {
		t.Errorf("after a failed build: releases %+v, %d imports", rel, imports)
	}

	code = h.run("template", "build", "--keep", "app")
	if code != 125 || !strings.Contains(h.errs(), "The builder sandbox sandpit-build-") || strings.Contains(h.errs(), "Use --keep") {
		t.Errorf("--keep: exit %d, stderr %q", code, h.errs())
	}
	if rel = h.srv.BuilderReleases(); len(rel) != 2 || !rel[1].Keep {
		t.Errorf("--keep: releases %+v", rel)
	}
	h.srv.Lock()
	for _, sb := range h.srv.Sandboxes {
		if sb.Builder != nil || sb.State != api.SandboxStateRunning {
			t.Errorf("--keep left %+v", sb)
		}
	}
	n := len(h.srv.Sandboxes)
	h.srv.Unlock()
	if n != 1 {
		t.Errorf("--keep left %d sandboxes", n)
	}

	// No image archive: the stream has another name.
	b.code = 0
	h.srv.Lock()
	h.srv.Files["*:/tmp/image.tar"] = tarOf(t, ent{name: "image.tar", typ: tar.TypeSymlink, link: "/etc/passwd"})
	h.srv.Unlock()
	if code := h.run("template", "build", "app"); code == 0 {
		t.Errorf("a symlink as the archive: exit 0")
	}

	for _, args := range [][]string{
		{"template", "build", "nope"},
		{"template", "build", "-f", "nope/Dockerfile", "app"},
	} {
		if code := h.run(args...); code != 125 {
			t.Errorf("%v: exit %d, %q", args, code, h.errs())
		}
	}
	for _, args := range [][]string{
		{"template", "build", "--build-arg", "novalue", "app"},
		{"template", "build", "-t", "a;b", "app"},
		{"template", "build", "-t", "Upper:1", "app"},
		{"template", "build"},
	} {
		if code := h.run(args...); code != 125 {
			t.Errorf("%v: exit %d, %q", args, code, h.errs())
		}
	}
}

func TestTemplatePullLsRm(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Templates = nil
	h.srv.Unlock()
	h.mustRun(0, "template", "pull", "registry.example.com/team/codex:1")
	if !strings.HasPrefix(h.out(), "Pulled registry.example.com/team/codex:1 (sha256:abab") || !strings.Contains(h.out(), "1.0 MiB") {
		t.Errorf("pull output = %q", h.out())
	}
	var body api.TemplatePull
	h.body("POST", "/v1/templates/pull", &body)
	if body.Ref != "registry.example.com/team/codex:1" {
		t.Errorf("pull body = %+v", body)
	}
	if len(h.srv.RequestsTo("POST", "/v1/templates/pull")[0].Header.Get("Idempotency-Key")) == 0 {
		t.Error("the pull has no Idempotency-Key")
	}
	h.mustRun(0, "templates", "ls")
	if !strings.Contains(h.out(), "REFERENCE") || !strings.Contains(h.out(), "registry.example.com/team/codex:1") {
		t.Errorf("ls = %q", h.out())
	}
	h.mustRun(0, "template", "ls", "-q")
	if h.out() != "registry.example.com/team/codex:1\n" {
		t.Errorf("ls -q = %q", h.out())
	}
	h.mustRun(0, "template", "rm", "000000000001")
	if h.out() != "000000000001\n" {
		t.Errorf("rm = %q", h.out())
	}
	if code := h.run("template", "rm", "a", "b"); code != 125 || strings.Count(h.errs(), "not found") != 2 {
		t.Errorf("rm of two missing templates: exit %d, %q", code, h.errs())
	}
	reqs := h.srv.RequestsTo("DELETE", "/v1/templates/a")
	if len(reqs) != 1 {
		t.Errorf("delete requests = %d", len(reqs))
	}
	if _, err := url.ParseQuery(reqs[0].Query); err != nil {
		t.Error(err)
	}
}

// A template with more than one name has one row for each name.
func TestTemplateLsNames(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Templates = []api.Template{
		{Id: "000000000001", Ref: "docker.io/library/app:2", Refs: &[]string{"docker.io/library/app:2", "docker.io/library/app:1\x1b[2J"}},
		// An earlier daemon gives no refs.
		{Id: "000000000002", Ref: "docker.io/library/tools:1"},
	}
	h.srv.Unlock()
	h.mustRun(0, "template", "ls")
	// The last row has the size of the whole store.
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[4], "total ") {
		t.Fatalf("ls = %q", h.out())
	}
	for i, want := range [][2]string{{"000000000001", "docker.io/library/app:2"}, {"000000000001", "docker.io/library/app:1"}, {"000000000002", "docker.io/library/tools:1"}} {
		if f := strings.Fields(lines[i+1]); len(f) < 2 || f[0] != want[0] || !strings.HasPrefix(f[1], want[1]) {
			t.Errorf("row %d = %q", i+1, lines[i+1])
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("ls shows a control character: %q", h.out())
	}
	h.mustRun(0, "template", "ls", "-q")
	if n := strings.Count(h.out(), "\n"); n != 3 || !strings.HasPrefix(h.out(), "docker.io/library/app:2\ndocker.io/library/app:1") {
		t.Errorf("ls -q = %q", h.out())
	}
}

// The local daemon does not know the current folder of the CLI, so the CLI
// sends an absolute path.
func TestTemplateRelativePath(t *testing.T) {
	h := newHarness(t)
	h.workspace("out")
	dir, tar := filepath.Join(h.wd, "out"), filepath.Join(h.wd, "image.tar")
	if err := os.WriteFile(tar, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{"docker-archive:image.tar", "docker-archive:" + tar},
		{"docker-archive:./image.tar", "docker-archive:" + tar},
		{"docker-archive:" + tar, "docker-archive:" + tar},
		{"oci-layout:out", "oci-layout:" + dir},
		{"oci-layout:./out:1", "oci-layout:" + dir + ":1"},
		{"ubuntu:24.04", "ubuntu:24.04"},
	} {
		h.mustRun(0, "template", "pull", tc.in)
		h.srv.Lock()
		got := h.srv.Pulls[len(h.srv.Pulls)-1]
		h.srv.Unlock()
		if got != tc.want {
			t.Errorf("pull %s sends %q, want %q", tc.in, got, tc.want)
		}
	}
	h.mustRun(0, "create", "shell", "--mode", "mountless", "--name", "s1", "--no-start", "--template", "oci-layout:./out:1")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Template == nil || *req.Template != "oci-layout:"+dir+":1" {
		t.Errorf("create template = %v", str(req.Template))
	}
}

// TestTemplateLsShared checks that the sizes of ls add up: SHARED is the part
// of SIZE that other templates use, and the last line counts it one time.
func TestTemplateLsShared(t *testing.T) {
	h := newHarness(t)
	const mib = int64(1) << 20
	tpl := func(id string, disk int64, shares ...api.TemplateShare) api.Template {
		tp := api.Template{Id: id, Ref: "example.com/" + id + ":1", Digest: "sha256:" + id, PulledAt: time.Now(), DiskBytes: &disk}
		var n int64
		for _, s := range shares {
			n += s.Bytes
		}
		tp.SharedBytes, tp.Shares = &n, &shares
		return tp
	}
	base := api.TemplateShare{Id: "s1", Bytes: 700 * mib}
	h.srv.Lock()
	h.srv.Templates = []api.Template{tpl("one", 800*mib, base), tpl("two", 750*mib, base), tpl("three", 10*mib)}
	h.srv.Unlock()
	h.mustRun(0, "template", "ls")
	var got []string
	for l := range strings.Lines(h.out()) {
		got = append(got, strings.Join(strings.Fields(l), " "))
	}
	want := []string{
		"ID REFERENCE AGENT VERSION SIZE SHARED PULLED IN USE",
		"one example.com/one:1 - - 800.0 MiB 700.0 MiB",
		"two example.com/two:1 - - 750.0 MiB 700.0 MiB",
		"three example.com/three:1 - - 10.0 MiB 0 B",
		"total - - - 860.0 MiB 700.0 MiB",
	}
	if !slices.EqualFunc(got, want, strings.HasPrefix) {
		t.Errorf("ls = %q, want lines that start with %q", got, want)
	}
	h.srv.Lock()
	h.srv.Templates[1].SignedBy = &[]string{"SHA256:abc"}
	h.srv.Unlock()
	h.mustRun(0, "template", "ls")
	if ls := strings.Split(h.out(), "\n"); !strings.HasSuffix(ls[0], "SIGNED BY") || !strings.HasSuffix(ls[2], "SHA256:abc") {
		t.Errorf("ls = %q", ls)
	}
	h.mustRun(0, "template", "ls", "-q")
	if strings.Contains(h.out(), "total") {
		t.Errorf("ls -q = %q", h.out())
	}
}

// TestTemplateLsDocs checks that the example of ls in docs/templates.md is
// the output of ls. The sizes are the ones of a gVisor host with the Codex
// and Claude Code templates on the default base template.
func TestTemplateLsDocs(t *testing.T) {
	h := newHarness(t)
	tpl := func(name, id, agent, version string, disk int64, age time.Duration, use bool) api.Template {
		base := api.TemplateShare{Id: "s1", Bytes: 1252527706}
		return api.Template{
			Id: id, Ref: "sandpit.invalid/" + name + ":" + id, Digest: "sha256:" + id, InUse: use,
			Agent: &agent, AgentVersion: &version, PulledAt: time.Now().Add(-age - time.Minute),
			DiskBytes: &disk, SharedBytes: &base.Bytes, Shares: &[]api.TemplateShare{base},
		}
	}
	h.srv.Lock()
	h.srv.Templates = []api.Template{
		tpl("codex", "3f9a1c2b7d4e", "codex", "0.172.0", 1881563988, time.Hour, false),
		tpl("claude-code", "a81c55e0f2d9", "claude", "2.1.332", 1849967302, 2*time.Hour, true),
	}
	h.srv.Unlock()
	h.mustRun(0, "template", "ls")
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "templates.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "$ sandpit template ls\n" + h.out(); !strings.Contains(string(doc), want) {
		t.Errorf("docs/templates.md does not have this example:\n%s", want)
	}
}

// saveOps returns the template save operations of the fake, by ID.
func saveOps(h *harness) []api.Operation {
	h.srv.Lock()
	defer h.srv.Unlock()
	var out []api.Operation
	for _, op := range h.srv.Operations {
		if op.Kind == api.OperationKindTemplateSave {
			out = append(out, *op)
		}
	}
	slices.SortFunc(out, func(a, b api.Operation) int { return strings.Compare(a.Id, b.Id) })
	return out
}

// saves returns the template save requests that the fake accepted.
func saves(h *harness) []api.TemplateSave {
	h.srv.Lock()
	defer h.srv.Unlock()
	return slices.Clone(h.srv.Saves)
}

func TestTemplateSave(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped,
		Template: api.TemplateRef{Ref: "docker.io/library/alpine:3.22", Digest: ptr("sha256:" + strings.Repeat("ab", 32))}})
	h.mustRun(0, "template", "save", "box", "my-template:1")
	want := "Saved my-template:1 (template 0000000000" // the ID of the fake
	if out := h.out(); !strings.HasPrefix(out, want) || !strings.HasSuffix(out, ", sha256:"+strings.Repeat("cd", 32)+", 2.0 MiB).\n") {
		t.Errorf("output = %q", out)
	}
	if errs := h.errs(); !strings.Contains(errs, "Saving sandbox box as my-template:1...") || !strings.Contains(errs, "save: step 1") {
		t.Errorf("stderr = %q", errs)
	}
	// The request has only the fields that the user set.
	reqs := h.srv.RequestsTo("POST", "/v1/templates/save")
	if len(reqs) != 1 || strings.TrimSpace(string(reqs[0].Body)) != `{"ref":"my-template:1","sandbox":"box"}` {
		t.Fatalf("save requests = %+v", reqs)
	}
	if reqs[0].Header.Get("Idempotency-Key") == "" {
		t.Error("the save has no Idempotency-Key")
	}
	h.srv.Lock()
	var found bool
	for _, tp := range h.srv.Templates {
		found = found || tp.Ref == "docker.io/library/my-template:1"
	}
	h.srv.Unlock()
	if !found {
		t.Error("the new template is not in the template list")
	}

	// The flags, -q and a running sandbox with --stop.
	h.srv.AddSandbox(api.Sandbox{Name: "clean", Agent: "shell", Mode: api.Mountless})
	h.mustRun(0, "-q", "template", "save", "--stop", "--include-workspace", "--exclude", "~/.cache", "--exclude=/var/cache/apt", "clean", "tools:2")
	if h.out() != "tools:2\n" {
		t.Errorf("-q output = %q", h.out())
	}
	if strings.Contains(h.errs(), "Saving") || strings.Contains(h.errs(), "step 1") {
		t.Errorf("-q shows the progress: %q", h.errs())
	}
	got := saves(h)
	if len(got) != 2 {
		t.Fatalf("saves = %+v", got)
	}
	s := got[1]
	if s.Sandbox != "clean" || s.Ref != "tools:2" || s.Stop == nil || !*s.Stop || s.IncludeWorkspace == nil || !*s.IncludeWorkspace ||
		s.Exclude == nil || !slices.Equal(*s.Exclude, []string{"~/.cache", "/var/cache/apt"}) {
		t.Errorf("save request = %+v", s)
	}

	// --format json shows the new template.
	h.mustRun(0, "--format", "json", "template", "save", "box", "my-template:2")
	var tpl api.Template
	if err := json.Unmarshal([]byte(h.out()), &tpl); err != nil || tpl.Ref != "docker.io/library/my-template:2" || tpl.Digest == "" {
		t.Errorf("json output = %q (%v)", h.out(), err)
	}
}

func TestTemplateSaveErrors(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.srv.AddSandbox(api.Sandbox{Name: "direct", Agent: "shell", State: api.SandboxStateStopped})

	// A running sandbox without --stop: the daemon refuses the save.
	if code := h.run("template", "save", "box", "my-template:1"); code != exitSandpit ||
		!strings.Contains(h.errs(), "Error: sandbox box is running") || !strings.Contains(h.errs(), "Hint: Stop it first, or use --stop.") {
		t.Errorf("running: exit %d, %q", code, h.errs())
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"template", "save", "nope", "t:1"}, "nope"},
		{[]string{"template", "save", "direct", "t:1", "--include-workspace"}, "Only a sandbox in mountless or clone mode"},
		{[]string{"template", "save", "direct", "t:1", "--exclude", "relative/path"}, "bad path to exclude"},
		{[]string{"template", "save", "direct", "sandpit.invalid/claude-code:1"}, "official template"},
		{[]string{"template", "save", "direct", "t@sha256:" + strings.Repeat("a", 64)}, "must not have a digest"},
	} {
		if code := h.run(tc.args...); code != exitSandpit || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, %q", tc.args, code, h.errs())
		}
	}
	// Usage errors: the CLI sends no save.
	for _, args := range [][]string{
		{"template", "save"},
		{"template", "save", "box"},
		{"template", "save", "box", "t:1", "more"},
		{"template", "save", "", "t:1"},
		{"template", "save", "box", " "},
		{"template", "save", "--nope", "box", "t:1"},
	} {
		if code := h.run(args...); code != exitSandpit || !strings.Contains(h.errs(), "--help") {
			t.Errorf("%q: exit %d, %q", args, code, h.errs())
		}
	}
	if n := len(saves(h)); n != 0 {
		t.Errorf("%d saves after refused requests", n)
	}

	// The operation fails: the error and its hint show, and no
	// template is made.
	h.srv.Lock()
	h.srv.FailSave = &api.Error{Code: "conflict", Message: "the disk of sandbox direct has secret material in 1 file: /home/agent/token.txt (placeholder of the github service)",
		Hint: ptr("Remove these files in the sandbox, or exclude them with --exclude PATH.")}
	before := len(h.srv.Templates)
	h.srv.Unlock()
	if code := h.run("template", "save", "direct", "t:1"); code != exitSandpit ||
		!strings.Contains(h.errs(), "Error: the disk of sandbox direct has secret material in 1 file: /home/agent/token.txt (placeholder of the github service)") ||
		!strings.Contains(h.errs(), "Hint: Remove these files in the sandbox, or exclude them with --exclude PATH.") {
		t.Errorf("failed save: exit %d, %q", code, h.errs())
	}
	if h.out() != "" {
		t.Errorf("failed save: stdout %q", h.out())
	}
	h.srv.Lock()
	after := len(h.srv.Templates)
	h.srv.Unlock()
	if after != before {
		t.Errorf("a failed save made a template")
	}
}

// The result shows only the warnings that the save adds to the sandbox.
func TestTemplateSaveWarnings(t *testing.T) {
	h := newHarness(t)
	sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped, Warnings: &[]string{"an old warning"}})
	h.srv.Lock()
	h.srv.OpPolls = 1 << 30
	h.srv.Unlock()
	done := make(chan int, 1)
	go func() { done <- h.run("template", "save", "box", "t:1") }()
	waitUntil(t, "the save starts", func() bool { return len(saveOps(h)) == 1 })
	h.srv.Lock()
	s := h.srv.Sandboxes[sb.Id]
	s.Warnings = &[]string{"an old warning", "The template does not have 1 entry that a template cannot hold, for example sockets and devices: /run/x.sock.\nsecond line"}
	h.srv.OpPolls = 1
	h.srv.Unlock()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d, %q", code, h.errs())
	}
	errs := h.errs()
	if strings.Contains(errs, "an old warning") {
		t.Errorf("the save shows an old warning: %q", errs)
	}
	if !strings.Contains(errs, `Warning: The template does not have 1 entry that a template cannot hold, for example sockets and devices: /run/x.sock.\nsecond line`) {
		t.Errorf("the save does not show its warning on one line: %q", errs)
	}
}

// Ctrl-C cancels the save on the daemon.
func TestTemplateSaveCancel(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped})
	h.srv.Lock()
	h.srv.OpPolls = 1 << 30
	h.srv.Unlock()
	done := make(chan int, 1)
	go func() { done <- h.run("template", "save", "box", "t:1") }()
	waitUntil(t, "the wait for the save", func() bool {
		ops := saveOps(h)
		return len(ops) == 1 && ops[0].State == api.OperationStateRunning
	})
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 130 || !strings.Contains(h.errs(), "Error: the template save was cancelled") ||
		!strings.Contains(h.errs(), "Cancelling the template save.") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	ops := saveOps(h)
	if len(ops) != 1 || ops[0].State != api.OperationStateFailed || !isCancelled(&ops[0]) {
		t.Fatalf("operations = %+v", ops)
	}
	if n := cancels(h, ops[0].Id); n != 1 {
		t.Errorf("%d cancels", n)
	}
	if h.out() != "" {
		t.Errorf("stdout = %q", h.out())
	}
	h.srv.Lock()
	for _, tp := range h.srv.Templates {
		if tp.Ref == "docker.io/library/t:1" {
			t.Errorf("a cancelled save made a template")
		}
	}
	h.srv.Unlock()
}

func TestSelectLayoutImage(t *testing.T) {
	const m = `"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + `","size":10`
	one := `{"schemaVersion":2,"manifests":[{` + m + `,"annotations":{"org.opencontainers.image.ref.name":"registry.example.com/a:1"}}]}`
	two := `{"schemaVersion":2,"manifests":[{` + m + `,"annotations":{"org.opencontainers.image.ref.name":"1"}},{` + m + `,"annotations":{"org.opencontainers.image.ref.name":"2","io.containerd.image.name":"registry.example.com/b:2"}}]}`
	for _, tc := range []struct {
		raw, tag string
		named    bool
		ref      string // the ref.name of the selected entry
		err      string
		needTag  bool
	}{
		{raw: one, named: true, ref: "registry.example.com/a:1"},
		{raw: one, tag: "1", named: true, ref: "registry.example.com/a:1"},
		{raw: two, tag: "1", named: false, ref: "1"},
		{raw: two, tag: "2", named: true, ref: "2"},
		{raw: two, err: "the layout has 2 images (tags: 1, 2)", needTag: true},
		{raw: two, tag: "3", err: `no image with the tag "3" (tags: 1, 2)`},
		{raw: `{"manifests":[]}`, err: "the layout has no images"},
		{raw: `not json`, err: "index.json is not valid JSON"},
		{raw: `{"manifests":[1]}`, err: "an entry that is not valid"},
		{raw: `{"manifests":[{"annotations":{"org.opencontainers.image.ref.name":"\u001b[31mred"}}]}`, tag: "x", err: `(tags: \x1b[31mred)`},
	} {
		out, named, err := selectLayoutImage([]byte(tc.raw), tc.tag)
		if tc.err != "" {
			var le *layoutError
			if err == nil || !strings.Contains(err.Error(), tc.err) || !errors.As(err, &le) || le.needTag != tc.needTag {
				t.Errorf("%s %q: error %v", tc.raw, tc.tag, err)
			}
			if err != nil && strings.ContainsRune(err.Error(), 0x1b) {
				t.Errorf("the error has a control character: %q", err)
			}
			continue
		}
		if err != nil || named != tc.named {
			t.Errorf("%s %q: named %v, error %v", tc.raw, tc.tag, named, err)
			continue
		}
		var idx struct {
			SchemaVersion int `json:"schemaVersion"`
			Manifests     []struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"manifests"`
		}
		if err := json.Unmarshal(out, &idx); err != nil || idx.SchemaVersion != 2 || len(idx.Manifests) != 1 || idx.Manifests[0].Annotations["org.opencontainers.image.ref.name"] != tc.ref {
			t.Errorf("%s %q: index %s, %v", tc.raw, tc.tag, out, err)
		}
	}
}

func TestSplitLayoutSpec(t *testing.T) {
	abs := func(p string) (string, error) { return p, nil }
	layout := hosttest.Path("/x/layout")
	tests := []struct{ in, path, tag string }{
		{layout, layout, ""},
		{layout + ":1", layout, "1"},
		{"/x:y/layout", "/x:y/layout", ""},
	}
	if runtime.GOOS != "windows" { // A name on Windows has no colon.
		colon := filepath.Join(t.TempDir(), "a:b")
		if err := os.Mkdir(colon, 0o755); err != nil {
			t.Fatal(err)
		}
		tests = append(tests, []struct{ in, path, tag string }{
			{colon, colon, ""},
			{colon + ":2", colon, "2"},
		}...)
	}
	for _, tc := range tests {
		if p, tag := splitLayoutSpec(tc.in, abs); p != tc.path || tag != tc.tag {
			t.Errorf("%q: %q %q, want %q %q", tc.in, p, tag, tc.path, tc.tag)
		}
	}
}

// FuzzSelectLayoutImage checks that selectLayoutImage never panics, that
// it selects one entry or fails, and that its errors are one clean line
// of limited size.
func FuzzSelectLayoutImage(f *testing.F) {
	f.Add([]byte(`{"schemaVersion":2,"manifests":[{"digest":"sha256:00","annotations":{"org.opencontainers.image.ref.name":"1"}}]}`), "")
	f.Add([]byte(`{"manifests":[{"annotations":{"org.opencontainers.image.ref.name":"a:1"}},{"annotations":{"org.opencontainers.image.ref.name":"b:1"}}]}`), "1")
	f.Add([]byte(`{"manifests":[{"annotations":{"io.containerd.image.name":"x/y:z"}}]}`), "z")
	f.Add([]byte(`{"manifests":[{}]}`), "\x1b[2J")
	f.Add([]byte(`{"manifests":null}`), "")
	f.Fuzz(func(t *testing.T, raw []byte, tag string) {
		out, _, err := selectLayoutImage(raw, tag)
		if err != nil {
			msg := err.Error()
			if len(msg) > 4096 || strings.ContainsAny(msg, "\n\r\x1b\x00") {
				t.Fatalf("error %q", msg)
			}
			return
		}
		var idx struct {
			Manifests []json.RawMessage `json:"manifests"`
		}
		if err := json.Unmarshal(out, &idx); err != nil || len(idx.Manifests) != 1 {
			t.Fatalf("index %s: %v", out, err)
		}
	})
}
