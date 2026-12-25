package server

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The import of a template from an image stream, and the template fields
// of the daemon settings.
//
// POST /v1/templates/import reads the request body (application/x-tar) as
// the image stream and gives it to the manager, which writes it into a
// staging folder and checks it (see sandbox.Manager.ImportTemplate). The
// answer comes when the daemon has the whole stream: 202 with the
// operation of the kind template.import. The body has a limit of 64 GiB
// (413 over it), and the read stops when no data comes for 5 minutes. The
// server never logs the body.

// Limits of a template import. Tests change them.
var (
	// maxImportBody is the largest request body of a template import.
	maxImportBody = sandbox.MaxTemplateImportBytes
	// importIdleTimeout stops the read of the body of a template import
	// when no data comes for this time.
	importIdleTimeout = 5 * time.Minute
)

// templateImporter is the manager method of the template import. The
// handler answers 501 when the manager does not have it.
type templateImporter interface {
	ImportTemplate(ctx context.Context, r io.Reader, req sandbox.TemplateImportRequest) (*sandbox.Operation, error)
}

// ImportTemplate implements api.ServerInterface.
func (s *server) ImportTemplate(w http.ResponseWriter, r *http.Request, params api.ImportTemplateParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	im, ok := m.(templateImporter)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon cannot import a template"))
		return
	}
	if !params.Format.Valid() {
		s.writeError(w, r, invalid("format must be docker-archive or oci-layout, not %q", cleanParam(string(params.Format))).
			withHint("Give the format of the stream, for example ?format=docker-archive."))
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/x-tar" && mt != "application/octet-stream") {
			s.writeError(w, r, newError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid,
				"the request body must be a tar stream (Content-Type: application/x-tar)"))
			return
		}
	}
	if r.Body == nil || r.Body == http.NoBody {
		s.writeError(w, r, invalid("the request body is empty; send the image as a tar stream"))
		return
	}
	body := &importBody{r: http.MaxBytesReader(w, r.Body, maxImportBody), rc: http.NewResponseController(w)}
	defer body.done()
	op, err := im.ImportTemplate(r.Context(), body, sandbox.TemplateImportRequest{
		Format: string(params.Format),
		Tag:    deref(params.Tag),
	})
	if err != nil {
		if body.tooLarge {
			s.writeError(w, r, newError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid,
				"the image stream is larger than %d bytes", maxImportBody).withHint("Import a smaller image."))
			return
		}
		s.writeError(w, r, err)
		return
	}
	s.log.Info("template import started", "op", op.ID, "ref", op.Target, "format", string(params.Format))
	s.writeOperation(w, op)
}

// cleanParam makes a query value safe for an error message: printable
// ASCII only, at most 64 bytes.
func cleanParam(v string) string {
	var b strings.Builder
	for _, c := range v {
		if b.Len() >= 64 {
			b.WriteString("...")
			break
		}
		if c < 0x20 || c > 0x7e {
			c = '?'
		}
		b.WriteRune(c)
	}
	return b.String()
}

// importBody is the request body of a template import. Before each read,
// it moves the read deadline of the connection, so that the server cuts
// off a client that sends no data for importIdleTimeout. It records
// whether the body was larger than maxImportBody.
type importBody struct {
	r        io.Reader
	rc       *http.ResponseController
	tooLarge bool
	// noDeadline is set when the connection does not take a deadline.
	noDeadline bool
}

func (b *importBody) Read(p []byte) (int, error) {
	if !b.noDeadline {
		if err := b.rc.SetReadDeadline(time.Now().Add(importIdleTimeout)); err != nil {
			b.noDeadline = true
		}
	}
	n, err := b.r.Read(p)
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		b.tooLarge = true
	}
	return n, err
}

// done removes the read deadline.
func (b *importBody) done() {
	if !b.noDeadline {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
}

// fillSettingsImport sets the template fields of the daemon settings: the
// base image of the templates (templates.base_image, or the default) and
// the templates of the agents (agents.<name>.template, an empty map when
// the settings have none). GetDaemonSettings and UpdateDaemonSettings call
// it. A client, for example a CLI on another host, reads them here, not in
// the settings file.
func (s *server) fillSettingsImport(out *api.DaemonSettings) {
	traceHook("fillSettingsImport")
	if s.opts.Settings == nil {
		return
	}
	cur := s.opts.Settings.Get()
	base := cur.BaseImage()
	out.TemplatesBaseImage = &base
	agents := make(map[string]string, len(cur.Agents))
	for name, a := range cur.Agents {
		if a.Template != "" {
			agents[name] = a.Template
		}
	}
	out.Agents = &agents
}
