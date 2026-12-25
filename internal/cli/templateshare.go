package cli

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The commands that give a template to another host: template export and
// template load with a file, and template push with a registry.

func (a *app) templateExportCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "export REF -o FILE",
		Short: "Export a template to an image archive",
		Long: `Export writes a template to the image archive FILE on this computer. REF is
the name or the ID of a template. With -o -, export writes the archive to
its standard output.

The archive is an OCI image layout and also a Docker archive. On another
computer, use sandpit template load FILE or docker load -i FILE.

First, the daemon examines the complete image for secret material: the
secrets that Sandpit stores, and the placeholders of the sandboxes. When it
finds secret material, export stops and names the files. The daemon cannot
find a secret that it does not store, so examine an image with private
data yourself before you give it to another person.`,
		Example: `  sandpit template export my-tools:1 -o my-tools.tar
  sandpit template export my-tools:1 -o - | gzip > my-tools.tar.gz`,
		Args:              exactArgs(1, "one template reference or ID"),
		ValidArgsFunction: a.completeTemplateRef,
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return usagef(cmd, "%s needs the file of the archive: -o FILE, or -o - for the standard output", cmd.CommandPath())
			}
			if out == "-" && a.term.StdoutIsTerminal() {
				return usagef(cmd, "%s does not write an archive to a terminal: use -o FILE", cmd.CommandPath())
			}
			return a.exportTemplate(cmd, args[0], out)
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "image archive FILE to write, or - for the standard output")
	return cmd
}

// exportTemplate writes the archive of the template ref to the file out.
func (a *app) exportTemplate(cmd *cobra.Command, ref, out string) (err error) {
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	a.infof("Examining and exporting %s...", clean(ref))
	if out == "-" {
		return a.copyExport(ctx, c, ref, a.out)
	}
	file, err := a.absPath(out)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(file); err == nil && !fi.Mode().IsRegular() {
		return &cmdError{msg: fmt.Sprintf("%s is not a file", clean(file)), hint: "Give the name of an image archive, for example -o my-template.tar."}
	}
	// A file with only a part of the archive never gets the name FILE.
	f, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".tmp*")
	if err != nil {
		return &cmdError{msg: fmt.Sprintf("cannot write %s: %s", clean(file), pathErrText(err))}
	}
	defer func() {
		if err != nil {
			f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if err := a.copyExport(ctx, c, ref, f); err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return &cmdError{msg: fmt.Sprintf("cannot write %s: %s", clean(file), pathErrText(err))}
	}
	if err := os.Rename(f.Name(), file); err != nil {
		return &cmdError{msg: fmt.Sprintf("cannot write %s: %s", clean(file), pathErrText(err))}
	}
	switch {
	case a.jsonOut():
		return a.printJSON(map[string]any{"template": ref, "file": file, "size_bytes": fi.Size()})
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(file))
		return err
	}
	_, err = fmt.Fprintf(a.out, "Exported %s to %s (%s).\n", clean(ref), clean(file), humanSize(fi.Size()))
	return err
}

// copyExport copies the archive of the template ref to w.
func (a *app) copyExport(ctx context.Context, c *client.Client, ref string, w io.Writer) error {
	rc, err := c.ExportTemplate(ctx, ref)
	if client.IsUnknownCall(err) {
		return a.oldDaemon("export a template")
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer rc.Close()
	if _, err := io.Copy(w, rc); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A write error of this computer names the file. Another error is
		// a connection that the daemon broke.
		var pe *os.PathError
		if errors.As(err, &pe) {
			return &cmdError{msg: fmt.Sprintf("cannot write %s: %s", clean(pe.Path), pathErrText(err)), hint: "Free some disk space, or use another folder."}
		}
		return &sandpitError{msg: "the export stopped before its end: " + oneLine(err.Error()), hint: "Look at the log of the daemon: sandpit daemon logs --tail 20"}
	}
	return nil
}

func (a *app) templateLoadCmd() *cobra.Command {
	var tag string
	cmd := &cobra.Command{
		Use:   "load [--tag NAME] FILE",
		Short: "Load a template from an image archive",
		Long: `Load makes a template from the image archive FILE on this computer: a file
of sandpit template export or docker save, or the tar file of an OCI image
layout. The archive must have one image. The template gets the name in the
archive, or the name NAME.`,
		Example: `  sandpit template load my-tools.tar
  sandpit template load --tag my-tools:2 my-tools.tar`,
		Args: exactArgs(1, "one image archive FILE"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if tag != "" {
				if err := checkTag(cmd, tag); err != nil {
					return err
				}
			}
			return a.loadTemplate(cmd, args[0], tag)
		},
	}
	cmd.Flags().StringVar(&tag, "tag", "", "name of the new template, for example my-template:1")
	return cmd
}

// loadTemplate sends the image archive p to the daemon.
func (a *app) loadTemplate(cmd *cobra.Command, p, tag string) error {
	file, err := a.hostPath(p)
	if err != nil {
		return err
	}
	docker, err := isDockerArchive(file)
	if err != nil {
		return &cmdError{msg: fmt.Sprintf("cannot read the image archive %s: %s", clean(file), oneLine(err.Error())),
			hint: "Make the archive with: sandpit template export REF -o FILE"}
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	var op *api.Operation
	if docker {
		op, err = a.uploadArchive(ctx, cmd, c, file, tag)
	} else {
		op, err = a.importFile(ctx, c, file, tag, api.ImportTemplateParamsFormatOciLayout)
	}
	if err != nil {
		return err
	}
	return a.printLoaded(op, file)
}

// maxArchiveHeads limits the entries that isDockerArchive reads.
const maxArchiveHeads = 100_000

// isDockerArchive tells if the tar file is a Docker archive (it has
// manifest.json) and not only an OCI image layout. It returns an error for
// a file that is neither.
func isDockerArchive(file string) (bool, error) {
	fi, err := os.Stat(file)
	if err != nil {
		return false, errors.New(pathErrText(err))
	}
	if !fi.Mode().IsRegular() {
		return false, errors.New("not a file")
	}
	f, err := os.Open(file)
	if err != nil {
		return false, errors.New(pathErrText(err))
	}
	defer f.Close()
	tr := tar.NewReader(f)
	layout := false
	for range maxArchiveHeads {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if layout {
				return false, nil
			}
			return false, errors.New("the file has no image")
		}
		if err != nil {
			return false, errors.New("the file is not a tar archive with no compression")
		}
		switch path.Clean(hdr.Name) {
		case "manifest.json":
			return true, nil
		case "index.json":
			layout = true
		}
	}
	return false, errors.New("the file has too many entries")
}

// printLoaded shows the result of template load.
func (a *app) printLoaded(op *api.Operation, file string) error {
	t := op.Template
	if a.jsonOut() || a.quiet || t == nil {
		return a.printPulled(op, file)
	}
	_, err := fmt.Fprintf(a.out, "Loaded %s (template %s, %s, %s).\n", clean(t.Ref), clean(t.Id), clean(t.Digest), humanSize(t.SizeBytes))
	return err
}

// pushCancelTimeout limits the call that cancels a push after Ctrl-C.
const pushCancelTimeout = 10 * time.Second

func (a *app) templatePushCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "push REF REGISTRY/NAME[:TAG]",
		Short: "Push a template to a registry",
		Long: `Push copies a template to a registry. REF is the name or the ID of a
template, and REGISTRY/NAME:TAG is the new name in the registry. The
default TAG is latest.

The daemon pushes from its host with the registry logins of the host user:
the file of docker login, and its credential helpers. On another computer,
use sandpit template pull REGISTRY/NAME:TAG.

First, the daemon examines the complete image for secret material, as
sandpit template export does. When it finds secret material, push stops and
names the files.

Press Ctrl-C to cancel the push.`,
		Example:           `  sandpit template push my-tools:1 ghcr.io/acme/my-tools:1`,
		Args:              exactArgs(2, "a template REF and the name REGISTRY/NAME[:TAG]"),
		ValidArgsFunction: a.completeTemplateRef,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.pushTemplate(cmd, args[0], strings.TrimSpace(args[1]))
		},
	}
}

func (a *app) pushTemplate(cmd *cobra.Command, ref, dest string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	op, err := c.PushTemplate(ctx, ref, dest)
	if client.IsUnknownCall(err) {
		return a.oldDaemon("push a template")
	}
	if err != nil {
		return err
	}
	a.infof("Pushing %s to %s...", clean(ref), clean(str(op.Target)))
	final, err := a.waitOp(ctx, c, op.Id, "push")
	if ctx.Err() != nil && (final == nil || final.State != api.OperationStateSucceeded && final.State != api.OperationStateFailed) {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), pushCancelTimeout)
		defer ccancel()
		if _, err := c.CancelOperation(cctx, op.Id); err != nil && !client.IsConflict(err) {
			return &cmdError{msg: "cannot cancel the push: " + oneLine(apiMessage(err)), hint: "The push continues on the daemon."}
		}
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	name := str(op.Target)
	switch {
	case a.jsonOut():
		return a.printJSON(final)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(name))
		return err
	}
	digest := ""
	if t := final.Template; t != nil {
		digest = " (" + clean(t.Digest) + ")"
	}
	_, err = fmt.Fprintf(a.out, "Pushed %s%s.\n", clean(name), digest)
	return err
}

// completeTemplateRef completes the first argument with the names of the
// templates.
func (a *app) completeTemplateRef(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	c, err := a.client()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	list, err := c.ListTemplates(cmd.Context())
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, t := range list {
		for _, n := range templateNames(t) {
			out = append(out, clean(n))
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
