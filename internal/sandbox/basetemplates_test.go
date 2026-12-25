package sandbox

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// baseEnv is an officialEnv whose registry has the base templates, and
// whose settings have no base image and no agents.
type baseEnv struct {
	*officialEnv
	log *syncBuffer
}

// newBaseEnv returns a baseEnv whose registry has the base templates of
// names.
func newBaseEnv(t *testing.T, names ...string) *baseEnv {
	t.Helper()
	be := &baseEnv{officialEnv: newOfficialEnv(t), log: &syncBuffer{}}
	be.mi.log = slog.New(slog.NewTextHandler(be.log, nil))
	be.setBases("")
	be.setSettings(func(s *config.Settings) { s.Templates.BaseImage, s.Agents = "", map[string]config.Agent{} })
	for _, n := range names {
		be.pushBase(n, "first")
	}
	return be
}

// setBases sets the base templates of the build, with the pins digests.
func (be *baseEnv) setBases(digests string) {
	be.t.Helper()
	restore, err := officialtemplates.ReplaceBases(be.base, digests)
	if err != nil {
		be.t.Fatal(err)
	}
	be.t.Cleanup(restore)
}

func (be *baseEnv) ref(name string) string {
	be.t.Helper()
	b, ok := officialtemplates.LookupBase(name)
	if !ok {
		be.t.Fatalf("no base template %q", name)
	}
	return b.Ref
}

// pushBase pushes the image of a base template, and returns its digest.
func (be *baseEnv) pushBase(short, version string) string {
	be.t.Helper()
	r, err := name.ParseReference(be.ref(short))
	if err != nil {
		be.t.Fatal(err)
	}
	img := testImage(be.t, map[string]string{officialtemplates.LabelBase: short, "version": version}, "/home/agent/workspace")
	if err := remote.Write(r, img); err != nil {
		be.t.Fatal(err)
	}
	d, err := img.Digest()
	if err != nil {
		be.t.Fatal(err)
	}
	return d.String()
}

func (be *baseEnv) official(agent, base string) string {
	be.t.Helper()
	tp, ok := officialtemplates.ForAgent(agent)
	if !ok {
		be.t.Fatalf("no template for %s", agent)
	}
	ref, err := tp.Ref(base)
	if err != nil {
		be.t.Fatal(err)
	}
	return ref
}

func (be *baseEnv) wantTemplate(sb *Sandbox, ref, base string) {
	be.t.Helper()
	if sb.Template.Ref != ref || sb.Template.Base != base || sb.Template.Digest == "" {
		be.t.Errorf("%s has the template %+v, want %s on %s", sb.Name, sb.Template, ref, base)
	}
}

// A short name selects the base image of the template of an agent, or the
// template of the shell agent. The default is docker.
func TestBaseTemplateSelect(t *testing.T) {
	be := newBaseEnv(t, "slim", "docker", "full")
	n := 0
	create := func(agent, template string, d display.Size) *Sandbox {
		n++
		return be.create(CreateRequest{Agent: agent, Mode: ModeMountless, Name: fmt.Sprintf("box-%d", n), Template: template, Display: d})
	}
	none := display.Size{}
	be.wantTemplate(create("kiro", "", none), be.official("kiro", "docker"), "docker")
	be.wantTemplate(create("kiro", "slim", none), be.official("kiro", "slim"), "slim")
	be.wantTemplate(create("kiro", " full ", none), be.official("kiro", "full"), "full")
	be.wantTemplate(create("shell", "", none), be.ref("docker"), "docker")
	be.wantTemplate(create("shell", "slim", none), be.ref("slim"), "slim")

	// The settings: one agent, all the agents, and the request before them.
	be.setSettings(func(s *config.Settings) {
		s.Templates.BaseImage = "full"
		s.Agents = map[string]config.Agent{"kiro": {Template: "docker"}, "gemini": {Template: be.ref("slim")}}
	})
	be.wantTemplate(create("kiro", "", none), be.official("kiro", "docker"), "docker")
	be.wantTemplate(create("kiro", "slim", none), be.official("kiro", "slim"), "slim")
	be.wantTemplate(create("shell", "", none), be.ref("full"), "full")
	be.wantTemplate(create("gemini", "", none), be.ref("slim"), "slim")
	be.wantTemplate(create("gemini", "docker", none), be.official("gemini", "docker"), "docker")
	list, err := be.m.Agents(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Name == "kiro" && (a.CustomTemplate || a.Template != be.official("kiro", "docker") || a.Setting != config.VersionPinned) || a.Name == "gemini" && !a.CustomTemplate {
			t.Errorf("agent %+v", a)
		}
	}

	// Only full has a display.
	be.setSettings(func(s *config.Settings) {
		s.Templates.BaseImage, s.Agents = "", map[string]config.Agent{"kiro": {Template: "docker"}}
	})
	d := display.Default()
	be.wantTemplate(create("kiro", "", d), be.official("kiro", "full"), "full")
	be.wantTemplate(create("shell", "", d), be.ref("full"), "full")
	be.wantTemplate(create("shell", "full", d), be.ref("full"), "full")
	_, err = be.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "box-d", Template: "docker", Display: d})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "docker has no display") || !strings.Contains(e.Hint, "--template full") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	// Another image can have a display: nobody knows.
	be.setSettings(func(s *config.Settings) { s.Templates.BaseImage, s.Agents = be.base+"-docker-mine", nil })
	if ref, xerr := selectBase(be.getSettings(), "kiro", "", d); xerr != nil || ref != be.base+"-docker-mine" {
		t.Errorf("selectBase = %q, %v", ref, xerr)
	}
}

// A version of the agent goes with each base template.
func TestBaseTemplateVersion(t *testing.T) {
	be := newBaseEnv(t, "slim", "docker")
	tp, _ := officialtemplates.ForAgent("claude")
	be.vendors.Add(tp, "99.9.9")
	be.vendors.SetLatest(tp, "99.9.9")
	be.setSettings(func(s *config.Settings) {
		s.Agents = map[string]config.Agent{"claude": {Template: "slim", Version: config.VersionLatest}}
	})
	sb := be.create(CreateRequest{Agent: "claude", Mode: ModeMountless, Name: "one"})
	pinned := be.official("claude", "slim")
	if sb.Template.Base != "slim" || sb.Template.Ref == pinned {
		t.Errorf("template %+v; the one with the pinned version is %s", sb.Template, pinned)
	}
	two := be.create(CreateRequest{Agent: "claude", Mode: ModeMountless, Name: "two", Template: "docker"})
	if two.Template.Base != "docker" || two.Template.Ref == sb.Template.Ref || two.Template.Ref == be.official("claude", "docker") {
		t.Errorf("template %+v", two.Template)
	}
}

// A registry with only the full base image, for example an older mirror:
// the daemon uses it and tells it.
func TestBaseTemplateFallback(t *testing.T) {
	be := newBaseEnv(t, "full")
	op, err := be.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	sb := be.mustOp(op, err).Sandbox
	be.wantTemplate(sb, be.official("kiro", "full"), "full")
	want := "the registry does not have the image " + be.ref("docker") + ", so Sandpit uses " + be.ref("full")
	if log := be.log.String(); strings.Count(log, want) != 1 || !strings.Contains(log, "level=WARN") {
		t.Errorf("log %q", log)
	}
	// The builder sandbox needs docker, and full has it.
	be.wantTemplate(be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "two", Template: be.ref("docker")}), be.ref("full"), "full")
	be.wantTemplate(be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "three"}), be.ref("full"), "full")
	// The sandbox starts again from its own template.
	be.reopen()
	be.wantTemplate(be.get("one"), be.official("kiro", "full"), "full")

	// With no registry, the templates of this computer stay usable.
	be.mi.layers = be.layers
	be.mi.log = slog.New(slog.NewTextHandler(be.log, nil))
	be.down.Store(http.StatusForbidden)
	layers := be.layers.count()
	be.wantTemplate(be.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "four"}), be.official("kiro", "full"), "full")
	be.wantTemplate(be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "five"}), be.ref("full"), "full")
	if n := be.layers.count(); n != layers {
		t.Errorf("%d layers made", n-layers)
	}
	if log := be.log.String(); !strings.Contains(log, "the registry did not give the image "+be.ref("docker")) {
		t.Errorf("log %q", log)
	}
	// An agent with no template on this computer, and an explicit pull,
	// need the registry.
	if o, err := be.m.Create(bg, CreateRequest{Agent: "gemini", Mode: ModeMountless}); err != nil {
		t.Error(err)
	} else if o = be.wait(o); o.State != OpFailed || !strings.Contains(o.Err.Message, "the base image "+be.ref("docker")) {
		t.Errorf("operation %+v", o)
	}
	if o, err := be.m.PullTemplate(bg, "slim"); err != nil {
		t.Error(err)
	} else if o = be.wait(o); o.State != OpFailed || o.Err.Code != CodeForbidden {
		t.Errorf("operation %+v", o)
	}
	be.down.Store(0)

	// The image is there now, so a new sandbox gets it.
	be.pushBase("docker", "first")
	be.wantTemplate(be.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "six"}), be.official("kiro", "docker"), "docker")
	be.wantTemplate(be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "seven"}), be.ref("docker"), "docker")
}

// The registry has only the full base image, and its tag moved. A create uses
// the image that the store has: it downloads the large image again only when
// the user asks for it.
func TestBaseTemplateFallbackStored(t *testing.T) {
	be := newBaseEnv(t)
	old := be.pushBase("full", "old")
	be.mustOp(be.m.PullTemplate(bg, "full"))
	newest := be.pushBase("full", "new")
	sb := be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "one"})
	be.wantTemplate(sb, be.ref("full"), "full")
	if sb.Template.Digest != old || len(sb.Warnings) != 0 {
		t.Errorf("template %+v, want the digest %s; warnings %q", sb.Template, old, sb.Warnings)
	}
	// The template of an agent starts from it too. It is new, so the user
	// gets the reason for the other base.
	sb = be.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "two"})
	be.wantTemplate(sb, be.official("kiro", "full"), "full")
	tm, err := be.tpl.Get(sb.Template.Digest)
	if err != nil || tm.Config.Labels["version"] != "old" {
		t.Errorf("template %+v, %v", tm, err)
	}
	if want := "the registry does not have the image " + be.ref("docker"); len(sb.Warnings) != 1 || !strings.Contains(sb.Warnings[0], want) {
		t.Errorf("warnings %q", sb.Warnings)
	}
	// The next sandbox uses the same template, with no warning.
	if sb = be.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "three"}); len(sb.Warnings) != 0 {
		t.Errorf("warnings %q", sb.Warnings)
	}
	// A pull asks for the image that the tag names now.
	if o := be.mustOp(be.m.PullTemplate(bg, "slim")); o.Template.Digest != newest {
		t.Errorf("the pull gave %s, want %s", o.Template.Digest, newest)
	}
}

// The builder sandbox of a build runs from the full base image too, and the
// next build uses it again with its cache.
func TestBaseTemplateFallbackBuilder(t *testing.T) {
	be := newBaseEnv(t, "full")
	build := func(n int) *Sandbox {
		t.Helper()
		return be.create(CreateRequest{Builder: &BuilderRequest{Cache: "docker", Lease: testLease(n), LeaseTime: 30 * time.Second}})
	}
	first := build(1)
	be.wantTemplate(first, be.ref("full"), "full")
	// A build at the same time gets a temporary builder.
	other := build(2)
	if other.ID == first.ID || other.Builder.Cache != "" {
		t.Errorf("the second builder %s %+v", other.ID, other.Builder)
	}
	be.endBuild(other, 2)
	be.endBuild(first, 1)
	if next := build(3); next.ID != first.ID {
		t.Errorf("the next build got the builder %s, want %s", next.ID, first.ID)
	} else {
		be.endBuild(next, 3)
	}

	// The registry has the image now, and a sandbox got it: the next build
	// starts a new builder, and the old one goes.
	be.pushBase("docker", "first")
	be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "one"})
	last := build(4)
	be.wantTemplate(last, be.ref("docker"), "docker")
	eventually(t, "the remove of the old builder", func() bool { return !be.has(first.ID) })
	be.endBuild(last, 4)
}

// Only a missing base image selects the full one: not a base image of the
// user, and not an error of the vendor of the agent.
func TestBaseTemplateNoFallback(t *testing.T) {
	be := newBaseEnv(t, "docker", "full")
	be.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "full", Template: "full"})
	vendorErr := &agentlayer.Error{Reason: agentlayer.ReasonNetwork, Name: "Gemini CLI", Host: "vendor.example.com", Err: errors.New("no route")}
	be.layers.setErr(vendorErr)
	fail := func(req CreateRequest, code, want string) {
		t.Helper()
		o, err := be.m.Create(bg, req)
		if err != nil {
			t.Fatal(err)
		}
		if o = be.wait(o); o.State != OpFailed || o.Err.Code != code || !strings.Contains(o.Err.Message, want) {
			t.Errorf("operation %+v, error %+v", o, o.Err)
		}
	}
	fail(CreateRequest{Agent: "gemini", Mode: ModeMountless}, CodeUnavailable, "vendor.example.com")
	be.layers.setErr(nil)
	tp := kiroTemplate(t)
	if f, ok := be.mi.baseFallback(&tp, be.ref("docker"), false, errors.New("no route")); !ok || f.stored == nil || f.ref != be.official("kiro", "full") {
		t.Errorf("fallback %+v, %v", f, ok)
	}
	for _, err := range []error{vendorErr, syscall.ENOSPC} {
		if f, ok := be.mi.baseFallback(&tp, be.ref("docker"), false, fmt.Errorf("make it: %w", err)); ok {
			t.Errorf("%v: fallback %+v", err, f)
		}
	}
	be.setSettings(func(s *config.Settings) { s.Templates.BaseImage = be.base + "-mine" })
	fail(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "new"}, CodeNotFound, "the base image "+be.base+"-mine")
	fail(CreateRequest{Agent: "shell", Mode: ModeMountless}, CodeNotFound, be.base+"-mine")
	if log := be.log.String(); strings.Contains(log, "so Sandpit uses") {
		t.Errorf("log %q", log)
	}
}

// A release build pins the base templates: a create gets the pinned image,
// and an explicit pull the image of the tag.
func TestBaseTemplatePin(t *testing.T) {
	be := newBaseEnv(t)
	var pins []string
	digests := map[string]string{}
	for _, b := range officialtemplates.BaseNames() {
		digests[b] = be.pushBase(b, "pinned")
		for _, a := range []string{"amd64", "arm64"} {
			pins = append(pins, b+"/"+a+"="+digests[b])
		}
	}
	noPin := be.official("kiro", "docker")
	be.setBases(strings.Join(pins, ","))
	newest := be.pushBase("docker", "newest")
	be.pushBase("slim", "newest")

	ref := be.official("kiro", "docker")
	if ref == noPin {
		t.Fatalf("the name %s has no pin", ref)
	}
	version := func(key string) string {
		t.Helper()
		tm, err := be.tpl.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		return tm.Config.Labels["version"]
	}
	sb := be.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	be.wantTemplate(sb, ref, "docker")
	if v := version(sb.Template.Digest); v != "pinned" {
		t.Errorf("the agent has the base image %q", v)
	}
	sb = be.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Name: "two"})
	if sb.Template.Digest != digests["docker"] || sb.Template.Ref != be.ref("docker") {
		t.Errorf("template %+v, want the digest %s", sb.Template, digests["docker"])
	}
	if o := be.mustOp(be.m.PullTemplate(bg, "docker")); o.Template.Digest != newest || o.Target != be.ref("docker") {
		t.Errorf("the pull gave %+v", o.Template)
	}
	if o := be.mustOp(be.m.PullTemplate(bg, ref)); version(o.Template.Digest) != "newest" {
		t.Errorf("the pull gave the base image %q", version(o.Template.Digest))
	}

	// A registry that does not have the pinned image cannot select another
	// one. The hint tells how the user can.
	be.setBases(strings.ReplaceAll(strings.Join(pins, ","), digests["slim"], "sha256:"+strings.Repeat("0", 64)))
	for _, agent := range []string{"kiro", "shell"} {
		o, err := be.m.Create(bg, CreateRequest{Agent: agent, Mode: ModeMountless, Name: "three-" + agent, Template: "slim"})
		if err != nil {
			t.Fatal(err)
		}
		if o = be.wait(o); o.State != OpFailed || o.Err.Code != CodeNotFound || !strings.Contains(o.Err.Hint, "Upgrade Sandpit, or get the newest image: sandpit template pull "+be.ref("slim")) {
			t.Errorf("%s: operation %+v, error %+v", agent, o, o.Err)
		}
	}
	be.mustOp(be.m.PullTemplate(bg, "slim"))
	for _, agent := range []string{"kiro", "shell"} {
		sb := be.create(CreateRequest{Agent: agent, Mode: ModeMountless, Name: "four-" + agent, Template: "slim"})
		if v := version(sb.Template.Digest); v != "newest" || sb.Template.Base != "slim" {
			t.Errorf("%s: base image %q, template %+v", agent, v, sb.Template)
		}
	}
}

// A short name asks for something that the sandbox of the workspace does not
// have.
func TestBaseTemplateReuse(t *testing.T) {
	be := newBaseEnv(t, "slim", "docker", "full")
	ws := workspaceDir(t, "app")
	sb := be.create(CreateRequest{Agent: "kiro", Workspace: ws, Template: "slim"})
	for _, tpl := range []string{"", "slim"} {
		if again := be.create(CreateRequest{Agent: "kiro", Workspace: ws, Template: tpl}); again.ID != sb.ID {
			t.Errorf("--template %q made the sandbox %s", tpl, again.Name)
		}
	}
	_, err := be.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: ws, Template: "docker"})
	if e := wantCode(t, err, CodeConflict); e.Message != "sandbox "+sb.Name+" exists with the base template slim, which does not have all that docker has" ||
		!strings.Contains(e.Hint, "sandpit exec -u root "+sb.Name+" -- sandpit-add-docker") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	_, err = be.m.Create(bg, CreateRequest{Agent: "kiro", Workspace: ws, Template: "full"})
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Hint, "sandpit rm "+sb.Name) {
		t.Errorf("hint %q", e.Hint)
	}
	other := be.create(CreateRequest{Agent: "kiro", Workspace: ws, Template: "full", Name: "with-full"})
	if other.ID == sb.ID {
		t.Error("another name used the same sandbox")
	}
	if again := be.create(CreateRequest{Agent: "kiro", Workspace: ws, Template: "docker", Name: "with-full"}); again.ID != other.ID {
		t.Errorf("docker made the sandbox %s, although full has all that docker has", again.Name)
	}
	// A template that does not tell its base template.
	if xerr := checkReuseBase(&Sandbox{Name: "old"}, "docker"); xerr != nil {
		t.Error(xerr)
	}
}

// The label of an image comes from outside: only a known name counts.
func TestBaseOf(t *testing.T) {
	for label, want := range map[string]string{"": "", "slim": "slim", "full": "full", "evil\x1b[2J": "", "Docker": ""} {
		tm := &templates.Template{Config: templates.ImageConfig{Labels: map[string]string{officialtemplates.LabelBase: label}}}
		if got := baseOf(tm); got != want {
			t.Errorf("baseOf(%q) = %q", label, got)
		}
	}
	if got := baseOf(&templates.Template{}); got != "" {
		t.Errorf("baseOf with no labels = %q", got)
	}
}

// A new template cannot have the name of a base template.
func TestBaseTemplateNames(t *testing.T) {
	be := newBaseEnv(t)
	for _, n := range []string{"slim", " docker ", "full"} {
		if _, xerr := be.mi.saveRef(n); xerr == nil || !strings.Contains(xerr.Message, "is the name of a base template") {
			t.Errorf("save as %q: %v", n, xerr)
		}
		if _, xerr := importTag(n); xerr == nil || !strings.Contains(xerr.Message, "is the name of a base template") {
			t.Errorf("import as %q: %v", n, xerr)
		}
		if _, xerr := be.mi.saveRef(be.ref(strings.TrimSpace(n))); xerr == nil || !strings.Contains(xerr.Message, "is the base image of the official templates") {
			t.Errorf("save as %q: %v", be.ref(strings.TrimSpace(n)), xerr)
		}
	}
	if _, xerr := be.mi.saveRef("docker:mine"); xerr != nil {
		t.Error(xerr)
	}
	if _, xerr := importTag("docker:mine"); xerr != nil {
		t.Error(xerr)
	}
	if got := baseImages(config.Settings{Templates: config.Templates{BaseImage: "docker"}}); len(got) != 3 || !slices.Contains(got, be.ref("slim")) {
		t.Errorf("baseImages = %q", got)
	}
}
