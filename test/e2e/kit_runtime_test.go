//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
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
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of the kit runtime: sbx@1, lifecycle@1 and long-running@1.

// layerFile is a file or a folder of a test layer.
type layerFile struct {
	name    string
	content string
	mode    int64
	uid     int
	dir     bool
}

// testLayer makes an image layer with the files.
func testLayer(t *testing.T, files []layerFile) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: f.mode, Uid: f.uid, Gid: f.uid, Typeflag: tar.TypeReg, Size: int64(len(f.content))}
		if f.dir {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if !f.dir {
			if _, err := tw.Write([]byte(f.content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// newRuntimeKit writes a kit made from the test template of d, with the
// extra layer files and the image config changes of edit, to a new OCI
// layout, and returns its reference.
func newRuntimeKit(t *testing.T, d *Daemon, k e2eKit, files []layerFile, edit func(*v1.Config)) string {
	t.Helper()
	src := templateImage(t, d)
	var err error
	if len(files) > 0 {
		if src, err = mutate.AppendLayers(src, testLayer(t, files)); err != nil {
			t.Fatal(err)
		}
	}
	cf, err := src.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cf = cf.DeepCopy()
	if edit != nil {
		edit(&cf.Config)
	}
	if src, err = mutate.ConfigFile(src, cf); err != nil {
		t.Fatal(err)
	}
	img := kitImage(t, src, "E2E runtime kit", k)
	dir := filepath.Join(t.TempDir(), "kit")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "1.0"})); err != nil {
		t.Fatal(err)
	}
	return kits.PrefixLayout + dir + ":1.0"
}

// lifecycleRequest returns a lifecycle@1 request with the config l.
func lifecycleRequest(t *testing.T, l spec.Lifecycle) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(e2eCap(t, "lifecycle@1", false), l)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// pollGuestFile waits until the guest file p has want.
func pollGuestFile(t *testing.T, d *Daemon, name, p, want string) {
	t.Helper()
	Poll(t, time.Minute, p+" has "+want, func() error {
		r := d.Exec(t, name, "cat", p)
		if r.Code != 0 || r.Stdout != want {
			return fmt.Errorf("%s: %q (exit code %d)", p, r.Stdout, r.Code)
		}
		return nil
	})
}

// sbxBash is the /bin/bash of the sbx@1 test kit. The test template has
// no bash. This small stand-in reads the file of BASH_ENV, as bash does
// for a command that is not interactive, and then runs sh.
const sbxBash = `#!/bin/sh
if [ -n "$BASH_ENV" ]; then . "$BASH_ENV"; fi
exec /bin/sh "$@"
`

// TestKitSbx checks a workload kit with sbx@1 and long-running@1: the
// image user runs the workload and the execs, bash starts the workload
// with BASH_ENV, the sbx@1 variables come last, and the workload keeps
// running when an attach ends.
func TestKitSbx(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	files := []layerFile{
		{name: "etc/passwd", mode: 0o644, content: "root:x:0:0:root:/root:/bin/sh\nsbxagent:x:1234:1234:kit user:/home/sbxagent:/bin/sh\nnobody:x:65534:65534:nobody:/:/sbin/nologin\n"},
		{name: "etc/group", mode: 0o644, content: "root:x:0:root\nsbxagent:x:1234:\nkittools:x:3000:sbxagent\nnogroup:x:65534:\n"},
		{name: "etc/kit-bash-env", mode: 0o644, content: "export FROM_BASH_ENV=yes\n"},
		{name: "bin/bash", mode: 0o755, content: sbxBash},
		{name: "home/", mode: 0o755, dir: true},
		{name: "home/sbxagent/", mode: 0o755, uid: 1234, dir: true},
	}
	workload := `echo "workload $(id -u) $(id -G) $FROM_BASH_ENV $IS_SANDBOX $SANDBOX_NAME ${WORKSPACE_DIR:-none} $SHELL" > /var/tmp/workload.out; exec /bin/sh`
	ref := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{e2eCap(t, "sbx@1", false), e2eCap(t, "long-running@1", false)}}, files, func(c *v1.Config) {
		c.User = "sbxagent"
		c.Env = append(c.Env, "BASH_ENV=/etc/kit-bash-env", "SANDBOX_NAME=from-image")
		c.Entrypoint = []string{"/bin/sh", "-c", workload}
		c.Cmd = nil
	})

	ws := NewWorkspace(t)
	gws := GuestPath(t, ws)
	name := UniqueName("kitsbx")
	if err := createKitSandbox(ctx, t, d, name, ws, true, api.KitRefArgs{Ref: ref}); err != nil {
		t.Fatalf("create an sbx@1 sandbox: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// The workload runs as the image user, under bash, with the sbx@1
	// variables of the runtime.
	pollGuestFile(t, d, name, "/var/tmp/workload.out",
		"workload 1234 1234 3000 yes 1 "+name+" "+gws+" /bin/bash\n")

	// An exec runs as the image user too, with the same variables.
	if out := d.Sh(t, name, `echo "$(id -u) $IS_SANDBOX $SANDBOX_NAME $HOME"`); out != "1234 1 "+name+" /home/sbxagent\n" {
		t.Errorf("exec: %q", out)
	}
	// The guest agent does not make its own agent user in the image.
	if out := d.Sh(t, name, "cut -d: -f1 /etc/passwd"); out != "root\nsbxagent\nnobody\n" {
		t.Errorf("the users of the image: %q", out)
	}

	// On vz, the files of the shares belong to the image user, so it can
	// write to a direct workspace. The backends of Linux show the owner of
	// the host, which is another user here.
	if Backend() == backendVZ {
		if out := d.Sh(t, name, `cd "$WORKSPACE_DIR" && echo kit > from-kit.txt && stat -c "%u %a" . from-kit.txt`); out != "1234 755\n1234 644\n" {
			t.Errorf("a write to the workspace: %q", out)
		}
		if data, err := os.ReadFile(filepath.Join(ws, "from-kit.txt")); err != nil || string(data) != "kit\n" {
			t.Errorf("the file on the host: %q, %v", data, err)
		}
	}

	// long-running@1: the workload keeps running after an attach ends.
	tm := d.StartTerm(t, "attach", name)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", termTimeout)
	tm.Send("echo attached-$(id -u)-$FROM_BASH_ENV\r")
	tm.Expect("attached-1234-yes", termTimeout)
	tm.Send(detachKeys)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Fatalf("attach exit code %d after a detach; output:\n%q", code, tm.Output())
	}
	time.Sleep(2 * time.Second)
	if got := d.Inspect(t, name); got.State != api.SandboxStateRunning || got.AgentSession == nil || !got.AgentSession.Running {
		t.Fatalf("after the detach: state %s, agent session %+v", got.State, got.AgentSession)
	}

	// A restart runs the workload again as the image user.
	d.Sh(t, name, "rm /var/tmp/workload.out")
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	pollGuestFile(t, d, name, "/var/tmp/workload.out",
		"workload 1234 1234 3000 yes 1 "+name+" "+gws+" /bin/bash\n")

	// sbx@1 needs a user in the image config.
	noUser := newRuntimeKit(t, d, e2eKit{version: "1.0.1", caps: []spec.Capability{e2eCap(t, "sbx@1", false)}}, nil, func(c *v1.Config) { c.User = "" })
	err := createKitSandbox(ctx, t, d, UniqueName("kitnouser"), "", false, api.KitRefArgs{Ref: noUser})
	e := wantClientErr(t, err, client.CodeInvalid, client.ReasonKitInvalid)
	if !strings.Contains(e.Message, "no user") {
		t.Errorf("message %q", e.Message)
	}
}

// TestKitLifecycle checks the hooks and the files of lifecycle@1: the
// install hooks run once, the startup hooks and the files at each start,
// a background hook keeps running, a hook gets only its baseline
// variables, the interactive tail is the launch command, and a hook that
// fails stops the start with its exit code and without its output.
func TestKitLifecycle(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	no := false
	l := spec.Lifecycle{
		Install: []spec.InstallHook{{
			Command:     spec.CommandLine{"/bin/sh", "-c", "echo i >> /var/tmp/install.count; env | cut -d= -f1 | sort > /var/tmp/install.env"},
			Description: "count the installs",
		}},
		Startup: []spec.StartupHook{
			{Command: spec.CommandLine{"/bin/sh", "-c", "echo s >> /var/tmp/startup.count; id -u > /var/tmp/startup.uid"}},
			{Command: spec.CommandLine{"/bin/sh", "-c", "echo $$ > /var/tmp/background.pid; exec sleep 3600"}, Background: true},
		},
		Files: []spec.File{
			{Path: "/var/tmp/kit/written", Content: "kit-file\n"},
			{Path: "/var/tmp/kit/kept", Content: "kit\n", Overwrite: &no},
			{Path: "/var/tmp/kit/run.sh", Content: "#!/bin/sh\necho run\n", Mode: "0750"},
		},
		Interactive: []string{"-c", "echo $0 > /var/tmp/launch.out; exec /bin/sh", "interactive-tail"},
	}
	ref := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{lifecycleRequest(t, l)}}, nil, func(c *v1.Config) {
		c.Entrypoint = []string{"/bin/sh"}
		c.Cmd = []string{"-c", "echo cmd > /var/tmp/launch.out; exec /bin/sh"}
		c.Env = append(c.Env, "IMAGE_ONLY=image")
	})
	name := UniqueName("kitlc")
	if err := createKitSandbox(ctx, t, d, name, "", true, api.KitRefArgs{Ref: ref}); err != nil {
		t.Fatalf("create a lifecycle@1 sandbox: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// The interactive tail runs after the Entrypoint, not the Cmd.
	pollGuestFile(t, d, name, "/var/tmp/launch.out", "interactive-tail\n")
	if got := d.Sh(t, name, "cat /var/tmp/install.count /var/tmp/startup.count"); got != "i\ns\n" {
		t.Errorf("hook counts %q", got)
	}
	// A startup hook runs as the agent user, the user of an exec.
	if uid, want := d.Sh(t, name, "cat /var/tmp/startup.uid"), d.Sh(t, name, "id -u"); uid != want {
		t.Errorf("startup hook user %q, want %q", uid, want)
	}
	// A hook gets only the baseline variables.
	allowed := []string{"HOME", "HOSTNAME", "OLDPWD", "PATH", "PWD", "SHLVL", "_"}
	for _, v := range strings.Fields(d.Sh(t, name, "cat /var/tmp/install.env")) {
		if !slices.Contains(allowed, v) {
			t.Errorf("the install hook got the variable %s", v)
		}
	}
	d.Sh(t, name, "kill -0 $(cat /var/tmp/background.pid)")
	if got := d.Sh(t, name, "cat /var/tmp/kit/written /var/tmp/kit/kept; /var/tmp/kit/run.sh; stat -c %a /var/tmp/kit/written /var/tmp/kit/run.sh"); got != "kit-file\nkit\nrun\n600\n750\n" {
		t.Errorf("kit files %q", got)
	}

	// A restart runs the startup hooks and writes the files again, but
	// runs no install hook and keeps a file with overwrite false.
	d.Sh(t, name, "echo user > /var/tmp/kit/kept; echo user > /var/tmp/kit/written")
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	pollGuestFile(t, d, name, "/var/tmp/startup.count", "s\ns\n")
	if got := d.Sh(t, name, "cat /var/tmp/install.count /var/tmp/kit/written /var/tmp/kit/kept"); got != "i\nkit-file\nuser\n" {
		t.Errorf("after the restart: %q", got)
	}
	d.Sh(t, name, "kill -0 $(cat /var/tmp/background.pid)")

	// A startup hook that fails stops the start. The error gives the exit
	// code of the hook, never its output.
	const secret = "hook-output-must-stay-in-the-guest"
	failing := newRuntimeKit(t, d, e2eKit{version: "1.0.1", caps: []spec.Capability{lifecycleRequest(t, spec.Lifecycle{
		Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/sh", "-c", "echo " + secret + "; exit 3"}}},
	})}}, nil, nil)
	failName := UniqueName("kitfail")
	err := createKitSandbox(ctx, t, d, failName, "", true, api.KitRefArgs{Ref: failing})
	if err == nil {
		t.Fatal("a failed startup hook did not stop the start")
	}
	if !strings.Contains(err.Error(), "startup hook 1 of 1, ") || !strings.Contains(err.Error(), "exit code 3") || strings.Contains(err.Error(), secret) {
		t.Errorf("start error: %v", err)
	}
	// The command of the hint shows the line of the guest agent for the hook.
	if r := d.MustRun(t, "logs", failName, "--source", "helper"); !strings.Contains(r.Stdout, "kit startup hook 1: exit code 3 after ") || strings.Contains(r.Stdout, secret) {
		t.Errorf("helper log:\n%s", r.Stdout)
	}
	if strings.Contains(d.Log(), secret) {
		t.Error("the daemon log has the output of a hook")
	}
	if sb := d.Inspect(t, failName); sb.State == api.SandboxStateRunning {
		t.Errorf("the sandbox runs after a failed startup hook")
	}
}
