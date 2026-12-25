package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/devcontainer"
	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Dev containers.
//
// sandpit run --devcontainer makes a sandbox with the devcontainer.json file
// of the workspace. The package devcontainer reads the file. The image of the
// file is the base image of the sandbox, and the daemon adds the agent to it.
// For a Dockerfile, the CLI builds the image first in a builder sandbox, as
// sandpit template build does. After the create, the CLI publishes the ports
// and runs the lifecycle commands in the sandbox. No command of the file runs
// on the host.

const (
	devcontainerFlag = "devcontainer"
	// devcontainerFind is the value of the flag with no path.
	devcontainerFind = "."
	// devImagePrefix starts the names of the images of dev containers. The
	// domain invalid never exists, so a pull cannot find such an image.
	devImagePrefix = "sandpit.invalid/devcontainer/"
)

// readDevcontainer reads the file of --devcontainer for the workspace of req.
func (a *app) readDevcontainer(cmd *cobra.Command, f *createFlags, req *api.SandboxCreate) (*devcontainer.Config, error) {
	switch {
	case a.remote():
		return nil, usagef(cmd, "--devcontainer reads files of this computer, and the workspace is on the server; run the command on the server")
	case req.Workspace == nil:
		return nil, usagef(cmd, "--devcontainer needs a workspace; it does not work with --mode mountless")
	case f.template != "":
		return nil, usagef(cmd, "--devcontainer and --template do not work together: each one gives the image of the sandbox")
	}
	ws := *req.Workspace
	file := ""
	if f.devcontainer == devcontainerFind {
		p, err := devcontainer.Find(ws)
		if errors.Is(err, devcontainer.ErrNotFound) {
			return nil, &cmdError{msg: err.Error(), hint: "Give the path of the file with --devcontainer=PATH, or run the command with no --devcontainer."}
		}
		if err != nil {
			return nil, &cmdError{msg: err.Error(), hint: "Give the path of the file with --devcontainer=PATH."}
		}
		file = p
	} else {
		p, err := a.absPath(f.devcontainer)
		if err != nil {
			return nil, err
		}
		file = p
	}
	guest, err := guestPath(ws)
	if err != nil {
		return nil, &cmdError{msg: err.Error()}
	}
	dev, err := devcontainer.Load(file, ws, guest)
	if err != nil {
		return nil, &cmdError{msg: err.Error(), hint: "Correct the file. The documentation has the keys that Sandpit uses: docs/devcontainers.md."}
	}
	return dev, nil
}

// applyDevcontainer puts the values of the file in the create request. The
// flags of the user win. It builds the image when the file has a Dockerfile.
func (a *app) applyDevcontainer(ctx context.Context, cmd *cobra.Command, c *client.Client, req *api.SandboxCreate, dev *devcontainer.Config) error {
	ok, err := a.hasFeature(ctx, c, api.FeatureBaseImage)
	if err != nil {
		return err
	}
	if !ok {
		return a.oldDaemon("make a sandbox with a dev container")
	}
	a.infof("Using the dev container %s.", oneLine(dev.Path))
	if len(dev.Env) > 0 {
		env := maps.Clone(dev.Env)
		maps.Copy(env, val(req.Env))
		req.Env = &env
		a.infof("Variables: %s", strings.Join(slices.Sorted(maps.Keys(dev.Env)), ", "))
	}
	direct := (req.Mode == nil || *req.Mode == api.Direct) && req.Worktree == nil
	if len(dev.Mounts) > 0 && !direct {
		dev.Ignored = append(dev.Ignored, devcontainer.Note{Key: "mounts", Reason: "only a sandbox in the mode direct, with no --worktree, gets them"})
	} else {
		for _, m := range dev.Mounts {
			mt := api.Mount{Source: m.Source, Destination: m.Target, ReadOnly: ptr(m.ReadOnly)}
			req.Mounts = ptr(append(deref(req.Mounts), mt))
			a.infof("Mount: %s", oneLine(m.Source+" -> "+m.Target))
		}
	}
	if len(dev.Shadows) > 0 && (req.Mode == nil || *req.Mode != api.Clone) {
		sh := slices.Concat(deref(req.Shadows), dev.Shadows)
		slices.Sort(sh)
		req.Shadows = ptr(slices.Compact(sh))
	}
	for _, n := range dev.Ignored {
		a.infof("Ignored: %s: %s.", oneLine(n.Key), oneLine(n.Reason))
	}
	labels := map[string]string{envfile.LabelDevcontainer: envfile.DevcontainerLabel(dev)}
	if len(dev.Create) > 0 {
		labels[envfile.LabelSetup] = envfile.SetupLabel(devcontainer.Lines(dev.Create))
	}
	maps.Copy(labels, val(req.Labels))
	req.Labels = &labels
	image := dev.Image
	if dev.Build != nil {
		if image, err = a.buildDevImage(ctx, cmd, c, dev); err != nil {
			return err
		}
	}
	req.BaseImage = &image
	// The build can take minutes.
	if err := dev.CheckPaths(); err != nil {
		return devChanged(err)
	}
	return nil
}

// devChanged is the error for a file or a folder of a dev container that
// changed after the command read the configuration.
func devChanged(err error) error {
	return &cmdError{msg: err.Error(), hint: "Examine the workspace and the devcontainer.json file, and run the command again."}
}

// checkDevMounts removes the new sandbox sb when it has a mount of another
// folder than the dev container. The daemon resolves the links of the request
// again, and an agent can change a link after CheckPaths.
func (a *app) checkDevMounts(ctx context.Context, c *client.Client, sb *api.Sandbox, dev *devcontainer.Config) error {
	i := slices.IndexFunc(dev.Mounts, func(m devcontainer.Mount) bool {
		at := envfile.MountAt(sb.Mounts, m.Target)
		return at >= 0 && sb.Mounts[at].Source != m.Source
	})
	if i < 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err := devChanged(fmt.Errorf("the folder %s of the dev container changed while the command ran", clean(dev.Mounts[i].Source)))
	op, rerr := c.RemoveSandbox(ctx, sb.Name, true)
	if rerr == nil {
		_, rerr = c.Wait(ctx, op.Id)
	}
	if rerr != nil {
		a.warnf("cannot remove the new sandbox: %s. Remove it: sandpit rm %s", oneLine(apiMessage(rerr)), clean(sb.Name))
	}
	return err
}

// devCreated does the work after the create of a sandbox with a dev container:
// the ports, and the files of the user of the image. A problem is a warning.
func (a *app) devCreated(ctx context.Context, c *client.Client, sb *api.Sandbox, dev *devcontainer.Config) {
	for _, p := range dev.Ports {
		got, err := c.PublishPort(ctx, sb.Name, api.Port{HostPort: p.Host, GuestPort: p.Guest, Protocol: ptr(api.PortProtocolTcp)})
		switch {
		case err != nil:
			a.warnf("cannot publish the port %s of the dev container: %s", p, oneLine(apiMessage(err)))
		case got != nil && got.State != nil && *got.State == api.PortStateFailed:
			a.warnf("cannot open the port 127.0.0.1:%d of the dev container: %s", p.Host, oneLine(str(got.Error)))
		default:
			a.infof("Published the port 127.0.0.1:%d.", p.Host)
		}
	}
	if dev.User != "" {
		out := &envOutput{a: a}
		_, stderr := out.SetupOutput("")
		if err := envfile.AdoptUser(ctx, c, sb.Name, dev.User, stderr); err != nil {
			a.warnf("cannot give the agent the files of the user %s of the image: %s", dev.User, oneLine(apiMessage(err)))
		}
		out.flush()
	}
}

// devCommands runs the lifecycle commands of a dev container in the running
// sandbox: the ones of the create that did not run yet, and then, with started
// or after such a command, the ones of the start.
func (a *app) devCommands(ctx context.Context, c *client.Client, sb *api.Sandbox, dev *devcontainer.Config, started bool) error {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	if have := val(sb.Labels)[envfile.LabelDevcontainer]; have != envfile.DevcontainerLabel(dev) {
		what := "The dev container configuration changed after the create of sandbox " + clean(sb.Name)
		if have == "" {
			what = "Sandbox " + clean(sb.Name) + " exists and does not use the dev container"
		}
		a.warnf("%s. To use it, remove the sandbox and run the command again: sandpit rm %s", what, clean(sb.Name))
		return nil
	}
	out := &envOutput{a: a}
	defer out.flush()
	ran, err := envfile.RunLines(ctx, c, sb, devcontainer.Lines(dev.Create), true, out)
	if se := new(envfile.SetupError); errors.As(err, &se) {
		l := dev.Create[se.Line-1]
		return &stopError{code: exitFailed, msg: fmt.Sprintf("the command %d of the dev container (%s) exited with code %d", se.Line, l.Key, se.Code),
			hint: "The sandbox " + sb.Name + " stays. Correct the cause, and run the command again: it continues with this command."}
	}
	if err != nil || !started && !ran {
		return err
	}
	if _, err := envfile.RunLines(ctx, c, sb, devcontainer.Lines(dev.Start), false, out); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.warnf("the postStartCommand of the dev container failed: %s", oneLine(err.Error()))
	}
	return nil
}

// devNameRe finds the characters that the name of an image cannot have.
var devNameRe = regexp.MustCompile(`[^a-z0-9]+`)

// devImageRef returns the reference of the image of a dev container build.
func devImageRef(dev *devcontainer.Config) string {
	name := strings.Trim(devNameRe.ReplaceAllString(strings.ToLower(filepath.Base(dev.Build.Context)), "-"), "-")
	if name == "" {
		name = "image"
	}
	return devImagePrefix + name[:min(len(name), 40)] + ":" + dev.ImageKey()[:16]
}

// devBuildScript builds the Dockerfile in the builder sandbox. The values go
// as arguments of sh, not into the script.
const devBuildScript = `set -e
tag="$1"; shift
docker build -t "$tag" -f /tmp/sandpit-build/Dockerfile "$@" /work
docker save "$tag" -o ` + builderImage

// buildDevImage builds the Dockerfile of a dev container in a builder sandbox
// and returns the reference of the image. It uses the image of an earlier
// build with the same Dockerfile and the same arguments.
func (a *app) buildDevImage(ctx context.Context, cmd *cobra.Command, c *client.Client, dev *devcontainer.Config) (string, error) {
	ref := devImageRef(dev)
	b := dev.Build
	unlock, err := a.lockBuild(ctx, ref, "dev container")
	if err != nil {
		return "", err
	}
	defer unlock()
	list, err := c.ListTemplates(ctx)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(list, func(t api.Template) bool { return t.Ref == ref }) {
		a.infof("Using the image %s of an earlier build. To build it again, remove it first: sandpit template rm %s", ref, ref)
		return ref, nil
	}
	base, err := builderTemplate(cmd, "", a.settingsFor(ctx, c).BaseImage())
	if err != nil {
		return "", err
	}
	// An agent can change the Dockerfile after the user accepted it. So the
	// build uses a copy that has the digest of the configuration.
	tmp, err := os.MkdirTemp("", "sandpit-devcontainer-*")
	if err != nil {
		return "", &sandpitError{msg: err.Error()}
	}
	defer os.RemoveAll(tmp)
	data, err := b.ReadDockerfile()
	if err != nil {
		return "", devChanged(err)
	}
	dockerfile := filepath.Join(tmp, "Dockerfile")
	if err := os.WriteFile(dockerfile, data, 0o600); err != nil {
		return "", &sandpitError{msg: err.Error()}
	}
	// The same cache as template build of the folder.
	cache := projectCache(cacheDocker, b.Context)
	if rel, err := filepath.Rel(b.Context, b.Dockerfile); err != nil || !filepath.IsLocal(rel) {
		cache = projectCache(cacheDocker, b.Context, b.Dockerfile)
	}
	job := buildJob{base: base, tag: ref, want: ref, cache: cache, localImages: !hasPlatform(dockerfile), noKeepFlag: true}
	job.prepare = func(ctx context.Context, c *client.Client, name string, _ *api.Sandbox) ([]string, error) {
		if err := a.prepareBuilder(ctx, c, name, "mkdir", "-p", "/work", "/tmp/sandpit-build"); err != nil {
			return nil, err
		}
		if b.NeedsContext {
			a.infof("Copying the build context %s...", clean(b.Context))
			if err := dev.CheckPaths(); err != nil {
				return nil, devChanged(err)
			}
			if err := a.sendTar(ctx, c, name, b.Context, ".", "/work"); err != nil {
				return nil, fmt.Errorf("copy the build context: %w", err)
			}
			// A link can also come during the copy.
			if err := dev.CheckPaths(); err != nil {
				return nil, devChanged(err)
			}
		}
		if err := a.sendTar(ctx, c, name, dockerfile, "Dockerfile", "/tmp/sandpit-build"); err != nil {
			return nil, fmt.Errorf("copy the Dockerfile: %w", err)
		}
		args := []string{"sh", "-c", devBuildScript, "sh", ref}
		if b.Target != "" {
			args = append(args, "--target", b.Target)
		}
		for _, k := range slices.Sorted(maps.Keys(b.Args)) {
			args = append(args, "--build-arg", k+"="+b.Args[k])
		}
		return args, nil
	}
	if _, err := a.runBuildJob(ctx, c, job); err != nil {
		return "", err
	}
	return ref, nil
}

// buildEnvImages builds the images of the dev containers of the creates of
// the plan. It runs after the user trusted the file.
func (a *app) buildEnvImages(ctx context.Context, cmd *cobra.Command, c *client.Client, plan *envfile.Plan, recreate bool) error {
	for _, it := range plan.Creates(recreate) {
		if d := it.Spec.Dev; d != nil && d.Build != nil {
			ref, err := a.buildDevImage(ctx, cmd, c, d)
			if err != nil {
				return err
			}
			it.Request.BaseImage = &ref
		}
	}
	return nil
}
