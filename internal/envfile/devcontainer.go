package envfile

import (
	"context"
	"fmt"
	"io"
	"maps"
	"runtime"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/devcontainer"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Dev containers.
//
// With the key devcontainer, an entry uses the devcontainer.json file of its
// workspace. The loader reads that file and puts its variables, ports, mounts
// and commands in the entry, before the values of the entry. So the plan shows
// them, and the trust digest has them: when an agent changes the file or its
// Dockerfile, the user sees the plan again.

// LabelDevcontainer holds the start of the digest of the devcontainer.json
// file that a sandbox was made with.
const LabelDevcontainer = "io.sandpit.devcontainer"

// devcontainerFind is the value of Spec.Devcontainer that looks for the file.
const devcontainerFind = "."

// DevcontainerLabel returns the value of LabelDevcontainer.
func DevcontainerLabel(c *devcontainer.Config) string { return c.Digest()[:16] }

// devcontainer decodes the devcontainer key: true (look for the file), false
// or null (no dev container), or the path of the file.
func (d *decoder) devcontainer(n *yaml.Node, field string) (string, error) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!bool" {
		on, err := d.bool(n, field)
		if err != nil || !on {
			return "", err
		}
		return devcontainerFind, nil
	}
	if n.Kind != yaml.ScalarNode && !isNull(n) {
		return "", d.errAt(n, field, "must be true, false or the path of a devcontainer.json file")
	}
	return d.str(n, field)
}

// readDevcontainers reads the devcontainer.json file of each entry that uses
// one, and merges it into the entry.
func (f *File) readDevcontainers() error {
	any := false
	for i := range f.Sandboxes {
		s := &f.Sandboxes[i]
		if s.Devcontainer == "" {
			continue
		}
		any = true
		field := join("sandboxes", s.Key) + ".devcontainer"
		switch {
		case s.Mode == "mountless":
			return f.errAt(field, "a mountless sandbox has no workspace, so it cannot use a dev container")
		case s.Template != "":
			return f.errAt(field, "an entry cannot have a template and a dev container: remove one of the two")
		}
		ws := resolvePath(f.Dir, defaultString(s.Workspace, "."))
		file := ""
		if s.Devcontainer == devcontainerFind {
			p, err := devcontainer.Find(ws)
			if err != nil {
				return f.errAt(field, "%s", cleanText(err.Error(), 1024))
			}
			file = p
		} else if file = resolvePath(f.Dir, s.Devcontainer); !within(realPath(file), realPath(ws)) {
			return f.errAt(field, "the file %s is outside the workspace", cleanText(file, 1024))
		}
		guest, err := workspace.GuestPathFor(runtime.GOOS, ws)
		if err != nil {
			return f.errAt(field, "%s", cleanText(err.Error(), 1024))
		}
		c, err := devcontainer.Load(file, ws, guest)
		if err != nil {
			return f.errAt(field, "%s", cleanText(err.Error(), 2048))
		}
		s.mergeDevcontainer(c)
	}
	if any {
		// The limits count for the entry with all its values.
		return f.Validate()
	}
	return nil
}

// mergeDevcontainer puts the values of c in the entry. The values of the entry
// win, and its setup lines run after the commands of c.
func (s *Spec) mergeDevcontainer(c *devcontainer.Config) {
	s.Dev = c
	if len(c.Env) > 0 {
		env := maps.Clone(c.Env)
		maps.Copy(env, s.Env)
		s.Env = env
	}
	have := desiredPorts(s)
	for _, p := range c.Ports {
		list, err := portfwd.ParseSpec(p.String())
		if err == nil && !slices.ContainsFunc(list, func(sp portfwd.Spec) bool {
			return slices.ContainsFunc(have, func(o portfwd.Spec) bool {
				return sp.HostPort != 0 && o.HostPort == sp.HostPort || o.GuestPort == sp.GuestPort
			})
		}) {
			s.Ports = append(s.Ports, p.String())
		}
	}
	if s.Mode == "" || s.Mode == "direct" {
		for _, m := range c.Mounts {
			s.Mounts = append(s.Mounts, Mount{Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
		}
	} else if len(c.Mounts) > 0 {
		// In the other modes, the sandbox must not write to the workspace.
		c.Ignored = append(c.Ignored, devcontainer.Note{Key: "mounts", Reason: "in the mode " + s.Mode + ", a sandbox has no other way to the workspace"})
		c.Mounts = nil
	}
	if s.Mode != "clone" {
		for _, p := range c.Shadows {
			if !slices.Contains(s.Shadows, p) {
				s.Shadows = append(s.Shadows, p)
			}
		}
	}
	if len(c.Start) > 0 {
		c.Ignored = append(c.Ignored, devcontainer.Note{Key: "postStartCommand", Reason: "env up runs it one time, after the other commands, and not at each start"})
	}
	s.Setup = slices.Concat(devcontainer.Lines(c.Create), devcontainer.Lines(c.Start), s.Setup)
}

// devSettings returns the lines of the plan for a dev container.
func devSettings(c *devcontainer.Config) []Change {
	what := "uses the image " + quote(c.Image, maxPlanValue)
	if b := c.Build; b != nil {
		what = "builds its image from the Dockerfile " + cleanText(b.Dockerfile, 1024) + " in a builder sandbox"
	}
	out := []Change{{Text: what + " (dev container " + cleanText(c.Path, 1024) + ")", Sensitive: true}}
	if c.User != "" {
		out = append(out, Change{Text: "gives the agent the groups and the files of the user " + c.User + " of the image"})
	}
	for _, n := range c.Ignored {
		out = append(out, Change{Text: "ignores " + cleanText(n.Key, 256) + " of the dev container: " + cleanText(n.Reason, 512)})
	}
	return out
}

// adoptUser is the shell script that gives the user $2, which runs the agent,
// the groups of the user $1 of the image, and a copy of the files in the home
// folder of that user in the home folder $3. The tools of a dev container image often belong to such a user. The
// script runs as root in the sandbox. It never changes a file that exists in
// the home folder of the agent, because that folder can have a mount.
const adoptUser = `set -u
u="$1"; agent="$2"; to="$3"
[ -d "$to" ] || { echo "The user $agent has no home folder $to." >&2; exit 3; }
[ "$u" != "$agent" ] || exit 0
line=$(grep "^$u:" /etc/passwd) || { echo "The image has no user $u." >&2; exit 3; }
from=$(printf '%s' "$line" | cut -d: -f6)
for g in $(id -Gn "$u"); do
  [ "$g" = root ] || [ "$agent" = root ] && continue
  usermod -aG "$g" "$agent" 2>/dev/null || addgroup "$agent" "$g" >/dev/null 2>&1 || true
done
[ -d "$from" ] && [ "$from" != / ] && [ "$from" != "$to" ] || exit 0
for dir in "" /.config /.cache /.local /.local/bin /.local/lib /.local/share; do
  [ -d "$from$dir" ] || continue
  for f in "$from$dir"/* "$from$dir"/.[!.]*; do
    { [ -e "$f" ] || [ -L "$f" ]; } || continue
    new="$to$dir/${f##*/}"
    { [ -e "$new" ] || [ -L "$new" ]; } && continue
    cp -a "$f" "$new" && chown -hR "$agent": "$new"
  done
done
exit 0`

// AdoptUser gives the user that runs the agent in the running sandbox the
// groups and the files of the user user of the image.
func AdoptUser(ctx context.Context, c *client.Client, sandbox, user string, stderr io.Writer) error {
	// The agent runs as the user agent, or as root when the daemon runs as
	// root. The answer of the guest is only an argument of the script, which
	// runs in the guest too.
	who := &limitedBuffer{max: 8 << 10}
	if err := runGuest(ctx, c, sandbox, api.ExecCreate{Cmd: &[]string{"sh", "-c", `id -un && printf '%s\n' "$HOME"`}}, who, stderr); err != nil {
		return err
	}
	agent, rest, _ := strings.Cut(who.String(), "\n")
	home, _, ok := strings.Cut(rest, "\n")
	if !ok || agent == "" || !strings.HasPrefix(home, "/") {
		agent, home = "agent", "/home/agent"
	}
	return runGuest(ctx, c, sandbox, api.ExecCreate{Cmd: &[]string{"sh", "-c", adoptUser, "sh", user, agent, home}, User: ptr("root")}, nil, stderr)
}

// runGuest runs a command in the running sandbox, and waits for its end.
func runGuest(ctx context.Context, c *client.Client, sandbox string, req api.ExecCreate, stdout, stderr io.Writer) error {
	x, err := c.CreateExec(ctx, sandbox, req)
	if err != nil {
		return err
	}
	sess, err := c.Attach(ctx, x.Id, client.AttachOptions{Stdout: stdout, Stderr: stderr})
	if err != nil {
		return err
	}
	code, err := sess.Wait()
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the command in the sandbox exited with code %d", code)
	}
	return nil
}

// limitedBuffer keeps the first max bytes, and drops the rest.
type limitedBuffer struct {
	strings.Builder
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.Builder.Write(p[:min(len(p), max(b.max-b.Len(), 0))])
	return len(p), nil
}

// SetupLabel returns the value of LabelSetup for a new sandbox with the setup
// lines lines.
func SetupLabel(lines []string) string { return newSetupState(lines, 0).String() }

// RunLines runs lines in the running sandbox sb as setup lines, outside an
// environment file, for example the commands of a dev container. When sb has
// the label LabelSetup, it continues after the lines that ran, and does
// nothing when the setup is complete. Without the label, it runs all lines
// with once false, and none with once true. ran tells that it ran lines.
func RunLines(ctx context.Context, c *client.Client, sb *api.Sandbox, lines []string, once bool, out Output) (ran bool, err error) {
	a := &applier{c: c, out: outputOf(out)}
	it := &Item{Key: sb.Name, Spec: &Spec{Setup: lines}, Sandbox: sb}
	if once {
		if it.planSetup(); !it.RunSetup {
			return false, nil
		}
	} else {
		bare := *sb
		bare.Labels = nil
		sb = &bare
	}
	n, err := a.setup(ctx, sb.Name, sb, it.Spec, it.SetupFrom, &ResultItem{Key: sb.Name})
	return n > 0, err
}

// checkDevImage tells that the caller did not build the image of the item.
func (it *Item) checkDevImage() error {
	if d := it.Spec.Dev; d != nil && d.Build != nil && strings.TrimSpace(str(it.Request.BaseImage)) == "" {
		return fmt.Errorf("the image of the dev container %s does not exist: build it before Apply", cleanText(d.Path, 1024))
	}
	return nil
}
