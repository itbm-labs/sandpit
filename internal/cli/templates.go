package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/internal/templates/imageref"
	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
	officialtemplates "github.com/itbm/sandpit/templates"
)

// defaultBaseTemplate is the default template of the builder sandbox of
// template build: the base image of the build (see package
// officialtemplates). It has Docker Engine with Buildx. At run time, the
// CLI uses templates.base_image of the settings instead, when it is set.
var defaultBaseTemplate = officialtemplates.DefaultBaseImage()

func (a *app) templateCmd() *cobra.Command {
	cmd := groupCmd("template", "Manage templates")
	cmd.Aliases = []string{"templates"}
	cmd.Long = `A template is an OCI image with an agent and tools. The daemon pulls
templates on the host. Start a Dockerfile with FROM ghcr.io/sandpit/base:1.

The official agent templates are not published. The CLI builds each one
from the files in the Sandpit binary the first time that a sandbox needs it,
or with template build --official NAME.`
	cmd.AddCommand(a.templateLsCmd(), a.templatePullCmd(), a.templateRmCmd(), a.templateBuildCmd(), a.templateSaveCmd())
	return cmd
}

func (a *app) templateLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the templates on the host",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListTemplates(cmd.Context())
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, t := range list {
					fmt.Fprintln(a.out, clean(t.Ref))
				}
				return nil
			}
			t := newTable(a.out, "ID", "REFERENCE", "AGENT", "SIZE", "PULLED", "IN USE")
			for _, tp := range list {
				use := "no"
				if tp.InUse {
					use = "yes"
				}
				t.row(tp.Id, tp.Ref, str(tp.Agent), humanSize(tp.SizeBytes), ago(tp.PulledAt), use)
			}
			return t.flush()
		},
	}
}

func (a *app) pullTemplate(ctx context.Context, c *client.Client, ref string) (*api.Operation, error) {
	op, err := c.PullTemplate(ctx, ref)
	if err != nil {
		return nil, err
	}
	return a.waitOp(ctx, c, op.Id, "pull")
}

func (a *app) templatePullCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pull REF",
		Short: "Pull a template image",
		Long: `Pull pulls a template image on the host. REF is an image reference, an OCI
layout (oci-layout:/path[:tag]) or a docker save archive
(docker-archive:/path.tar).`,
		Args: exactArgs(1, "one image reference"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			a.infof("Pulling %s...", clean(args[0]))
			op, err := a.pullTemplate(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			return a.printPulled(op, args[0])
		},
	}
}

func (a *app) printPulled(op *api.Operation, ref string) error {
	switch {
	case a.jsonOut():
		if op.Template != nil {
			return a.printJSON(op.Template)
		}
		return a.printJSON(op)
	case a.quiet:
		if op.Template != nil {
			ref = op.Template.Ref
		}
		_, err := fmt.Fprintln(a.out, clean(ref))
		return err
	}
	if t := op.Template; t != nil {
		_, err := fmt.Fprintf(a.out, "Pulled %s (%s, %s).\n", clean(t.Ref), clean(t.Digest), humanSize(t.SizeBytes))
		return err
	}
	_, err := fmt.Fprintf(a.out, "Pulled %s.\n", clean(ref))
	return err
}

func (a *app) templateRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm REF|ID...",
		Aliases: []string{"remove"},
		Short:   "Remove templates that no sandbox uses",
		Args:    minArgs(1, "one or more template references or IDs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(ref string) error {
				if err := c.DeleteTemplate(cmd.Context(), ref); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(ref))
				return err
			})
		},
	}
}

// saveOpts are the options of template save.
type saveOpts struct {
	stop             bool
	includeWorkspace bool
	exclude          []string
}

const (
	// saveStartTimeout limits the call that starts a template save. The
	// daemon only checks the request before it answers.
	saveStartTimeout = 30 * time.Second
	// saveCancelTimeout limits the call that cancels a template save
	// after Ctrl-C.
	saveCancelTimeout = 10 * time.Second
	// saveCancelWait limits the wait for the end of a cancelled template
	// save. The end can include the start of the sandbox.
	saveCancelWait = 2 * time.Minute
)

// errSaveCancelled is the error of a template save that Ctrl-C cancelled.
var errSaveCancelled = &cmdError{msg: "the template save was cancelled"}

func (a *app) templateSaveCmd() *cobra.Command {
	var o saveOpts
	cmd := &cobra.Command{
		Use:   "save [--stop] [--exclude PATH]... [--include-workspace] NAME TEMPLATE",
		Short: "Save a sandbox as a template",
		Long: `Save makes a new template from the changes on the disk of sandbox NAME.
TEMPLATE is the name of the new template, for example my-template:1. The
new template has the layers of the template of the sandbox and one new
layer with the changes. Save shows the progress and waits until the
template is ready. A TEMPLATE name that another template has moves to the
new template.

Save needs a stopped sandbox. With --stop, save stops a running sandbox
first, and starts it again after the save.

The new layer does not include these paths: the files that Sandpit writes
in the sandbox, the shell history files, the state and login files of the
agent, the mounts and the workspace. With --include-workspace, the layer
includes the workspace of a sandbox in mountless or clone mode. Each
--exclude PATH leaves out one more guest path. A PATH starts with / or
with ~/, the home folder of the agent user. Put quotes around a ~/ path, so
that your shell does not change it. In review mode, the changes that you
did not apply never go into the template.

Before the template is ready, the daemon examines the new layer for secret
material: the placeholders and the secret values of the sandbox, the
placeholders of other sandboxes and the OAuth placeholders. When the
daemon finds secret material, save stops and names the files. Remove the
files in the sandbox, or exclude them with --exclude PATH. Then save again.

Press Ctrl-C to cancel the save. The daemon then stops the save. When save
stopped the sandbox, the daemon starts it again.`,
		Example: `  sandpit template save claude-my-app my-claude:1
  sandpit template save --stop claude-my-app my-claude:1
  sandpit template save claude-my-app my-claude:2 --exclude '~/.cache' --exclude /var/cache/apt
  sandpit run claude --template my-claude:1`,
		Args:              exactArgs(2, "a sandbox NAME and a TEMPLATE name"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.saveTemplate(cmd, args[0], args[1], o)
		},
	}
	fs := cmd.Flags()
	fs.BoolVar(&o.stop, "stop", false, "stop a running sandbox first, and start it again after the save")
	fs.StringArrayVar(&o.exclude, "exclude", nil, "guest PATH to leave out of the template, absolute or ~/... (repeatable)")
	fs.BoolVar(&o.includeWorkspace, "include-workspace", false, "also save the workspace (mountless and clone mode only)")
	return cmd
}

// saveTemplate starts the template save of sandbox name as ref, waits for
// its end and shows the result. Ctrl-C cancels the save on the daemon.
func (a *app) saveTemplate(cmd *cobra.Command, name, ref string, o saveOpts) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(ref) == "" {
		return usagef(cmd, "%s takes a sandbox NAME and a TEMPLATE name, and neither can be empty", cmd.CommandPath())
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()

	req := api.TemplateSave{Sandbox: name, Ref: ref}
	if o.stop {
		req.Stop = ptr(true)
	}
	if o.includeWorkspace {
		req.IncludeWorkspace = ptr(true)
	}
	if len(o.exclude) > 0 {
		ex := o.exclude
		req.Exclude = &ex
	}
	// The warnings of the sandbox before the save. The result shows only
	// the warnings that the save adds. A sandbox that the CLI cannot read
	// here gives its error at the start of the save.
	var before []string
	if sb, err := c.GetSandbox(ctx, name); err == nil {
		before = strs(sb.Warnings)
	}
	if ctx.Err() != nil {
		return errSaveCancelled
	}

	a.infof("Saving sandbox %s as %s...", clean(name), clean(ref))
	// The start is short, and Ctrl-C does not stop it: the CLI needs the
	// ID of the operation to cancel the save on the daemon.
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), saveStartTimeout)
	op, err := c.SaveTemplate(sctx, req)
	scancel()
	if err != nil {
		return err
	}
	final := op
	if ctx.Err() == nil {
		final, err = a.waitOp(ctx, c, op.Id, "save")
	}
	if ctx.Err() != nil {
		final, err = a.cancelSave(ctx, c, op.Id)
	}
	if final != nil {
		a.showSaveWarnings(final, before)
	}
	if err != nil {
		return err
	}
	return a.printSaved(final, ref)
}

// cancelSave cancels the template save opID on the daemon after Ctrl-C.
// Then it waits for the end of the save, so that the user knows when the
// sandbox runs again. A second Ctrl-C stops the wait. It returns the last
// state of the operation that it knows, which can be nil. The error is
// nil only when the save completed before the cancel.
func (a *app) cancelSave(ctx context.Context, c *client.Client, opID string) (*api.Operation, error) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveCancelTimeout)
	_, err := c.CancelOperation(cctx, opID)
	cancel()
	if err != nil && !client.IsConflict(err) {
		// A conflict tells that the save has ended. The wait below then
		// gets its result.
		return nil, &cmdError{
			msg:  "cannot cancel the template save: " + oneLine(apiMessage(err)),
			hint: "The save continues on the daemon. Look for the new template with: sandpit template ls",
		}
	}
	a.infof("Cancelling the template save. Press Ctrl-C again to stop the wait.")
	wctx, wcancel := a.signalContext(context.WithoutCancel(ctx))
	defer wcancel()
	wctx, tcancel := context.WithTimeout(wctx, saveCancelWait)
	defer tcancel()
	final, err := a.waitOp(wctx, c, opID, "save")
	switch {
	case err == nil:
		a.infof("The save completed before the cancel.")
		return final, nil
	case wctx.Err() != nil:
		return final, &cmdError{msg: errSaveCancelled.msg, hint: "The daemon stops the save. When the save stopped the sandbox, the daemon starts it again."}
	case isCancelled(final):
		return final, errSaveCancelled
	}
	return final, err
}

// isCancelled tells if op failed because a client cancelled it. The API
// gives a cancelled operation the code conflict and the message "the
// operation was cancelled".
func isCancelled(op *api.Operation) bool {
	return op != nil && op.State == api.OperationStateFailed && op.Error != nil &&
		op.Error.Code == client.CodeConflict && op.Error.Message == "the operation was cancelled"
}

// showSaveWarnings shows the warnings that the template save op adds to
// the sandbox: the warnings of the sandbox that are not in before. For
// example, the template cannot hold sockets, or the sandbox did not start
// again.
func (a *app) showSaveWarnings(op *api.Operation, before []string) {
	if op.Sandbox == nil {
		return
	}
	for _, w := range strs(op.Sandbox.Warnings) {
		if !slices.Contains(before, w) {
			a.warnf("%s", oneLine(w))
		}
	}
}

// printSaved shows the result of template save. ref is the TEMPLATE name
// that the user gave.
func (a *app) printSaved(op *api.Operation, ref string) error {
	t := op.Template
	switch {
	case a.jsonOut() && t != nil:
		return a.printJSON(t)
	case a.jsonOut():
		return a.printJSON(op)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(ref))
		return err
	}
	if t == nil {
		_, err := fmt.Fprintf(a.out, "Saved %s.\n", clean(ref))
		return err
	}
	_, err := fmt.Fprintf(a.out, "Saved %s (template %s, %s, %s).\n", clean(ref), clean(t.Id), clean(t.Digest), humanSize(t.SizeBytes))
	return err
}

func (a *app) kitCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "kit",
		Short:              "Manage kits (phase 4)",
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase("Kit support", 4) },
	}
}

// buildOpts are the options of template build.
type buildOpts struct {
	tag        string
	dockerfile string
	base       string
	buildArgs  []string
	keep       bool
	official   string
}

func (a *app) templateBuildCmd() *cobra.Command {
	var o buildOpts
	cmd := &cobra.Command{
		Use:   "build [-t TAG] [-f Dockerfile] CONTEXT | --official NAME",
		Short: "Build a template in a builder sandbox",
		Long: `Build builds a template image from a Dockerfile, so that the host needs no
Docker. It makes a builder sandbox (mountless, from the base template, with
Docker), copies CONTEXT into it, runs docker build there, copies the image
out and imports it as a template. At the end it removes the builder
sandbox. The builder sandbox uses the network policy of the host, so the
policy must allow the registries of the FROM images.`,
		Example: `  sandpit template build -t my-template:1 .
  sandpit template build -t my-tools -f docker/Dockerfile.agent .
  sandpit template build --official claude-code
  sandpit template build --official codex --build-arg CODEX_VERSION=0.172.0 -t my-codex:1`,
		Args: func(cmd *cobra.Command, args []string) error {
			if o.official != "" {
				return noArgs(cmd, args)
			}
			return exactArgs(1, "one build CONTEXT folder")(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if o.official != "" {
				return a.buildOfficialCmd(cmd, o)
			}
			return a.buildTemplate(cmd, args[0], o)
		},
	}
	cmd.Long += `

With --official NAME, build builds the official agent template NAME from
the files in the Sandpit binary, with no CONTEXT. The image gets the name
of the official template, for example sandpit.invalid/claude-code:<hash>,
and an older image with that name loses it. The first use of an agent does
the same build. --base then sets the base image of the build, and -t and
--build-arg make a custom template from the official Dockerfile.`
	fs := cmd.Flags()
	fs.StringVarP(&o.tag, "tag", "t", "", "name and tag of the image, for example my-template:1")
	fs.StringVarP(&o.dockerfile, "file", "f", "", "path of the Dockerfile (default CONTEXT/Dockerfile)")
	fs.StringVar(&o.base, "base", defaultBaseTemplate, "template of the builder sandbox; it must have Docker. With --official, also the base image of the build. templates.base_image in the settings changes the default")
	fs.StringArrayVar(&o.buildArgs, "build-arg", nil, "build argument K=V (repeatable)")
	fs.BoolVar(&o.keep, "keep", false, "keep the builder sandbox after the build, to look for errors")
	fs.StringVar(&o.official, "official", "", "build the official agent template NAME ("+officialNames()+")")
	return cmd
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// buildTemplate composes API calls: a builder sandbox, file copy, exec, file
// copy back and a template import.
func (a *app) buildTemplate(cmd *cobra.Command, contextDir string, o buildOpts) error {
	ctxDir, err := a.hostPath(contextDir)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(ctxDir); err != nil || !fi.IsDir() {
		return &cmdError{msg: fmt.Sprintf("build context %s is not a folder", ctxDir)}
	}
	dockerfile := filepath.Join(ctxDir, "Dockerfile")
	if o.dockerfile != "" {
		if dockerfile, err = a.hostPath(o.dockerfile); err != nil {
			return err
		}
	}
	if fi, err := os.Stat(dockerfile); err != nil || !fi.Mode().IsRegular() {
		return &cmdError{msg: fmt.Sprintf("Dockerfile %s does not exist", dockerfile)}
	}
	for _, kv := range o.buildArgs {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			return usagef(cmd, "bad --build-arg %q: use K=V", kv)
		}
	}
	tag := o.tag
	if tag == "" {
		tag = "sandpit-build:latest"
	}
	if strings.ContainsAny(tag, " \t\n'\"$`\\;&|") {
		return usagef(cmd, "bad --tag %q", tag)
	}
	wantTag, err := imageref.Normalise(tag)
	if err != nil {
		return usagef(cmd, "bad --tag %q: %v", tag, err)
	}
	if err := checkTag(cmd, tag); err != nil {
		return err
	}

	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	if !flagChanged(cmd.Flags(), "base") {
		o.base = a.settingsFor(ctx, c).BaseImage()
	}

	job := buildJob{
		base: o.base,
		tag:  tag,
		want: wantTag,
		keep: o.keep,
		prepare: func(ctx context.Context, c *client.Client, name string, _ *api.Sandbox) ([]string, error) {
			// The build context, into /work.
			if err := a.runBuilder(ctx, c, name, []string{"mkdir", "-p", "/work", "/tmp/sandpit-build"}, false); err != nil {
				return nil, fmt.Errorf("prepare the builder: %w", err)
			}
			a.infof("Copying the build context %s...", ctxDir)
			if err := a.sendTar(ctx, c, name, ctxDir, ".", "/work"); err != nil {
				return nil, fmt.Errorf("copy the build context: %w", err)
			}
			guestDockerfile := ""
			if rel, err := filepath.Rel(ctxDir, dockerfile); err == nil && filepath.IsLocal(rel) {
				guestDockerfile = path.Join("/work", filepath.ToSlash(rel))
			} else {
				if err := a.sendTar(ctx, c, name, dockerfile, "Dockerfile", "/tmp/sandpit-build"); err != nil {
					return nil, fmt.Errorf("copy the Dockerfile: %w", err)
				}
				guestDockerfile = "/tmp/sandpit-build/Dockerfile"
			}
			// docker build and docker save. The values go as arguments of
			// sh, not into the script, so that no value can change the
			// script.
			script := `set -e
tag="$1"; file="$2"; shift 2
docker build -t "$tag" -f "$file" "$@" /work
docker save "$tag" -o /tmp/image.tar`
			shArgs := []string{"sh", "-c", script, "sh", tag, guestDockerfile}
			for _, kv := range o.buildArgs {
				shArgs = append(shArgs, "--build-arg", kv)
			}
			return shArgs, nil
		},
	}
	op, err := a.runBuildJob(ctx, c, job)
	if err != nil {
		return err
	}
	return a.printBuilt(op, tag)
}

// buildJob is one image build in a builder sandbox.
type buildJob struct {
	// base is the template of the builder sandbox.
	base string
	// tag is the tag of the image, as the user gave it, and want is its
	// normalised form.
	tag, want string
	keep      bool
	// prepare copies the inputs into the running builder sandbox name and
	// returns the build command. The command must write the image with
	// the tag to /tmp/image.tar with docker save. sb is the builder
	// sandbox.
	prepare func(ctx context.Context, c *client.Client, name string, sb *api.Sandbox) ([]string, error)
}

// runBuildJob composes API calls: a builder sandbox, file copy, exec, file
// copy back and a template import. It returns the operation of the import.
func (a *app) runBuildJob(ctx context.Context, c *client.Client, j buildJob) (*api.Operation, error) {
	// 1. The builder sandbox.
	name := "sandpit-build-" + randomHex(3)
	mode := api.Mountless
	base := j.base
	req := api.SandboxCreate{Agent: "shell", Name: &name, Mode: &mode, Template: &base, Start: ptr(true)}
	a.infof("Making the builder sandbox %s from %s...", name, clean(base))
	op, err := c.CreateSandbox(ctx, req)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		if j.keep {
			a.infof("The builder sandbox %s stays. Remove it with: sandpit rm -f %s", name, name)
			return
		}
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer ccancel()
		rop, err := c.RemoveSandbox(cctx, name, true)
		if err == nil {
			_, err = c.Wait(cctx, rop.Id)
		}
		if err != nil && !client.IsNotFound(err) {
			a.warnf("cannot remove the builder sandbox %s: %s. Remove it with: sandpit rm -f %s", name, apiMessage(err), name)
		}
	}
	defer cleanup()
	op, err = a.waitOp(ctx, c, op.Id, "builder")
	if err != nil {
		return nil, err
	}
	if op.Sandbox != nil && op.Sandbox.Name != "" {
		name = op.Sandbox.Name
	}

	// 2. The inputs and the build command.
	shArgs, err := j.prepare(ctx, c, name, op.Sandbox)
	if err != nil {
		return nil, err
	}

	// 3. The build, and docker save.
	a.infof("Building %s...", j.tag)
	if err := a.runBuilder(ctx, c, name, shArgs, true); err != nil {
		var ex *exitError
		if errors.As(err, &ex) {
			return nil, &cmdError{msg: fmt.Sprintf("docker build failed with exit code %d", ex.code), hint: "Look at the build output above. Use --keep to keep the builder sandbox."}
		}
		return nil, err
	}

	// 4. The image, out to a temporary folder on the host.
	tmp, err := os.MkdirTemp("", "sandpit-build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	rc, err := c.CopyFrom(ctx, name, "/tmp/image.tar", false)
	if err != nil {
		return nil, fmt.Errorf("copy the image out: %w", err)
	}
	err = client.ExtractTar(rc, tmp, client.ExtractOptions{Rename: "image.tar"})
	rc.Close()
	if err != nil {
		return nil, fmt.Errorf("copy the image out: %w", err)
	}
	archive := filepath.Join(tmp, "image.tar")
	if fi, err := os.Lstat(archive); err != nil || !fi.Mode().IsRegular() {
		return nil, &sandpitError{msg: "the builder did not make an image archive"}
	}

	if err := checkBuiltTags(archive, j.tag, j.want); err != nil {
		return nil, err
	}

	// 5. Import. The CLI and the daemon are on the same host in phase 1.
	a.infof("Importing %s...", j.tag)
	return a.pullTemplate(ctx, c, "docker-archive:"+archive)
}

// checkBuiltTags checks that the image archive of the builder sandbox
// holds one image, with the tag of the build and no other tag. The builder
// sandbox is not trusted, and the import records each tag of the archive
// as a template reference: another tag could move a reference of another
// template to this image. want is the normalised tag.
func checkBuiltTags(archive, tag, want string) error {
	const hint = "The builder sandbox made an image archive that Sandpit does not import. Examine the Dockerfile and the base template, and build again."
	images, err := imageref.ArchiveTags(archive)
	if err != nil {
		return &sandpitError{msg: fmt.Sprintf("cannot read the image archive of the builder: %v", err), hint: hint}
	}
	if len(images) != 1 {
		return &sandpitError{msg: fmt.Sprintf("the image archive of the builder has %d images, not one", len(images)), hint: hint}
	}
	ok := false
	for _, t := range images[0] {
		n, err := imageref.Normalise(t)
		if err != nil || n != want {
			return &sandpitError{msg: fmt.Sprintf("the image in the archive of the builder has the tag %q, not only %q", clean(t), clean(tag)), hint: hint}
		}
		ok = true
	}
	if !ok {
		return &sandpitError{msg: fmt.Sprintf("the image in the archive of the builder does not have the tag %q", clean(tag)), hint: hint}
	}
	return nil
}

// printBuilt shows the result of template build. The reference of the
// import names the temporary archive, so the output names the tag.
func (a *app) printBuilt(op *api.Operation, tag string) error {
	t := op.Template
	switch {
	case a.jsonOut() && t != nil:
		return a.printJSON(t)
	case a.jsonOut():
		return a.printJSON(op)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(tag))
		return err
	}
	if t == nil {
		_, err := fmt.Fprintf(a.out, "Built %s.\n", clean(tag))
		return err
	}
	_, err := fmt.Fprintf(a.out, "Built %s (template %s, %s, %s).\n", clean(tag), clean(t.Id), clean(t.Digest), humanSize(t.SizeBytes))
	return err
}

// runBuilder runs a command in the builder sandbox. With show, the output
// goes to stderr.
func (a *app) runBuilder(ctx context.Context, c *client.Client, name string, cmdline []string, show bool) error {
	x, err := c.CreateExec(ctx, name, api.ExecCreate{Cmd: &cmdline, User: ptr("root")})
	if err != nil {
		return err
	}
	out := io.Discard
	if show {
		out = a.errOut
	}
	s, err := c.Attach(ctx, x.Id, client.AttachOptions{Stdout: out, Stderr: a.errOut})
	if err != nil {
		return err
	}
	defer s.Close()
	// Ctrl-C ends ctx (see signalContext), and the build then removes the
	// builder sandbox, which stops the command.
	code, err := s.Wait()
	if err != nil {
		return err
	}
	return exitFor(code)
}

// sendTar copies the host path src into the folder dir of the sandbox, with
// the top entry name.
func (a *app) sendTar(ctx context.Context, c *client.Client, sandbox, src, name, dir string) error {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(client.WriteTar(pw, src, client.TarOptions{Name: name, OnSkip: func(p, reason string) {
			a.warnf("skipped %s: %s", p, reason)
		}}))
	}()
	err := c.CopyTo(ctx, sandbox, dir, pr)
	pr.CloseWithError(errors.New("upload ended"))
	return err
}
