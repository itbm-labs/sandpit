package sandbox

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// writeRuntimeKitLayout writes an OCI layout with one workload kit under
// the tag "v1", and returns its reference. edit, when it is not nil,
// changes the image config.
func writeRuntimeKitLayout(t *testing.T, edit func(*v1.Config), caps ...spec.Capability) string {
	t.Helper()
	img := testImage(t, nil, "/work")
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cf = cf.DeepCopy()
	if edit != nil {
		edit(&cf.Config)
	}
	if img, err = mutate.ConfigFile(img, cf); err != nil {
		t.Fatal(err)
	}
	img, ok := mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: testKitDescriptor(t, "Runtime kit", caps...)}).(v1.Image)
	if !ok {
		t.Fatal("the annotated image is not an image")
	}
	dir := filepath.Join(t.TempDir(), "kit")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "v1"})); err != nil {
		t.Fatal(err)
	}
	return kits.PrefixLayout + dir + ":v1"
}

// lifecycleCap returns a lifecycle@1 request with the config l.
func lifecycleCap(t *testing.T, l spec.Lifecycle) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "lifecycle@1", false), l)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// startKitBox makes and starts a kit sandbox with a fake guest that serves
// the kit operations, and returns the sandbox, the guest and the guest
// part of its kit plan.
func startKitBox(te *testEnv, name, ref string) (*Sandbox, *fakeGuest, *guestproto.KitConfig) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}})
	g := te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, name))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		te.t.Fatal("the guest config has no kit part")
	}
	return sb, g, kc
}

// TestKitHooksNeverHost checks that no part of a kit reaches the host
// hooks of the settings (Settings.Hooks) or runs on the host: the kit
// hooks and files go only to the guest, in the guest config and through
// the kit operations.
func TestKitHooksNeverHost(t *testing.T) {
	te := newTestEnv(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "kit-ran-on-host")
	dump := filepath.Join(dir, "host-hooks")
	script := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n{ echo \"hook $*\"; env; } >> "+dump+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	te.setSettings(func(s *config.Settings) {
		s.Hooks = config.Hooks{Create: []string{script}, Start: []string{script}, Stop: []string{script}}
	})
	hooksOf := func() config.Hooks {
		te.smu.Lock()
		defer te.smu.Unlock()
		h := te.settings.Hooks
		return config.Hooks{Create: slices.Clone(h.Create), Start: slices.Clone(h.Start), Stop: slices.Clone(h.Stop)}
	}
	before := hooksOf()

	const sentinel = "kit-sentinel-7f3a"
	kitCmd := spec.CommandLine{"/bin/sh", "-c", "touch " + marker + " # " + sentinel}
	ref := writeRuntimeKitLayout(t, func(c *v1.Config) {
		c.Entrypoint = []string{"/bin/sh", "-c", "touch " + marker + "-entry # " + sentinel}
	}, lifecycleCap(t, spec.Lifecycle{
		Install: []spec.InstallHook{{Command: kitCmd, Description: "install " + sentinel}},
		Startup: []spec.StartupHook{{Command: kitCmd}, {Command: kitCmd, Background: true}},
		Files:   []spec.File{{Path: "/home/agent/.kit-file", Content: sentinel}},
	}))
	sb, g, kc := startKitBox(te, "kithooks", ref)

	// The kit parts are in the guest config.
	if len(kc.Install) != 1 || len(kc.Startup) != 2 || len(kc.Files) != 1 ||
		!slices.Contains(kc.Install[0].Argv, kitCmd[2]) || string(kc.Files[0].Content) != sentinel {
		t.Fatalf("guest kit config %+v", kc)
	}
	te.mustOp(te.m.Stop(bg, "kithooks", time.Second))
	te.mustOp(te.m.Start(bg, "kithooks"))
	te.mustOp(te.m.Stop(bg, "kithooks", time.Second))

	// The host hooks ran for create, start, stop, start and stop.
	eventually(t, "the host hooks", func() bool {
		b, _ := os.ReadFile(dump)
		return strings.Count(string(b), "hook ") >= 5
	})
	if n := len(g.ops(guestproto.OpKitInstall)); n != 1 {
		t.Errorf("%d kit.install calls, want 1", n)
	}
	if n := len(g.ops(guestproto.OpKitStart)); n != 2 {
		t.Errorf("%d kit.start calls, want 2", n)
	}
	// The daemon starts the workload as the agent session, with no
	// command of its own: the guest takes the command from its config.
	for _, r := range g.ops(guestproto.OpExecStart) {
		if strings.Contains(strings.Join(r.Argv, " "), sentinel) {
			t.Errorf("an exec request has the kit command: %q", r.Argv)
		}
	}
	te.mustOp(te.m.Remove(bg, "kithooks", true))

	if _, err := os.Stat(marker); err == nil {
		t.Error("a kit hook ran on the host")
	}
	if _, err := os.Stat(marker + "-entry"); err == nil {
		t.Error("the kit workload ran on the host")
	}
	after := hooksOf()
	if !slices.Equal(after.Create, before.Create) || !slices.Equal(after.Start, before.Start) || !slices.Equal(after.Stop, before.Stop) {
		t.Errorf("the host hooks changed: %+v, want %+v", after, before)
	}
	b, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), sentinel) || strings.Contains(string(b), marker) {
		t.Errorf("a host hook got a part of the kit:\n%s", b)
	}
	if !strings.Contains(string(b), "SANDPIT_SANDBOX_ID="+sb.ID) {
		t.Errorf("the host hooks did not run for the kit sandbox:\n%s", b)
	}
}

// TestKitSbxImageUser checks that the handler of sbx@1 gives the user of
// the image config to the guest, with the runtime variables of sbx@1.
func TestKitSbxImageUser(t *testing.T) {
	te := newTestEnv(t)
	ref := writeRuntimeKitLayout(t, func(c *v1.Config) {
		c.User = "sbxagent:tools"
		c.Entrypoint = []string{"/usr/local/bin/agent"}
		c.Cmd = []string{"--serve"}
	}, kitCap(t, "sbx@1", false), kitCap(t, "long-running@1", false))
	sb, g, kc := startKitBox(te, "sbxbox", ref)
	if !kc.ImageUser || kc.User != "sbxagent:tools" || kc.Shell != "/bin/bash" {
		t.Errorf("guest kit config: image user %v, user %q, shell %q", kc.ImageUser, kc.User, kc.Shell)
	}
	if kc.RuntimeEnv["IS_SANDBOX"] != "1" || kc.RuntimeEnv["SANDBOX_NAME"] != "sbxbox" || kc.RuntimeEnv["SANDBOX_ID"] != sb.ID {
		t.Errorf("runtime variables %v", kc.RuntimeEnv)
	}
	if !slices.Equal(kc.Launch, []string{"/usr/local/bin/agent", "--serve"}) {
		t.Errorf("launch %q", kc.Launch)
	}
	// The workload starts after the kits, as the agent session.
	eventually(t, "the agent session", func() bool {
		for _, r := range g.ops(guestproto.OpExecStart) {
			if r.ExecID == guestproto.AgentExecID {
				return true
			}
		}
		return false
	})

	// A restart gives the user again.
	te.mustOp(te.m.Stop(bg, "sbxbox", time.Second))
	te.mustOp(te.m.Start(bg, "sbxbox"))
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc == nil || kc.User != "sbxagent:tools" {
		t.Errorf("guest kit config after the restart %+v", kc)
	}
}

// TestKitSbxNoUser checks that sbx@1 needs a user in the image config,
// and that a rejected optional sbx@1 does not.
func TestKitSbxNoUser(t *testing.T) {
	te := newTestEnv(t)
	required := writeRuntimeKitLayout(t, nil, kitCap(t, "sbx@1", false))
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "nouser", Kits: []kits.RefArgs{{Ref: required}}})),
		CodeInvalid, ReasonKitInvalid)
	if !strings.Contains(e.Message, "has no user") || !strings.Contains(e.Hint, "sbx@1") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}

	// A user that the guest config cannot take is refused too, and the
	// error does not quote it.
	long := writeRuntimeKitLayout(t, func(c *v1.Config) { c.User = strings.Repeat("u", 600) + "\x1b" }, kitCap(t, "sbx@1", false))
	e = te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "baduser", Kits: []kits.RefArgs{{Ref: long}}})),
		CodeInvalid, ReasonKitInvalid)
	if !strings.Contains(e.Message, "is not valid") || strings.Contains(e.Message, "uuu") {
		t.Errorf("error %q", e.Message)
	}

	optional := writeRuntimeKitLayout(t, nil, kitCap(t, "sbx@1", true))
	sb := te.create(CreateRequest{Agent: "shell", Name: "rejected", Kits: []kits.RefArgs{{Ref: optional}}, RejectCapabilities: []string{"sbx@1"}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "rejected"))
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc == nil || kc.ImageUser || kc.User != "" {
		t.Errorf("guest kit config %+v", kc)
	}
}

// TestKitInteractiveLaunch checks the launch command of the workload: the
// Entrypoint and the interactive tail of lifecycle@1, else the Entrypoint
// and the Cmd of the image config.
func TestKitInteractiveLaunch(t *testing.T) {
	image := func(c *v1.Config) {
		c.Entrypoint = []string{"/entry", "-x"}
		c.Cmd = []string{"default"}
	}
	hook := []spec.StartupHook{{Command: spec.CommandLine{"true"}}}
	tests := []struct {
		name string
		l    spec.Lifecycle
		want []string
	}{
		{name: "tail", l: spec.Lifecycle{Startup: hook, Interactive: []string{"--tui", "a b"}}, want: []string{"/entry", "-x", "--tui", "a b"}},
		{name: "no-tail", l: spec.Lifecycle{Startup: hook}, want: []string{"/entry", "-x", "default"}},
		{name: "empty-tail", l: spec.Lifecycle{Startup: hook, Interactive: []string{}}, want: []string{"/entry", "-x"}},
	}
	te := newTestEnv(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref := writeRuntimeKitLayout(t, image, lifecycleCap(t, tt.l))
			_, _, kc := startKitBox(te, "launch-"+tt.name, ref)
			if !slices.Equal(kc.Launch, tt.want) || kc.Interactive != nil {
				t.Errorf("launch %q, interactive %q; want launch %q", kc.Launch, kc.Interactive, tt.want)
			}
		})
	}
}

// TestKitRuntimeTypesClaimed checks that the daemon claims sbx@1,
// lifecycle@1 and long-running@1.
func TestKitRuntimeTypesClaimed(t *testing.T) {
	for _, typ := range []string{"sbx@1", "lifecycle@1", "long-running@1"} {
		full, err := kits.FullType(typ)
		if err != nil {
			t.Fatal(err)
		}
		if hs := kitHandlersFor(map[string]bool{full: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
	if got := interactiveLaunch(nil, nil); got != nil {
		t.Errorf("interactiveLaunch(nil, nil) = %q", got)
	}
}

// TestKitSbxEnvironment checks the environment of sbx@1 (SPEC-v3 §6.1):
// the expansion of kit.env at create sees the sandbox variables after the
// environment of the sandbox, a hook gets the variables that it declares
// from the environment of the sandbox, and WORKSPACE_DIR is the workdir
// of a mountless sandbox.
func TestKitSbxEnvironment(t *testing.T) {
	te := newTestEnv(t)
	declared := []string{"SANDBOX_NAME", "GREETING", "WORKSPACE_DIR"}
	ref := writeRuntimeKitLayout(t, func(c *v1.Config) {
		c.User = "sbxagent"
	}, kitCap(t, "sbx@1", false), lifecycleCap(t, spec.Lifecycle{
		Install: []spec.InstallHook{{Command: spec.CommandLine{"true"}, Env: declared}},
		Files: []spec.File{
			{Path: "/home/sbxagent/name", Content: "${{ kit.env.SANDBOX_NAME }}"},
			{Path: "/home/sbxagent/greeting", Content: "${{ kit.env.GREETING }}"},
		},
	}))
	sb := te.create(CreateRequest{Agent: "shell", Name: "sbxenv", Kits: []kits.RefArgs{{Ref: ref}},
		Env: map[string]string{"SANDBOX_NAME": "conflict", "GREETING": "hello"}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "sbxenv"))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		t.Fatal("the guest config has no kit part")
	}
	got := te.get("sbxenv")
	if got.Workdir == "" || kc.RuntimeEnv["WORKSPACE_DIR"] != got.Workdir {
		t.Errorf("WORKSPACE_DIR %q, workdir %q", kc.RuntimeEnv["WORKSPACE_DIR"], got.Workdir)
	}
	files := map[string]string{}
	for _, f := range kc.Files {
		files[f.Path] = string(f.Content)
	}
	if files["/home/sbxagent/name"] != "sbxenv" || files["/home/sbxagent/greeting"] != "hello" {
		t.Errorf("expanded files %q", files)
	}
	if len(kc.Install) != 1 {
		t.Fatalf("install hooks %+v", kc.Install)
	}
	want := []string{"SANDBOX_NAME=sbxenv", "GREETING=hello", "WORKSPACE_DIR=" + got.Workdir}
	if !slices.Equal(kc.Install[0].Env, want) {
		t.Errorf("hook environment %q, want %q", kc.Install[0].Env, want)
	}
}

// TestKitComposeEnv checks the runtime overrides of the kit.env expansion.
func TestKitComposeEnv(t *testing.T) {
	withSbx, err := kits.NewSelector(nil)
	if err != nil {
		t.Fatal(err)
	}
	withSbx.Claimed[spec.CapabilitySbx] = true
	off, err := kits.NewSelector([]string{"sbx@1"})
	if err != nil {
		t.Fatal(err)
	}
	off.Claimed[spec.CapabilitySbx] = true
	sbxKit := kits.Workload{Sbx: true, WorkingDir: "/home/sbxagent/project"}
	sb := &Sandbox{Name: "box", ID: "0123456789ab", Mode: ModeDirect, Workdir: "/work",
		Env: map[string]string{"A": "1", "IS_SANDBOX": "", "WORKSPACE_DIR": "/elsewhere"}}
	got := kitComposeEnv(sb, withSbx, sbxKit)
	want := map[string]string{"A": "1", "IS_SANDBOX": "1", "SANDBOX_NAME": "box", "SANDBOX_ID": "0123456789ab", "WORKSPACE_DIR": "/work"}
	if !maps.Equal(got, want) {
		t.Errorf("with sbx@1: %v, want %v", got, want)
	}
	if sb.Env["IS_SANDBOX"] != "" {
		t.Error("kitComposeEnv changed the environment of the sandbox")
	}
	sb.Mode = ModeMountless
	if got := kitComposeEnv(sb, withSbx, sbxKit)["WORKSPACE_DIR"]; got != "/home/sbxagent/project" {
		t.Errorf("mountless WORKSPACE_DIR %q", got)
	}
	if got := kitComposeEnv(sb, withSbx, kits.Workload{Sbx: true})["WORKSPACE_DIR"]; got != defaultAgentWorkdir {
		t.Errorf("mountless WORKSPACE_DIR with no WORKDIR %q", got)
	}
	// With no sbx@1, the agent user runs the workload: HOME is its home,
	// and the environment of the sandbox can replace it.
	for _, tc := range []struct {
		sel *kits.Selector
		wl  kits.Workload
	}{{withSbx, kits.Workload{}}, {off, sbxKit}, {nil, sbxKit}} {
		got := kitComposeEnv(sb, tc.sel, tc.wl)
		want := map[string]string{"HOME": agentHome, "A": "1", "IS_SANDBOX": "", "WORKSPACE_DIR": "/elsewhere"}
		if !maps.Equal(got, want) {
			t.Errorf("no sbx@1 (%+v): %v, want %v", tc.wl, got, want)
		}
	}
	sb.Env["HOME"] = "/root"
	if got := kitComposeEnv(sb, nil, kits.Workload{})["HOME"]; got != "/root" {
		t.Errorf("HOME of the sandbox environment %q", got)
	}
}
