package clienttest

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Template import.
//
// POST /v1/templates/import checks the request as the daemon does, in
// short:
//
//   - format must be docker-archive or oci-layout (400);
//   - a Content-Type must be application/x-tar or application/octet-stream
//     (415);
//   - the body must not be empty (400) and must not be larger than the
//     limit (413; see SetImportLimit);
//   - tag, when it is set, must be a registry reference with no digest
//     (400);
//   - with no tag, the stream names the image: the RepoTags of
//     manifest.json in a Docker archive, or the annotation
//     io.containerd.image.name or org.opencontainers.image.ref.name of the
//     image in index.json of an OCI layout (400 when it does not).
//
// The fake reads the tar stream, manifest.json and index.json. It does not
// check the blobs. Imports returns each import that the fake accepted. The
// operation of the kind template.import ends as the other operations do
// (OpPolls). When it ends, Templates gets the new template with the
// normalised reference in place of a template with the same reference,
// and the operation shows it. With SetFailImport, the operation fails with
// that error instead, and Templates does not change. CancelOperation
// cancels an import that has not ended.
//
// The settings answers have the template fields: templates_base_image (the
// value of Settings, or the default base image) and agents (the value of
// Settings, or an empty map).

// DefaultImportLimit is the default largest body of a template import in
// the fake.
const DefaultImportLimit = 64 << 20

const (
	// maxImportManifest is the largest manifest.json or index.json that the
	// fake reads.
	maxImportManifest = 1 << 20
	// maxImportTag is the longest tag of a template import, as in the
	// daemon.
	maxImportTag = 512
)

// TemplateImport is a template import that the fake accepted.
type TemplateImport struct {
	// Format is the format of the stream.
	Format api.ImportTemplateParamsFormat
	// Tag is the tag of the request, as the client sent it.
	Tag string
	// Ref is the normalised reference of the new template.
	Ref string
	// Bytes is the size of the stream.
	Bytes int64
}

// importState is the template import state of a fake. Server.mu guards
// it.
type importState struct {
	imports []TemplateImport
	fail    *api.Error
	limit   int64
}

// importStates holds the import state of each fake, by *Server.
var importStates sync.Map

// importStateLocked returns the import state of s. The caller holds s.mu.
func (s *Server) importStateLocked() *importState {
	v, _ := importStates.LoadOrStore(s, &importState{limit: DefaultImportLimit})
	return v.(*importState)
}

// Imports returns the template imports that the fake accepted.
func (s *Server) Imports() []TemplateImport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]TemplateImport(nil), s.importStateLocked().imports...)
}

// SetFailImport makes the template import operations fail with e at their
// end. nil makes them succeed again.
func (s *Server) SetFailImport(e *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.importStateLocked().fail = e
}

// SetImportLimit sets the largest body of a template import.
// DefaultImportLimit is the default.
func (s *Server) SetImportLimit(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.importStateLocked().limit = n
}

// ImportTemplate implements api.ServerInterface.
func (s *Server) ImportTemplate(w http.ResponseWriter, r *http.Request, params api.ImportTemplateParams) {
	if !params.Format.Valid() {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("format must be docker-archive or oci-layout, not %q", params.Format),
			"Give the format of the stream, for example ?format=docker-archive.")
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/x-tar" && mt != "application/octet-stream") {
			writeError(w, http.StatusUnsupportedMediaType, "invalid_argument",
				"the request body must be a tar stream (Content-Type: application/x-tar)", "")
			return
		}
	}
	if r.Body == nil || r.Body == http.NoBody {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is empty; send the image as a tar stream", "")
		return
	}
	var tagRef string
	if t := strings.TrimSpace(deref(params.Tag)); t != "" {
		ref, msg := importRef(t)
		if msg != "" {
			writeError(w, http.StatusBadRequest, "invalid_argument", msg, "Give a template name such as my-template:1.")
			return
		}
		tagRef = ref
	}
	s.mu.Lock()
	limit := s.importStateLocked().limit
	s.mu.Unlock()
	body := &countReader{r: http.MaxBytesReader(w, r.Body, limit)}
	name, msg := scanImport(params.Format, body)
	var mbe *http.MaxBytesError
	switch {
	case errors.As(body.err, &mbe):
		writeError(w, http.StatusRequestEntityTooLarge, "invalid_argument",
			fmt.Sprintf("the image stream is larger than %d bytes", limit), "Import a smaller image.")
		return
	case body.err != nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the read of the image stream failed", "Try again.")
		return
	case msg != "":
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "Send the output of docker save, or an OCI image layout, for one image.")
		return
	}
	ref := tagRef
	if ref == "" {
		ref = name
	}
	if ref == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the image stream does not name the image",
			"Give the name of the template, for example tag=my-template:1.")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.importStateLocked()
	st.imports = append(st.imports, TemplateImport{Format: params.Format, Tag: deref(params.Tag), Ref: ref, Bytes: body.n})
	fail := st.fail
	op := s.newOp(api.OperationKindTemplateImport, ref, func(op *api.Operation) {
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		tpl := api.Template{
			Id:        fmt.Sprintf("%012d", len(s.Templates)+1),
			Ref:       ref,
			Digest:    "sha256:" + strings.Repeat("ef", 32),
			SizeBytes: body.n,
			PulledAt:  time.Now().UTC(),
		}
		kept := s.Templates[:0]
		for _, t := range s.Templates {
			if t.Ref != ref {
				kept = append(kept, t)
			}
		}
		s.Templates = append(kept, tpl)
		op.Template = &tpl
	})
	writeJSON(w, http.StatusAccepted, op)
}

// countReader counts the bytes that it reads, and keeps the first read
// error that is not io.EOF.
type countReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && c.err == nil {
		c.err = err
	}
	return n, err
}

// scanImport reads the tar stream of an import to its end, and returns the
// normalised name in the stream, or "". msg is the message for a stream
// that is not valid.
func scanImport(format api.ImportTemplateParamsFormat, r io.Reader) (name, msg string) {
	want := "manifest.json"
	if format == api.ImportTemplateParamsFormatOciLayout {
		want = "index.json"
	}
	tr := tar.NewReader(r)
	var data []byte
	found := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", "the image stream is not a valid tar stream"
		}
		if found || path.Clean(hdr.Name) != want || hdr.Typeflag != tar.TypeReg {
			continue
		}
		found = true
		if hdr.Size > maxImportManifest {
			return "", fmt.Sprintf("%s of the image stream is too large", want)
		}
		if data, err = io.ReadAll(tr); err != nil {
			return "", "the image stream is not a valid tar stream"
		}
	}
	// Read the rest, as the daemon does.
	_, _ = io.Copy(io.Discard, r)
	if !found {
		return "", fmt.Sprintf("the image stream has no %s", want)
	}
	if format == api.ImportTemplateParamsFormatOciLayout {
		return layoutImportName(data)
	}
	return archiveImportName(data)
}

// archiveImportName returns the first RepoTag of manifest.json of a
// Docker archive.
func archiveImportName(data []byte) (string, string) {
	var list []struct{ RepoTags []string }
	if err := json.Unmarshal(data, &list); err != nil {
		return "", "manifest.json of the image archive is not valid"
	}
	if len(list) != 1 {
		return "", fmt.Sprintf("the image archive has %d images, not one", len(list))
	}
	if len(list[0].RepoTags) == 0 {
		return "", ""
	}
	ref, msg := importRef(list[0].RepoTags[0])
	if msg != "" {
		return "", fmt.Sprintf("the image archive has the tag %q, which is not valid", list[0].RepoTags[0])
	}
	return ref, ""
}

// layoutImportName returns the name in the annotations of the image in
// index.json of an OCI layout.
func layoutImportName(data []byte) (string, string) {
	var idx struct {
		Manifests []struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		return "", "index.json of the OCI layout is not valid"
	}
	if len(idx.Manifests) != 1 {
		return "", fmt.Sprintf("index.json of the OCI layout has %d images, not one", len(idx.Manifests))
	}
	ann := idx.Manifests[0].Annotations
	if ref, msg := importRef(ann["io.containerd.image.name"]); msg == "" {
		return ref, ""
	}
	if rn := ann["org.opencontainers.image.ref.name"]; strings.ContainsAny(rn, ":/") {
		if ref, msg := importRef(rn); msg == "" {
			return ref, ""
		}
	}
	return "", ""
}

// importRef checks the reference of an imported template as the daemon
// does. It returns the normalised reference, or a message for a reference
// that the daemon refuses. An imported template can have the name of an
// official template: the CLI imports the official templates that it
// builds.
func importRef(ref string) (string, string) {
	if len(ref) > maxImportTag {
		return "", fmt.Sprintf("the tag of an imported template has more than %d bytes", maxImportTag)
	}
	if strings.HasPrefix(ref, "oci-layout:") || strings.HasPrefix(ref, "docker-archive:") {
		return "", fmt.Sprintf("the tag of an imported template must be a registry reference, not %q", ref)
	}
	n, err := imageref.Normalise(ref)
	switch {
	case ref == "" || err != nil:
		return "", fmt.Sprintf("bad template reference %q", ref)
	case strings.Contains(n, "@"):
		return "", fmt.Sprintf("bad template reference %q: it has a digest", ref)
	}
	return n, ""
}

// fillSettingsImport sets the template fields of the daemon settings: the
// base image of the templates and the templates of the agents.
// GetDaemonSettings and UpdateDaemonSettings call it with s.mu held.
func (s *Server) fillSettingsImport(out *api.DaemonSettings) {
	if out.TemplatesBaseImage == nil {
		out.TemplatesBaseImage = ptr(officialtemplates.BaseImage(""))
	} else {
		out.TemplatesBaseImage = ptr(*out.TemplatesBaseImage)
	}
	agents := map[string]string{}
	if out.Agents != nil {
		maps.Copy(agents, *out.Agents)
	}
	out.Agents = &agents
}
