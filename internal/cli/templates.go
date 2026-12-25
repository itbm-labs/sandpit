package cli

import (
	"archive/tar"
	"context"
	"encoding/json"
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

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) templateCmd() *cobra.Command {
	cmd := groupCmd("template", "Manage templates")
	cmd.Aliases = []string{"templates"}
	cmd.Long = `A template is an OCI image with an agent and tools. The daemon pulls
templates on the host.

Sandpit has three base templates. Each one has all that the ones before it
have:

  slim    Git, GitHub CLI, Python and Node.js
  docker  slim, and Docker Engine (the default)
  full    docker, and more languages, databases, a browser and a display

To select one for a new sandbox, use --template, for example:
sandpit run claude --template full. To change the default for all new
sandboxes, set templates.base_image in the settings. For a template of your
own, start the Dockerfile with FROM ghcr.io/itbm-labs/sandpit/base:1-docker.
The other two images are base:1-slim and base:1 (full). A base template has
no agent, so the Dockerfile must also install the agent.

The official agent templates are not published. The daemon makes each one
from the base template and the packages of the vendor, the first time that a
sandbox needs it, or with template build --official NAME. To use another
version of an agent, see sandpit agent update.`
	cmd.AddCommand(a.templateLsCmd(), a.templatePullCmd(), a.templateRmCmd(), a.templatePruneCmd(), a.templateBuildCmd(), a.templateSaveCmd(), a.templateExportCmd(), a.templateLoadCmd(), a.templatePushCmd(), a.templateCacheCmd())
	return cmd
}

func (a *app) templateLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the templates on the host",
		Long: `Ls lists the templates on the host. A template with more than one name has
one row for each name, with the same ID. template rm NAME removes only that
name when the template has another one.

SIZE is all the disk space of a template: the downloaded layers and the
unpacked files or disks. SHARED is the part of it that other templates or
kits also use, for example the layers of the base image. A removal of the
template frees SIZE minus SHARED.

The last line is the disk space of all the templates together. It counts
the shared layers one time, so it is less than the sum of the sizes.`,
		Args: noArgs,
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
					for _, ref := range templateNames(t) {
						fmt.Fprintln(a.out, clean(ref))
					}
				}
				return nil
			}
			head := []string{"ID", "REFERENCE", "AGENT", "VERSION", "SIZE", "SHARED", "PULLED", "IN USE"}
			signed := slices.ContainsFunc(list, func(t api.Template) bool { return t.SignedBy != nil })
			if signed {
				head = append(head, signedHead)
			}
			t := newTable(a.out, head...)
			for _, tp := range list {
				use := "no"
				if tp.InUse {
					use = "yes"
				}
				disk, shared := tp.Space()
				for _, ref := range templateNames(tp) {
					row := []string{tp.Id, ref, str(tp.Agent), str(tp.AgentVersion), humanSize(disk), humanSize(shared), ago(tp.PulledAt), use}
					if signed {
						row = append(row, signedCell(tp.SignedBy))
					}
					t.row(row...)
				}
			}
			if len(list) > 1 {
				disk, shared := api.TemplatesSpace(list)
				t.row("total", "", "", "", humanSize(disk), humanSize(shared), "", "")
			}
			return t.flush()
		},
	}
}

// signedHead is the column of the lists of templates and kits for the keys
// that signed an image. The lists show it only when a signature was checked.
const signedHead = "SIGNED BY"

// signedCell is the cell of signedHead: the IDs of the keys.
func signedCell(keys *[]string) string {
	if keys == nil || len(*keys) == 0 {
		return "-"
	}
	return clean(strings.Join(*keys, ","))
}

// templateNames returns the names of a template. The first one is the newest. A
// daemon of an earlier version gives only the newest one.
func templateNames(t api.Template) []string {
	out := []string{t.Ref}
	for _, ref := range strs(t.Refs) {
		if ref != t.Ref {
			out = append(out, ref)
		}
	}
	return out
}

// pullTemplate pulls the template ref on the daemon and waits for the end.
// When ctx ends, it cancels the pull (see signalContext).
func (a *app) pullTemplate(ctx context.Context, c *client.Client, ref string) (*api.Operation, error) {
	return a.runPull(ctx, c, "template pull", func(ctx context.Context) (*api.Operation, error) { return c.PullTemplate(ctx, ref) })
}

// runPull is pullTemplate for the operation that start starts. what names
// it for the user.
func (a *app) runPull(ctx context.Context, c *client.Client, what string, start func(context.Context) (*api.Operation, error)) (*api.Operation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sctx, cancel := startContext(ctx)
	op, err := start(sctx)
	cancel()
	if err != nil {
		return nil, err
	}
	op, err = a.waitCancel(ctx, c, op.Id, "pull", cancelTexts{
		what:   what,
		goesOn: "The daemon continues to get the template. To see the templates on the host, run: sandpit template ls",
	})
	if err != nil {
		return nil, err
	}
	a.opWarnings(op)
	return op, nil
}

// pullOpts are the options of template pull.
type pullOpts struct {
	tag string
}

func (a *app) templatePullCmd() *cobra.Command {
	var o pullOpts
	cmd := &cobra.Command{
		Use:   "pull [--tag NAME] REF",
		Short: "Pull a template image",
		Long: `Pull pulls a template image on the host. REF is an image reference, a base
template (slim, docker or full), an OCI layout (oci-layout:/path[:tag]) or a
docker save archive (docker-archive:/path.tar).

The local daemon reads an OCI layout or an archive itself. For a remote
host, the CLI reads the OCI layout or the archive on this computer and
sends it to the daemon (a template import). The CLI does the same with
--tag, and the new template gets the name NAME. Without --tag, the image
must have a name: a tag in the archive, or the annotation
io.containerd.image.name or org.opencontainers.image.ref.name in the OCI
layout.

Press Ctrl-C to cancel the pull.`,
		Example: `  sandpit template pull docker
  sandpit template pull registry.example.com/team/codex:1
  sandpit template pull docker-archive:/tmp/my-template.tar
  sandpit --host build template pull --tag my-template:1 oci-layout:./out:1`,
		Args: exactArgs(1, "one image reference"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref := strings.TrimSpace(args[0])
			file := isImageFile(ref)
			if o.tag != "" {
				if !file {
					return usagef(cmd, "--tag works only with an oci-layout: or a docker-archive: reference")
				}
				if err := checkTag(cmd, o.tag); err != nil {
					return err
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if file && (c.Remote() || o.tag != "") {
				return a.uploadTemplate(cmd, c, ref, o.tag)
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			if err := a.checkBaseTemplate(ctx, c, ref); err != nil {
				return err
			}
			if ref, err = a.absImageRef(ref); err != nil {
				return err
			}
			a.infof("Pulling %s...", clean(ref))
			op, err := a.pullTemplate(ctx, c, ref)
			if err != nil {
				return err
			}
			return a.printPulled(op, ref)
		},
	}
	cmd.Flags().StringVar(&o.tag, "tag", "", "name of the new template, for example my-template:1; the CLI then reads the OCI layout or the archive and sends it")
	return cmd
}

// isImageFile tells if the template reference ref names an image in a
// file or a folder: an OCI layout or a Docker archive.
func isImageFile(ref string) bool {
	ref = strings.TrimSpace(ref)
	return strings.HasPrefix(ref, layoutPrefix) || strings.HasPrefix(ref, archivePrefix)
}

// absImageRef makes the path of an oci-layout: or a docker-archive:
// reference absolute, because the local daemon does not know the current
// folder of the CLI. Another reference stays as it is.
func (a *app) absImageRef(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if p, ok := strings.CutPrefix(ref, archivePrefix); ok && p != "" {
		p, err := a.absPath(p)
		return archivePrefix + p, err
	}
	if s, ok := strings.CutPrefix(ref, layoutPrefix); ok && s != "" {
		p, tag := splitLayoutSpec(s, a.absPath)
		p, err := a.absPath(p)
		if tag != "" {
			p += ":" + tag
		}
		return layoutPrefix + p, err
	}
	return ref, nil
}

// The prefixes of the template references of an image in a file or a
// folder.
const (
	layoutPrefix  = "oci-layout:"
	archivePrefix = "docker-archive:"
)

// maxLayoutIndex limits index.json of an OCI layout that the CLI reads.
const maxLayoutIndex = 1 << 20

// uploadTemplate reads the OCI layout or the Docker archive ref on this
// computer and sends it to the daemon with the template import of the
// API. tag names the new template; empty uses the name in the image.
func (a *app) uploadTemplate(cmd *cobra.Command, c *client.Client, ref, tag string) error {
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	var op *api.Operation
	var err error
	if p, ok := strings.CutPrefix(ref, archivePrefix); ok {
		op, err = a.uploadArchive(ctx, cmd, c, p, tag)
	} else {
		op, err = a.uploadLayout(ctx, cmd, c, strings.TrimPrefix(ref, layoutPrefix), tag)
	}
	if err != nil {
		return err
	}
	return a.printPulled(op, ref)
}

// uploadArchive sends the Docker archive p on this computer to the daemon.
func (a *app) uploadArchive(ctx context.Context, cmd *cobra.Command, c *client.Client, p, tag string) (*api.Operation, error) {
	if strings.TrimSpace(p) == "" {
		return nil, usagef(cmd, "docker-archive: needs the path of an archive, for example docker-archive:/tmp/image.tar")
	}
	file, err := a.hostPath(p)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(file)
	if err != nil {
		return nil, &cmdError{msg: fmt.Sprintf("image archive %s: %s", file, pathErrText(err))}
	}
	if !fi.Mode().IsRegular() {
		return nil, &cmdError{msg: fmt.Sprintf("image archive %s is not a file", file)}
	}
	images, err := imageref.ArchiveTags(file)
	switch {
	case err != nil:
		return nil, &cmdError{msg: fmt.Sprintf("cannot read the image archive %s: %s", file, oneLine(err.Error())), hint: "Make the archive with: docker save IMAGE -o FILE"}
	case len(images) != 1:
		return nil, &cmdError{msg: fmt.Sprintf("the image archive %s has %d images, not one", file, len(images)), hint: "Save one image in the archive: docker save IMAGE -o FILE"}
	case tag == "" && len(images[0]) == 0:
		return nil, &cmdError{msg: fmt.Sprintf("the image archive %s does not name the image", file), hint: "Give the name of the template with --tag NAME, for example --tag my-template:1."}
	}
	return a.importImage(ctx, c, file, tag)
}

// uploadLayout sends the OCI layout spec (PATH[:TAG]) on this computer to
// the daemon. The daemon takes a layout with one image, so for a TAG, the
// CLI sends an index.json with only the image of the TAG. It sends all the
// blobs of the layout.
func (a *app) uploadLayout(ctx context.Context, cmd *cobra.Command, c *client.Client, spec, tag string) (*api.Operation, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, usagef(cmd, "oci-layout: needs the path of an OCI layout folder, for example oci-layout:/tmp/layout")
	}
	p, sel := splitLayoutSpec(spec, a.absPath)
	dir, err := a.hostPath(p)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, &cmdError{msg: fmt.Sprintf("OCI layout %s is not a folder", dir)}
	}
	raw, err := readSmallFile(filepath.Join(dir, "index.json"), maxLayoutIndex)
	if err != nil {
		return nil, &cmdError{msg: fmt.Sprintf("OCI layout %s: cannot read index.json: %s", dir, oneLine(err.Error()))}
	}
	index, named, err := selectLayoutImage(raw, sel)
	if err != nil {
		hint := ""
		var le *layoutError
		if errors.As(err, &le) && le.needTag {
			hint = fmt.Sprintf("Name the image with a tag, for example oci-layout:%s:<tag>.", dir)
		}
		return nil, &cmdError{msg: fmt.Sprintf("OCI layout %s: %s", dir, oneLine(err.Error())), hint: hint}
	}
	if tag == "" && !named {
		return nil, &cmdError{msg: fmt.Sprintf("the image in the OCI layout %s has no name", dir), hint: "Give the name of the template with --tag NAME, for example --tag my-template:1."}
	}
	what := clean(tag)
	if what == "" {
		what = clean(dir)
	}
	a.infof("Importing %s...", what)
	if c.Remote() {
		a.infof("This computer sends the image to the server.")
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(writeLayoutUpload(pw, dir, index, func(p, reason string) {
			a.warnf("skipped %s: %s", clean(p), oneLine(reason))
		}))
	}()
	defer pr.CloseWithError(errors.New("upload ended"))
	return a.importStream(ctx, c, pr, client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: tag})
}

// splitLayoutSpec splits "PATH[:TAG]" of an oci-layout: reference, as the
// daemon does: a colon in the last element of the path starts the tag,
// unless the whole value names a folder. abs makes a path absolute.
func splitLayoutSpec(s string, abs func(string) (string, error)) (string, string) {
	i := strings.LastIndex(s, ":")
	if i < 0 || i < strings.LastIndexAny(s, `/\`) {
		return s, ""
	}
	if p, err := abs(s); err == nil {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return s, ""
		}
	}
	return s[:i], s[i+1:]
}

// readSmallFile reads the file p, which must not be larger than limit.
func readSmallFile(p string, limit int64) ([]byte, error) {
	// Check the type before the open: the open of a FIFO waits for a
	// writer.
	fi, err := os.Stat(p)
	if err != nil {
		return nil, errors.New(pathErrText(err))
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, errors.New(pathErrText(err))
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errors.New(pathErrText(err))
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("the file is larger than %d bytes", limit)
	}
	return raw, nil
}

// layoutError is an index.json that the CLI cannot send.
type layoutError struct {
	msg string
	// needTag tells that a tag selects one image.
	needTag bool
}

func (e *layoutError) Error() string { return e.msg }

// The annotations that name the image of an OCI layout entry.
const (
	annotationImageName = "io.containerd.image.name"
	annotationRefName   = "org.opencontainers.image.ref.name"
)

// maxLayoutTags limits the tags that an error names.
const maxLayoutTags = 10

// selectLayoutImage reads index.json of an OCI layout and selects one
// image, as the daemon does for a local layout: the entry whose
// annotation org.opencontainers.image.ref.name is tag (or ends with
// ":"+tag), or the only entry when tag is empty. It returns an index.json
// with only that entry. named tells that the entry has a name for the
// template: io.containerd.image.name, or a ref.name with ":" or "/". The
// file is on this computer, but the CLI does not trust it: the errors
// quote only cleaned and shortened values.
func selectLayoutImage(raw []byte, tag string) ([]byte, bool, error) {
	if len(raw) > maxLayoutIndex {
		return nil, false, &layoutError{msg: "index.json is too large"}
	}
	var idx struct {
		Manifests []json.RawMessage `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, false, &layoutError{msg: "index.json is not valid JSON"}
	}
	type entry struct {
		raw     json.RawMessage
		refName string
		named   bool
	}
	var cands []entry
	var tags []string
	for _, m := range idx.Manifests {
		var d struct {
			MediaType   string            `json:"mediaType"`
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		}
		if err := json.Unmarshal(m, &d); err != nil {
			return nil, false, &layoutError{msg: "index.json has an entry that is not valid"}
		}
		rn := d.Annotations[annotationRefName]
		if rn != "" && len(tags) < maxLayoutTags {
			tags = append(tags, oneLine(clip(rn, 128)))
		}
		if tag == "" || rn == tag || strings.HasSuffix(rn, ":"+tag) {
			named := strings.TrimSpace(d.Annotations[annotationImageName]) != "" || strings.ContainsAny(rn, ":/")
			cands = append(cands, entry{raw: m, refName: rn, named: named})
		}
	}
	list := strings.Join(tags, ", ")
	if list == "" {
		list = "none"
	}
	switch {
	case len(cands) == 0 && tag != "":
		return nil, false, &layoutError{msg: fmt.Sprintf("the layout has no image with the tag %q (tags: %s)", oneLine(clip(tag, 128)), list)}
	case len(cands) == 0:
		return nil, false, &layoutError{msg: "the layout has no images"}
	case len(cands) > 1 && tag == "":
		return nil, false, &layoutError{msg: fmt.Sprintf("the layout has %d images (tags: %s)", len(cands), list), needTag: true}
	case len(cands) > 1:
		return nil, false, &layoutError{msg: fmt.Sprintf("the layout has %d images with the tag %q", len(cands), oneLine(clip(tag, 128)))}
	}
	out, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     []json.RawMessage{cands[0].raw},
	})
	if err != nil {
		return nil, false, err
	}
	return out, cands[0].named, nil
}

// clip shortens s to at most n bytes.
func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// writeLayoutUpload writes the OCI layout in the folder dir as a tar
// stream, with index in place of its index.json: oci-layout, index.json,
// then the folder blobs.
func writeLayoutUpload(w io.Writer, dir string, index []byte, onSkip func(p, reason string)) error {
	tw := tar.NewWriter(w)
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", index},
	} {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.name, Mode: 0o644, Size: int64(len(f.data))}); err != nil {
			return err
		}
		if _, err := tw.Write(f.data); err != nil {
			return err
		}
	}
	// Flush ends the last entry with no end of the archive, so that the
	// blobs follow in the same stream.
	if err := tw.Flush(); err != nil {
		return err
	}
	return client.WriteTar(w, filepath.Join(dir, "blobs"), client.TarOptions{Name: "blobs", OnSkip: onSkip})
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
		_, err := fmt.Fprintf(a.out, "Pulled %s (%s, %s).\n", clean(t.Ref), clean(t.Digest), templateSize(t))
		return err
	}
	_, err := fmt.Fprintf(a.out, "Pulled %s.\n", clean(ref))
	return err
}

func (a *app) templateRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "rm REF|ID...",
		Aliases:           []string{"remove"},
		Short:             "Remove templates that no sandbox uses",
		Args:              minArgs(1, "one or more template references or IDs"),
		ValidArgsFunction: a.completeTemplates,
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
var errSaveCancelled = &stopError{code: exitInterrupted, msg: "the template save was cancelled"}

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
		return final, &stopError{code: exitInterrupted, msg: errSaveCancelled.msg, hint: "The daemon stops the save. When the save stopped the sandbox, the daemon starts it again."}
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
	_, err := fmt.Fprintf(a.out, "Saved %s (template %s, %s, %s).\n", clean(ref), clean(t.Id), clean(t.Digest), templateSize(t))
	return err
}

// templateSize is the text for the disk space of a template, with the part
// that other templates also use.
func templateSize(t *api.Template) string {
	disk, shared := t.Space()
	if shared == 0 {
		return humanSize(disk)
	}
	return humanSize(disk) + ", of which other templates share " + humanSize(shared)
}

// buildOpts are the options of template build.
type buildOpts struct {
	tag        string
	dockerfile string
	base       string
	buildArgs  []string
	keep       bool
	official   string
	target     string
	noCache    bool
	pull       bool
	secrets    []string
}

// dockerBuildScript is the build command of template build. The values go
// as arguments of sh, not into the script, so that no value can change the
// script. The arguments are the tag, the Dockerfile and then the arguments
// of docker build.
//
// With the containerd image store, BuildKit writes the archive itself, so
// the engine does not get a second copy of the layers. The classic image
// store cannot do that: docker save writes the archive there, and the image
// goes from the engine, so that a kept builder does not collect images.
const dockerBuildScript = `set -e
tag="$1"; file="$2"; shift 2
if docker buildx version >/dev/null 2>&1 &&
  docker info --format '{{json .DriverStatus}}' | grep -q io.containerd.snapshotter; then
  exec docker buildx build --provenance=false --sbom=false \
    --output "type=docker,dest=` + builderImage + `" -t "$tag" -f "$file" "$@" /work
fi
docker build -t "$tag" -f "$file" "$@" /work
docker save "$tag" -o ` + builderImage + `
docker image rm "$tag" >/dev/null 2>&1 || true`

func (a *app) templateBuildCmd() *cobra.Command {
	var o buildOpts
	cmd := &cobra.Command{
		Use:   "build [-t TAG] [-f Dockerfile] CONTEXT | --official NAME",
		Short: "Build a template in a builder sandbox",
		Long: `Build builds a template image from a Dockerfile, so that the host needs no
Docker. It makes a builder sandbox (mountless, by default from the base
template docker), copies CONTEXT into it, runs docker build there, copies
the image out to this computer and sends it to the daemon (a template
import). The builder sandbox uses the network policy of the host, so the
policy must allow the registries of the FROM images. When a build fails,
build names the hosts that the policy blocked.

CONTEXT and the Dockerfile are on this computer, also when the daemon is
on a remote host. The image then goes from the server to this computer
and back.

The daemon keeps the builder sandbox with the build cache, and the next
build of the same CONTEXT uses it. --no-cache runs each step again. To see
and to remove the build cache, use sandpit template cache. A FROM image
that is a template on the host needs no download. --pull looks for a new
one in the registry.

--secret gives a secret to a RUN step with --mount=type=secret,id=ID. The
value comes from a file or from an environment variable of this computer,
and it stays in the memory of the builder sandbox. Build hides the value in
the output. It does not import an image that has the value. A build with
--secret does not use the build cache, so each step runs again.`,
		Example: `  sandpit template build -t my-template:1 .
  sandpit template build -t my-tools -f docker/Dockerfile.agent .
  sandpit template build -t my-tools --target dev --pull .
  sandpit template build -t my-tools --secret id=npm,src=$HOME/.npmrc .
  sandpit template build --official claude-code
  sandpit template build --official claude-code --base slim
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

With --official NAME, build makes the official agent template NAME, with
no CONTEXT. The daemon makes this template itself, with no builder sandbox,
as at the first use of the agent. It also looks for a new base image. The
template has the version of the agent in the settings (see sandpit agent
update), so a new sandbox uses it. The image gets the name of the official
template, for example sandpit.invalid/claude-code:<hash>, and an older image
with that name loses it.

--base slim, --base docker and --base full make the template on that base
template. A sandbox with --template slim uses the template of --base slim.

With --official and -t, --build-arg, --keep or a --base image of your own,
build builds the official Dockerfile in a builder sandbox. The image then has
the pinned version of the agent, or the version of --build-arg. -t and
--build-arg make a custom template, and --base sets the base image of the
build.

Press Ctrl-C to cancel the build.`
	fs := cmd.Flags()
	fs.StringVarP(&o.tag, "tag", "t", "", "name and tag of the image, for example my-template:1")
	fs.StringVarP(&o.dockerfile, "file", "f", "", "path of the Dockerfile (default CONTEXT/Dockerfile)")
	fs.StringVar(&o.base, "base", "", baseFlagHelp+". With --official, the base image of the new template: slim, docker, full or another image (default templates.base_image)")
	fs.StringArrayVar(&o.buildArgs, "build-arg", nil, "build argument K=V (repeatable)")
	fs.BoolVar(&o.keep, "keep", false, "keep the builder sandbox after the build, to look for errors")
	fs.StringVar(&o.target, "target", "", "name of the build stage to build")
	fs.BoolVar(&o.noCache, "no-cache", false, "run each step again, and do not use the build cache")
	fs.BoolVar(&o.pull, "pull", false, "look for new FROM images in the registries, also when the host has the images")
	fs.StringArrayVar(&o.secrets, "secret", nil, "build secret for RUN --mount=type=secret: id=ID,src=FILE or id=ID,env=NAME (repeatable)")
	fs.StringVar(&o.official, "official", "", "make the official agent template NAME ("+officialNames()+"), or the template of the agent NAME")
	return cmd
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

	if o.target != "" && !buildTarget.MatchString(o.target) {
		return usagef(cmd, "bad --target %q: use the name or the number of a build stage", o.target)
	}
	secrets, err := a.parseBuildSecrets(cmd, o.secrets)
	if err != nil {
		return err
	}
	secrets.warnShort(a)
	relFile, err := filepath.Rel(ctxDir, dockerfile)
	inContext := err == nil && filepath.IsLocal(relFile)
	cache := projectCache(cacheDocker, ctxDir)
	switch {
	case len(secrets) > 0:
		// See buildsecrets.go: the cache could keep a value.
		cache = ""
	case !inContext:
		cache = projectCache(cacheDocker, ctxDir, dockerfile)
	}

	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	setting := ""
	if o.base == "" {
		setting = a.settingsFor(ctx, c).BaseImage()
	}
	if o.base, err = builderTemplate(cmd, o.base, setting); err != nil {
		return err
	}

	job := buildJob{
		base:        o.base,
		tag:         tag,
		want:        wantTag,
		keep:        o.keep,
		cache:       cache,
		localImages: !o.pull && !hasPlatform(dockerfile),
		secrets:     secrets,
		prepare: func(ctx context.Context, c *client.Client, name string, _ *api.Sandbox) ([]string, error) {
			// The build context, into /work.
			if err := a.prepareBuilder(ctx, c, name, "mkdir", "-p", "/work", "/tmp/sandpit-build"); err != nil {
				return nil, err
			}
			a.infof("Copying the build context %s...", ctxDir)
			if err := a.sendTar(ctx, c, name, ctxDir, ".", "/work"); err != nil {
				return nil, fmt.Errorf("copy the build context: %w", err)
			}
			guestDockerfile := ""
			if inContext {
				guestDockerfile = path.Join("/work", filepath.ToSlash(relFile))
			} else {
				if err := a.sendTar(ctx, c, name, dockerfile, "Dockerfile", "/tmp/sandpit-build"); err != nil {
					return nil, fmt.Errorf("copy the Dockerfile: %w", err)
				}
				guestDockerfile = "/tmp/sandpit-build/Dockerfile"
			}
			shArgs := []string{"sh", "-c", dockerBuildScript, "sh", tag, guestDockerfile}
			for _, kv := range o.buildArgs {
				shArgs = append(shArgs, "--build-arg", kv)
			}
			if o.target != "" {
				shArgs = append(shArgs, "--target", o.target)
			}
			if o.noCache {
				shArgs = append(shArgs, "--no-cache")
			}
			if o.pull {
				shArgs = append(shArgs, "--pull")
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
