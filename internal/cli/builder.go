package cli

import (
	"archive/tar"
	"bytes"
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

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The builder makes an image in a builder sandbox, so that the host needs
// no Docker. template build and kit build use it. The steps are the same for
// the local daemon and for a remote daemon:
//
//  1. The CLI makes a mountless builder sandbox from a base template that
//     has Docker, or gets the one that the daemon keeps with the build
//     cache (builderBox).
//  2. Copy-in: the CLI copies the inputs from this computer into the
//     builder sandbox (sendTar).
//  3. The builder sandbox runs the build and writes the image archive.
//  4. Copy-out: the CLI copies the image archive to a temporary folder in
//     the data folder of the user on this computer (archiveDir and
//     copyOutFile), and checks it. The archive can have some gigabytes, and
//     /tmp is in memory on many Linux systems.
//  5. The CLI sends the archive to the daemon with the template import of
//     the API (importImage). The daemon never reads a file of the CLI, so
//     the same code works when the daemon is on another computer.
//
// At the end, also when a signal stops the build (see cancelSignals), the
// CLI releases the builder sandbox and removes the temporary folder.

// builderImage is the guest path of the image archive that the build
// command of a buildJob writes: a Docker archive, or the tar file of an OCI
// layout for kit build.
const builderImage = "/tmp/image.tar"

const (
	// archiveDirPrefix starts the name of the folder of each image archive
	// in paths.BuildsDir.
	archiveDirPrefix = "build-"
	// archiveMargin is the free disk space that the copy of an image
	// archive leaves.
	archiveMargin = 256 << 20
	// staleArchive is the age of a folder in paths.BuildsDir that a stopped
	// CLI left behind. The copy and the import of an archive take much less
	// time.
	staleArchive = 24 * time.Hour
)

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
	// noKeepFlag tells that the command of the user has no flag --keep, for
	// example run --kit DIR. keepCmd is then the command that does the same
	// build with --keep, or nil when there is none.
	noKeepFlag bool
	keepCmd    []string
	// cache is the key of the build cache that the build uses (projectCache),
	// or "" for a new builder sandbox with no cache.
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

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// keepHint tells how to keep the builder sandbox of a build that failed. It
// is empty when the build keeps it.
func (j buildJob) keepHint() string {
	if j.keep {
		return ""
	}
	if j.noKeepFlag {
		if len(j.keepCmd) == 0 {
			return ""
		}
		return " To keep the builder sandbox and look for the cause, run: " + shellQuote(j.keepCmd)
	}
	return " Use --keep to keep the builder sandbox and look for the cause."
}

// goneBuilderError is the error of a build after the CLI removed the
// builder sandbox name. An error of the daemon can have a hint such as
// "sandpit inspect NAME", which cannot work any more, so a hint with the
// name becomes a hint for the build.
func (j buildJob) goneBuilderError(err error, name string) error {
	if _, _, hint := classify(err); !strings.Contains(hint, name) {
		return err
	}
	return &hintError{err: err, hint: "Run the command again." + j.keepHint()}
}

// runBuildJob composes API calls: a builder sandbox, copy-in, exec,
// copy-out and a template import. It returns the operation of the import.
func (a *app) runBuildJob(ctx context.Context, c *client.Client, j buildJob) (_ *api.Operation, err error) {
	// The folder of the archive first: a folder that the CLI cannot use
	// must not cost the user a build.
	tmp, err := a.archiveDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	// 1. The builder sandbox.
	b := a.newBuilderBox(ctx, c, &j)
	defer func() { err = b.end(err) }()
	if err := b.open(); err != nil {
		return nil, err
	}
	ctx = b.ctx
	name := b.name
	a.warnArchiveSpace(ctx, c, tmp, j.base)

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
	end := &tailWriter{w: a.errOut}
	out := j.secrets.mask(end)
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
			hint := "Look at the build output above."
			if h := noBaseHint(end.buf); h != "" {
				hint = h
			} else if h := b.blockedHint(); h != "" {
				hint += " " + h
			} else {
				hint += j.keepHint()
			}
			return nil, &cmdError{msg: fmt.Sprintf("%s failed with exit code %d", tool, ex.code), hint: hint}
		}
		return nil, err
	}
	b.built = true

	// 4. Copy-out: the image, to the temporary folder on this computer.
	if c.Remote() {
		a.infof("Copying the image from the server to this computer...")
	}
	archive, err := a.copyOutFile(ctx, c, name, builderImage, tmp)
	if err != nil {
		return nil, err
	}
	if err := a.checkImageSecrets(ctx, archive, j.secrets); err != nil {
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

// tailWriter writes to w and keeps the end of the output of a build.
type tailWriter struct {
	w   io.Writer
	buf []byte
}

// maxBuildTail is the smallest part of the output that a tailWriter keeps.
// The error of a build is in its last lines.
const maxBuildTail = 16 << 10

func (t *tailWriter) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p[max(0, len(p)-maxBuildTail):]...)
	if len(t.buf) > 2*maxBuildTail {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-maxBuildTail:]...)
	}
	return t.w.Write(p)
}

// noBaseHint returns the hint for a build that failed because the registry
// does not have the tag of a base template of Sandpit, for example before the
// release that brings the tag, or "". The output comes from the builder
// sandbox, so only the references that the CLI knows go into the hint.
func noBaseHint(out []byte) string {
	full, _ := officialtemplates.LookupBase(officialtemplates.BaseFull)
	for _, b := range officialtemplates.Bases() {
		if b.Ref == full.Ref {
			continue
		}
		_, after, found := bytes.Cut(out, []byte("failed to resolve source metadata for "+b.Ref+": "))
		line, _, _ := bytes.Cut(after, []byte("\n"))
		if !found || !bytes.HasSuffix(bytes.TrimSpace(line), []byte("not found")) {
			continue
		}
		hint := fmt.Sprintf("The registry does not have the base template %s. Use the full one in the Dockerfile: FROM %s. It has all that the other one has, but is larger.", b.Ref, full.Ref)
		if _, ok := b.Fallback(); ok {
			// Not a release: a release pins the base templates of its registry.
			hint += " Or wait for the release of Sandpit that puts " + b.Ref + " into the registry."
		}
		return hint
	}
	return ""
}

// archiveDir makes a new folder for the image archive of a build in
// paths.BuildsDir, and returns it. It removes the folders that a stopped CLI
// left there. The caller removes the new folder.
func (a *app) archiveDir() (string, error) {
	p, err := a.d.Paths()
	if err != nil {
		return "", &sandpitError{msg: "cannot find the data folder for the image archive: " + err.Error()}
	}
	dir := p.BuildsDir()
	for _, d := range []string{p.DataDir, dir} {
		if err := paths.MakeDir(d); err != nil {
			return "", &sandpitError{msg: "cannot make the folder for the image archive: " + err.Error()}
		}
	}
	removeStaleArchives(dir, time.Now())
	if err := a.checkArchiveSpace(dir, 0); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, archiveDirPrefix)
	if err != nil {
		return "", &sandpitError{msg: "cannot make the folder for the image archive: " + err.Error()}
	}
	return tmp, nil
}

// removeStaleArchives removes the folders of archiveDir in dir that are
// older than staleArchive. An error stays for the next build.
func removeStaleArchives(dir string, now time.Time) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), archiveDirPrefix) {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > staleArchive {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// checkArchiveSpace checks that dir has room for an image archive with size
// bytes, and archiveMargin more. When the free space is not known, the
// build goes on.
func (a *app) checkArchiveSpace(dir string, size int64) error {
	free, err := a.d.DiskFree(dir)
	if err != nil || free-archiveMargin >= size {
		return nil
	}
	return archiveSpaceError(dir, fmt.Sprintf("%s free, %s needed", humanSize(max(free, 0)), humanSize(min(size, 1<<62)+archiveMargin)))
}

func archiveSpaceError(dir, detail string) error {
	return &cmdError{
		msg:  fmt.Sprintf("not enough free disk space for the image archive of the build in %s: %s", dir, detail),
		hint: "Free some disk space, then run the command again. To see what Sandpit uses: sandpit df",
	}
}

// warnArchiveSpace warns before the build when dir can be too small for the
// image archive. The size of the archive is not known then: an image that
// starts from the base template base has at most about the size of the base
// template and the new files, but a Dockerfile can start from another image.
// So the build goes on.
func (a *app) warnArchiveSpace(ctx context.Context, c *client.Client, dir, base string) {
	t := a.findTemplate(ctx, c, base)
	if t == nil {
		return
	}
	// A template of a microVM backend can have only a base disk.
	size := t.SizeBytes
	if t.BaseDiskBytes != nil {
		size = max(size, *t.BaseDiskBytes)
	}
	if free, err := a.d.DiskFree(dir); err == nil && free-archiveMargin < size {
		a.warnf("%s has %s of free disk space. The archive of an image that starts from %s can need %s there.",
			filepath.Dir(dir), humanSize(free), clean(base), humanSize(size))
	}
}

// copyOutFile copies the regular file guestPath of the sandbox into the
// folder dir on this computer, and returns the path of the copy. The
// sandbox is not trusted: the copy must be one regular file, not a link or
// a folder. It checks the free disk space first.
func (a *app) copyOutFile(ctx context.Context, c *client.Client, sandbox, guestPath, dir string) (string, error) {
	base := path.Base(guestPath)
	rc, err := c.CopyFrom(ctx, sandbox, guestPath, false)
	if err != nil {
		return "", fmt.Errorf("copy the image out: %w", err)
	}
	defer rc.Close()
	// The header of the first entry tells the size. ExtractTar reads the
	// header again, and gives the error of a bad one.
	var head bytes.Buffer
	if h, err := tar.NewReader(io.TeeReader(rc, &head)).Next(); err == nil {
		if err := a.checkArchiveSpace(dir, h.Size); err != nil {
			return "", err
		}
	}
	err = client.ExtractTar(io.MultiReader(&head, rc), dir, client.ExtractOptions{Rename: base})
	switch {
	case diskspace.IsFull(err):
		return "", archiveSpaceError(dir, "the disk is full")
	case err != nil:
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
