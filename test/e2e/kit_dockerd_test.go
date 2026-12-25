//go:build e2e

package e2e

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of dockerd@1: the Docker Engine of a kit sandbox.

// kitDockerdWrapper is the dockerd of the test kits. It is first in the
// PATH of the Docker template (/usr/local/sbin). It records its PID and
// the number of its arguments, then runs the dockerd of the template with
// the same PID.
const kitDockerdWrapper = `#!/bin/sh
umask 022
mkdir -p /var/tmp/kit-e2e-docker
echo "$$ $# $*" >> /var/tmp/kit-e2e-docker/argv
exec /usr/local/bin/dockerd "$@"
`

// kitDockerdSilent is a dockerd that runs and never answers.
const kitDockerdSilent = `#!/bin/sh
umask 022
mkdir -p /var/tmp/kit-e2e-docker
echo "$$ $# $*" >> /var/tmp/kit-e2e-docker/argv
exec sleep 100000
`

// kitDockerdConfig is the /etc/docker/daemon.json of the test kits. With
// the group root, the agent user cannot use the socket that dockerd
// makes, so the guest must give the socket to the user of the workload.
const kitDockerdConfig = `{"group": "root"}
`

// kitDockerdBootHook appends a line to a record at each boot: the PID of
// the engine that answers, or "missing" when no engine answers.
const kitDockerdBootHook = `umask 022; mkdir -p /var/tmp/kit-e2e-docker
if docker version >/dev/null 2>&1; then echo "$(cat /var/run/docker.pid)"; else echo missing; fi >> /var/tmp/kit-e2e-docker/boots`

// kitDockerdTokenHook keeps a token in the Docker storage. It writes the
// token only when there is none, so a storage that Sandpit lost gets a
// new token.
const kitDockerdTokenHook = `f=/var/lib/docker/kit-e2e-token
[ -e "$f" ] || { cat /proc/sys/kernel/random/uuid > "$f.tmp" && chmod 0644 "$f.tmp" && mv "$f.tmp" "$f"; }
chmod 0711 /var/lib/docker`

// dockerTemplateImage returns the image of the Docker template from the
// template store of d.
func dockerTemplateImage(t *testing.T, d *Daemon) v1.Image {
	t.Helper()
	tpl := d.PullTemplateRef(t, DockerTemplate())
	p, err := layout.FromPath(filepath.Join(d.Paths.TemplatesDir(), "layout"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := v1.NewHash(tpl.Digest)
	if err != nil {
		t.Fatal(err)
	}
	img, err := p.Image(h)
	if err != nil {
		t.Fatalf("read the Docker template from the store: %v", err)
	}
	return img
}

// newDockerdKit writes a kit made from base and the extra layer files to a
// new OCI layout, and returns its reference.
func newDockerdKit(t *testing.T, base v1.Image, k e2eKit, files []layerFile) string {
	t.Helper()
	src, err := mutate.AppendLayers(base, testLayer(t, files))
	if err != nil {
		t.Fatal(err)
	}
	img := kitImage(t, src, "E2E dockerd kit", k)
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

// dockerdRequest returns a dockerd@1 request. A nil autoStart leaves the
// default (true).
func dockerdRequest(t *testing.T, autoStart *bool) spec.Capability {
	t.Helper()
	c := e2eCap(t, "dockerd@1", false)
	if autoStart == nil {
		return c
	}
	cp, err := spec.CapabilityWithConfig(c, spec.Dockerd{AutoStart: autoStart})
	if err != nil {
		t.Fatal(err)
	}
	return *cp
}

// rootHook returns a lifecycle@1 request with one startup hook that runs
// script as root.
func rootHook(t *testing.T, script string) spec.Capability {
	t.Helper()
	return lifecycleRequest(t, spec.Lifecycle{Startup: []spec.StartupHook{{
		Command: spec.CommandLine{"/bin/sh", "-c", script},
		User:    "0",
	}}})
}

// guestLines returns the lines of the guest file p, read as root, or nil
// when it does not exist.
func guestLines(t *testing.T, d *Daemon, name, p string) []string {
	t.Helper()
	r := d.Run(t, "exec", "-u", "root", name, "--", "sh", "-c", "if [ -e "+p+" ]; then cat "+p+"; fi")
	if r.Code != 0 {
		t.Fatalf("read %s: %s", p, r)
	}
	var lines []string
	for l := range strings.SplitSeq(r.Stdout, "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// rootSh runs script as root in the sandbox and returns its stdout.
func rootSh(t *testing.T, d *Daemon, name, script string) string {
	t.Helper()
	r := d.Run(t, "exec", "-u", "root", name, "--", "sh", "-c", script)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r.Stdout
}

// restart stops and starts the sandbox name.
func restart(t *testing.T, d *Daemon, name string) {
	t.Helper()
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
}

// dockerdKits makes kits with a dockerd wrapper and sandboxes from them.
type dockerdKits struct {
	d *Daemon
	// base is the image of the template with Docker Engine.
	base v1.Image
}

// newDockerdKits starts a daemon and makes the base image.
func newDockerdKits(t *testing.T) dockerdKits {
	t.Helper()
	d := NewDaemon(t)
	return dockerdKits{d: d, base: dockerTemplateImage(t, d)}
}

// kit makes a kit with the program dockerd and the capabilities, and grants
// it.
func (k dockerdKits) kit(ctx context.Context, t *testing.T, version, dockerd string, caps ...spec.Capability) []api.KitRefArgs {
	t.Helper()
	files := []layerFile{
		{name: "usr/", mode: 0o755, dir: true},
		{name: "usr/local/", mode: 0o755, dir: true},
		{name: "usr/local/sbin/", mode: 0o755, dir: true},
		{name: "usr/local/sbin/dockerd", mode: 0o755, content: dockerd},
		{name: "etc/", mode: 0o755, dir: true},
		{name: "etc/docker/", mode: 0o755, dir: true},
		{name: "etc/docker/daemon.json", mode: 0o644, content: kitDockerdConfig},
	}
	refs := []api.KitRefArgs{{Ref: newDockerdKit(t, k.base, e2eKit{version: version, caps: caps}, files)}}
	if _, err := k.d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	return refs
}

// create makes a running sandbox from the kits and returns its name.
func (k dockerdKits) create(ctx context.Context, t *testing.T, refs []api.KitRefArgs) string {
	t.Helper()
	name := UniqueName("kitdk")
	if err := createKitSandbox(ctx, t, k.d, name, "", true, refs...); err != nil {
		t.Fatalf("create: %v", err)
	}
	k.d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	return name
}

// TestKitDockerd checks dockerd@1: the engine answers before the startup
// hooks at each boot, dockerd gets no argument and reads the daemon.json
// of the image, the workload is elevated and can use the socket that the
// guest gives to its user, the Docker storage stays over a stop, a start
// and a recreate, and it is private to the sandbox and goes with rm.
func TestKitDockerd(t *testing.T) {
	k := newDockerdKits(t)
	d := k.d
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	gvisor := Backend() == backendGVisor

	// enginePID returns the PID of the running engine, as root.
	enginePID := func(t *testing.T, name string) string {
		t.Helper()
		return strings.TrimSpace(rootSh(t, d, name, "cat /var/run/docker.pid"))
	}
	// volumes returns the Docker volumes of the sandbox, as the user of
	// the workload.
	volumes := func(t *testing.T, name string) []string {
		t.Helper()
		return strings.Fields(d.Sh(t, name, "docker volume ls -q"))
	}

	auto := k.kit(ctx, t, "1.0.0", kitDockerdWrapper, dockerdRequest(t, nil), rootHook(t, kitDockerdBootHook))
	name := k.create(ctx, t, auto)

	t.Run("engine", func(t *testing.T) {
		pid := enginePID(t, name)
		// The startup hook saw the engine of this boot.
		if boots := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/boots"); !slices.Equal(boots, []string{pid}) {
			t.Errorf("the startup hook saw %q, want the engine %s", boots, pid)
		}
		// The engine is the dockerd of the PATH of the image, with no
		// argument.
		if argv := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/argv"); len(argv) != 1 || argv[0] != pid+" 0 " {
			t.Errorf("the dockerd starts are %q, want one start of PID %s with no argument", argv, pid)
		}
		sb := d.Inspect(t, name)
		if limited := strList(sb.Limited); slices.Contains(limited, "docker") != gvisor {
			t.Errorf("the limited features are %v; docker limited: want %v", limited, gvisor)
		}
	})

	t.Run("elevated", func(t *testing.T) {
		s := parseConfine(t, d.Sh(t, name, confineScript))
		for _, n := range []int{capSysAdmin, capSysModule, capSysRawio} {
			if !s.has(n) {
				t.Errorf("CapBnd %016x has no capability %d", s.capBnd, n)
			}
		}
		if s.seccomp != "0" {
			t.Errorf("Seccomp %q, want 0", s.seccomp)
		}
	})

	t.Run("socket", func(t *testing.T) {
		// The user of the workload is not root, and uses the engine.
		if uid := strings.TrimSpace(d.Sh(t, name, "id -u")); uid == "0" {
			t.Fatalf("the workload runs as root")
		}
		// dockerd read the daemon.json of the image and made the socket
		// with the group root. The guest then gave the socket the primary
		// group of the user of the workload.
		gid := strings.TrimSpace(d.Sh(t, name, "id -g"))
		if got := strings.TrimSpace(rootSh(t, d, name, "stat -c '%g %a' /var/run/docker.sock")); got != gid+" 660" {
			t.Errorf("the socket has the group and mode %q, want %q", got, gid+" 660")
		}
		d.Sh(t, name, makeImageScript)
		if out := d.Sh(t, name, "docker run --rm "+dockerImage+" echo hello-from-a-kit-container"); strings.TrimSpace(out) != "hello-from-a-kit-container" {
			t.Fatalf("docker run printed %q", out)
		}
		d.Sh(t, name, "docker volume create kit-e2e-volume")
	})

	t.Run("storage", func(t *testing.T) {
		d.Sh(t, name, "touch /var/tmp/kit-e2e-scratch")
		restart(t, d, name)
		pid := enginePID(t, name)
		if boots := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/boots"); len(boots) != 2 || boots[1] != pid {
			t.Errorf("after a restart the startup hook saw %q, want two boots, the last with the engine %s", boots, pid)
		}
		if v := volumes(t, name); !slices.Contains(v, "kit-e2e-volume") {
			t.Errorf("after a restart the volumes are %q", v)
		}

		// A recreate removes the changes to the root file system, and
		// keeps the Docker storage.
		recreate(ctx, t, d, name, api.SandboxRecreate{})
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		if r := d.Exec(t, name, "test", "-e", "/var/tmp/kit-e2e-scratch"); r.Code == 0 {
			t.Error("the root file system kept a file over a recreate")
		}
		if boots := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/boots"); len(boots) != 1 || boots[0] != enginePID(t, name) {
			t.Errorf("after a recreate the startup hook saw %q", boots)
		}
		if v := volumes(t, name); !slices.Contains(v, "kit-e2e-volume") {
			t.Errorf("after a recreate the volumes are %q", v)
		}
		if out := d.Sh(t, name, "docker image ls -q "+dockerImage); strings.TrimSpace(out) == "" {
			t.Error("the image of the engine went with the recreate")
		}
	})

	t.Run("private", func(t *testing.T) {
		other := k.create(ctx, t, auto)
		if v := volumes(t, other); slices.Contains(v, "kit-e2e-volume") {
			t.Errorf("another sandbox has the volume of the first one: %q", v)
		}

		// rm removes the storage. A new sandbox with the same name gets
		// an empty storage.
		id := d.Inspect(t, name).Id
		d.MustRun(t, "rm", "-f", name)
		if _, err := os.Stat(d.Paths.SandboxDataDir(id)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the data folder of the removed sandbox: %v", err)
		}
		if err := createKitSandbox(ctx, t, d, name, "", true, auto...); err != nil {
			t.Fatalf("create again: %v", err)
		}
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		if v := volumes(t, name); slices.Contains(v, "kit-e2e-volume") {
			t.Errorf("the new sandbox with the same name has the old volume: %q", v)
		}
	})
}

// TestKitDockerdNoEngine checks the kits with no engine: autoStart false
// starts no engine and keeps the storage, a kit without dockerd@1 gets no
// engine, and a start fails with the time limit when the engine does not
// answer. It is not a part of TestKitDockerd, because each of the two starts
// about ten VMs, and a Mac of GitHub stops after some more (see "The
// end-to-end tests on a Mac" in docs/dev/testing.md).
func TestKitDockerdNoEngine(t *testing.T) {
	k := newDockerdKits(t)
	d := k.d
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	t.Run("manual", func(t *testing.T) {
		off := false
		refs := k.kit(ctx, t, "1.1.0", kitDockerdWrapper, dockerdRequest(t, &off), rootHook(t, kitDockerdTokenHook+"\n"+kitDockerdBootHook))
		name := k.create(ctx, t, refs)
		check := func(when string) string {
			t.Helper()
			if argv := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/argv"); len(argv) != 0 {
				t.Errorf("%s: an engine started with autoStart false: %q", when, argv)
			}
			if r := d.Exec(t, name, "docker", "version"); r.Code == 0 {
				t.Errorf("%s: an engine answers with autoStart false", when)
			}
			s := parseConfine(t, d.Sh(t, name, confineScript))
			if !s.has(capSysAdmin) || s.seccomp != "0" {
				t.Errorf("%s: the workload is not elevated: %s", when, s.status)
			}
			return strings.TrimSpace(rootSh(t, d, name, "cat /var/lib/docker/kit-e2e-token"))
		}
		token := check("first boot")
		if boots := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/boots"); !slices.Equal(boots, []string{"missing"}) {
			t.Errorf("the startup hook saw %q, want no engine", boots)
		}
		restart(t, d, name)
		if again := check("after a restart"); again != token {
			t.Errorf("the token of the storage changed over a restart: %q, then %q", token, again)
		}
	})

	t.Run("absent without dockerd@1", func(t *testing.T) {
		refs := k.kit(ctx, t, "1.2.0", kitDockerdWrapper, rootHook(t, kitDockerdBootHook))
		name := k.create(ctx, t, refs)
		for boot := 1; boot <= 2; boot++ {
			if boot == 2 {
				restart(t, d, name)
			}
			if argv := guestLines(t, d, name, "/var/tmp/kit-e2e-docker/argv"); len(argv) != 0 {
				t.Errorf("boot %d: an engine started without dockerd@1: %q", boot, argv)
			}
			if r := d.Run(t, "exec", "-u", "root", name, "--", "test", "-e", "/var/run/docker.sock"); r.Code == 0 {
				t.Errorf("boot %d: the sandbox has a Docker socket without dockerd@1", boot)
			}
		}
		if limited := strList(d.Inspect(t, name).Limited); slices.Contains(limited, "docker") {
			t.Errorf("the limited features are %v; want no docker without dockerd@1", limited)
		}
	})

	t.Run("no answer", func(t *testing.T) {
		refs := k.kit(ctx, t, "1.3.0", kitDockerdSilent, dockerdRequest(t, nil))
		name := UniqueName("kitdk")
		err := createKitSandbox(ctx, t, d, name, "", true, refs...)
		if err == nil {
			t.Fatal("the create succeeded, but the engine never answers")
		}
		var ce *client.Error
		if errors.As(err, &ce) && ce.Reason == "kit_approval_required" {
			t.Fatalf("the create was refused, not failed: %v", err)
		}
		if msg := err.Error(); !strings.Contains(msg, "did not answer GET /_ping") || !strings.Contains(msg, "time limit of 2m0s") {
			t.Errorf("the error does not name the time limit: %v", err)
		}
		if sb := d.Inspect(t, name); sb.State == api.SandboxStateRunning {
			t.Error("the sandbox runs, but its engine never answered")
		}
		t.Logf("the create failed: %v", err)
	})
}
