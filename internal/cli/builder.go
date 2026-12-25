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
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The builder makes an image in a builder sandbox, so that the host needs
// no Docker. template build and the first use of an official agent
// template use it. The steps are the same for the local daemon and for a
// remote daemon:
//
//  1. The CLI makes a mountless builder sandbox from a base template that
//     has Docker, or gets the one that the daemon keeps with the build
//     cache (builderBox).
//  2. Copy-in: the CLI copies the inputs from this computer into the
//     builder sandbox (sendTar).
//  3. The builder sandbox runs the build and writes the image archive.
//  4. Copy-out: the CLI copies the image archive to a temporary folder on
//     this computer (copyOutFile), and checks it.
//  5. The CLI sends the archive to the daemon with the template import of
//     the API (importImage). The daemon never reads a file of the CLI, so
//     the same code works when the daemon is on another computer.
//
// At the end, the CLI releases the builder sandbox and removes the temporary
// folder.

// builderImage is the guest path of the image archive that the build
// command of a buildJob writes: a Docker archive, or the tar file of an OCI
// layout for kit build.
const builderImage = "/tmp/image.tar"

// importCancelTimeout limits the call that cancels a template import after
// Ctrl-C.
const importCancelTimeout = 10 * time.Second

// buildJob is one image build in a builder sandbox.
type buildJob struct {
	// base is the template of the builder sandbox.
	base string
	// tag is the tag of the image, as the user gave it, and want is its
	// normalised form.
	tag, want string
	keep      bool
	// cache is the key of the build cache that the build uses, for example
	// cacheDocker, or "" for a new builder sandbox with no cache.
	cache string
	// localImages lets the build use the templates of the host for its FROM
	// images, with no download.
	localImages bool
	// secrets are the build secrets. runBuildJob gives them to the build
	// command after its own arguments (buildSecrets.args).
	secrets buildSecrets
	// prepare copies the inputs into the running builder sandbox name and
	// returns the build command. The command must write the image with
	// the tag to builderImage with docker save. sb is the builder
	// sandbox.
	prepare func(ctx context.Context, c *client.Client, name string, sb *api.Sandbox) ([]string, error)
	// tool names the build command in an error, for example "docker
	// build" (the default).
	tool string
	// finish, when it is set, takes the place of steps 4 and 5 after the
	// copy-out: it checks the image archive at the path archive on this
	// computer and sends it to the daemon. The archive is in a temporary
	// folder that runBuildJob removes after finish. kit build uses it for
	// an OCI layout.
	finish func(ctx context.Context, c *client.Client, archive string) (*api.Operation, error)
}

// isUnknownField tells if err is the answer of a daemon that does not know
// the field name of a request body.
func isUnknownField(err error, name string) bool {
	var ae *client.Error
	return errors.As(err, &ae) && ae.Code == client.CodeInvalid && strings.Contains(ae.Message, `unknown field "`+name+`"`)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runBuildJob composes API calls: a builder sandbox, copy-in, exec,
// copy-out and a template import. It returns the operation of the import.
func (a *app) runBuildJob(ctx context.Context, c *client.Client, j buildJob) (_ *api.Operation, err error) {
	// 1. The builder sandbox.
	b := a.newBuilderBox(ctx, c, &j)
	defer func() { err = b.end(err) }()
	if err := b.open(); err != nil {
		return nil, err
	}
	ctx = b.ctx
	name := b.name

	// 2. The inputs and the build command.
	shArgs, err := j.prepare(ctx, c, name, b.sb)
	if err != nil {
		return nil, err
	}
	secretDir, err := a.sendSecrets(ctx, c, name, j.secrets)
	if err != nil {
		return nil, err
	}
	shArgs = append(shArgs, j.secrets.args(secretDir)...)

	// 3. The build, and docker save.
	a.infof("Building %s...", j.tag)
	out := j.secrets.mask(a.errOut)
	err = a.runBuilderTo(ctx, c, name, shArgs, out)
	out.Close()
	a.dropSecrets(ctx, c, name, secretDir)
	if err != nil {
		var ex *exitError
		if errors.As(err, &ex) {
			tool := j.tool
			if tool == "" {
				tool = "docker build"
			}
			hint := "Look at the build output above. "
			if h := b.blockedHint(); h != "" {
				hint += h
			} else {
				hint += "Use --keep to keep the builder sandbox."
			}
			return nil, &cmdError{msg: fmt.Sprintf("%s failed with exit code %d", tool, ex.code), hint: hint}
		}
		return nil, err
	}
	b.built = true

	// 4. Copy-out: the image, to a temporary folder on this computer.
	tmp, err := os.MkdirTemp("", "sandpit-build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if c.Remote() {
		a.infof("Copying the image from the server to this computer...")
	}
	archive, err := a.copyOutFile(ctx, c, name, builderImage, tmp)
	if err != nil {
		return nil, err
	}
	if err := a.checkImageSecrets(ctx, archive, j.secrets); err != nil {
		var le *secretLeakError
		b.leaked = errors.As(err, &le)
		return nil, err
	}
	if j.finish != nil {
		return j.finish(ctx, c, archive)
	}
	if err := checkBuiltTags(archive, j.tag, j.want); err != nil {
		return nil, err
	}

	// 5. The import, with the template import of the API.
	return a.importImage(ctx, c, archive, j.tag)
}

// copyOutFile copies the regular file guestPath of the sandbox into the
// folder dir on this computer, and returns the path of the copy. The
// sandbox is not trusted: the copy must be one regular file, not a link or
// a folder.
func (a *app) copyOutFile(ctx context.Context, c *client.Client, sandbox, guestPath, dir string) (string, error) {
	base := path.Base(guestPath)
	rc, err := c.CopyFrom(ctx, sandbox, guestPath, false)
	if err != nil {
		return "", fmt.Errorf("copy the image out: %w", err)
	}
	err = client.ExtractTar(rc, dir, client.ExtractOptions{Rename: base})
	rc.Close()
	if err != nil {
		return "", fmt.Errorf("copy the image out: %w", err)
	}
	file := filepath.Join(dir, base)
	if fi, err := os.Lstat(file); err != nil || !fi.Mode().IsRegular() {
		return "", &sandpitError{msg: "the builder did not make an image archive"}
	}
	return file, nil
}

// importImage sends the image archive file (the output of docker save) on
// this computer to the daemon of c with the template import of the API.
// tag names the new template; empty uses the tag in the archive. It waits
// for the import and returns the operation. Ctrl-C (the end of ctx) stops
// the upload, or cancels the import on the daemon.
func (a *app) importImage(ctx context.Context, c *client.Client, file, tag string) (*api.Operation, error) {
	return a.importFile(ctx, c, file, tag, api.ImportTemplateParamsFormatDockerArchive)
}

// importFile is importImage for an image archive file in the format
// format: a Docker archive, or the tar file of an OCI layout.
func (a *app) importFile(ctx context.Context, c *client.Client, file, tag string, format api.ImportTemplateParamsFormat) (*api.Operation, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, &cmdError{msg: fmt.Sprintf("cannot read the image archive %s: %s", file, pathErrText(err))}
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, &cmdError{msg: fmt.Sprintf("the image archive %s is not a file", file)}
	}
	what := clean(tag)
	if what == "" {
		what = filepath.Base(file)
	}
	a.infof("Importing %s (%s)...", what, humanSize(fi.Size()))
	if c.Remote() {
		a.infof("This computer sends the image to the server.")
	}
	return a.importStream(ctx, c, f, client.ImportTemplateOptions{Format: format, Tag: tag})
}

// pathErrText returns the reason of a file error with no path, for example
// "no such file or directory".
func pathErrText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return oneLine(pe.Err.Error())
	}
	return oneLine(err.Error())
}

// importStream starts a template import with the image stream r, and
// waits for its end. When ctx ends during the wait, it cancels the import
// on the daemon.
func (a *app) importStream(ctx context.Context, c *client.Client, r io.Reader, o client.ImportTemplateOptions) (*api.Operation, error) {
	op, err := c.ImportTemplate(ctx, r, o)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	final, err := a.waitOp(ctx, c, op.Id, "import")
	if ctx.Err() != nil && (final == nil || (final.State != api.OperationStateSucceeded && final.State != api.OperationStateFailed)) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), importCancelTimeout)
		_, _ = c.CancelOperation(cctx, op.Id)
		cancel()
		return nil, ctx.Err()
	}
	return final, err
}

// checkBuiltTags checks that the image archive of the builder sandbox
// holds one image, with the tag of the build and no other tag. The builder
// sandbox is not trusted. The import gives the new template only the tag
// of the build, but an archive with another tag or with more than one
// image is not the image of the build. want is the normalised tag.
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

// printBuilt shows the result of template build. The output names the tag
// of the build.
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
	out := io.Discard
	if show {
		out = a.errOut
	}
	return a.runInBuilder(ctx, c, name, cmdline, client.AttachOptions{Stdout: out, Stderr: a.errOut})
}

// runBuilderTo runs a command in the builder sandbox with all its output to
// out. The calls of Write on out never overlap.
func (a *app) runBuilderTo(ctx context.Context, c *client.Client, name string, cmdline []string, out io.Writer) error {
	return a.runInBuilder(ctx, c, name, cmdline, client.AttachOptions{Stdout: out, Stderr: out})
}

func (a *app) runInBuilder(ctx context.Context, c *client.Client, name string, cmdline []string, o client.AttachOptions) error {
	x, err := c.CreateExec(ctx, name, api.ExecCreate{Cmd: &cmdline, User: ptr("root")})
	if err != nil {
		return err
	}
	s, err := c.Attach(ctx, x.Id, o)
	if err != nil {
		return err
	}
	defer s.Close()
	// Ctrl-C ends ctx (see signalContext), and the build then releases the
	// builder sandbox: the daemon stops it, which stops the command.
	code, err := s.Wait()
	if err != nil {
		return err
	}
	return exitFor(code)
}

// sendTar copies the path src on this computer into the folder dir of the
// sandbox, with the top entry name (copy-in).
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
