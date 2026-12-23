package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// kit-registry@1: the kit registry of the daemon.
//
// A sandbox whose kits select kit-registry@1 can read the kits of the
// template store of the daemon (sandpit kit pull) with the Docker
// Registry HTTP API. The registry listens on
// 127.0.0.1:guestproto.KitRegistryPort in the guest, and the daemon
// announces it in SANDPIT_KIT_REGISTRY ("127.0.0.1:27411") to the
// workload, to each exec and to each hook that declares the variable. A
// Docker client treats a loopback registry as a plain HTTP registry, so
// it needs no TLS. The address works only in the network namespace of
// the guest: a container of the sandbox Docker Engine with its own
// network cannot reach it.
//
// The registry is not a route through the gateway. The daemon listens in
// the guest with an OpPortReverse call (see kitLocalService), and serves
// each guest connection itself. A sandbox with no kit-registry@1 has no
// listener on the port, so a connection fails in the guest. The network
// policy does not change.
//
// The registry is read-only: it answers GET and HEAD only. It serves
// only the kits of the store, by the repository of their registry
// reference, for example /v2/ghcr.io/acme/kit/manifests/1 for the kit
// ghcr.io/acme/kit:1. It serves a manifest or an image index by tag or by
// digest, the configuration and the layers of the manifest of a kit, and
// the tags of a repository (/v2/NAME/tags/list). It never serves a
// template, a composed image or a blob of another image. A kit that the
// store has from an OCI layout, or from a registry with a port, has no
// name in the registry. The frontend of the kit build is not a kit, so
// the registry does not serve it.
//
// No log line holds a header. The debug line of a request names the
// method, the repository and the answer.

func init() { registerKitHandler(kitRegistryHandler{}) }

const (
	// kitRegistryEnv is the variable that announces the registry.
	kitRegistryEnv = "SANDPIT_KIT_REGISTRY"
	// kitRegistryIdle closes a guest connection with no request.
	kitRegistryIdle = 30 * time.Second
	// kitRegistryHeaderWait limits the time of the request headers.
	kitRegistryHeaderWait = 30 * time.Second
	// maxKitRegistryName is the longest repository name.
	maxKitRegistryName = 255
)

// kitRegistryAddr is the address that SANDPIT_KIT_REGISTRY announces.
var kitRegistryAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(guestproto.KitRegistryPort)))

var (
	// kitRegistryName is the grammar of a repository name of the
	// Distribution specification.
	kitRegistryName = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*)*$`)
	// kitRegistryTag is the grammar of a tag.
	kitRegistryTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

// kitRegistryHandler is the kit handler of kit-registry@1.
type kitRegistryHandler struct{}

func (kitRegistryHandler) Types() []string { return []string{spec.CapabilityKitRegistry} }

func (kitRegistryHandler) Prepare(context.Context, *kitCreate) error { return nil }

func (kitRegistryHandler) Recreate(context.Context, *kitCreate, *kits.KitState) error { return nil }

// Phase announces the registry to the workload, to each exec and to each
// hook that declares the variable. The first policy step of a start puts
// the variable in the guest config before buildSpec copies it.
func (kitRegistryHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	if !kr.tr.KitRegistry || phase != kitStartPhase(kr) {
		return nil
	}
	kitServiceEnv(kr, kitRegistryEnv, kitRegistryAddr)
	return nil
}

// kitServiceEnv sets the variable name to value for the workload, for
// each exec, and for each hook that declares the variable.
func kitServiceEnv(kr *kitRun, name, value string) {
	cfg := &kr.tr.Config
	env := map[string]string{name: value}
	kitCredHookEnv(cfg.Install, kr.tr.InstallEnv, env)
	kitCredHookEnv(cfg.Startup, kr.tr.StartupEnv, env)
	if cfg.RuntimeEnv == nil {
		cfg.RuntimeEnv = map[string]string{}
	}
	cfg.RuntimeEnv[name] = value
}

// GuestReady makes the guest listen on the port of the registry.
func (kitRegistryHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if !kr.tr.KitRegistry {
		return nil
	}
	return kr.m.openKitLocal(ctx, kr, rt, kr.m.kitRegistryService(kr))
}

func (kitRegistryHandler) Started(context.Context, *entry) error { return nil }

func (kitRegistryHandler) Stopped(e *entry) { closeKitLocal(e, guestproto.KitRegistryPort, nil) }

func (kitRegistryHandler) Removed(e *entry) { closeKitLocal(e, guestproto.KitRegistryPort, nil) }

// Recovered opens the registry of a running sandbox again when a new
// daemon loads it.
func (kitRegistryHandler) Recovered(_ context.Context, e *entry) error {
	kr := e.kitRun
	if kr == nil || !kr.tr.KitRegistry {
		return nil
	}
	m := kr.m
	m.goBackground(func() { m.recoverKitLocal(e, kr, func() kitLocalService { return m.kitRegistryService(kr) }) })
	return nil
}

// kitRegistryService returns the registry service of the kit run kr.
func (m *manager) kitRegistryService(kr *kitRun) kitLocalService {
	name := kr.sb.Name
	h := &kitRegistryServer{m: m, sandbox: name}
	return kitLocalService{
		name: spec.CapabilityKitRegistry,
		port: guestproto.KitRegistryPort,
		http: &http.Server{
			Handler:           h,
			ReadHeaderTimeout: kitRegistryHeaderWait,
			IdleTimeout:       kitRegistryIdle,
			MaxHeaderBytes:    64 << 10,
		},
	}
}

// kitRegistryServer serves the Docker Registry HTTP API over the kits of
// the template store.
type kitRegistryServer struct {
	m       *manager
	sandbox string
	// kits returns the kits of the store. Nil means m.tpl.Kits. Tests
	// set it.
	kits func() []*templates.Template
	// source returns a source of the kits. Nil means m.tpl.KitSource.
	// Tests set it.
	source func() kitStoredSource
}

// kitStoredSource gives the stored data of a kit reference.
type kitStoredSource interface {
	Stored(ctx context.Context, ref string) (*kits.Stored, error)
	Close()
}

// registryError is one error of the Docker Registry HTTP API.
type registryError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeRegistryError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	b, _ := json.Marshal(struct {
		Errors []registryError `json:"errors"`
	}{Errors: []registryError{{Code: code, Message: msg}}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(b)
	}
}

func (s *kitRegistryServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status := s.serve(w, r)
	s.m.log.Debug("kit-registry@1: request", "sandbox", s.sandbox, "method", cleanText(r.Method, 16), "status", status)
}

// serve answers the request and returns the status.
func (s *kitRegistryServer) serve(w http.ResponseWriter, r *http.Request) int {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeRegistryError(w, r, http.StatusMethodNotAllowed, "UNSUPPORTED", "The kit registry of the sandbox is read-only.")
		return http.StatusMethodNotAllowed
	}
	p := r.URL.Path
	if p == "/v2" || p == "/v2/" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "2")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "{}")
		}
		return http.StatusOK
	}
	rest, ok := strings.CutPrefix(p, "/v2/")
	if !ok {
		writeRegistryError(w, r, http.StatusNotFound, "NAME_UNKNOWN", "The kit registry serves only /v2/.")
		return http.StatusNotFound
	}
	if name, ok := strings.CutSuffix(rest, "/tags/list"); ok {
		return s.serveTags(w, r, name)
	}
	if i := strings.LastIndex(rest, "/manifests/"); i > 0 {
		return s.serveManifest(w, r, rest[:i], rest[i+len("/manifests/"):])
	}
	if i := strings.LastIndex(rest, "/blobs/"); i > 0 {
		return s.serveBlob(w, r, rest[:i], rest[i+len("/blobs/"):])
	}
	writeRegistryError(w, r, http.StatusNotFound, "NAME_UNKNOWN", "The kit registry does not have this path.")
	return http.StatusNotFound
}

// kitRepository returns the normal form of the repository name of a
// request, for example "docker.io/acme/kit" for "acme/kit", or "".
func kitRepository(name string) string {
	if len(name) > maxKitRegistryName || !kitRegistryName.MatchString(name) {
		return ""
	}
	r, err := kits.ParseRef(name + ":latest")
	if err != nil || r.Kind != kits.RefRegistry {
		return ""
	}
	return r.Repository
}

// kitRepoRefs returns the registry references of the kits of the store
// with the repository repo.
func (s *kitRegistryServer) kitRepoRefs(repo string) []kits.Ref {
	list := s.kits
	if list == nil {
		list = s.m.tpl.Kits
	}
	var out []kits.Ref
	for _, t := range list() {
		if !t.IsKit() {
			continue
		}
		refs := t.Refs
		if len(refs) == 0 {
			refs = []string{t.Ref}
		}
		for _, raw := range refs {
			r, err := kits.ParseRef(raw)
			if err == nil && r.Kind == kits.RefRegistry && r.Repository == repo {
				out = append(out, r)
			}
		}
	}
	return out
}

func (s *kitRegistryServer) newSource() kitStoredSource {
	if s.source != nil {
		return s.source()
	}
	return s.m.tpl.KitSource(templates.KitSourceOptions{})
}

func (s *kitRegistryServer) serveTags(w http.ResponseWriter, r *http.Request, name string) int {
	repo := kitRepository(name)
	if repo == "" {
		writeRegistryError(w, r, http.StatusNotFound, "NAME_INVALID", "The repository name is not valid.")
		return http.StatusNotFound
	}
	tags := []string{}
	for _, ref := range s.kitRepoRefs(repo) {
		if ref.Tag != "" && !slices.Contains(tags, ref.Tag) {
			tags = append(tags, ref.Tag)
		}
	}
	if len(tags) == 0 {
		writeRegistryError(w, r, http.StatusNotFound, "NAME_UNKNOWN", "The kit registry has no kit with this name.")
		return http.StatusNotFound
	}
	slices.Sort(tags)
	b, _ := json.Marshal(struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}{Name: name, Tags: tags})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
	return http.StatusOK
}

// kitManifestDoc is a manifest or an image index with its digest and its
// media type.
type kitManifestDoc struct {
	data      []byte
	digest    string
	mediaType string
}

func newKitManifestDoc(data []byte, index bool) kitManifestDoc {
	sum := sha256.Sum256(data)
	d := kitManifestDoc{data: data, digest: "sha256:" + hex.EncodeToString(sum[:])}
	var head struct {
		MediaType string `json:"mediaType"`
	}
	if json.Unmarshal(data, &head) == nil && head.MediaType != "" && len(head.MediaType) < 256 {
		d.mediaType = head.MediaType
	}
	if d.mediaType == "" {
		d.mediaType = ocispec.MediaTypeImageManifest
		if index {
			d.mediaType = ocispec.MediaTypeImageIndex
		}
	}
	return d
}

// kitStored returns the stored data of each kit of the repository repo
// whose reference matches the tag, or each one when tag is "". The caller
// closes the source.
func (s *kitRegistryServer) kitStored(ctx context.Context, src kitStoredSource, repo, tag string) []*kits.Stored {
	var out []*kits.Stored
	for _, ref := range s.kitRepoRefs(repo) {
		if tag != "" && ref.Tag != tag {
			continue
		}
		st, err := src.Stored(ctx, ref.Image)
		if err != nil {
			continue
		}
		out = append(out, st)
	}
	return out
}

func (s *kitRegistryServer) serveManifest(w http.ResponseWriter, r *http.Request, name, ref string) int {
	repo := kitRepository(name)
	if repo == "" {
		writeRegistryError(w, r, http.StatusNotFound, "NAME_INVALID", "The repository name is not valid.")
		return http.StatusNotFound
	}
	byDigest := false
	switch {
	case kitRegistryTag.MatchString(ref):
	case digest.Digest(ref).Validate() == nil && strings.HasPrefix(ref, "sha256:"):
		byDigest = true
	default:
		writeRegistryError(w, r, http.StatusNotFound, "MANIFEST_INVALID", "The reference is not a tag or a sha256 digest.")
		return http.StatusNotFound
	}
	src := s.newSource()
	defer src.Close()
	tag := ref
	if byDigest {
		tag = ""
	}
	var found *kitManifestDoc
	for _, st := range s.kitStored(r.Context(), src, repo, tag) {
		docs := []kitManifestDoc{}
		if st.Index != nil {
			docs = append(docs, newKitManifestDoc(st.Index, true))
		}
		docs = append(docs, newKitManifestDoc(st.Manifest, false))
		for i := range docs {
			if (byDigest && docs[i].digest == ref) || (!byDigest && i == 0) {
				found = &docs[i]
				break
			}
		}
		if found != nil {
			break
		}
	}
	if found == nil {
		writeRegistryError(w, r, http.StatusNotFound, "MANIFEST_UNKNOWN", "The kit registry has no such kit manifest.")
		return http.StatusNotFound
	}
	h := w.Header()
	h.Set("Content-Type", found.mediaType)
	h.Set("Docker-Content-Digest", found.digest)
	h.Set("Content-Length", strconv.Itoa(len(found.data)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(found.data)
	}
	return http.StatusOK
}

func (s *kitRegistryServer) serveBlob(w http.ResponseWriter, r *http.Request, name, ref string) int {
	repo := kitRepository(name)
	if repo == "" {
		writeRegistryError(w, r, http.StatusNotFound, "NAME_INVALID", "The repository name is not valid.")
		return http.StatusNotFound
	}
	d := digest.Digest(ref)
	if d.Validate() != nil || d.Algorithm() != digest.SHA256 {
		writeRegistryError(w, r, http.StatusNotFound, "DIGEST_INVALID", "The digest is not a sha256 digest.")
		return http.StatusNotFound
	}
	src := s.newSource()
	defer src.Close()
	for _, st := range s.kitStored(r.Context(), src, repo, "") {
		var mf ocispec.Manifest
		if json.Unmarshal(st.Manifest, &mf) != nil || st.Blob == nil {
			continue
		}
		descs := append([]ocispec.Descriptor{mf.Config}, mf.Layers...)
		for _, desc := range descs {
			if desc.Digest != d || desc.Size < 0 {
				continue
			}
			return s.writeBlob(w, r, st, desc)
		}
	}
	writeRegistryError(w, r, http.StatusNotFound, "BLOB_UNKNOWN", "The kit registry has no such kit blob.")
	return http.StatusNotFound
}

// writeBlob writes the blob desc of the kit st. It writes at most
// desc.Size bytes.
func (s *kitRegistryServer) writeBlob(w http.ResponseWriter, r *http.Request, st *kits.Stored, desc ocispec.Descriptor) int {
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Docker-Content-Digest", desc.Digest.String())
	h.Set("Content-Length", strconv.FormatInt(desc.Size, 10))
	if r.Method == http.MethodHead {
		return http.StatusOK
	}
	rc, err := st.Blob(r.Context(), desc.Digest)
	if err != nil {
		h.Del("Content-Length")
		h.Del("Docker-Content-Digest")
		writeRegistryError(w, r, http.StatusNotFound, "BLOB_UNKNOWN", "The store of the host does not have the blob.")
		return http.StatusNotFound
	}
	defer rc.Close()
	w.WriteHeader(http.StatusOK)
	_, _ = io.CopyN(w, rc, desc.Size)
	return http.StatusOK
}

// Services of the daemon in the guest.
//
// A kitLocalService is a service of the daemon that guest programs reach
// on 127.0.0.1:port in the guest: the kit registry of kit-registry@1, and
// the clipboard of clipboard@1. At each start, after the guest agent
// answers and before the hooks run (GuestReady), the daemon asks the
// guest agent to listen on the port, as for host-port@1. The Reverser of
// the service does not connect to the host: its Dial gives one end of an
// in-memory pipe, and the service serves the other end. Nothing listens
// on the host. A guest port that another guest program uses stops the
// start. The port closes when the sandbox stops.

// kitLocalService is one service of the daemon in the guest.
type kitLocalService struct {
	// name is the capability of the service, for the errors.
	name string
	// port is the guest loopback port.
	port uint16
	// serve serves one guest connection, and closes it. Nil with http.
	serve func(ctx context.Context, c net.Conn)
	// http serves the connections when serve is nil.
	http *http.Server
}

// kitLocalRun is a service of one start of a sandbox.
type kitLocalRun struct {
	kr  *kitRun
	svc kitLocalService
	r   *portfwd.Reverser
	// ln gives the connections to svc.http.
	ln *pipeListener
	// ctx ends when the run ends.
	ctx    context.Context
	cancel context.CancelFunc
	// stop removes the function that closes the run when the manager
	// stops.
	stop func() bool
}

// close ends the run.
func (lr *kitLocalRun) close() {
	if lr.stop != nil {
		lr.stop()
	}
	lr.cancel()
	lr.r.CloseAll()
	if lr.svc.http != nil {
		_ = lr.svc.http.Close()
	}
	if lr.ln != nil {
		_ = lr.ln.Close()
	}
}

// kitLocalKey names the service of a sandbox on a port.
type kitLocalKey struct {
	e    *entry
	port uint16
}

// kitLocals holds the services of the running sandboxes.
var kitLocals = struct {
	mu sync.Mutex
	m  map[kitLocalKey]*kitLocalRun
}{m: make(map[kitLocalKey]*kitLocalRun)}

// closeKitLocal closes the service of e on port. When lr is not nil, it
// closes the service only when it is lr.
func closeKitLocal(e *entry, port uint16, lr *kitLocalRun) {
	key := kitLocalKey{e, port}
	kitLocals.mu.Lock()
	cur := kitLocals.m[key]
	if cur == nil || (lr != nil && cur != lr) {
		kitLocals.mu.Unlock()
		return
	}
	delete(kitLocals.m, key)
	kitLocals.mu.Unlock()
	cur.close()
}

// kitLocalOf returns the service run of e on port, or nil.
func kitLocalOf(e *entry, port uint16) *kitLocalRun {
	kitLocals.mu.Lock()
	defer kitLocals.mu.Unlock()
	return kitLocals.m[kitLocalKey{e, port}]
}

// errKitLocalEnded denies a guest connection of a run that ended.
var errKitLocalEnded = errors.New("the service of the kit run ended")

// openKitLocal makes the guest of rt listen on the port of svc for the
// kit run kr, and waits until it listens. It replaces the service of an
// earlier start.
func (m *manager) openKitLocal(ctx context.Context, kr *kitRun, rt *runtime, svc kitLocalService) error {
	typ := kits.ShortType(svc.name)
	if err := kitGuestFeature(ctx, rt, kr.sb, guestproto.FeaturePortReverse, typ); err != nil {
		return err
	}
	if err := kitGuestFeature(ctx, rt, kr.sb, guestproto.FeaturePortForward, typ); err != nil {
		return err
	}
	lr := &kitLocalRun{kr: kr, svc: svc}
	lr.ctx, lr.cancel = context.WithCancel(m.ctx)
	if svc.http != nil {
		lr.ln = newPipeListener()
		srv := svc.http
		go func() { _ = srv.Serve(lr.ln) }()
	}
	lr.r = portfwd.NewReverser(kitReverseDialer{m: m, e: kr.e}, portfwd.ReverseOptions{
		Check: func(portfwd.ReverseMapping, netip.AddrPort) error {
			if lr.ctx.Err() != nil || kitLocalOf(kr.e, svc.port) != lr {
				return errKitLocalEnded
			}
			return nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			guest, local := net.Pipe()
			switch {
			case lr.ln != nil:
				if !lr.ln.give(local) {
					_ = guest.Close()
					return nil, errKitLocalEnded
				}
			default:
				go svc.serve(lr.ctx, local)
			}
			return guest, nil
		},
		Logger: m.log.With("sandbox", kr.sb.Name, "service", typ),
	})
	lr.stop = context.AfterFunc(m.ctx, func() { closeKitLocal(kr.e, svc.port, lr) })
	key := kitLocalKey{kr.e, svc.port}
	kitLocals.mu.Lock()
	old := kitLocals.m[key]
	kitLocals.m[key] = lr
	kitLocals.mu.Unlock()
	if old != nil {
		old.close()
	}
	octx, cancel := context.WithTimeout(ctx, kitReverseOpenTimeout)
	err := lr.r.Open(octx, portfwd.ReverseMapping{Proto: guestproto.ReverseTCP, GuestPort: svc.port, HostPort: svc.port})
	timedOut := octx.Err() != nil
	cancel()
	if err == nil {
		return nil
	}
	closeKitLocal(kr.e, svc.port, lr)
	if ctx.Err() != nil {
		return asError(ctx.Err(), CodeUnavailable)
	}
	if timedOut || errors.Is(err, portfwd.ErrClosed) {
		return newError(CodeUnavailable, "Start the sandbox again: sandpit start "+kr.sb.Name,
			"sandbox %s cannot get %s: the guest agent did not answer", kr.sb.Name, typ)
	}
	return &Error{Code: CodeConflict, Reason: ReasonKitCapabilityUnsupported,
		Message: fmt.Sprintf("sandbox %s cannot get %s on the guest port %d: %s", kr.sb.Name, typ, svc.port, cleanText(err.Error(), maxErrText)),
		Hint:    "Stop the program in the sandbox that uses the port, then start the sandbox again: sandpit start " + kr.sb.Name}
}

// recoverKitLocal opens the service of the kit run kr again after a
// restart of the daemon. It waits until the runtime of the sandbox
// starts, and stops when the sandbox stops or the manager closes.
func (m *manager) recoverKitLocal(e *entry, kr *kitRun, svc func() kitLocalService) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		m.mu.Lock()
		rt, cur, gone := e.rt, e.kitRun, e.gone
		m.mu.Unlock()
		if gone || cur != kr || m.ctx.Err() != nil {
			return
		}
		if rt != nil {
			m.reopenKitLocal(e, kr, svc())
			return
		}
		if time.Now().After(deadline) {
			m.log.Warn("a kit service of a running sandbox did not open again: the guest sessions did not start", "sandbox", kr.sb.Name)
			return
		}
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// reopenKitLocal is the part of recoverKitLocal that opens the service.
// It holds the operation lock of e, so that a stop and a new start of the
// sandbox cannot run at the same time.
func (m *manager) reopenKitLocal(e *entry, kr *kitRun, svc kitLocalService) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	m.mu.Lock()
	rt, cur, gone := e.rt, e.kitRun, e.gone
	m.mu.Unlock()
	if gone || cur != kr || rt == nil {
		return
	}
	if lr := kitLocalOf(e, svc.port); lr != nil && lr.kr == kr {
		return
	}
	if err := m.openKitLocal(m.ctx, kr, rt, svc); err != nil {
		m.log.Warn("cannot open a kit service of a running sandbox again", "sandbox", kr.sb.Name,
			"capability", kits.ShortType(svc.name), "err", asError(err, CodeInternal).Message)
	}
}

// pipeListener is a net.Listener of in-memory connections.
type pipeListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{ch: make(chan net.Conn), done: make(chan struct{})}
}

// give hands c to Accept. It returns false when the listener is closed.
func (l *pipeListener) give(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.done:
		return false
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

// pipeAddr is the address of a pipeListener.
type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "sandpit-kit-service" }
