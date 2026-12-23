package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const (
	testWorkload = `schemaVersion: "3"
kind: workload
displayName: Hello
version: "1.0.0"
args:
  greeting:
    default: world
    buildArg: GREETING
  colour:
    default: red
`
	testMixin = `schemaVersion: "3"
kind: mixin
displayName: Mixin
version: "1.0.0"
args:
  size:
    default: small
`
)

// writeKit writes a kit folder NAME with the descriptor NAME.yaml under
// root, and returns its path.
func writeKit(t *testing.T, root, name, descriptor string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(descriptor), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// buildAnswer answers "sandpit kit build" with a reference for the folder.
func buildAnswer(args []string) (string, int) {
	if len(args) > 3 && args[2] == "kit" && args[3] == "build" {
		return "building\nsandpit.invalid/kit/" + filepath.Base(args[len(args)-1]) + ":abc\n", 0
	}
	return "", 0
}

func TestCapabilities(t *testing.T) {
	h := newHarness(t)
	h.d.caps = []string{"volume@1", "sbx@1", "com.docker.sandbox/sbx@1"}
	out := h.mustRun("capabilities")
	want := "com.docker.sandbox/sbx@1\ncom.docker.sandbox/volume@1\n"
	if out != want {
		t.Fatalf("capabilities %q, want %q", out, want)
	}
	h.env[envClaim] = "sbx@1"
	if out := h.mustRun("capabilities"); out != "com.docker.sandbox/sbx@1\n" {
		t.Fatalf("capabilities with a claim limit %q", out)
	}
	h.env[envClaim] = "not a type"
	if code := h.run("capabilities"); code != exitFailed {
		t.Fatalf("a bad claim limit exits with %d", code)
	}
}

func TestCreate(t *testing.T) {
	h := newHarness(t)
	h.cli.answer = buildAnswer
	h.env[envBoundSecret] = "s3cr3t-value"
	h.env[envClaim] = "sbx@1,volume@1"
	root := t.TempDir()
	work := writeKit(t, root, "hello", testWorkload)
	mixin := writeKit(t, root, "extra", testMixin)
	out := h.mustRun("create", work, mixin, "docker.io/x/kit:1",
		"--arg", "greeting=hi", "--arg", "colour=blue", "--arg", "size=big", "--arg", "other=1",
		"--env", "A=B", "--name", "kit-tck-ABC", "--reject-capability", "volume@1")
	if out != "kit-tck-ABC\n" {
		t.Fatalf("create printed %q", out)
	}
	builds := h.cli.commands()
	wantBuilds := []string{
		"--no-input -q kit build --arg greeting=hi " + work,
		"--no-input -q kit build " + mixin,
	}
	if !reflect.DeepEqual(builds, wantBuilds) {
		t.Fatalf("builds\n got %q\nwant %q", builds, wantBuilds)
	}
	if len(h.d.creates) != 1 {
		t.Fatalf("%d creates", len(h.d.creates))
	}
	req := h.d.creates[0]
	if req.Agent != workloadAgent || *req.Name != "kit-tck-ABC" || *req.Mode != "mountless" || !*req.Start {
		t.Fatalf("create request %+v", req)
	}
	kits := *req.Kits
	if len(kits) != 3 || kits[0].Ref != "sandpit.invalid/kit/hello:abc" || kits[2].Ref != "docker.io/x/kit:1" {
		t.Fatalf("kits %+v", kits)
	}
	if got := *kits[0].Args; !reflect.DeepEqual(got, map[string]string{"colour": "blue"}) {
		t.Fatalf("args of the workload %v", got)
	}
	if got := *kits[1].Args; !reflect.DeepEqual(got, map[string]string{"size": "big"}) {
		t.Fatalf("args of the mixin %v", got)
	}
	if got := *kits[2].Args; !reflect.DeepEqual(got, map[string]string{"other": "1"}) {
		t.Fatalf("args of the reference %v", got)
	}
	// The claim limit holds lifecycle@1 and clipboard@1 back.
	wantRejects := []string{
		"com.docker.sandbox/clipboard@1",
		"com.docker.sandbox/lifecycle@1",
		"com.docker.sandbox/volume@1",
	}
	if !reflect.DeepEqual(*req.RejectCapabilities, wantRejects) {
		t.Fatalf("rejects %v", *req.RejectCapabilities)
	}
	if len(h.d.grants) != 1 || !reflect.DeepEqual(*h.d.grants[0].RejectCapabilities, wantRejects) {
		t.Fatalf("grants %+v", h.d.grants)
	}
	if !reflect.DeepEqual(*req.Env, map[string]string{"A": "B"}) {
		t.Fatalf("env %v", *req.Env)
	}
	if want := []string{"custom global/kit-tck kit-tck.invalid"}; !reflect.DeepEqual(h.d.secretOps, want) {
		t.Fatalf("secret calls %v", h.d.secretOps)
	}
	// The skill store has the marker skill of the suite.
	store := *req.KitOptions.SkillsHostStore
	if _, err := os.Stat(filepath.Join(store, defaultSkill, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	rec, err := h.st.load("kit-tck-ABC")
	if err != nil || rec == nil {
		t.Fatalf("record %v %v", rec, err)
	}
	if !reflect.DeepEqual(rec.Kits, []string{work, mixin, "docker.io/x/kit:1"}) || !reflect.DeepEqual(rec.Rejects, wantRejects) {
		t.Fatalf("record %+v", rec)
	}
	// The secret is in no command line and in no file of the adapter.
	for _, c := range h.cli.commands() {
		if strings.Contains(c, "s3cr3t") {
			t.Fatalf("command line %q has the secret", c)
		}
	}
	_ = filepath.Walk(h.st.dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			if data, _ := os.ReadFile(p); strings.Contains(string(data), "s3cr3t") {
				t.Errorf("%s has the secret", p)
			}
		}
		return nil
	})

	// A second create changes only the value of the secret.
	h.mustRun("create", "docker.io/x/kit:1", "--name", "kit-tck-DEF")
	if want := "put global/kit-tck"; h.d.secretOps[1] != want {
		t.Fatalf("secret calls %v", h.d.secretOps)
	}
	if code := h.run("create", "docker.io/x/kit:1", "--name", "kit-tck-DEF"); code != exitFailed {
		t.Fatalf("a create with a name in use exits with %d", code)
	}
}

func TestCreateWorkspaceMode(t *testing.T) {
	for _, mode := range []string{"host", "cloned", "none"} {
		h := newHarness(t)
		if code := h.run("create", "/no/such/kit", "--workspace-mode", mode); code != exitRefused {
			t.Fatalf("mode %s exits with %d", mode, code)
		}
		if got, want := h.stderr.String(), "unsupported workspace mode: "+mode+"\n"; got != want {
			t.Fatalf("stderr %q, want %q", got, want)
		}
		if len(h.d.creates) != 0 || len(h.cli.calls) != 0 {
			t.Fatal("the adapter did work before the refusal")
		}
	}
	h := newHarness(t)
	h.mustRun("create", "docker.io/x/kit:1", "--workspace-mode", "internal")
}

func TestCreateRefusal(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{&client.Error{Status: 400, Code: "invalid_argument", Reason: client.ReasonKitCapabilityUnsupported, Message: "no"}, exitRefused},
		{&client.Error{Status: 400, Code: "invalid_argument", Reason: client.ReasonKitInvalid, Message: "no"}, exitRefused},
		{&client.Error{Status: 403, Code: "forbidden", Reason: client.ReasonOrgLocked, Message: "no"}, exitRefused},
		{&client.Error{Status: 500, Code: "internal", Message: "broken"}, exitFailed},
	} {
		h := newHarness(t)
		h.d.createErr = tc.err
		h.d.keepOnError = true
		if code := h.run("create", "docker.io/x/kit:1", "--name", "kit-tck-X1"); code != tc.code {
			t.Fatalf("%v: exit %d, want %d", tc.err, code, tc.code)
		}
		if h.stdout.Len() != 0 {
			t.Fatalf("a failed create printed %q", h.stdout.String())
		}
		if !slices.Contains(h.d.removed, "kit-tck-X1") {
			t.Fatalf("the adapter kept the sandbox of a failed create")
		}
		if rec, _ := h.st.load("kit-tck-X1"); rec != nil {
			t.Fatal("the adapter kept the state of a failed create")
		}
	}
}

// TestRefusalNamesOperand checks that the text of a refusal names a built
// kit by its folder, not by the reference that the adapter built.
func TestRefusalNamesOperand(t *testing.T) {
	h := newHarness(t)
	h.cli.answer = buildAnswer
	work := writeKit(t, t.TempDir(), "hello", testWorkload)
	h.d.createErr = &client.Error{Status: 409, Code: "conflict", Reason: client.ReasonKitInvalid,
		Message: "agent-context@1 (request capabilities[0] of the kit sandpit.invalid/kit/hello:abc), and sandpit.invalid/kit/hello:abc: no"}
	h.d.keepOnError = true
	if code := h.run("create", work, "--name", "kit-tck-N1"); code != exitRefused {
		t.Fatalf("exit %d, want %d (%s)", code, exitRefused, h.stderr.String())
	}
	want := "agent-context@1 (request capabilities[0] of the kit " + work + "), and " + work + ": no"
	if got := h.stderr.String(); !strings.Contains(got, want) || strings.Contains(got, "sandpit.invalid") {
		t.Fatalf("stderr %q, want %q", got, want)
	}
}

// TestReplaceRefs checks that only whole kit references change.
func TestReplaceRefs(t *testing.T) {
	names := map[string]string{"r.io/k:1": "/f/k", "r.io/k:1.2": "/f/k2", "docker.io/x/kit:1": "x/kit:1"}
	for _, tc := range []struct{ in, want string }{
		{"kit r.io/k:1 is bad", "kit /f/k is bad"},
		{"kit r.io/k:1: bad. r.io/k:1.", "kit /f/k: bad. /f/k."},
		{"kit r.io/k:1.2 wins", "kit /f/k2 wins"},
		{"kit r.io/k:10 and xr.io/k:1 and r.io/k:1x stay", "kit r.io/k:10 and xr.io/k:1 and r.io/k:1x stay"},
		{"kit r.io/k:1:2 stays", "kit r.io/k:1:2 stays"},
		{`kit "docker.io/x/kit:1"`, `kit "x/kit:1"`},
		{"", ""},
	} {
		if got := replaceRefs(tc.in, names); got != tc.want {
			t.Errorf("replaceRefs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	base := &client.Error{Status: 409, Reason: client.ReasonKitInvalid, Message: "no kit"}
	if err := withOperands(base, []string{"/f/k"}, []api.KitRefArgs{{Ref: "r.io/k:1"}}); err != error(base) {
		t.Errorf("an error with no reference changed: %v", err)
	}
	if withOperands(nil, nil, nil) != nil {
		t.Error("no error gave an error")
	}
}

func TestCreateClipboard(t *testing.T) {
	h := newHarness(t)
	clip := t.TempDir()
	data := t.TempDir()
	h.d.caps = append(h.d.caps, "clipboard@1")
	// The data folder of the first sandbox of the fake.
	h.data["000000000001"] = data
	if err := os.Mkdir(filepath.Join(data, clipboardDir), 0o700); err != nil {
		t.Fatal(err)
	}
	h.mustRun("create", "docker.io/x/kit:1", "--name", "kit-tck-C1", "--clipboard-isolated", clip)
	req := h.d.creates[0]
	if *req.Start {
		t.Fatal("a create with a clipboard folder starts at once")
	}
	target, err := os.Readlink(filepath.Join(data, clipboardDir))
	if err != nil || target != clip {
		t.Fatalf("link %q %v", target, err)
	}
	if !reflect.DeepEqual(h.d.started, []string{"kit-tck-C1"}) {
		t.Fatalf("started %v", h.d.started)
	}
}

func TestCreateDockerAuth(t *testing.T) {
	h := newHarness(t)
	in := filepath.Join(t.TempDir(), "auth.json")
	input := `{"version":1,"bindings":{"registry.test":{"username":"u","password":"pw-123"}},"routes":{"registry.test":"127.0.0.1:5000"},"trust":"/ca.pem"}`
	if err := os.WriteFile(in, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun("create", "docker.io/x/kit:1", "--name", "kit-tck-D1", "--docker-auth-config", in)
	p := *h.d.creates[0].KitOptions.DockerAuthConfig
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file %v %v", fi, err)
	}
	data, _ := os.ReadFile(p)
	var cfg struct {
		Auths map[string]struct{ Auth string } `json:"auths"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.Auths["registry.test"].Auth != "dTpwdy0xMjM=" {
		t.Fatalf("config %s %v", data, err)
	}
	// rm removes the files of the adapter.
	h.mustRun("rm", "kit-tck-D1")
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("rm kept %s: %v", p, err)
	}
}

func TestDockerConfigJSONErrors(t *testing.T) {
	for _, in := range []string{
		`not json pw-secret`,
		`{"version":2,"bindings":{"r":{"username":"u","password":"pw-secret"}}}`,
		`{"version":1,"bindings":{"r/x":{"username":"u","password":"pw-secret"}}}`,
		`{"version":1,"bindings":{"r":{"username":"","password":"pw-secret"}}}`,
		`{"version":1,"bindings":{"r":{"username":"us:er","password":"pw-secret"}}}`,
	} {
		_, err := dockerConfigJSON([]byte(in))
		if err == nil {
			t.Fatalf("%s: no error", in)
		}
		if strings.Contains(err.Error(), "pw-secret") || strings.Contains(err.Error(), "us:er") {
			t.Fatalf("error %q has a credential", err)
		}
	}
}

func TestSkillStore(t *testing.T) {
	h := newHarness(t)
	h.env[envSkillName] = "Bad Name"
	if code := h.run("create", "docker.io/x/kit:1", "--name", "kit-tck-S0"); code != exitFailed {
		t.Fatalf("a bad skill name exits with %d", code)
	}
	delete(h.env, envSkillName)
	h.mustRun("create", "docker.io/x/kit:1", "--name", "kit-tck-S1", "--skills-host-store", "empty", "--skills-host-mode", "readonly")
	o := h.d.creates[len(h.d.creates)-1].KitOptions
	if ents, err := os.ReadDir(*o.SkillsHostStore); err != nil || len(ents) != 0 {
		t.Fatalf("empty store %v %v", ents, err)
	}
	if *o.SkillsHostMode != "readonly" {
		t.Fatalf("mode %v", *o.SkillsHostMode)
	}
	h.mustRun("create", "docker.io/x/kit:1", "--name", "kit-tck-S2", "--skills-host-store", "missing")
	o = h.d.creates[len(h.d.creates)-1].KitOptions
	if _, err := os.Stat(*o.SkillsHostStore); !os.IsNotExist(err) {
		t.Fatalf("missing store %v", err)
	}
}

func TestRecreateAndSelectionPolicy(t *testing.T) {
	h := newHarness(t)
	h.cli.answer = buildAnswer
	root := t.TempDir()
	work := writeKit(t, root, "hello", testWorkload)
	h.mustRun("create", work, "--arg", "colour=blue", "--name", "kit-tck-R1", "--reject-capability", "volume@1")

	// A recreate with no kits keeps the kits, the args and the rejects.
	h.mustRun("recreate", "kit-tck-R1", "--arg", "greeting=yo")
	req := h.d.recreates[0]
	if req.RejectCapabilities != nil {
		t.Fatalf("a recreate with no policy sends rejects %v", *req.RejectCapabilities)
	}
	if got := *(*req.Kits)[0].Args; !reflect.DeepEqual(got, map[string]string{"colour": "blue"}) {
		t.Fatalf("args %v", got)
	}
	if last := h.cli.commands()[len(h.cli.calls)-1]; !strings.Contains(last, "--arg greeting=yo") {
		t.Fatalf("build %q", last)
	}
	if g := h.d.grants[len(h.d.grants)-1]; !reflect.DeepEqual(*g.RejectCapabilities, []string{"com.docker.sandbox/volume@1"}) {
		t.Fatalf("grant rejects %v", *g.RejectCapabilities)
	}

	// selection-policy applies at the next recreate, then clears.
	h.mustRun("selection-policy", "kit-tck-R1", "--reject-capability", "lifecycle@1")
	if len(h.d.recreates) != 1 {
		t.Fatal("selection-policy recreated the sandbox")
	}
	h.mustRun("recreate", "kit-tck-R1")
	req = h.d.recreates[1]
	if req.RejectCapabilities == nil || !reflect.DeepEqual(*req.RejectCapabilities, []string{"com.docker.sandbox/lifecycle@1"}) {
		t.Fatalf("rejects %v", req.RejectCapabilities)
	}
	h.mustRun("selection-policy", "kit-tck-R1")
	h.mustRun("recreate", "kit-tck-R1")
	if req = h.d.recreates[2]; req.RejectCapabilities == nil || len(*req.RejectCapabilities) != 0 {
		t.Fatalf("a cleared policy sends %v", req.RejectCapabilities)
	}

	// Kits on the command line replace the kits.
	other := writeKit(t, root, "extra", testMixin)
	h.mustRun("recreate", "kit-tck-R1", work, other)
	if got := len(*h.d.recreates[3].Kits); got != 2 {
		t.Fatalf("%d kits", got)
	}
	if code := h.run("recreate", "kit-tck-NONE"); code != exitFailed {
		t.Fatalf("recreate of an unknown sandbox exits with %d", code)
	}
}

func TestExecAndLifecycle(t *testing.T) {
	h := newHarness(t)
	h.mustRun("create", "docker.io/x/kit:1", "--name", "kit-tck-E1")
	h.cli.answer = func(args []string) (string, int) {
		if args[1] == "exec" {
			return "out\n", 7
		}
		return "", 0
	}
	if code := h.run("exec", "kit-tck-E1", "--cwd", "/w", "--env", "A=1", "--", "sh", "-c", "exit 7"); code != 7 {
		t.Fatalf("exec exits with %d", code)
	}
	if h.stdout.String() != "out\n" {
		t.Fatalf("exec printed %q", h.stdout.String())
	}
	cmds := h.cli.commands()
	if want := "--no-input exec -w /w -e A=1 kit-tck-E1 -- sh -c exit 7"; cmds[len(cmds)-1] != want {
		t.Fatalf("exec command %q", cmds[len(cmds)-1])
	}
	h.cli.answer = nil
	h.mustRun("stop", "kit-tck-E1")
	h.mustRun("start", "kit-tck-E1")
	cmds = h.cli.commands()
	if cmds[len(cmds)-2] != "--no-input stop kit-tck-E1" || cmds[len(cmds)-1] != "--no-input start kit-tck-E1" {
		t.Fatalf("commands %q", cmds)
	}
	if out := h.mustRun("status", "kit-tck-E1"); out != "running\n" {
		t.Fatalf("status %q", out)
	}
	h.d.sandboxes["kit-tck-E1"].State = api.SandboxStateStopped
	if out := h.mustRun("status", "kit-tck-E1"); out != "stopped\n" {
		t.Fatalf("status %q", out)
	}
	h.mustRun("wait-idle", "kit-tck-E1")
	if n := len(h.cli.commands()); n != len(cmds) {
		t.Fatal("wait-idle connected to a stopped sandbox")
	}
	h.d.sandboxes["kit-tck-E1"].State = api.SandboxStateRunning
	h.mustRun("wait-idle", "kit-tck-E1")
	if last := h.cli.commands()[len(h.cli.calls)-1]; last != "--no-input exec kit-tck-E1 -- true" {
		t.Fatalf("wait-idle %q", last)
	}
	h.mustRun("rm", "kit-tck-E1")
	if last := h.cli.commands()[len(h.cli.calls)-1]; last != "--no-input rm -f kit-tck-E1" {
		t.Fatalf("rm %q", last)
	}
	delete(h.d.sandboxes, "kit-tck-E1")
	h.mustRun("rm", "kit-tck-E1")
	if code := h.run("status", "kit-tck-E1"); code != exitFailed {
		t.Fatalf("status of a removed sandbox exits with %d", code)
	}
}

func TestVolumes(t *testing.T) {
	h := newHarness(t)
	h.d.volumes = []api.Volume{
		{Name: "v1", Path: "/data", Sandbox: "kit-tck-V1", Storage: api.VolumeStorageBlock},
		{Name: "v2", Path: "/cache", Sandbox: "kit-tck-V1", Storage: api.VolumeStorageBlock},
		{Name: "v3", Path: "/tmp/x", Sandbox: "kit-tck-V1", Storage: api.VolumeStorage("tmpfs")},
		{Name: "v4", Path: "/data", Sandbox: "kit-tck-V2", Storage: api.VolumeStorageBlock},
	}
	if out := h.mustRun("volume-paths", "kit-tck-V1"); out != `["/cache","/data"]`+"\n" {
		t.Fatalf("volume-paths %q", out)
	}
	if out := h.mustRun("volume-storage", "kit-tck-NONE"); out != "[]\n" {
		t.Fatalf("volume-storage %q", out)
	}
	h.mustRun("volume-rm", "kit-tck-V1", "/data")
	if last := h.cli.commands()[0]; last != "--no-input kit volumes rm --sandbox kit-tck-V1 v1" {
		t.Fatalf("volume-rm %q", last)
	}
	h.mustRun("volume-rm", "kit-tck-NONE")
	if len(h.cli.calls) != 1 {
		t.Fatal("volume-rm of no volume ran the CLI")
	}
}

func TestHostMounts(t *testing.T) {
	h := newHarness(t)
	h.cli.answer = buildAnswer
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "f.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	h.d.mounts = []api.HostMount{
		{Id: "aaaa-bbbb", Identity: "sandpit.invalid/kit/host-mount", Path: "/srv", HostPath: folder},
		{Id: "cccc-dddd", Identity: "example.com/other", Path: "/x", HostPath: "/nowhere"},
	}
	kit := writeKit(t, t.TempDir(), "host-mount", testMixin)
	out := h.mustRun("host-mounts", kit)
	var list []hostMount
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || list[0].ID != "aaaa-bbbb" || list[0].HostPath != folder {
		t.Fatalf("host-mounts %q %v", out, err)
	}
	if out := h.mustRun("host-mount-read", "aaaa-bbbb", "f.txt"); out != "hello" {
		t.Fatalf("host-mount-read %q", out)
	}
	if code := h.run("host-mount-read", "aaaa-bbbb", "link"); code != exitFailed {
		t.Fatalf("a link out of the folder exits with %d", code)
	}
	if code := h.run("host-mount-read", "eeee-ffff", "f.txt"); code != exitFailed {
		t.Fatalf("an unknown folder exits with %d", code)
	}
	calls := len(h.cli.calls)
	h.mustRun("host-mount-rm", "eeee-ffff")
	if len(h.cli.calls) != calls {
		t.Fatal("host-mount-rm of an unknown folder ran the CLI")
	}
	h.mustRun("host-mount-rm", "aaaa-bbbb")
	if last := h.cli.commands()[len(h.cli.calls)-1]; last != "--no-input kit host-mounts rm aaaa-bbbb" {
		t.Fatalf("host-mount-rm %q", last)
	}
}

func TestSelection(t *testing.T) {
	h := newHarness(t)
	h.d.kits["kit-tck-S1"] = &api.SandboxKit{}
	if out := h.mustRun("selection", "kit-tck-S1"); out != `{"selection":{"selected":[],"skipped":[]},"surface":{}}`+"\n" {
		t.Fatalf("selection %q", out)
	}
	sel := []map[string]any{{"path": "capabilities[0]", "kit": "x"}}
	surface := map[string]any{"volumes": []any{}}
	h.d.kits["kit-tck-S1"] = &api.SandboxKit{Selection: &api.KitSelection{Selected: &sel}, Surface: &surface}
	out := h.mustRun("selection", "kit-tck-S1")
	var got selectionOut
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Selection.Selected) != 1 || got.Selection.Skipped == nil || got.Surface["volumes"] == nil {
		t.Fatalf("selection %q %v", out, err)
	}
}

// TestSelectionOperands checks that selection gives the suite its kit
// operands in place of the kit references of the daemon, also after a
// recreate with other kits, and keeps the source of another kit.
func TestSelectionOperands(t *testing.T) {
	h := newHarness(t)
	h.cli.answer = buildAnswer
	root := t.TempDir()
	work := writeKit(t, root, "hello", testWorkload)
	h.mustRun("create", work, "docker.io/x/kit:1", "--name", "kit-tck-O1")
	if rec, err := h.st.load("kit-tck-O1"); err != nil || !slices.Equal(rec.Refs, []string{"sandpit.invalid/kit/hello:abc", "docker.io/x/kit:1"}) {
		t.Fatalf("record %+v %v", rec, err)
	}
	source := func(kit, path string) map[string]any { return map[string]any{"kit": kit, "path": path} }
	selected := []map[string]any{
		{"kit": "sandpit.invalid/kit/hello:abc", "path": "capabilities[0]",
			"source":        source("sandpit.invalid/kit/hello:abc", "capabilities[0]"),
			"memberSources": []any{source("sandpit.invalid/kit/hello:abc", "capabilities[0]")}},
		// A source of another kit, from the publisher of the kit.
		{"kit": "docker.io/x/kit:1", "path": "capabilities[1]",
			"source":        source("registry.example/feature:1.0.0", "capabilities[0]"),
			"memberSources": []any{source("registry.example/feature:1.0.0", "capabilities[0].group.capabilities[0]")}},
	}
	skipped := []map[string]any{
		{"kit": "docker.io/x/kit:1", "path": "capabilities[0]",
			"source":        source("docker.io/x/kit:1", "capabilities[0]"),
			"memberSources": []any{source("docker.io/x/kit:1", "capabilities[0]")}},
	}
	h.d.kits["kit-tck-O1"] = &api.SandboxKit{Selection: &api.KitSelection{Selected: &selected, Skipped: &skipped}}
	var got struct {
		Selection struct {
			Selected []spec.SelectionRecord `json:"selected"`
			Skipped  []spec.SelectionRecord `json:"skipped"`
		} `json:"selection"`
	}
	if err := json.Unmarshal([]byte(h.mustRun("selection", "kit-tck-O1")), &got); err != nil {
		t.Fatal(err)
	}
	sel, skip := got.Selection.Selected, got.Selection.Skipped
	if len(sel) != 2 || len(skip) != 1 {
		t.Fatalf("records %+v", got)
	}
	if sel[0].Source.Kit != work || !slices.Equal(sel[0].MemberSources, []spec.CapabilitySource{*sel[0].Source}) {
		t.Fatalf("the built kit is not named by its folder: %+v", sel[0])
	}
	if sel[1].Source.Kit != "registry.example/feature:1.0.0" || sel[1].MemberSources[0].Kit != "registry.example/feature:1.0.0" {
		t.Fatalf("the source of another kit changed: %+v", sel[1])
	}
	if skip[0].Source.Kit != "docker.io/x/kit:1" {
		t.Fatalf("a kit reference changed: %+v", skip[0])
	}

	// The daemon keeps the normalised reference; a recreate with other
	// kits changes the names.
	other := writeKit(t, root, "extra", testMixin)
	h.mustRun("recreate", "kit-tck-O1", other, "x/kit:1")
	skipped[0]["source"] = source("docker.io/x/kit:1", "capabilities[0]")
	selected = selected[:1]
	selected[0]["source"] = source("sandpit.invalid/kit/extra:abc", "capabilities[0]")
	h.d.kits["kit-tck-O1"] = &api.SandboxKit{Selection: &api.KitSelection{Selected: &selected, Skipped: &skipped}}
	if err := json.Unmarshal([]byte(h.mustRun("selection", "kit-tck-O1")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Selection.Selected[0].Source.Kit != other || got.Selection.Skipped[0].Source.Kit != "x/kit:1" {
		t.Fatalf("after a recreate %+v", got)
	}
}

func TestUsageExit(t *testing.T) {
	h := newHarness(t)
	if code := h.run("bogus"); code != exitFailed {
		t.Fatalf("an unknown verb exits with %d", code)
	}
	if !strings.HasPrefix(h.stderr.String(), prefix) {
		t.Fatalf("stderr %q", h.stderr.String())
	}
}

func TestCLIName(t *testing.T) {
	for args, want := range map[string]string{
		"--no-input exec -w /secret NAME -- cat": "exec",
		"--no-input -q kit build --arg a=b DIR":  "kit build",
		"--no-input kit volumes rm --sandbox x":  "kit volumes",
		"rm -f NAME":                             "rm",
	} {
		if got := cliName(strings.Fields(args)); got != want {
			t.Errorf("cliName(%q) = %q, want %q", args, got, want)
		}
	}
}

func TestNewExecCLIDropsSecret(t *testing.T) {
	// The folder of true and false is not the same on each system.
	prog := func(name string) string {
		t.Helper()
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("the test needs the program %s: %v", name, err)
		}
		return p
	}
	truePath, falsePath := prog("true"), prog("false")
	c, err := newExecCLI(func(k string) string {
		if k == envSandpit {
			return truePath
		}
		return ""
	}, []string{"PATH=/bin", envBoundSecret + "=v", "KIT_TCK_SKILL_NAME=x"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.env, []string{"PATH=/bin", "KIT_TCK_SKILL_NAME=x"}) {
		t.Fatalf("env %q", c.env)
	}
	if _, err := c.output(t.Context(), "version"); err != nil {
		t.Fatal(err)
	}
	c.path = falsePath
	_, err = c.output(t.Context(), "--no-input", "exec", "NAME", "--", "secret-arg")
	if err == nil || strings.Contains(err.Error(), "secret-arg") || !strings.Contains(err.Error(), "sandpit exec exited with 1") {
		t.Fatalf("error %v", err)
	}
	if code, err := c.stream(t.Context(), nil, nil, "x"); err != nil || code != 1 {
		t.Fatalf("stream %d %v", code, err)
	}
}

func TestStoreLoad(t *testing.T) {
	h := newHarness(t)
	if rec, err := h.st.load("kit-tck-none"); rec != nil || err != nil {
		t.Fatalf("load %v %v", rec, err)
	}
	if err := os.WriteFile(h.st.recordPath("kit-tck-x"), []byte(`{"name":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.load("kit-tck-x"); err == nil {
		t.Fatal("load takes a record of another name")
	}
	big := make([]byte, maxRecordBytes+2)
	if err := os.WriteFile(h.st.recordPath("kit-tck-y"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.load("kit-tck-y"); err == nil {
		t.Fatal("load takes a record that is too large")
	}
	if _, err := openStore(func(string) string { return "relative" }); err == nil {
		t.Fatal("openStore takes a relative folder")
	}
}
