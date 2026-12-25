package mirror

import (
	"io"
	"net/http"
	"time"
)

// LocalImages is a source of images on the host: the template store. A
// registry name and a repository are as in Request.
type LocalImages interface {
	// LocalManifest returns the manifest of an image by its tag or its
	// digest. body has the digest that it returns.
	LocalManifest(registry, repo, ref string) (digest, mediaType string, body []byte, ok bool)
	// LocalBlob opens a blob of an image in the repository. The mirror
	// closes the reader.
	LocalBlob(registry, repo, digest string) (r io.ReadSeekCloser, size int64, ok bool)
}

// BuilderHandler is SandboxHandler for a builder sandbox: the handler first
// looks for each image in Options.Local, and asks the registry only for an
// image that is not there. An image of the host comes with no check of the
// network policy, because no request leaves the host.
func (m *Mirror) BuilderHandler(sandbox string, up http.RoundTripper, rec func(Access)) http.Handler {
	h := m.SandboxHandler(sandbox, up, rec).(*handler)
	h.local = m.opts.Local
	return h
}

// serveLocal answers a request for a manifest or a blob from the images of
// the host. It returns false when the host does not have the data.
func (h *handler) serveLocal(w http.ResponseWriter, r *http.Request, req Request, a *Access) bool {
	if h.local == nil {
		return false
	}
	if req.Kind == KindManifest {
		digest, mt, body, ok := h.local.LocalManifest(req.Registry, req.Repo, req.Ref)
		if !ok || !knownManifest(mt) || len(body) > MaxManifestBytes {
			return false
		}
		a.Local = true
		writeManifest(w, r, desc{digest: digest, mediaType: mt, size: int64(len(body))}, body)
		return true
	}
	rd, _, ok := h.local.LocalBlob(req.Registry, req.Repo, req.Digest)
	if !ok {
		return false
	}
	defer rd.Close()
	a.Local = true
	blobHeaders(w, req)
	// The guest checks the digest, as for each registry.
	http.ServeContent(w, r, "", time.Time{}, rd)
	return true
}
