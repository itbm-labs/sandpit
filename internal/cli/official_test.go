package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// fakeStore is a template folder of the daemon with one image: the base
// image.
type fakeStore struct {
	dir      string
	manifest string // the digest of the manifest
	config   string
	layer    string
	raw      []byte
}

// writeBlob writes a blob into the store and returns its digest.
func (s *fakeStore) writeBlob(t *testing.T, data []byte) string {
	t.Helper()
	sum := sha256.Sum256(data)
	d := "sha256:" + hex.EncodeToString(sum[:])
	p := filepath.Join(s.dir, "layout", "blobs", "sha256", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

func newFakeStore(t *testing.T) *fakeStore {
	t.Helper()
	s := &fakeStore{dir: t.TempDir()}
	cfg := []byte(`{"architecture":"amd64","os":"linux"}`)
	layer := []byte("the layer of the base image")
	s.config = s.writeBlob(t, cfg)
	s.layer = s.writeBlob(t, layer)
	s.raw = []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},`+
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":%q,"size":%d}]}`,
		s.config, len(cfg), s.layer, len(layer)))
	s.manifest = s.writeBlob(t, s.raw)
	return s
}

// officialHost sets up a fake host that has the base image base, and no
// official agent template. The policy allows all hosts. The builder makes
// an image with the tag tag.
func officialHost(t *testing.T, h *harness, base, tag string) (*builder, *fakeStore) {
	t.Helper()
	st := newFakeStore(t)
	b := &builder{}
	h.srv.Lock()
	h.srv.ExecFunc = b.exec
	h.srv.Templates = []api.Template{{Id: "0ba5e0000001", Ref: base, Digest: st.manifest, SizeBytes: 1 << 30}}
	h.srv.Info.Paths = map[string]string{"socket": h.srv.Socket, "templates": st.dir}
	h.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionAllow, Reason: "a rule matches"}
	h.srv.Unlock()
	setBuiltImage(t, h, fmt.Sprintf(`[{"Config":"c.json","RepoTags":[%q],"Layers":[]}]`, tag))
	return b, st
}

func mustOfficialRef(t *testing.T, tmpl, base string) string {
	t.Helper()
	ref, err := officialtemplates.RefFor(tmpl, base)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// record returns the records of the fake: the puts, the pulls and the
// policy checks.
func record(t *testing.T, h *harness) (puts []clienttest.PutFiles, pulls []string, checks []string) {
	t.Helper()
	h.srv.Lock()
	puts = append(puts, h.srv.Puts...)
	pulls = append(pulls, h.srv.Pulls...)
	h.srv.Unlock()
	for _, r := range h.srv.RequestsTo("POST", "/v1/policy/check") {
		var req api.PolicyCheckRequest
		if err := json.Unmarshal(r.Body, &req); err != nil || req.Host == nil || req.Port == nil {
			t.Fatalf("policy check %s: %v", r.Body, err)
		}
		checks = append(checks, fmt.Sprintf("%s:%d", *req.Host, *req.Port))
	}
	return puts, pulls, checks
}

// builderCreates returns the bodies of the creates of builder sandboxes.
func builderCreates(t *testing.T, h *harness) []api.SandboxCreate {
	t.Helper()
	var out []api.SandboxCreate
	for _, r := range h.srv.RequestsTo("POST", "/v1/sandboxes") {
		var c api.SandboxCreate
		if err := json.Unmarshal(r.Body, &c); err != nil {
			t.Fatal(err)
		}
		if c.Builder != nil {
			out = append(out, c)
		}
	}
	return out
}

// template build --official with a name builds the Dockerfile of the
// template in a builder sandbox.
func TestOfficialBuilder(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	b, st := officialHost(t, h, base, "my-claude:1")

	h.mustRun(0, "template", "build", "--official", "claude-code", "-t", "my-claude:1")
	for _, want := range []string{
		"Building the claude-code template.\n",
		"Copying the base image ghcr.io/itbm-labs/sandpit/base:1-docker from the template store into the builder...\n",
		"Building my-claude:1...\n",
		"Importing my-claude:1 (2.0 KiB)...\n",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	if !strings.HasPrefix(h.out(), "Built my-claude:1 (template 000000000002, ") {
		t.Errorf("output = %q", h.out())
	}

	// The builder sandbox runs from the base image, which has Docker.
	bc := builderCreates(t, h)
	if len(bc) != 1 || bc[0].Agent != "shell" || bc[0].Template == nil || *bc[0].Template != "ghcr.io/itbm-labs/sandpit/base:1-docker" {
		t.Fatalf("builder creates = %+v", bc)
	}
	name := builderName(t, h)

	// The commands: mkdir, then the bake target.
	cmds := b.commands()
	if len(cmds) != 2 || strings.Join(cmds[0], " ") != name+" root mkdir -p /work" {
		t.Fatalf("commands = %q", cmds)
	}
	sh := cmds[1]
	want := []string{name, "root", "sh", "-c", bakeScript, "sh", "claude-code", "my-claude:1", "oci-layout://sandpit-base@" + st.manifest, "linux/amd64"}
	if !slices.Equal(sh, want) {
		t.Errorf("build command = %q\nwant %q", sh, want)
	}

	// The build files and the base image layout.
	puts, pulls, checks := record(t, h)
	if len(puts) != 2 || puts[0].Path != "/work" || puts[1].Path != "/work" {
		t.Fatalf("puts = %+v", puts)
	}
	claude, ok := officialtemplates.Lookup("claude-code")
	if !ok {
		t.Fatal("no template claude-code")
	}
	files, err := claude.Files()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range tarNames(t, puts[0].Tar) {
		if k, v, ok := strings.Cut(n, "="); ok {
			if string(files[k]) != v {
				t.Errorf("%s has other content", k)
			}
			names = append(names, k)
		}
	}
	if !slices.Equal(names, []string{"templates/claude-code/Dockerfile", "templates/docker-bake.hcl"}) {
		t.Errorf("build files = %q", names)
	}
	layout := tarNames(t, puts[1].Tar)
	index := fmt.Sprintf(`sandpit-base/index.json={"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":%q,"size":%d}],"mediaType":"application/vnd.oci.image.index.v1+json","schemaVersion":2}`, st.manifest, len(st.raw))
	wantLayout := []string{
		"sandpit-base/", "sandpit-base/blobs/", "sandpit-base/blobs/sha256/",
		`sandpit-base/oci-layout={"imageLayoutVersion":"1.0.0"}`,
		index,
		"sandpit-base/blobs/sha256/" + strings.TrimPrefix(st.manifest, "sha256:") + "=" + string(st.raw),
		"sandpit-base/blobs/sha256/" + strings.TrimPrefix(st.config, "sha256:") + `={"architecture":"amd64","os":"linux"}`,
		"sandpit-base/blobs/sha256/" + strings.TrimPrefix(st.layer, "sha256:") + "=the layer of the base image",
	}
	if !slices.Equal(layout, wantLayout) {
		t.Errorf("layout = %q\nwant %q", layout, wantLayout)
	}
	if imports := h.srv.Imports(); len(pulls) != 0 || len(imports) != 1 || imports[0].Tag != "my-claude:1" || imports[0].Format != api.ImportTemplateParamsFormatDockerArchive {
		t.Errorf("pulls = %q, imports = %+v", pulls, imports)
	}
	wantChecks := append(officialtemplates.FrontendHosts(), "registry.npmjs.org:443")
	if !slices.Equal(checks, wantChecks) {
		t.Errorf("policy checks = %q, want %q", checks, wantChecks)
	}

	// template ls shows the built template.
	h.mustRun(0, "template", "ls", "-q")
	if !strings.Contains(h.out(), "my-claude:1\n") {
		t.Errorf("ls = %q", h.out())
	}
}

// The daemon makes the official template of a new sandbox. run and create
// send only the create, also when the host does not have the template.
func TestCreateBuildsNothing(t *testing.T) {
	base := officialtemplates.DefaultBaseImage()
	for name, args := range map[string][]string{
		"create":   {"create", "claude", "--mode", "mountless", "--name", "c1", "--no-start"},
		"template": {"create", "claude", "--mode", "mountless", "--name", "c1", "--no-start", "--template", mustOfficialRef(t, "claude-code", base)},
		"run":      {"run", "claude", "-d"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			b, _ := officialHost(t, h, base, "x:1")
			h.wd = h.workspace("proj")
			h.mustRun(0, args...)
			_, pulls, checks := record(t, h)
			if len(b.commands()) != 0 || len(builderCreates(t, h)) != 0 || len(h.srv.Imports()) != 0 || len(pulls) != 0 || len(checks) != 0 {
				t.Errorf("the command makes a template: pulls %q, checks %q, stderr %q", pulls, checks, h.errs())
			}
			for _, p := range []string{"/v1/system/settings", "/v1/templates"} {
				if n := len(h.srv.RequestsTo("GET", p)); n != 0 {
					t.Errorf("%d requests to %s", n, p)
				}
			}
			var got api.SandboxCreate
			h.body("POST", "/v1/sandboxes", &got)
			if got.Agent != "claude" || (got.Template != nil) != (name == "template") {
				t.Errorf("create body = %+v", got)
			}
		})
	}
}

// The CLI does not change the network policy. It names the hosts that the
// build needs.
func TestOfficialBuilderPolicyDenies(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	b, _ := officialHost(t, h, base, "my-codex:1")
	build := []string{"template", "build", "--official", "codex", "-t", "my-codex:1"}
	h.srv.Lock()
	h.srv.CheckResult = nil
	h.srv.Rules = []api.PolicyRule{{Id: "r-0001", Decision: api.RuleDecisionAllow, Hosts: []string{"registry-1.docker.io", "auth.docker.io"}}}
	h.srv.Unlock()
	h.mustRun(125, build...)
	for _, want := range []string{
		"Error: the network policy does not allow production.cloudflare.docker.com:443, production.cloudfront.docker.com:443, registry.npmjs.org:443, which the build of the codex template needs\n",
		"Hint: Allow the hosts, then run the command again: sandpit policy allow network production.cloudflare.docker.com:443 production.cloudfront.docker.com:443 registry.npmjs.org:443\n",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	if len(b.commands()) != 0 || len(h.srv.RequestsTo("POST", "/v1/sandboxes")) != 0 {
		t.Errorf("the command made a sandbox")
	}
	if len(h.srv.RequestsTo("POST", "/v1/policy/rules")) != 0 {
		t.Errorf("the command changed the policy")
	}

	// An approval rule gives a line, and the build goes on.
	h.srv.Lock()
	h.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionAsk}
	h.srv.Unlock()
	h.mustRun(0, build...)
	if !strings.Contains(h.errs(), "The network policy asks before it allows registry-1.docker.io:443") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// When the CLI cannot read the template store, the build downloads the
// base image again, after a check of its registry.
func TestOfficialBuilderBaseFallback(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	build := []string{"template", "build", "--official", "gemini", "-t", "my-gemini:1"}
	b, st := officialHost(t, h, base, "my-gemini:1")
	// The store does not have the layer.
	if err := os.Remove(filepath.Join(st.dir, "layout", "blobs", "sha256", strings.TrimPrefix(st.layer, "sha256:"))); err != nil {
		t.Fatal(err)
	}
	h.srv.Lock()
	h.srv.CheckResult = nil
	h.srv.Rules = []api.PolicyRule{{Id: "r-0001", Decision: api.RuleDecisionAllow, Hosts: []string{
		"registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com", "production.cloudfront.docker.com", "registry.npmjs.org"}}}
	h.srv.Unlock()
	h.mustRun(125, build...)
	for _, want := range []string{
		"The build downloads the base image ghcr.io/itbm-labs/sandpit/base:1-docker again: the CLI cannot read the template store: " + strings.TrimSuffix(syscall.ENOENT.Error(), ".") + ".\n",
		"Error: the network policy does not allow ghcr.io:443, pkg-containers.githubusercontent.com:443, which the download of the base image needs\n",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	// The builder sandbox is gone.
	h.srv.Lock()
	left := len(h.srv.Sandboxes)
	h.srv.Unlock()
	if left != 0 {
		t.Errorf("%d sandboxes stay", left)
	}

	h.srv.Lock()
	h.srv.Rules[0].Hosts = append(h.srv.Rules[0].Hosts, "ghcr.io", "pkg-containers.githubusercontent.com")
	h.srv.Unlock()
	h.mustRun(0, build...)
	// The first build stopped after the mkdir.
	cmds := b.commands()
	if len(cmds) != 3 || cmds[2][8] != "docker-image://"+base {
		t.Errorf("commands = %q", cmds)
	}

	// With no template folder, the same.
	h2 := newHarness(t)
	b2, _ := officialHost(t, h2, base, "my-gemini:1")
	h2.srv.Lock()
	delete(h2.srv.Info.Paths, "templates")
	h2.srv.Unlock()
	h2.mustRun(0, build...)
	if !strings.Contains(h2.errs(), "again: the daemon does not name its template folder.") {
		t.Errorf("stderr = %q", h2.errs())
	}
	if cmds := b2.commands(); len(cmds) != 2 || cmds[1][8] != "docker-image://"+base {
		t.Errorf("commands = %q", cmds)
	}
}

// A store with a bad manifest gives the fallback too.
func TestOfficialBuilderBadStore(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, st *fakeStore){
		"manifest digest": func(t *testing.T, st *fakeStore) {
			p := filepath.Join(st.dir, "layout", "blobs", "sha256", strings.TrimPrefix(st.manifest, "sha256:"))
			if err := os.WriteFile(p, []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"layer size": func(t *testing.T, st *fakeStore) {
			p := filepath.Join(st.dir, "layout", "blobs", "sha256", strings.TrimPrefix(st.layer, "sha256:"))
			if err := os.WriteFile(p, []byte("short"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			base := officialtemplates.DefaultBaseImage()
			b, st := officialHost(t, h, base, "my-opencode:1")
			change(t, st)
			h.mustRun(0, "template", "build", "--official", "opencode", "-t", "my-opencode:1")
			if !strings.Contains(h.errs(), "The build downloads the base image ghcr.io/itbm-labs/sandpit/base:1-docker again: ") {
				t.Errorf("stderr = %q", h.errs())
			}
			if cmds := b.commands(); len(cmds) != 2 || cmds[1][8] != "docker-image://"+base {
				t.Errorf("commands = %q", cmds)
			}
		})
	}
}

// templates.base_image changes the base image of the build and the name of
// the template.
func TestOfficialBaseSetting(t *testing.T) {
	h := newHarness(t)
	base := "registry.example.com/sandpit/base:7"
	ref := mustOfficialRef(t, "claude-code", base)
	if ref == mustOfficialRef(t, "claude-code", officialtemplates.DefaultBaseImage()) {
		t.Fatal("the base image does not change the name")
	}
	b, st := officialHost(t, h, base, ref)
	h.srv.Lock()
	h.srv.Settings.TemplatesBaseImage = &base
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--official", "claude-code")
	if _, pulls, _ := record(t, h); !slices.Equal(pulls, []string{"claude@"}) || len(b.commands()) != 0 || !strings.HasPrefix(h.out(), "Built "+ref+" ") {
		t.Errorf("pulls = %q, stdout %q", pulls, h.out())
	}
	h.mustRun(0, "template", "build", "--official", "claude-code", "--base", base)
	if _, pulls, _ := record(t, h); !slices.Equal(pulls, []string{"claude@", "claude@" + base}) || len(b.commands()) != 0 {
		t.Errorf("pulls = %q", pulls)
	}
	h.mustRun(0, "template", "build", "--official", "claude-code", "--keep")
	bc := builderCreates(t, h)
	if len(bc) != 1 || *bc[0].Template != base {
		t.Fatalf("builder creates = %+v", bc)
	}
	if cmds := b.commands(); len(cmds) != 2 || cmds[1][7] != ref || cmds[1][8] != "oci-layout://sandpit-base@"+st.manifest {
		t.Errorf("commands = %q", cmds)
	}

	// template build uses the setting for the builder sandbox too.
	ctxDir := h.workspace("app")
	if err := os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte("FROM "+base+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
	if bc := builderCreates(t, h); len(bc) != 2 || *bc[1].Template != base {
		t.Fatalf("builder creates = %+v", bc)
	}

	// A bad value gives a warning and the defaults.
	h.srv.Lock()
	h.srv.Settings.TemplatesBaseImage = ptr("oci-layout:/x")
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
	if !strings.Contains(h.errs(), "Warning: the daemon gives a base image that is not valid: ") {
		t.Errorf("stderr = %q", h.errs())
	}
	if bc := builderCreates(t, h); len(bc) != 3 || *bc[2].Template != officialtemplates.BuilderImage("") {
		t.Fatalf("builder creates = %+v", bc)
	}
}

// template build --official also accepts the name of the agent.
func TestTemplateBuildOfficialAgent(t *testing.T) {
	h := newHarness(t)
	b, _ := officialHost(t, h, officialtemplates.DefaultBaseImage(), "my-claude:1")
	h.mustRun(0, "-q", "template", "build", "--official", "claude", "-t", "my-claude:1")
	if h.out() != "my-claude:1\n" {
		t.Errorf("output = %q", h.out())
	}
	if cmds := b.commands(); len(cmds) != 2 || cmds[1][6] != "claude-code" {
		t.Errorf("commands = %q", cmds)
	}
	if code := h.run("template", "build", "--official", "nope"); code != 125 || !strings.Contains(h.errs(), `unknown official template "nope"`) {
		t.Errorf("--official nope: exit %d, %q", code, h.errs())
	}
}

func TestTemplateBuildOfficial(t *testing.T) {
	base := officialtemplates.DefaultBaseImage()
	ref := mustOfficialRef(t, "kiro", base)
	h := newHarness(t)
	b, st := officialHost(t, h, base, ref)
	// The daemon makes the official template. The second time, the template
	// is up to date.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "Built " + ref + " (template 00000000000"},
		{[]string{"--base", base}, "The template " + ref + " is up to date (template 00000000000"},
	} {
		h.mustRun(0, append([]string{"template", "build", "--official", "kiro"}, tc.args...)...)
		if !strings.HasPrefix(h.out(), tc.want) || !strings.Contains(h.errs(), "Making the kiro template.\n") {
			t.Errorf("%q: output %q, stderr %q", tc.args, h.out(), h.errs())
		}
	}
	if _, pulls, checks := record(t, h); !slices.Equal(pulls, []string{"kiro@", "kiro@" + base}) || len(checks) != 0 || len(b.commands()) != 0 || len(builderCreates(t, h)) != 0 {
		t.Errorf("pulls %q, checks %q, commands %q", pulls, checks, b.commands())
	}

	// With --keep, the builder sandbox makes it.
	h.mustRun(0, "template", "build", "--official", "kiro", "--keep")
	cmds := b.commands()
	if len(cmds) != 2 || !slices.Equal(cmds[1][6:], []string{"kiro", ref, "oci-layout://sandpit-base@" + st.manifest, "linux/amd64"}) {
		t.Errorf("commands = %q", cmds)
	}
	if !strings.Contains(h.errs(), " stays. Remove it with: sandpit rm -f sandpit-build-") {
		t.Errorf("stderr = %q", h.errs())
	}

	// A custom template from the official Dockerfile.
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-kiro:1"],"Layers":[]}]`)
	h.mustRun(0, "-q", "template", "build", "--official", "kiro", "--build-arg", "KIRO_CLI_VERSION=9.9.9", "-t", "my-kiro:1")
	if h.out() != "my-kiro:1\n" {
		t.Errorf("-q output = %q", h.out())
	}
	cmds = b.commands()
	if len(cmds) != 4 || !slices.Equal(cmds[3][6:], []string{"kiro", "my-kiro:1", "oci-layout://sandpit-base@" + st.manifest, "linux/amd64", "--set", "kiro.args.KIRO_CLI_VERSION=9.9.9"}) {
		t.Errorf("commands = %q", cmds)
	}

	// Another base image: the store has no copy of it, and the daemon makes
	// only the templates of its own base image.
	other := "registry.example.com/sandpit/base:7"
	oref := mustOfficialRef(t, "kiro", other)
	setBuiltImage(t, h, fmt.Sprintf(`[{"Config":"c.json","RepoTags":[%q],"Layers":[]}]`, oref))
	h.mustRun(0, "-q", "template", "build", "--official", "kiro", "--base", other)
	if h.out() != oref+"\n" {
		t.Errorf("-q output = %q", h.out())
	}
	cmds = b.commands()
	if bc := builderCreates(t, h); len(bc) != 3 || *bc[2].Template != other {
		t.Errorf("builder creates = %+v", bc)
	}
	if len(cmds) != 6 || !slices.Equal(cmds[5][6:], []string{"kiro", oref, "docker-image://" + other, "linux/amd64"}) {
		t.Errorf("commands = %q", cmds)
	}
	if _, _, checks := record(t, h); !slices.Contains(checks, "registry.example.com:443") {
		t.Errorf("policy checks = %q", checks)
	}

	if err := os.WriteFile(filepath.Join(h.workspace("app"), "Dockerfile"), []byte("FROM "+base+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--official", "nope"}, `unknown official template "nope": use antigravity, claude-code, codex, copilot, cursor, docker-agent, droid, gemini, goose, grok, kiro, opencode, pi`},
		{[]string{"--official", "kiro", "-f", "Dockerfile"}, "--file does not work with --official"},
		{[]string{"--official", "kiro", "app"}, "sandpit template build takes no arguments"},
		{[]string{"--official", "kiro", "--build-arg", "X=1"}, "give it a name with -t"},
		{[]string{"--official", "kiro", "--build-arg", "1X=1", "-t", "a:1"}, `bad --build-arg "1X=1"`},
		{[]string{"--official", "kiro", "--build-arg", "BASE_IMAGE=x:1", "-t", "a:1"}, "use --base"},
		{[]string{"--official", "kiro", "--base", "oci-layout:/x"}, `bad --base "oci-layout:/x"`},
		{[]string{"--official", "kiro", "-t", "sandpit.invalid/kiro:1"}, "are for the official templates"},
		{[]string{"-t", "sandpit.invalid/x:1", "app"}, "are for the official templates"},
		{[]string{"-t", "docker", "app"}, `bad --tag "docker": docker is the name of a base template of Sandpit; give another name, such as my-template:1`},
		{[]string{"-t", "slim", "app"}, "slim is the name of a base template"},
		{[]string{"--official", "kiro", "-t", "full"}, "full is the name of a base template"},
	} {
		if code := h.run(append([]string{"template", "build"}, tc.args...)...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, code, h.errs())
		}
	}
	if n := len(b.commands()); n != 6 {
		t.Errorf("%d builder commands", n)
	}
}

// The failure of the daemon is the failure of the command.
func TestTemplateBuildOfficialFails(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.FailPull = &api.Error{Code: "unavailable", Message: "cannot make the official template kiro: no network", Hint: ptr("Check the network.")}
	h.srv.Unlock()
	h.mustRun(125, "template", "build", "--official", "kiro")
	if !strings.Contains(h.errs(), "Error: cannot make the official template kiro: no network\n") || !strings.Contains(h.errs(), "Hint: Check the network.\n") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// A daemon of an old version does not make the templates. The CLI tells the
// user to start the new version. A custom template still works.
func TestTemplateBuildOfficialOldDaemon(t *testing.T) {
	for name, tc := range map[string]struct {
		remote bool
		hint   string
	}{
		"local":  {hint: "sandpit daemon restart"},
		"remote": {remote: true, hint: "Install the Sandpit version of this CLI on the server"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			mustRun := h.mustRun
			if tc.remote {
				mh := newMappedHarness(t)
				h, mustRun = mh.harness, mh.mustRun
			}
			b, _ := officialHost(t, h, officialtemplates.DefaultBaseImage(), "my-kiro:1")
			h.srv.Lock()
			h.srv.Info.Features = nil
			h.srv.Info.Version = "0.0.9"
			h.srv.Unlock()
			mustRun(125, "template", "build", "--official", "kiro")
			if !strings.Contains(h.errs(), "the daemon has version 0.0.9, which cannot make the official templates") || !strings.Contains(h.errs(), tc.hint) {
				t.Errorf("stderr = %q", h.errs())
			}
			if _, pulls, _ := record(t, h); len(pulls) != 0 || len(b.commands()) != 0 {
				t.Errorf("pulls %q, commands %q", pulls, b.commands())
			}
			mustRun(0, "template", "build", "--official", "kiro", "-t", "my-kiro:1")
			if len(b.commands()) != 2 {
				t.Errorf("commands %q", b.commands())
			}
		})
	}
}

// A daemon of another version makes its own template, which has another
// name. The command shows the name that the daemon gives.
func TestTemplateBuildOfficialOtherVersion(t *testing.T) {
	h := newHarness(t)
	ref := officialtemplates.Registry + "/claude-code:0123456789ab"
	h.srv.Lock()
	h.srv.Info.Version = "0.0.9"
	h.srv.Agents[0].Template = &ref
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--official", "claude-code")
	if !strings.HasPrefix(h.out(), "Built "+ref+" ") {
		t.Errorf("stdout = %q", h.out())
	}
}

func TestParseStoreManifest(t *testing.T) {
	d := "sha256:" + strings.Repeat("a", 64)
	ok := fmt.Sprintf(`{"config":{"digest":%q,"size":2},"layers":[{"digest":%q,"size":3}]}`, d, d)
	if m, err := parseStoreManifest([]byte(ok)); err != nil || len(m.Layers) != 1 || m.Config.Size != 2 {
		t.Fatalf("parse = %+v, %v", m, err)
	}
	for _, raw := range []string{
		``,
		`[]`,
		`{"mediaType":"application/vnd.oci.image.index.v1+json"}`,
		fmt.Sprintf(`{"config":{"digest":"sha256:x","size":2},"layers":[{"digest":%q,"size":3}]}`, d),
		fmt.Sprintf(`{"config":{"digest":%q,"size":-1},"layers":[{"digest":%q,"size":3}]}`, d, d),
		fmt.Sprintf(`{"config":{"digest":%q,"size":2},"layers":[]}`, d),
		fmt.Sprintf(`{"config":{"digest":%q,"size":2},"layers":[{"digest":"sha256:%s","size":3}]}`, d, strings.Repeat("A", 64)),
		fmt.Sprintf(`{"config":{"digest":%q,"size":2},"layers":[{"digest":"sha512:%s","size":3}]}`, d, strings.Repeat("a", 64)),
		fmt.Sprintf(`{"config":{"digest":%q,"size":2},"layers":[{"digest":"sha256:../../%s","size":3}]}`, d, strings.Repeat("a", 58)),
		`{"config":{"digest":"` + d + `","size":2},"layers":[` + strings.Repeat(`{"digest":"`+d+`","size":3},`, maxStoreLayers) + `{"digest":"` + d + `","size":3}]}`,
		strings.Repeat(" ", maxStoreManifest+1),
	} {
		if _, err := parseStoreManifest([]byte(raw)); err == nil {
			t.Errorf("parse %.80q: no error", raw)
		}
	}
}

func FuzzStoreManifest(f *testing.F) {
	d := "sha256:" + strings.Repeat("a", 64)
	f.Add([]byte(fmt.Sprintf(`{"config":{"digest":%q,"size":2},"layers":[{"digest":%q,"size":3}]}`, d, d)))
	f.Add([]byte(`{"mediaType":"application/vnd.docker.distribution.manifest.v2+json","layers":[{}]}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m, err := parseStoreManifest(raw)
		if err != nil {
			return
		}
		// Each digest names a file in the blob folder, never a path.
		for _, b := range append([]storeDesc{m.Config}, m.Layers...) {
			h := strings.TrimPrefix(b.Digest, "sha256:")
			if !validDigest(b.Digest) || len(h) != 64 || strings.ContainsAny(h, "/.\\") || b.Size < 0 {
				t.Fatalf("bad descriptor %+v", b)
			}
		}
		if len(m.Layers) == 0 || len(m.Layers) > maxStoreLayers {
			t.Fatalf("%d layers", len(m.Layers))
		}
	})
}
