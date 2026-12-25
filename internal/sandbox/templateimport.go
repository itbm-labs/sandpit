package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// Template import.
//
// ImportTemplate reads an image as a tar stream from a client, for example
// from a CLI on another host, and keeps it as a template. The stream is
// untrusted data. The import has two phases:
//
//  1. The request phase. The manager writes the stream into a new staging
//     folder in paths.ImportDir ("template-" and random characters), with
//     the limits below. An "oci-layout" stream goes through package
//     layoutstage, which checks each name, size and digest. A
//     "docker-archive" stream goes into one file, image.tar; the manager
//     reads each tar header while it writes the file, and checks the
//     entries, manifest.json, the config and the layers. Then it starts
//     the operation and returns it.
//  2. The operation of the kind OpTemplateImport. templates.Store.Import
//     reads the staging folder, checks each blob again and keeps the
//     template. CancelOperation cancels it.
//
// The template gets the reference of TemplateImportRequest.Tag. With no
// tag, it gets the RepoTags of a Docker archive, or the name in the
// annotations of the image in an OCI layout. A reference moves from
// another template to the new one, as on a pull.
//
// The manager removes the staging folder on every path: after an error of
// the request phase, at the end of the operation, and when the operation
// does not start. Before it makes a new staging folder, it removes the
// staging folders of template imports that no import of this process
// uses, for example after a crash.
//
// Limits: 64 GiB for the stream (MaxTemplateImportBytes), at most 4
// template imports at the same time, and at least 1 GiB of free disk space
// in paths.ImportDir during the stream. After the stream, the folder must
// have room for a copy of the stream and 1 GiB more, because the template
// store copies the blobs. In a Docker archive: at most 16384 tar entries,
// names and link targets of at most 1024 bytes, a manifest.json of at
// most 1 MiB with one image, a config of at most 8 MiB, at most 500
// layers and 16 RepoTags, and each link points to a regular file. In an
// OCI layout: the limits of package layoutstage, a config of at most
// 8 MiB and at most 500 layers in each image manifest.

// Formats of a template import (TemplateImportRequest.Format).
const (
	// ImportDockerArchive is the output of docker save.
	ImportDockerArchive = "docker-archive"
	// ImportOCILayout is an OCI image layout in a tar stream.
	ImportOCILayout = "oci-layout"
)

// MaxTemplateImportBytes is the largest image stream of a template import:
// 64 GiB, the largest template (layoutstage.DefaultMaxBytes).
const MaxTemplateImportBytes = layoutstage.DefaultMaxBytes

const (
	// importStagePrefix starts the name of each staging folder of a
	// template import in paths.ImportDir.
	importStagePrefix = "template-"
	// importArchiveFile is the file of a Docker archive in its staging
	// folder.
	importArchiveFile = "image.tar"
	// maxImportStages is the largest number of template imports at the
	// same time.
	maxImportStages = 4
	// importFreeMargin is the free disk space that an import keeps in
	// paths.ImportDir.
	importFreeMargin = 1 << 30
	// importCheckStep is the number of stream bytes between two checks of
	// the free disk space.
	importCheckStep = 256 << 20
	// maxImportTag is the longest TemplateImportRequest.Tag.
	maxImportTag = 512
	// maxArchiveEntries is the largest number of tar entries of a Docker
	// archive.
	maxArchiveEntries = 16384
	// maxArchiveName is the longest name or link target of a tar entry of
	// a Docker archive.
	maxArchiveName = 1024
	// maxArchiveManifest is the largest manifest.json of a Docker archive.
	maxArchiveManifest = 1 << 20
	// maxArchiveTags is the largest number of RepoTags of the image of a
	// Docker archive.
	maxArchiveTags = 16
	// maxImportConfig is the largest image config, as for a commit of the
	// template store.
	maxImportConfig = 8 << 20
	// maxImportLayers is the largest number of layers of an image, as in
	// the template store.
	maxImportLayers = 500
	// defaultImportTimeout limits the operation of a template import.
	defaultImportTimeout = 3 * time.Hour
	// Annotations of an index entry of an OCI layout that name the image.
	annotationImageName = "io.containerd.image.name"
	annotationRefName   = "org.opencontainers.image.ref.name"
)

// Values that tests change.
var (
	// importMaxBytes limits the image stream.
	importMaxBytes = MaxTemplateImportBytes
	// importTimeout limits the operation of a template import.
	importTimeout = defaultImportTimeout
)

var (
	// errImportTooLarge is the error of a stream that is larger than
	// importMaxBytes.
	errImportTooLarge = errors.New("the image stream is larger than the limit")
	// errImportTimeout is the cause of the context of an import that took
	// longer than importTimeout.
	errImportTimeout = errors.New("the template import took too long")
)

// importStages holds the staging folders of the template imports that run
// in this process, by path. A daemon has one manager for its data folder,
// so a staging folder that is not here is left over from an earlier
// process.
var importStages = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

// TemplateImportRequest is a request of ImportTemplate.
type TemplateImportRequest struct {
	// Format is the format of the stream: ImportDockerArchive or
	// ImportOCILayout.
	Format string
	// Tag is the reference of the new template, for example
	// "my-template:1". It must be a registry reference with no digest.
	// Empty means the name in the stream: the RepoTags of a Docker
	// archive, or the annotation io.containerd.image.name or
	// org.opencontainers.image.ref.name of the image in an OCI layout.
	// The second annotation counts only when it is a reference, not only
	// a tag.
	Tag string
}

// ImportTemplate reads an image as a tar stream from r and starts an
// operation of the kind OpTemplateImport, which keeps the image as a
// template. See the section "Template import" in templateimport.go.
//
// ImportTemplate reads r to the end of the tar stream before it returns.
// ctx limits only this read: cancel it to stop the read. The read stops
// also at the first error of r. The text of an error of r does not go into
// the error of ImportTemplate. Use CancelOperation to stop the operation.
// The template of the operation is the new template.
//
// The error codes: CodeInvalid for a bad request and for a stream that is
// not valid or is larger than a limit; CodeUnavailable when the template
// store is not available, when the disk has not enough free space, when
// too many imports run, and when the read of r stopped; CodeInternal for
// an error of the staging folder.
func (m *Manager) ImportTemplate(ctx context.Context, r io.Reader, req TemplateImportRequest) (*Operation, error) {
	return m.impl.importTemplate(ctx, r, req)
}

func (m *manager) importTemplate(ctx context.Context, r io.Reader, req TemplateImportRequest) (*Operation, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if r == nil {
		return nil, errInvalid("", "a template import needs an image stream")
	}
	switch req.Format {
	case ImportDockerArchive, ImportOCILayout:
	default:
		return nil, errInvalid("Use docker-archive or oci-layout.", "unknown template import format %s", quoteKey(req.Format))
	}
	tagRefs, xerr := importTag(req.Tag)
	if xerr != nil {
		return nil, xerr
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, errClosed()
	}
	dir := m.paths.ImportDir()
	stage, release, xerr := m.newImportStage(dir)
	if xerr != nil {
		return nil, xerr
	}
	started := false
	done := func() {
		m.removeImportStage(stage)
		release()
	}
	defer func() {
		if !started {
			done()
		}
	}()
	if xerr := m.importSpace(dir, importFreeMargin); xerr != nil {
		return nil, xerr
	}
	body := &importReader{ctx: ctx, r: r, limit: importMaxBytes, next: importCheckStep,
		space: func() *Error { return m.importSpace(dir, importFreeMargin) }}
	var names []string
	var src string
	switch req.Format {
	case ImportDockerArchive:
		tags, err := stageArchive(stage, body)
		if err != nil {
			return nil, importStageError(err, body)
		}
		names = tagRefs
		if names == nil {
			if names, xerr = archiveNames(tags); xerr != nil {
				return nil, xerr
			}
		}
		src = "docker-archive:" + filepath.Join(stage, importArchiveFile)
	case ImportOCILayout:
		_, err := layoutstage.StageTar(ctx, stage, body, layoutstage.Options{MaxBytes: importMaxBytes})
		if err != nil {
			return nil, importStageError(err, body)
		}
		name, err := checkStagedLayout(stage)
		if err != nil {
			return nil, importStageError(err, body)
		}
		names = tagRefs
		if names == nil && name != "" {
			names = []string{name}
		}
		src = "oci-layout:" + stage
	}
	if len(names) == 0 {
		return nil, errInvalid("Give the name of the template, for example tag=my-template:1.",
			"the image stream does not name the image")
	}
	if xerr := m.importSpace(dir, body.n+importFreeMargin); xerr != nil {
		return nil, xerr
	}
	format := req.Format
	op, err := m.runOp(OpTemplateImport, names[0], "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		defer done()
		t, err := m.runTemplateImport(ctx, opID, src, format, names)
		return nil, t, err
	})
	if err != nil {
		return nil, err
	}
	started = true
	return op, nil
}

// runTemplateImport keeps the staged image src as a template with the
// references names. It is the work of the operation.
func (m *manager) runTemplateImport(ctx context.Context, opID, src, format string, names []string) (*templates.Template, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, importTimeout, errImportTimeout)
	defer cancel()
	t, err := m.tpl.Import(ctx, templates.ImportOptions{
		Source:    src,
		Refs:      names,
		Artefacts: m.pullOptions(ctx, nil),
	}, m.progress(opID, ""))
	if err != nil {
		return nil, importError(ctx, names[0], err)
	}
	m.log.Info("template imported", "ref", names[0], "template", t.ID, "format", format)
	return t, nil
}

// importError maps an error of templates.Store.Import.
func importError(ctx context.Context, ref string, err error) *Error {
	msg := cleanText(err.Error(), maxErrText)
	var pe *fs.PathError
	switch {
	case errors.Is(context.Cause(ctx), errImportTimeout):
		return newError(CodeUnavailable, "Try again.", "the import of the template %s did not finish in %s", ref, importTimeout)
	case ctx.Err() != nil:
		return asError(err, CodeUnavailable)
	case isDiskFull(err):
		return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
			"not enough free disk space to import the template %s: %s", ref, msg)
	case errors.As(err, &pe):
		return newError(CodeInternal, "", "cannot import the template %s: %s", ref, msg)
	}
	return errInvalid("Check the image, then try again.", "cannot import the template %s: %s", ref, msg)
}

// importTag checks the tag of an import, and returns its normal form in a
// list, or nil for no tag.
func importTag(tag string) ([]string, *Error) {
	const hint = "Give a template name such as my-template:1."
	t := strings.TrimSpace(tag)
	switch {
	case t == "":
		return nil, nil
	case len(t) > maxImportTag:
		return nil, errInvalid(hint, "the tag of an imported template has more than %d bytes", maxImportTag)
	case strings.HasPrefix(t, "oci-layout:") || strings.HasPrefix(t, "docker-archive:"):
		return nil, errInvalid(hint, "the tag of an imported template must be a registry reference, not %s", quoteKey(t))
	}
	if xerr := checkShortName(t); xerr != nil {
		return nil, xerr
	}
	norm, err := importRef(t)
	if err != nil {
		return nil, errInvalid(hint, "bad template reference %s: %s", quoteKey(t), cleanText(err.Error(), maxErrText))
	}
	return []string{norm}, nil
}

// importRef returns the normal form of a reference of an imported
// template: a registry reference with no digest.
func importRef(ref string) (string, error) {
	norm, err := templates.NormaliseRef(ref)
	switch {
	case err != nil:
		return "", err
	case strings.HasPrefix(norm, "oci-layout:") || strings.HasPrefix(norm, "docker-archive:"):
		return "", errors.New("it is not a registry reference")
	case strings.Contains(norm, "@"):
		return "", errors.New("it has a digest")
	}
	return norm, nil
}

// archiveNames returns the normal form of the RepoTags of a Docker
// archive.
func archiveNames(tags []string) ([]string, *Error) {
	const hint = "Give the name of the template, for example tag=my-template:1."
	var out []string
	for _, t := range tags {
		norm, err := importRef(strings.TrimSpace(t))
		if err != nil {
			return nil, errInvalid(hint, "the image archive has the tag %s, which is not valid: %s",
				quoteKey(t), cleanText(err.Error(), maxErrText))
		}
		if !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	return out, nil
}

// newImportStage makes a new staging folder in dir. release frees its
// place in importStages; call it after the folder is removed. Before it
// makes the folder, it removes the template staging folders in dir that
// no import of this process uses.
func (m *manager) newImportStage(dir string) (stage string, release func(), xerr *Error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, newError(CodeInternal, "", "cannot make the import folder: %s", cleanText(err.Error(), maxErrText))
	}
	importStages.Lock()
	n := 0
	for p := range importStages.m {
		if filepath.Dir(p) == dir {
			n++
		}
	}
	if n >= maxImportStages {
		importStages.Unlock()
		return "", nil, newError(CodeUnavailable, "Wait for an import to end, then try again.",
			"%d template imports run; the limit is %d", n, maxImportStages)
	}
	stale := staleImportStages(dir)
	stage, err := os.MkdirTemp(dir, importStagePrefix)
	if err == nil {
		importStages.m[stage] = true
	}
	importStages.Unlock()
	for _, p := range stale {
		m.removeImportStage(p)
	}
	if err != nil {
		return "", nil, newError(CodeInternal, "", "cannot make the import folder: %s", cleanText(err.Error(), maxErrText))
	}
	release = sync.OnceFunc(func() {
		importStages.Lock()
		delete(importStages.m, stage)
		importStages.Unlock()
	})
	return stage, release, nil
}

// staleImportStages returns the template staging folders in dir that are
// not in importStages. The caller holds importStages.
func staleImportStages(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if strings.HasPrefix(e.Name(), importStagePrefix) && !importStages.m[p] {
			out = append(out, p)
		}
	}
	return out
}

// removeImportStage removes a staging folder. The manager made the folder,
// and the files in it have names that the manager checked or chose.
func (m *manager) removeImportStage(stage string) {
	if err := os.RemoveAll(stage); err != nil {
		m.log.Warn("cannot remove the staging folder of a template import", "dir", stage, "err", cleanText(err.Error(), maxErrText))
	}
}

// importSpace checks that dir has need bytes of free disk space. When the
// free space is not known, the import goes on.
func (m *manager) importSpace(dir string, need int64) *Error {
	free, err := m.diskFree(dir)
	if err != nil || free >= need {
		return nil
	}
	return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
		"not enough free disk space for the template import: %s free in %s, %s needed", formatSize(free), dir, formatSize(need))
}

// importReader reads the image stream of an import. It stops when ctx
// ends, after limit bytes, and when the free disk space is too small. It
// keeps its first error, so that the caller can tell the cause of an
// error of a reader that reads through it.
type importReader struct {
	ctx   context.Context
	r     io.Reader
	limit int64
	// n is the number of bytes that the reader read.
	n int64
	// next is the value of n at the next check of the free disk space.
	next int64
	// space checks the free disk space.
	space func() *Error
	// err is the first error that is not io.EOF.
	err error
}

func (b *importReader) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if err := b.ctx.Err(); err != nil {
		b.err = err
		return 0, err
	}
	// One byte more than the limit shows a stream that is too large.
	if max := b.limit + 1 - b.n; int64(len(p)) > max {
		p = p[:max]
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	switch {
	case b.n > b.limit:
		b.err = errImportTooLarge
		return n, b.err
	case b.space != nil && b.n >= b.next:
		b.next = b.n + importCheckStep
		if xerr := b.space(); xerr != nil {
			b.err = xerr
			return n, b.err
		}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

// importStageError maps an error of the request phase of an import. An
// error of the stream reader comes first, because the stagers wrap it.
// The text of an error of the client stream is not shown.
func importStageError(err error, body *importReader) *Error {
	var xerr *Error
	if berr := body.err; berr != nil {
		switch {
		case errors.As(berr, &xerr):
			// The check of the free disk space.
			return xerr
		case errors.Is(berr, errImportTooLarge):
			return errInvalid("Import a smaller image.", "%s of %s", errImportTooLarge.Error(), formatSize(body.limit))
		case errors.Is(berr, context.Canceled), errors.Is(berr, context.DeadlineExceeded):
			return newError(CodeUnavailable, "Try again.", "the read of the image stream stopped")
		}
		return newError(CodeUnavailable, "Try again.", "the read of the image stream failed")
	}
	switch {
	case errors.As(err, &xerr):
		return xerr
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return newError(CodeUnavailable, "Try again.", "the read of the image stream stopped")
	case isDiskFull(err):
		return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
			"not enough free disk space for the template import")
	case errors.Is(err, layoutstage.ErrInvalid), errors.Is(err, layoutstage.ErrLimit):
		return errInvalid(layoutHint, "%s", cleanText(err.Error(), maxErrText))
	}
	return newError(CodeInternal, "", "cannot stage the template import: %s", cleanText(err.Error(), maxErrText))
}

// archiveHint is the hint of an error for a Docker archive that is not
// valid.
const archiveHint = "Send the output of docker save for one image."

// archiveEntry is a tar entry of a Docker archive.
type archiveEntry struct {
	typ  byte
	size int64
	link string
}

// archiveManifest is one image in manifest.json of a Docker archive.
type archiveManifest struct {
	Config   string
	RepoTags []string
	Layers   []string
}

// stageArchive writes the Docker archive from r into the file
// importArchiveFile in the empty folder dir, and returns the RepoTags of
// its image. It reads each tar header while it writes the file, and stops
// at the end of the tar stream. It checks the entries, manifest.json, the
// config and the layers with the limits of a template import, as
// go-containerregistry finds them: by the clean name of the first entry
// with that name (a global header counts as an entry), through one
// symbolic or hard link. The errors that it
// makes are *Error values with CodeInvalid; other errors come from r or
// from the file.
func stageArchive(dir string, r io.Reader) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(importArchiveFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	entries, manifest, err := scanArchive(tar.NewReader(io.TeeReader(r, f)))
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return checkArchive(entries, manifest)
}

// scanArchive reads the tar headers of a Docker archive, and returns the
// first entry of each clean name and the data of manifest.json.
func scanArchive(tr *tar.Reader) (map[string]archiveEntry, []byte, error) {
	entries := map[string]archiveEntry{}
	var manifest []byte
	for n := 1; ; n++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, archiveReadError(err)
		}
		if n > maxArchiveEntries {
			return nil, nil, errInvalid(archiveHint, "the image archive has more than %d entries", maxArchiveEntries)
		}
		if len(hdr.Name) > maxArchiveName || len(hdr.Linkname) > maxArchiveName {
			return nil, nil, errInvalid(archiveHint, "the entry number %d of the image archive has a name or a link target of more than %d bytes", n, maxArchiveName)
		}
		name := path.Clean(hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink:
		case tar.TypeXGlobalHeader:
			// A global header has a name too, and go-containerregistry
			// finds a file by the name of the first entry with that name.
			// So a global header counts as an entry that is not a regular
			// file.
		default:
			return nil, nil, errInvalid(archiveHint, "the entry %s of the image archive is not a file, a folder or a link", quoteKey(hdr.Name))
		}
		if _, ok := entries[name]; ok {
			continue
		}
		entries[name] = archiveEntry{typ: hdr.Typeflag, size: hdr.Size, link: hdr.Linkname}
		if name == "manifest.json" && hdr.Typeflag == tar.TypeReg {
			if hdr.Size > maxArchiveManifest {
				return nil, nil, errInvalid(archiveHint, "manifest.json of the image archive has more than %d bytes", maxArchiveManifest)
			}
			manifest, err = io.ReadAll(tr)
			if err != nil {
				return nil, nil, archiveReadError(err)
			}
		}
	}
	return entries, manifest, nil
}

// archiveReadError converts an error of the tar reader. An error of the
// stream reader passes as it is, so that the caller finds it.
func archiveReadError(err error) error {
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errInvalid(archiveHint, "the image archive ends in the middle of an entry")
	case strings.HasPrefix(err.Error(), "archive/tar:"):
		return errInvalid(archiveHint, "the image archive is not a valid tar stream")
	}
	return err
}

// checkArchive checks manifest.json and the files that it names, and
// returns the RepoTags of the image.
func checkArchive(entries map[string]archiveEntry, manifest []byte) ([]string, error) {
	if manifest == nil {
		return nil, errInvalid(archiveHint, "the image archive has no manifest.json")
	}
	var list []archiveManifest
	if err := decodeOneJSON(manifest, &list); err != nil {
		return nil, errInvalid(archiveHint, "manifest.json of the image archive is not valid")
	}
	if len(list) != 1 {
		return nil, errInvalid(archiveHint, "the image archive has %d images, not one", len(list))
	}
	im := list[0]
	cfg, xerr := archiveFile(entries, im.Config)
	if xerr != nil {
		return nil, xerr
	}
	if cfg.size > maxImportConfig {
		return nil, errInvalid(archiveHint, "the image config of the image archive has more than %d bytes", maxImportConfig)
	}
	if len(im.Layers) > maxImportLayers {
		return nil, errInvalid(archiveHint, "the image has %d layers; the limit is %d", len(im.Layers), maxImportLayers)
	}
	for _, l := range im.Layers {
		if _, xerr := archiveFile(entries, l); xerr != nil {
			return nil, xerr
		}
	}
	if len(im.RepoTags) > maxArchiveTags {
		return nil, errInvalid(archiveHint, "the image has %d tags; the limit is %d", len(im.RepoTags), maxArchiveTags)
	}
	return im.RepoTags, nil
}

// archiveFile finds the regular file p of a Docker archive as
// go-containerregistry does: the entry with the clean name, or the target
// of a link entry. The target must be a regular file.
func archiveFile(entries map[string]archiveEntry, p string) (archiveEntry, *Error) {
	if p == "" || len(p) > maxArchiveName {
		return archiveEntry{}, errInvalid(archiveHint, "manifest.json of the image archive names a file that is not valid")
	}
	e, ok := entries[path.Clean(p)]
	if ok && (e.typ == tar.TypeSymlink || e.typ == tar.TypeLink) {
		target := path.Join(path.Dir(p), path.Clean(e.link))
		e, ok = entries[path.Clean(target)]
		if ok && e.typ != tar.TypeReg {
			return archiveEntry{}, errInvalid(archiveHint, "the link %s of the image archive does not point to a regular file", quoteKey(p))
		}
	}
	switch {
	case !ok:
		return archiveEntry{}, errInvalid(archiveHint, "the image archive has no file %s", quoteKey(p))
	case e.typ != tar.TypeReg:
		return archiveEntry{}, errInvalid(archiveHint, "%s of the image archive is not a regular file", quoteKey(p))
	}
	return e, nil
}

// decodeOneJSON decodes one JSON value and refuses data after it.
func decodeOneJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the JSON value")
	}
	return nil
}

// layoutHint is the hint of an error for an OCI layout that is not valid.
const layoutHint = "Send an OCI image layout with one image as a tar stream."

// checkStagedLayout checks the limits of the image manifests of the OCI
// layout in dir, which layoutstage staged and checked, and returns the
// name of the image from the annotations of its index entry, or "".
func checkStagedLayout(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	data, err := readStaged(root, layoutstage.IndexFile, -1, layoutstage.MaxIndex)
	if err != nil {
		return "", err
	}
	var idx v1.IndexManifest
	if err := json.Unmarshal(data, &idx); err != nil || len(idx.Manifests) != 1 {
		return "", errInvalid(layoutHint, "%s of the OCI layout must have one image", layoutstage.IndexFile)
	}
	d := idx.Manifests[0]
	if err := checkLayoutManifest(root, d, 0, map[string]bool{}); err != nil {
		return "", err
	}
	return layoutName(d.Annotations), nil
}

// checkLayoutManifest checks the config size and the number of layers of
// each image manifest under the descriptor d. depth is the number of
// indexes above d.
func checkLayoutManifest(root *os.Root, d v1.Descriptor, depth int, seen map[string]bool) error {
	if seen[d.Digest.Hex] {
		return nil
	}
	seen[d.Digest.Hex] = true
	if depth > layoutstage.MaxDepth {
		return errInvalid(layoutHint, "the image indexes of the OCI layout are nested more than %d levels deep", layoutstage.MaxDepth)
	}
	switch {
	case d.MediaType.IsIndex():
		data, err := readStaged(root, layoutstage.BlobPrefix+d.Digest.Hex, d.Size, layoutstage.MaxManifestBlob)
		if err != nil {
			return err
		}
		var im v1.IndexManifest
		if err := json.Unmarshal(data, &im); err != nil {
			return errInvalid(layoutHint, "the index %s of the OCI layout is not valid", d.Digest)
		}
		for _, c := range im.Manifests {
			if err := checkLayoutManifest(root, c, depth+1, seen); err != nil {
				return err
			}
		}
	case d.MediaType.IsImage():
		data, err := readStaged(root, layoutstage.BlobPrefix+d.Digest.Hex, d.Size, layoutstage.MaxManifestBlob)
		if err != nil {
			return err
		}
		var mf v1.Manifest
		if err := json.Unmarshal(data, &mf); err != nil {
			return errInvalid(layoutHint, "the manifest %s of the OCI layout is not valid", d.Digest)
		}
		if mf.Config.Size > maxImportConfig {
			return errInvalid(layoutHint, "the image config %s of the OCI layout has more than %d bytes", mf.Config.Digest, maxImportConfig)
		}
		if len(mf.Layers) > maxImportLayers {
			return errInvalid(layoutHint, "the image %s has %d layers; the limit is %d", d.Digest, len(mf.Layers), maxImportLayers)
		}
	}
	return nil
}

// readStaged reads a staged file with size bytes, or with at most max bytes
// when size is negative.
func readStaged(root *os.Root, name string, size, max int64) ([]byte, error) {
	if size > max {
		return nil, errInvalid(layoutHint, "the file %s of the OCI layout has more than %d bytes", name, max)
	}
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	switch {
	case err != nil:
		return nil, err
	case int64(len(data)) > max:
		return nil, errInvalid(layoutHint, "the file %s of the OCI layout has more than %d bytes", name, max)
	case size >= 0 && int64(len(data)) != size:
		return nil, fmt.Errorf("the staged file %s changed", name)
	}
	return data, nil
}

// layoutName returns the image name of the annotations of an index entry:
// io.containerd.image.name, or org.opencontainers.image.ref.name when it
// is a reference and not only a tag. It returns "" when neither is a valid
// reference.
func layoutName(ann map[string]string) string {
	if n, err := importRef(ann[annotationImageName]); err == nil {
		return n
	}
	rn := ann[annotationRefName]
	if !strings.ContainsAny(rn, ":/") {
		return ""
	}
	if n, err := importRef(rn); err == nil {
		return n
	}
	return ""
}
