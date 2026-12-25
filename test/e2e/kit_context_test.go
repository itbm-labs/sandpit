//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of the agent context and the skills of the kits:
// agent-context@1, agent-context@2, agent-skills@1 and agent-skill@1.

// configRequest returns a request of the type typ with the config c.
func configRequest(t *testing.T, typ string, optional bool, c any) spec.Capability {
	t.Helper()
	cp, err := spec.CapabilityWithConfig(e2eCap(t, typ, optional), c)
	if err != nil {
		t.Fatal(err)
	}
	return *cp
}

// newMixinKit writes a mixin kit with the requests caps and one layer
// with the files to the OCI layout <temp>/name, and returns its reference.
// base gives the platform of the image.
func newMixinKit(t *testing.T, base v1.Image, name string, caps []spec.Capability, files []layerFile) string {
	t.Helper()
	baseCfg, err := base.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	if img, err = mutate.Append(img, mutate.Addendum{Layer: testLayer(t, files), MediaType: types.OCILayer}); err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture, cfg.Variant = baseCfg.OS, baseCfg.Architecture, baseCfg.Variant
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		t.Fatal(err)
	}
	d := &spec.Descriptor{
		SchemaVersion: spec.SchemaVersion,
		Kind:          spec.KindMixin,
		DisplayName:   "E2E context mixin " + name,
		Description:   "A mixin kit of the e2e tests",
		Version:       "1.0.0",
		Provides:      []string{"e2e-" + name + "@1.0.0"},
		Capabilities:  caps,
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: string(raw)}).(v1.Image)
	if !ok {
		t.Fatal("the annotated mixin is not an image")
	}
	dir := filepath.Join(t.TempDir(), name)
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(out, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "1.0"})); err != nil {
		t.Fatal(err)
	}
	return kits.PrefixLayout + dir + ":1.0"
}

// skillFiles returns the layer files of a skill folder dir (with no "/"
// at the start) with a SKILL.md that holds text.
func skillFiles(dir, text string) []layerFile {
	var out []layerFile
	parts := strings.Split(dir, "/")
	for i := range parts {
		out = append(out, layerFile{name: strings.Join(parts[:i+1], "/") + "/", mode: 0o755, dir: true})
	}
	return append(out, layerFile{name: dir + "/SKILL.md", mode: 0o644, content: text})
}

// createContextSandbox makes and starts a mountless sandbox of the shell
// agent with the kits refs and the kit options opts, and waits for the
// operation. The cleanup removes the sandbox.
func createContextSandbox(ctx context.Context, t *testing.T, d *Daemon, name string, opts *api.KitOptions, refs ...api.KitRefArgs) error {
	t.Helper()
	start := true
	mode := api.WorkspaceMode("mountless")
	op, err := d.Client().CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Name: &name, Kits: &refs, Start: &start, Mode: &mode, KitOptions: opts})
	if err != nil {
		return err
	}
	d.CleanupSandbox(t, name)
	_, err = d.Client().Wait(ctx, op.Id)
	return err
}

// guestFails checks that script fails in the sandbox as the user user.
func guestFails(t *testing.T, d *Daemon, name, user, script string) {
	t.Helper()
	if r := d.Run(t, "exec", "-u", user, name, "--", "sh", "-c", script); r.Code == 0 {
		t.Errorf("%q as %s worked; want a failure: %s", script, user, r)
	}
}

// TestKitContext checks the agent context and the skills of the kits:
//
//   - agent-context@2: the profile has the managed section with the root
//     guidance and a link to a file with the progressive body of a mixin.
//     A start keeps the text of the user and writes the same section.
//   - agent-skills@1 and agent-skill@1 with the host skill store: the skills
//     folder shows the store and the skills of the kits, read-only.
//   - agent-context@1: the profile goes beside the workspace and links to
//     the context file in the image and to the inline body of a mixin; with
//     the store off, the skill is a link in the skills folder.
//   - A create fails with selected agent-context@1 and agent-context@2
//     requests, with a required skill whose name is in the store, and
//     with a required skill whose name is an entry of the image below the
//     store.
func TestKitContext(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*kitTestTimeout)
	defer cancel()
	c := d.Client()
	base := templateImage(t, d)

	// The host skill store.
	store := realTempDir(t)
	if err := os.Chmod(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(store, "host-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "host-skill", "SKILL.md"), []byte("host skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const skills = "/home/agent/.e2e/skills"
	skillsCap := configRequest(t, "agent-skills@1", false, spec.AgentSkills{Path: skills, Mode: spec.SkillsReadOnly})
	lintCap := configRequest(t, "agent-skill@1", false, spec.AgentSkill{Path: "/usr/share/e2e/skills/lint"})
	lintFiles := skillFiles("usr/share/e2e/skills/lint", "lint skill\n")
	grant := func(t *testing.T, refs []api.KitRefArgs) {
		t.Helper()
		if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
			t.Fatalf("PutKitGrant: %v", err)
		}
	}

	t.Run("agent-context@2 and the skill store", func(t *testing.T) {
		workload := newRuntimeKit(t, d, e2eKit{version: "2.0.0", caps: []spec.Capability{
			configRequest(t, "agent-context@2", false, spec.AgentContextV2{Directory: "/home/agent", Filename: "AGENTS.md", Content: "Workload root guidance."}),
			skillsCap, lintCap,
		}}, lintFiles, nil)
		mixin := newMixinKit(t, base, "helper", []spec.Capability{
			configRequest(t, "agent-context@2", false, spec.AgentContextV2{Content: "Mixin details."}),
			configRequest(t, "agent-skill@1", false, spec.AgentSkill{Path: "/usr/share/e2e-mixin/skills/review"}),
		}, skillFiles("usr/share/e2e-mixin/skills/review", "review skill\n"))
		refs := []api.KitRefArgs{{Ref: workload}, {Ref: mixin}}
		grant(t, refs)
		name := UniqueName("kitctx")
		if err := createContextSandbox(ctx, t, d, name, &api.KitOptions{SkillsHostStore: &store}, refs...); err != nil {
			t.Fatalf("create: %v", err)
		}
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

		profile := d.Sh(t, name, "cat /home/agent/AGENTS.md")
		for _, s := range []string{
			guestproto.KitProfileBegin + "\n## Sandpit\n",
			"\nWorkload root guidance.\n",
			"- [helper:1.0](/home/agent/.sandpit-kits/01-helper-1-0.md)",
			guestproto.KitProfileEnd + "\n",
		} {
			if !strings.Contains(profile, s) {
				t.Errorf("the profile has no %q:\n%s", s, profile)
			}
		}
		if strings.Contains(profile, "Mixin details.") || strings.Count(profile, guestproto.KitProfileBegin) != 1 {
			t.Errorf("the profile:\n%s", profile)
		}
		if out := d.Sh(t, name, "cat /home/agent/.sandpit-kits/01-helper-1-0.md"); out != "Mixin details." {
			t.Errorf("the body of the mixin: %q", out)
		}

		wantSkills := func(when string) {
			t.Helper()
			if out := d.Sh(t, name, "ls "+skills); out != "host-skill\nlint\nreview\n" {
				t.Errorf("%s: the skills folder has %q", when, out)
			}
			if out := d.Sh(t, name, "cd "+skills+" && cat host-skill/SKILL.md lint/SKILL.md review/SKILL.md"); out != "host skill\nlint skill\nreview skill\n" {
				t.Errorf("%s: the skills have %q", when, out)
			}
		}
		wantSkills("first start")
		for _, user := range []string{"agent", "root"} {
			guestFails(t, d, name, user, "touch "+skills+"/new")
			guestFails(t, d, name, user, "touch "+skills+"/host-skill/new")
			guestFails(t, d, name, user, "rm "+skills+"/lint")
		}
		if entries, err := os.ReadDir(store); err != nil || len(entries) != 1 {
			t.Errorf("the host store has %v (%v)", entries, err)
		}

		// The text of the user stays, and a start writes the same section.
		d.Sh(t, name, "cd /home/agent && { printf '# Mine\\n\\n'; cat AGENTS.md; echo Tail; } > /tmp/profile && cat /tmp/profile > AGENTS.md")
		restart(t, d, name)
		if got, want := d.Sh(t, name, "cat /home/agent/AGENTS.md"), "# Mine\n\n"+profile+"Tail\n"; got != want {
			t.Errorf("after a restart the profile has\n%s\nwant\n%s", got, want)
		}
		wantSkills("restart")
	})

	t.Run("agent-context@1 with the store off", func(t *testing.T) {
		workload := newRuntimeKit(t, d, e2eKit{version: "1.0.0", caps: []spec.Capability{
			configRequest(t, "agent-context@1", false, spec.AgentContext{Filename: "AGENTS.md", ContentFile: "/usr/share/e2e/context.md"}),
			skillsCap, lintCap,
		}}, append(slices.Clip(lintFiles), layerFile{name: "usr/share/e2e/context.md", mode: 0o644, content: "Read the e2e guide.\n"}), nil)
		mixin := newMixinKit(t, base, "guide", []spec.Capability{
			configRequest(t, "agent-context@1", false, spec.AgentContext{Content: "Mixin guidance."}),
		}, []layerFile{{name: "usr/share/e2e-guide/", mode: 0o755, dir: true}, {name: "usr/share/e2e-guide/README", mode: 0o644, content: "guide\n"}})
		refs := []api.KitRefArgs{{Ref: workload}, {Ref: mixin}}
		grant(t, refs)
		name := UniqueName("kitctx1")
		off := api.KitOptionsSkillsHostModeOff
		if err := createContextSandbox(ctx, t, d, name, &api.KitOptions{SkillsHostStore: &store, SkillsHostMode: &off}, refs...); err != nil {
			t.Fatalf("create: %v", err)
		}
		sb := d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		if sb.Workdir == nil {
			t.Fatal("the sandbox has no workdir")
		}
		home := path.Dir(*sb.Workdir)
		profile := d.Sh(t, name, "cat "+home+"/AGENTS.md")
		for _, s := range []string{
			"- [kit:1.0](/usr/share/e2e/context.md)",
			"- [guide:1.0](" + home + "/.sandpit-kits/01-guide-1-0.md)",
		} {
			if !strings.Contains(profile, s) {
				t.Errorf("the profile has no %q:\n%s", s, profile)
			}
		}
		if out := d.Sh(t, name, "cat /usr/share/e2e/context.md "+home+"/.sandpit-kits/01-guide-1-0.md"); out != "Read the e2e guide.\nMixin guidance." {
			t.Errorf("the bodies: %q", out)
		}
		if out := d.Sh(t, name, "ls "+skills+"; readlink "+skills+"/lint; cat "+skills+"/lint/SKILL.md"); out != "lint\n/usr/share/e2e/skills/lint\nlint skill\n" {
			t.Errorf("the skills folder: %q", out)
		}
	})

	t.Run("refused", func(t *testing.T) {
		both := newRuntimeKit(t, d, e2eKit{version: "3.0.0", caps: []spec.Capability{
			configRequest(t, "agent-context@1", false, spec.AgentContext{Filename: "AGENTS.md", Content: "One"}),
			configRequest(t, "agent-context@2", false, spec.AgentContextV2{Filename: "AGENTS.md", Content: "Two"}),
		}}, nil, nil)
		_, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: both}}})
		wantClientErr(t, err, client.CodeInvalid, client.ReasonKitInvalid)

		// A required skill with the name of an entry of the store.
		taken := realTempDir(t)
		if err := os.Chmod(taken, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(taken, "lint"), 0o755); err != nil {
			t.Fatal(err)
		}
		workload := newRuntimeKit(t, d, e2eKit{version: "4.0.0", caps: []spec.Capability{skillsCap, lintCap}}, lintFiles, nil)
		refs := []api.KitRefArgs{{Ref: workload}}
		grant(t, refs)
		err = createContextSandbox(ctx, t, d, UniqueName("kitctxno"), &api.KitOptions{SkillsHostStore: &taken}, refs...)
		e := wantClientErr(t, err, client.CodeConflict, client.ReasonKitInvalid)
		if strings.Contains(e.Message, taken) || strings.Contains(e.Message, "lint") {
			t.Errorf("message %q has the host path or the skill name", e.Message)
		}

		// A required skill with the name of an entry of the image in a
		// skills folder below the mount of the store. The store hides the
		// entry, but the skill must not take its name (agent-skill@1,
		// existing-conflict).
		image := newMixinKit(t, base, "image-entry", nil, skillFiles(strings.TrimPrefix(skills, "/")+"/lint", "image entry\n"))
		refs = []api.KitRefArgs{{Ref: newRuntimeKit(t, d, e2eKit{version: "5.0.0", caps: []spec.Capability{skillsCap, lintCap}}, lintFiles, nil)}, {Ref: image}}
		grant(t, refs)
		err = createContextSandbox(ctx, t, d, UniqueName("kitctxim"), &api.KitOptions{SkillsHostStore: &store}, refs...)
		e = wantClientErr(t, err, client.CodeConflict, client.ReasonKitInvalid)
		if strings.Contains(e.Message, store) || strings.Contains(e.Message, "lint") {
			t.Errorf("message %q has the host path or the skill name", e.Message)
		}
	})
}
