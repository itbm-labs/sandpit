package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// A daemon that does not know the short names would pull docker.io/library/docker.
func TestBaseTemplateOldDaemon(t *testing.T) {
	for name, args := range map[string][]string{
		"run":    {"run", "claude", "-d", "--template", "docker"},
		"create": {"create", "claude", "--template", " docker "},
		"pull":   {"template", "pull", "docker"},
		"env":    {"env", "up", "--yes"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := envHarness(t, "version: 1\nsandboxes:\n  web: {agent: claude, template: docker}\n")
			h.mustRun(0, args...)
			creates, pulls := len(h.srv.RequestsTo("POST", "/v1/sandboxes")), len(h.srv.RequestsTo("POST", "/v1/templates/pull"))
			if creates+pulls != 1 {
				t.Fatalf("%d creates, %d pulls", creates, pulls)
			}
			h, _ = envHarness(t, "version: 1\nsandboxes:\n  web: {agent: claude, template: docker}\n")
			h.srv.Lock()
			h.srv.Info.Features = &[]string{api.FeatureOfficialTemplates, api.FeatureAgentVersions}
			h.srv.Info.Version = "0.0.9"
			h.srv.Unlock()
			h.mustRun(125, args...)
			if !strings.Contains(h.errs(), "Error: the daemon has version 0.0.9, which does not know the base template docker of this CLI (version ") ||
				!strings.Contains(h.errs(), "sandpit daemon restart") {
				t.Errorf("stderr = %q", h.errs())
			}
			if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")) + len(h.srv.RequestsTo("POST", "/v1/templates/pull")); n != 0 {
				t.Errorf("%d requests", n)
			}
		})
	}
}

// run with a base template and a sandbox that exists: a warning only when
// the sandbox lacks something.
func TestRunBaseTemplateReuse(t *testing.T) {
	const noEffect = "these options have no effect"
	for _, tc := range []struct {
		have, flag, want, not string
	}{
		{"docker", "docker", "", noEffect},
		{"full", "docker", "", noEffect},
		{"slim", "docker", "Warning: sandbox claude-proj exists, so these options have no effect: --template docker (it has the base template slim). To add Docker to the sandbox, run: sandpit exec -u root claude-proj -- sandpit-add-docker\n", "sandpit rm"},
		{"slim", "full", "--template full (it has the base template slim). Only a new sandbox can have these options: give it another --name, or remove this sandbox first with: sandpit rm claude-proj\n", "sandpit-add-docker"},
		{"", "docker", noEffect, "sandpit-add-docker"},
		{"slim", "ghcr.io/me/claude:1", noEffect, "sandpit-add-docker"},
	} {
		h := newHarness(t)
		h.wd = h.workspace("proj")
		tpl := api.TemplateRef{Ref: "sandpit.invalid/claude-code:0123456789ab"}
		if tc.have != "" {
			tpl.Base = &tc.have
		}
		h.srv.AddSandbox(api.Sandbox{Name: "claude-proj", Agent: "claude", Workspace: &h.wd, Mode: api.Direct, State: api.SandboxStateRunning, Template: tpl})
		h.mustRun(0, "run", "claude", "-d", "--template", tc.flag)
		if !strings.Contains(h.errs(), tc.want) || strings.Contains(h.errs(), tc.not) {
			t.Errorf("%+v: stderr = %q", tc, h.errs())
		}
	}
}

// --base takes the short names. slim has no Docker, so a builder sandbox
// cannot use it.
func TestTemplateBuildBase(t *testing.T) {
	h := newHarness(t)
	b, st := officialHost(t, h, officialtemplates.BuilderImage(""), "my-tools:1")
	if err := os.WriteFile(filepath.Join(h.workspace("app"), "Dockerfile"), []byte("FROM debian:13\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ base, want string }{
		{"docker", "ghcr.io/itbm-labs/sandpit/base:1-docker"},
		{"full", "ghcr.io/itbm-labs/sandpit/base:1"},
		{"registry.example.com/mine:1", "registry.example.com/mine:1"},
	} {
		h.mustRun(0, "template", "build", "-t", "my-tools:1", "--base", tc.base, "app")
		if bc := builderCreates(t, h); len(bc) != i+1 || *bc[i].Template != tc.want || bc[i].Personal == nil || *bc[i].Personal {
			t.Errorf("--base %s: builder creates = %+v", tc.base, bc)
		}
	}
	n := len(builderCreates(t, h))
	for _, base := range []string{"slim", "ghcr.io/itbm-labs/sandpit/base:1-slim"} {
		if code := h.run("template", "build", "-t", "my-tools:1", "--base", base, "app"); code != 125 || !strings.Contains(h.errs(), "the base template slim has no Docker, so a builder sandbox cannot use it: use --base docker") {
			t.Errorf("--base %s: exit %d, stderr %q", base, code, h.errs())
		}
	}
	if len(builderCreates(t, h)) != n {
		t.Error("the command made a builder sandbox")
	}

	// An official template on each base template: the daemon makes it.
	ref := mustOfficialRef(t, "claude-code", "slim")
	before := len(b.commands())
	h.mustRun(0, "template", "build", "--official", "claude-code", "--base", "slim")
	if _, pulls, _ := record(t, h); !slices.Equal(pulls, []string{"claude@ghcr.io/itbm-labs/sandpit/base:1-slim"}) || len(b.commands()) != before || !strings.HasPrefix(h.out(), "Built "+ref+" ") {
		t.Errorf("pulls = %q, %d commands, stdout %q", pulls, len(b.commands())-before, h.out())
	}

	// The user sets slim: each builder sandbox has docker. For the build of
	// an official template on slim, the daemon also pulls slim when the store
	// does not have it.
	h.srv.Lock()
	h.srv.Settings.TemplatesBaseImage = ptr("slim")
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
	if bc := builderCreates(t, h); *bc[len(bc)-1].Template != "ghcr.io/itbm-labs/sandpit/base:1-docker" {
		t.Errorf("with the setting slim, the builder sandbox runs from %s", *bc[len(bc)-1].Template)
	}
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-claude:1"],"Layers":[]}]`)
	h.srv.Lock()
	h.srv.PullDigest = st.manifest
	h.srv.Pulls = nil
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--official", "claude-code", "-t", "my-claude:1")
	bc := builderCreates(t, h)
	if got := *bc[len(bc)-1].Template; got != "ghcr.io/itbm-labs/sandpit/base:1-docker" {
		t.Errorf("the builder sandbox runs from %s", got)
	}
	_, pulls, _ := record(t, h)
	cmds := b.commands()
	if !slices.Equal(pulls, []string{"ghcr.io/itbm-labs/sandpit/base:1-slim"}) || cmds[len(cmds)-1][8] != "oci-layout://sandpit-base@"+st.manifest {
		t.Errorf("pulls = %q, last command %q", pulls, cmds[len(cmds)-1])
	}
	// When the pull fails, the build downloads the image.
	h.srv.Lock()
	h.srv.Templates = nil
	h.srv.FailPull = &api.Error{Code: "unavailable", Message: "no route to the registry"}
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--official", "claude-code", "-t", "my-claude:1")
	cmds = b.commands()
	if !strings.Contains(h.errs(), "downloads the base image ghcr.io/itbm-labs/sandpit/base:1-slim again: no route to the registry") || cmds[len(cmds)-1][8] != "docker-image://ghcr.io/itbm-labs/sandpit/base:1-slim" {
		t.Errorf("last command %q, stderr %q", cmds[len(cmds)-1], h.errs())
	}
}

// A daemon that makes the official templates only on its own base image
// gets no name of another one: the builder sandbox makes that template.
func TestTemplateBuildBaseOldDaemon(t *testing.T) {
	h := newHarness(t)
	ref := mustOfficialRef(t, "claude-code", "full")
	b, _ := officialHost(t, h, officialtemplates.BaseImage("full"), ref)
	h.srv.Lock()
	h.srv.Info.Features = &[]string{api.FeatureOfficialTemplates}
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--official", "claude-code", "--base", "full")
	if _, pulls, _ := record(t, h); len(pulls) != 0 || len(b.commands()) != 2 {
		t.Errorf("pulls = %q, commands %q", pulls, b.commands())
	}
}

// The settings can select another base template for one agent. The template
// of template build --official is the one that the agent uses.
func TestTemplateBuildOfficialAgentBase(t *testing.T) {
	h := newHarness(t)
	ref := mustOfficialRef(t, "claude-code", "full")
	h.srv.Lock()
	h.srv.Agents[0].Template = &ref
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--official", "claude-code")
	if _, pulls, _ := record(t, h); !slices.Equal(pulls, []string{"claude@"}) || !strings.HasPrefix(h.out(), "Built "+ref+" ") {
		t.Errorf("pulls = %q, stdout %q, want %q", pulls, h.out(), ref)
	}
}
