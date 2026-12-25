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

// firstUse sets up a fake host that has the base image base, and no
// official agent template. The policy allows all hosts. The builder makes
// an image with the tag tag.
func firstUse(t *testing.T, h *harness, base, tag string) (*builder, *fakeStore) {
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

// The first create of an agent builds its official template; the next
// create does not build it again.
func TestFirstUseBuildsOnce(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	ref := mustOfficialRef(t, "claude-code", base)
	b, st := firstUse(t, h, base, ref)

	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "c1", "--no-start")
	for _, want := range []string{
		"Building the claude-code template. This happens once for each Sandpit version and can take some minutes.\n",
		"Copying the base image ghcr.io/itbm-labs/sandpit/base:1 from the template store into the builder...\n",
		"Building " + ref + "...\n",
		"Importing " + ref + " (2.0 KiB)...\n",
		"Built " + ref + " (template 000000000002, 2.0 KiB).\n",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}

	// The builder sandbox runs from the base image.
	bc := builderCreates(t, h)
	if len(bc) != 1 || bc[0].Agent != "shell" || bc[0].Template == nil || *bc[0].Template != base {
		t.Fatalf("builder creates = %+v", bc)
	}
	name := builderName(t, h)

	// The commands: mkdir, then the bake target.
	cmds := b.commands()
	if len(cmds) != 2 || strings.Join(cmds[0], " ") != name+" root mkdir -p /work" {
		t.Fatalf("commands = %q", cmds)
	}
	sh := cmds[1]
	want := []string{name, "root", "sh", "-c", bakeScript, "sh", "claude-code", ref, "oci-layout://sandpit-base@" + st.manifest, "linux/amd64"}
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
	if imports := h.srv.Imports(); len(pulls) != 0 || len(imports) != 1 || imports[0].Tag != ref || imports[0].Format != api.ImportTemplateParamsFormatDockerArchive {
		t.Errorf("pulls = %q, imports = %+v", pulls, imports)
	}
	wantChecks := append(officialtemplates.FrontendHosts(), "registry.npmjs.org:443")
	if !slices.Equal(checks, wantChecks) {
		t.Errorf("policy checks = %q, want %q", checks, wantChecks)
	}

	// Then the sandbox.
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Agent != "claude" || got.Name == nil || *got.Name != "c1" || got.Template != nil {
		t.Errorf("create body = %+v", got)
	}

	// template ls shows the built template.
	h.mustRun(0, "template", "ls", "-q")
	if !strings.Contains(h.out(), ref+"\n") {
		t.Errorf("ls = %q", h.out())
	}

	// The next create does not build.
	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "c2", "--no-start")
	if strings.Contains(h.errs(), "Building") {
		t.Errorf("the second create builds: %q", h.errs())
	}
	if n := len(b.commands()); n != 2 {
		t.Errorf("%d builder commands", n)
	}
	if n := len(h.srv.Imports()); n != 1 {
		t.Errorf("%d imports", n)
	}
	if n := len(builderCreates(t, h)); n != 1 {
		t.Errorf("%d builder sandboxes", n)
	}
}

// run builds the template too.
func TestFirstUseRun(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	ref := mustOfficialRef(t, "kiro", base)
	b, _ := firstUse(t, h, base, ref)
	h.wd = h.workspace("proj")
	h.mustRun(0, "run", "kiro", "-d")
	if !strings.Contains(h.errs(), "Building the kiro template.") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n := len(b.commands()); n != 2 {
		t.Errorf("%d builder commands", n)
	}
	_, _, checks := record(t, h)
	if !slices.Contains(checks, "prod.download.cli.kiro.dev:443") || slices.Contains(checks, "registry.npmjs.org:443") {
		t.Errorf("policy checks = %q", checks)
	}
	// run attaches to the sandbox the next time, with no build.
	h.mustRun(0, "run", "kiro", "-d", "-q")
	if n := len(b.commands()); n != 2 {
		t.Errorf("%d builder commands", n)
	}
}

// The CLI does not change the network policy. It names the hosts that the
// build needs.
func TestFirstUsePolicyDenies(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	b, _ := firstUse(t, h, base, mustOfficialRef(t, "codex", base))
	h.srv.Lock()
	h.srv.CheckResult = nil
	h.srv.Rules = []api.PolicyRule{{Id: "r-0001", Decision: api.RuleDecisionAllow, Hosts: []string{"registry-1.docker.io", "auth.docker.io"}}}
	h.srv.Unlock()
	h.mustRun(1, "create", "codex", "--mode", "mountless", "--name", "c1")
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
	h.mustRun(0, "create", "codex", "--mode", "mountless", "--name", "c1", "--no-start")
	if !strings.Contains(h.errs(), "The network policy asks before it allows registry-1.docker.io:443") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// When the CLI cannot read the template store, the build downloads the
// base image again, after a check of its registry.
func TestFirstUseBaseFallback(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	ref := mustOfficialRef(t, "gemini", base)
	b, st := firstUse(t, h, base, ref)
	// The store does not have the layer.
	if err := os.Remove(filepath.Join(st.dir, "layout", "blobs", "sha256", strings.TrimPrefix(st.layer, "sha256:"))); err != nil {
		t.Fatal(err)
	}
	h.srv.Lock()
	h.srv.CheckResult = nil
	h.srv.Rules = []api.PolicyRule{{Id: "r-0001", Decision: api.RuleDecisionAllow, Hosts: []string{
		"registry-1.docker.io", "auth.docker.io", "production.cloudflare.docker.com", "production.cloudfront.docker.com", "registry.npmjs.org"}}}
	h.srv.Unlock()
	h.mustRun(1, "create", "gemini", "--mode", "mountless", "--name", "g1")
	for _, want := range []string{
		"The build downloads the base image ghcr.io/itbm-labs/sandpit/base:1 again: the CLI cannot read the template store: no such file or directory.\n",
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
	h.mustRun(0, "create", "gemini", "--mode", "mountless", "--name", "g1", "--no-start")
	// The first create stopped after the mkdir.
	cmds := b.commands()
	if len(cmds) != 3 || cmds[2][8] != "docker-image://"+base {
		t.Errorf("commands = %q", cmds)
	}

	// With no template folder, the same.
	h2 := newHarness(t)
	b2, _ := firstUse(t, h2, base, ref)
	h2.srv.Lock()
	delete(h2.srv.Info.Paths, "templates")
	h2.srv.Unlock()
	h2.mustRun(0, "create", "gemini", "--mode", "mountless", "--name", "g1", "--no-start")
	if !strings.Contains(h2.errs(), "again: the daemon does not name its template folder.") {
		t.Errorf("stderr = %q", h2.errs())
	}
	if cmds := b2.commands(); len(cmds) != 2 || cmds[1][8] != "docker-image://"+base {
		t.Errorf("commands = %q", cmds)
	}
}

// A store with a bad manifest gives the fallback too.
func TestFirstUseBadStore(t *testing.T) {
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
			b, st := firstUse(t, h, base, mustOfficialRef(t, "opencode", base))
			change(t, st)
			h.mustRun(0, "create", "opencode", "--mode", "mountless", "--name", "o1", "--no-start")
			if !strings.Contains(h.errs(), "The build downloads the base image ghcr.io/itbm-labs/sandpit/base:1 again: ") {
				t.Errorf("stderr = %q", h.errs())
			}
			if cmds := b.commands(); len(cmds) != 2 || cmds[1][8] != "docker-image://"+base {
				t.Errorf("commands = %q", cmds)
			}
		})
	}
}

// The CLI builds only the official template of this version and base
// image, and only for a new sandbox.
func TestFirstUseSkips(t *testing.T) {
	base := officialtemplates.DefaultBaseImage()
	stale := officialtemplates.Registry + "/claude-code:000000000000"
	for name, tc := range map[string]struct {
		args   []string
		agents map[string]string
		setup  func(h *harness)
		// noInfo: the CLI needs no system information of the daemon.
		noInfo bool
	}{
		"template":     {args: []string{"--template", "registry.example.com/team/claude:1"}, noInfo: true},
		"stale name":   {args: []string{"--template", stale}},
		"agents":       {agents: map[string]string{"claude": "registry.example.com/team/claude:1"}},
		"stale agents": {agents: map[string]string{"claude": stale}},
		"exists": {setup: func(h *harness) {
			h.srv.AddSandbox(api.Sandbox{Name: "c1", Agent: "claude", Mode: api.Mountless})
		}, noInfo: true},
		"built": {setup: func(h *harness) {
			h.srv.Lock()
			h.srv.Templates = append(h.srv.Templates, api.Template{Id: "0fc1a1000001", Ref: mustOfficialRef(h.t, "claude-code", base), Digest: "sha256:" + strings.Repeat("cd", 32)})
			h.srv.Unlock()
		}},
		// The template has a second, newer name.
		"other name": {setup: func(h *harness) {
			ref := mustOfficialRef(h.t, "claude-code", base)
			h.srv.Lock()
			h.srv.Templates = append(h.srv.Templates, api.Template{Id: "0fc1a1000001", Ref: "docker.io/library/mine:1", Refs: &[]string{"docker.io/library/mine:1", ref}, Digest: "sha256:" + strings.Repeat("cd", 32)})
			h.srv.Unlock()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			b, _ := firstUse(t, h, base, mustOfficialRef(t, "claude-code", base))
			if tc.agents != nil {
				// The CLI reads the agents setting from the API, not from
				// the settings file of the daemon.
				h.srv.Lock()
				h.srv.Settings.Agents = &tc.agents
				h.srv.Unlock()
			}
			if tc.setup != nil {
				tc.setup(h)
			}
			h.mustRun(0, append([]string{"create", "claude", "--mode", "mountless", "--name", "c1", "--no-start"}, tc.args...)...)
			if len(b.commands()) != 0 || len(builderCreates(t, h)) != 0 || strings.Contains(h.errs(), "Building") {
				t.Errorf("the create builds: %q", h.errs())
			}
			if n := len(h.srv.RequestsTo("GET", "/v1/system/info")); tc.noInfo && n != 0 {
				t.Errorf("%d system info requests", n)
			}
		})
	}

	// The shell agent uses the base image.
	h := newHarness(t)
	b, _ := firstUse(t, h, base, "x:1")
	h.mustRun(0, "create", "shell", "--mode", "mountless", "--name", "s1", "--no-start")
	if len(b.commands()) != 0 {
		t.Errorf("the shell create builds")
	}
}

// templates.base_image changes the base image of the build and the name of
// the template.
func TestFirstUseBaseSetting(t *testing.T) {
	h := newHarness(t)
	base := "registry.example.com/sandpit/base:7"
	ref := mustOfficialRef(t, "claude-code", base)
	if ref == mustOfficialRef(t, "claude-code", officialtemplates.DefaultBaseImage()) {
		t.Fatal("the base image does not change the name")
	}
	b, st := firstUse(t, h, base, ref)
	h.srv.Lock()
	h.srv.Settings.TemplatesBaseImage = &base
	h.srv.Unlock()
	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "c1", "--no-start")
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
	if bc := builderCreates(t, h); len(bc) != 3 || *bc[2].Template != officialtemplates.DefaultBaseImage() {
		t.Fatalf("builder creates = %+v", bc)
	}
}

// template build --official also accepts the name of the agent.
func TestTemplateBuildOfficialAgent(t *testing.T) {
	h := newHarness(t)
	b, _ := firstUse(t, h, officialtemplates.DefaultBaseImage(), "my-claude:1")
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
	b, st := firstUse(t, h, base, ref)
	h.mustRun(0, "template", "build", "--official", "kiro")
	if !strings.HasPrefix(h.out(), "Built "+ref+" (template 000000000002, sha256:") {
		t.Errorf("output = %q", h.out())
	}
	cmds := b.commands()
	if len(cmds) != 2 || !slices.Equal(cmds[1][6:], []string{"kiro", ref, "oci-layout://sandpit-base@" + st.manifest, "linux/amd64"}) {
		t.Errorf("commands = %q", cmds)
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

	// Another base image: the store has no copy of it.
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
	} {
		if code := h.run(append([]string{"template", "build"}, tc.args...)...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, code, h.errs())
		}
	}
	if n := len(b.commands()); n != 6 {
		t.Errorf("%d builder commands", n)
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
