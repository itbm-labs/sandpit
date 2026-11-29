package cli

import (
	"archive/tar"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client/clienttest"
)

// builder is a fake builder sandbox: it records the commands, and "sh"
// (docker build and docker save) returns code.
type builder struct {
	mu   sync.Mutex
	cmds [][]string
	code int
}

func (b *builder) exec(x *clienttest.ExecIO) int {
	b.mu.Lock()
	b.cmds = append(b.cmds, append([]string{x.Exec.Sandbox, *x.Exec.Request.User}, x.Cmd...))
	code := b.code
	b.mu.Unlock()
	if len(x.Cmd) > 0 && x.Cmd[0] == "sh" {
		fmt.Fprintln(x.Stdout, "Step 1/2 : FROM ghcr.io/sandpit/base:1")
		if code != 0 {
			fmt.Fprintln(x.Stderr, "ERROR: failed to solve")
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

func buildSetup(t *testing.T, h *harness) (*builder, string) {
	t.Helper()
	b := &builder{}
	h.srv.Lock()
	h.srv.ExecFunc = b.exec
	h.srv.Templates = nil
	h.srv.Unlock()
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["sandpit-build:latest"],"Layers":[]}]`)
	ctx := h.workspace("app")
	for p, body := range map[string]string{"Dockerfile": "FROM ghcr.io/sandpit/base:1\n", "main.go": "package main\n"} {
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
	if create.Agent != "shell" || create.Mode == nil || *create.Mode != api.Mountless || create.Template == nil || *create.Template != defaultBaseTemplate ||
		create.Name == nil || !strings.HasPrefix(*create.Name, "sandpit-build-") || create.Workspace != nil {
		t.Fatalf("builder body = %+v", create)
	}
	name := *create.Name

	cmds := b.commands()
	if len(cmds) != 2 {
		t.Fatalf("commands = %q", cmds)
	}
	if strings.Join(cmds[0], " ") != name+" root mkdir -p /work /tmp/sandpit-build" {
		t.Errorf("first command = %q", cmds[0])
	}
	sh := cmds[1]
	if sh[0] != name || sh[1] != "root" || sh[2] != "sh" || sh[3] != "-c" || strings.Join(sh[5:], " ") != "sh my-tools:1 /work/Dockerfile --build-arg GO=1.27" {
		t.Errorf("build command = %q", sh)
	}
	if !strings.Contains(sh[4], `docker build -t "$tag" -f "$file" "$@" /work`) || strings.Contains(sh[4], "my-tools") {
		t.Errorf("script = %q", sh[4])
	}

	h.srv.Lock()
	puts := append([]clienttest.PutFiles(nil), h.srv.Puts...)
	pulls := append([]string(nil), h.srv.Pulls...)
	left := len(h.srv.Sandboxes)
	h.srv.Unlock()
	if len(puts) != 1 || puts[0].Path != "/work" || strings.Join(tarNames(t, puts[0].Tar), ",") != "Dockerfile=FROM ghcr.io/sandpit/base:1\n,main.go=package main\n" {
		t.Errorf("puts = %+v", puts)
	}
	if len(pulls) != 1 || !strings.HasPrefix(pulls[0], "docker-archive:") || filepath.Base(pulls[0]) != "image.tar" {
		t.Fatalf("pulls = %q", pulls)
	}
	if _, err := os.Stat(strings.TrimPrefix(pulls[0], "docker-archive:")); !os.IsNotExist(err) {
		t.Errorf("the temporary archive stays: %v", err)
	}
	if left != 0 {
		t.Errorf("the builder sandbox stays")
	}
	dels := h.srv.RequestsTo("DELETE", "/v1/sandboxes/"+name)
	if len(dels) != 1 || !strings.Contains(dels[0].Query, "force=true") {
		t.Errorf("delete requests = %+v", dels)
	}
	if !strings.HasPrefix(h.out(), "Built my-tools:1 (template 000000000001, sha256:") {
		t.Errorf("output = %q", h.out())
	}
	if !strings.Contains(h.errs(), "Step 1/2 : FROM ghcr.io/sandpit/base:1") {
		t.Errorf("the build output is not on stderr: %q", h.errs())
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
	if len(cmds) != 2 || cmds[1][6] != "sandpit-build:latest" || cmds[1][7] != "/tmp/sandpit-build/Dockerfile" {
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
		`[{"Config":"c.json","RepoTags":["my-tools:1","ghcr.io/sandpit/base:1"],"Layers":[]}]`,
		`[{"Config":"c.json","RepoTags":["ghcr.io/sandpit/base:1"],"Layers":[]}]`,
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
	h.srv.Lock()
	pulls := len(h.srv.Pulls)
	h.srv.Unlock()
	if pulls != 0 {
		t.Fatalf("%d imports of a foreign archive", pulls)
	}
	// The same tag in another form is the tag of the build.
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["docker.io/library/my-tools:1"],"Layers":[]}]`)
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
}

func TestTemplateBuildFails(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	b.code = 2
	code := h.run("template", "build", "app")
	if code != 1 || !strings.Contains(h.errs(), "Error: docker build failed with exit code 2") || !strings.Contains(h.errs(), "--keep") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	h.srv.Lock()
	n, pulls := len(h.srv.Sandboxes), len(h.srv.Pulls)
	h.srv.Unlock()
	if n != 0 || pulls != 0 {
		t.Errorf("after a failed build: %d sandboxes, %d pulls", n, pulls)
	}

	code = h.run("template", "build", "--keep", "app")
	if code != 1 || !strings.Contains(h.errs(), "The builder sandbox sandpit-build-") {
		t.Errorf("--keep: exit %d, stderr %q", code, h.errs())
	}
	h.srv.Lock()
	n = len(h.srv.Sandboxes)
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
		if code := h.run(args...); code != 1 {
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
