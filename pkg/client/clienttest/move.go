package clienttest

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Sandbox move.
//
// The fake has the four endpoints of a move (see client.Move). They check
// the requests as the daemon does, in short:
//
//   - GET /v1/sandboxes/{id}/export/manifest makes the manifest from the
//     fields of the sandbox. source.daemon_id is the daemon ID of Info, or
//     a random ID of the fake when Info has none (see SetDaemonID).
//     sandbox_secrets are the secrets in the scope of the sandbox, and
//     review_changes counts the changes of SetReview. A sandbox with kits
//     has the kit extension: its references, a lock that has the same
//     data, the types that it turns off and its phase. The fake keeps no
//     argument value, so the extension has the redacted values. An MCP
//     helper sandbox, and a sandbox that the daemon creates or removes
//     now, answer 409.
//   - GET /v1/sandboxes/{id}/export also needs a stopped sandbox, or a
//     sandbox in the state error (409). It streams a real bundle (package
//     internal/move): the manifest, the template when template is not
//     false, one layer entry (see SetExportSize) or one disk extent, and
//     the end member. SetFailExport breaks the stream.
//   - POST /v1/sandboxes/import/check reads the manifest with
//     move.ParseManifest and gives the import plan. planImportLocked has
//     the rules of the plan. SetImportProblems adds problems.
//   - POST /v1/sandboxes/import reads the bundle with a move.Reader. The
//     Content-Type must be application/x-tar or application/octet-stream
//     (415). The body must not be empty (400) or larger than the limit
//     (413; see SetSandboxImportLimit). The fake plans the import again,
//     and a plan with problems gives the error of the first problem. The
//     form of the disk in the bundle must be the form of the plan (400).
//     The operation of the kind sandbox.import ends as the other
//     operations do (OpPolls). When it ends, Sandboxes gets the new
//     sandbox, which runs when start is true, and the operation shows it.
//     With SetFailSandboxImport, the operation fails with that error
//     instead. CancelOperation cancels an import that has not ended.
//
// SandboxImports returns each import that the fake accepted.

// DefaultSandboxImportLimit is the default largest body of a sandbox
// import in the fake.
const DefaultSandboxImportLimit = 64 << 20

const (
	// defaultExportSize is the default size of the layer entry of an
	// export.
	defaultExportSize = 4 << 10
	// fakeImageBytes is the size of the disk image of a sandbox of a
	// microVM backend.
	fakeImageBytes = 1 << 30
	// maxMoveName is the longest sandbox name of an import, as in the
	// daemon.
	maxMoveName = 63
	// moveLayerFile is the name of the layer entry of an export.
	moveLayerFile = "home/.sandpit-move"
)

// The problem codes of an import plan, as in the daemon.
const (
	problemNameTaken          = "name_taken"
	problemWorkspaceMissing   = "workspace_missing"
	problemWorkspaceInUse     = "workspace_in_use"
	problemMountMissing       = "mount_missing"
	problemBackendUnavailable = "backend_unavailable"
	problemReviewChanges      = "review_changes"
	problemFormatUnknown      = "format_unknown"
	problemNoSpace            = "no_space"
	problemKitMissing         = "kit_missing"
)

// SandboxImport is a sandbox import that the fake accepted.
type SandboxImport struct {
	// Name, Workspace, Backend, DropMounts and Start are the parameters
	// of the request, as the client sent them.
	Name       string
	Workspace  string
	Backend    string
	DropMounts bool
	// AllowSensitive is allow_sensitive_folders of the import.
	AllowSensitive bool
	Start          bool
	// Manifest is the manifest of the bundle.
	Manifest api.SandboxBundleManifest
	// Plan is the import plan of the bundle.
	Plan api.SandboxImportPlan
	// DiskFormat is the form of the disk in the bundle.
	DiskFormat string
	// Template is true when the bundle has the template.
	Template bool
	// Bytes is the size of the stream.
	Bytes int64
}

// moveState is the move state of a fake. Server.mu guards it.
type moveState struct {
	daemonID   string
	imports    []SandboxImport
	fail       *api.Error
	problems   []api.ImportProblem
	limit      int64
	exportSize int64
	// failExport breaks the export stream after this number of bytes, or
	// is -1.
	failExport int64
	// pending holds the operation IDs of the imports that have not ended,
	// by sandbox name. Their names are taken.
	pending map[string]string
}

// moveStates holds the move state of each fake, by *Server.
var moveStates sync.Map

// moveStateLocked returns the move state of s. The caller holds s.mu.
func (s *Server) moveStateLocked() *moveState {
	if v, ok := moveStates.Load(s); ok {
		return v.(*moveState)
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	v, _ := moveStates.LoadOrStore(s, &moveState{
		daemonID:   hex.EncodeToString(b[:]),
		limit:      DefaultSandboxImportLimit,
		exportSize: defaultExportSize,
		failExport: -1,
		pending:    map[string]string{},
	})
	return v.(*moveState)
}

// SetDaemonID sets the daemon ID of GET /v1/system/info and of the
// manifests of the fake. client.Move needs a daemon ID on the target. ""
// removes the daemon ID from the system info.
func (s *Server) SetDaemonID(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		s.Info.DaemonId = nil
		return
	}
	s.Info.DaemonId = ptr(id)
}

// SandboxImports returns the sandbox imports that the fake accepted.
func (s *Server) SandboxImports() []SandboxImport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SandboxImport(nil), s.moveStateLocked().imports...)
}

// SetFailSandboxImport makes the sandbox import operations fail with e at
// their end. nil makes them succeed again.
func (s *Server) SetFailSandboxImport(e *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moveStateLocked().fail = e
}

// SetImportProblems adds the problems p to each import plan, also to the
// plan of an import. With no problems, the plans get no added problems.
func (s *Server) SetImportProblems(p ...api.ImportProblem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moveStateLocked().problems = slices.Clone(p)
}

// SetSandboxImportLimit sets the largest body of a sandbox import.
// DefaultSandboxImportLimit is the default.
func (s *Server) SetSandboxImportLimit(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moveStateLocked().limit = n
}

// SetExportSize sets the size of the layer entry of an export. The default
// is 4 KiB.
func (s *Server) SetExportSize(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moveStateLocked().exportSize = max(n, 0)
}

// SetFailExport breaks each export stream after n bytes. A negative n
// turns it off.
func (s *Server) SetFailExport(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moveStateLocked().failExport = max(n, -1)
}

// daemonIDLocked returns the daemon ID of the manifests.
func (s *Server) daemonIDLocked() string {
	if id := deref(s.Info.DaemonId); id != "" {
		return id
	}
	return s.moveStateLocked().daemonID
}

// microVM tells if the backend is a microVM backend, which can export and
// import a disk image. The kind of the backend in Info tells it. A backend
// that is not in Info is a microVM backend when its name is one of the
// microVM backends of Sandpit.
func (s *Server) microVM(name string) bool {
	for _, b := range s.Info.Backends {
		if b.Name == name {
			return b.Kind != nil && *b.Kind == "microvm"
		}
	}
	switch name {
	case "libkrun", "vz", "openvmm", "microvm":
		return true
	}
	return false
}

// moveManifestLocked makes the manifest of a sandbox. The caller holds
// s.mu.
func (s *Server) moveManifestLocked(sb *api.Sandbox) (*move.Manifest, *api.Error) {
	var kitExt *move.KitExtension
	if sb.Kit != nil {
		d := s.sandboxKits()[sb.Name]
		if d == nil {
			return nil, &api.Error{Code: "conflict", Message: fmt.Sprintf("the kit state of sandbox %s is missing or not valid", sb.Name),
				Hint: ptr("Make the sandbox again from its kits: sandpit recreate " + sb.Name + " --kit REF")}
		}
		kitExt = &move.KitExtension{Lock: fakeLock(d.refs), Rejected: slices.Clone(d.reject), Phase: d.phase}
		for _, r := range d.refs {
			kitExt.Refs = append(kitExt.Refs, move.KitRef{Ref: r.Ref, Args: maps.Clone(deref(r.Args))})
		}
	}
	switch {
	case sb.Helper != nil:
		return nil, &api.Error{Code: "conflict", Message: fmt.Sprintf("sandbox %s is an MCP helper sandbox, which cannot move", sb.Name),
			Hint: ptr("Move its parent sandbox. A helper comes back at the first use of its MCP server.")}
	case sb.State == api.SandboxStateCreating:
		return nil, &api.Error{Code: "conflict", Message: fmt.Sprintf("sandbox %s is not created yet", sb.Name), Hint: ptr("Wait for the create, then try again.")}
	case sb.State == api.SandboxStateRemoving:
		return nil, &api.Error{Code: "conflict", Message: fmt.Sprintf("sandbox %s is being removed", sb.Name)}
	}
	st := s.moveStateLocked()
	man := &move.Manifest{
		Format: move.Format,
		Source: move.Source{
			DaemonID: s.daemonIDLocked(),
			Version:  s.Info.Version,
			OS:       s.Info.Os,
			Arch:     s.Info.Arch,
			Backend:  sb.Backend,
		},
		Sandbox: move.Sandbox{
			Name:      sb.Name,
			Agent:     sb.Agent,
			Mode:      string(sb.Mode),
			Workspace: deref(sb.Workspace),
			Shadows:   slices.Clone(deref(sb.Shadows)),
			Template:  move.TemplateRef{Ref: sb.Template.Ref, Digest: deref(sb.Template.Digest)},
			Resources: move.Resources{
				CPUs:        deref(sb.Resources.Cpus),
				MemoryBytes: deref(sb.Resources.MemoryBytes),
				DiskBytes:   deref(sb.Resources.DiskBytes),
			},
			Labels:    maps.Clone(deref(sb.Labels)),
			CreatedAt: sb.CreatedAt,
		},
		Services:      slices.Clone(deref(sb.Services)),
		Disk:          move.Disk{Formats: []string{move.DiskFormatLayer}, LayerBytes: st.exportSize},
		TemplateBytes: int64(len(fakeBlob(sb.Template.Ref))),
	}
	mounts := sb.Mounts
	if sb.Workspace != nil && sb.Mode != api.Mountless && len(mounts) > 0 {
		// The first mount is the workspace.
		man.Sandbox.Workdir = mounts[0].Destination
		mounts = mounts[1:]
	}
	for _, mt := range mounts {
		man.Sandbox.Mounts = append(man.Sandbox.Mounts, move.Mount{
			Source: mt.Source, Destination: mt.Destination, ReadOnly: deref(mt.ReadOnly), Review: deref(mt.Review),
		})
	}
	if sb.Clone != nil {
		man.Sandbox.Workdir = sb.Clone.Path
	}
	if s.microVM(sb.Backend) {
		man.Disk.Formats = append(man.Disk.Formats, move.DiskFormatImage)
		man.Disk.ImageBytes = fakeImageBytes
	}
	for _, sec := range s.Secrets {
		if sec.Scope == sb.Name {
			man.SandboxSecrets = append(man.SandboxSecrets, sec.Name)
		}
	}
	slices.Sort(man.SandboxSecrets)
	if sb.Mode == api.Review {
		if rd := s.reviewOf(sb); rd != nil {
			man.ReviewChanges = len(rd.diff.Changes)
		}
	}
	if kitExt != nil {
		man.Extensions = &move.Extensions{Kit: kitExt}
	}
	if err := man.Validate(); err != nil {
		return nil, &api.Error{Code: "internal", Message: fmt.Sprintf("the fake cannot make the manifest of sandbox %s: %v", sb.Name, err)}
	}
	return man, nil
}

// fakeBlob is the template blob of an export of the fake.
func fakeBlob(ref string) []byte { return []byte("fake template " + ref + "\n") }

// GetSandboxExportManifest implements api.ServerInterface.
func (s *Server) GetSandboxExportManifest(w http.ResponseWriter, _ *http.Request, id api.SandboxID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	man, e := s.moveManifestLocked(sb)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	data, err := move.EncodeManifest(man)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot encode the manifest", "")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(data, '\n'))
}

// ExportSandbox implements api.ServerInterface.
func (s *Server) ExportSandbox(w http.ResponseWriter, _ *http.Request, id api.SandboxID, params api.ExportSandboxParams) {
	if params.Disk != nil && !params.Disk.Valid() {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("disk must be rootfs-layer or disk-image, not %q", *params.Disk), "")
		return
	}
	s.mu.Lock()
	sb := s.find(id)
	if sb == nil {
		s.mu.Unlock()
		notFound(w, "sandbox", id)
		return
	}
	man, e := s.moveManifestLocked(sb)
	if e == nil && sb.State != api.SandboxStateStopped && sb.State != api.SandboxStateError {
		e = &api.Error{Code: "conflict", Message: fmt.Sprintf("sandbox %s is running", sb.Name), Hint: ptr("Stop it first: sandpit stop " + sb.Name)}
	}
	format := move.DiskFormatLayer
	if e == nil && params.Disk != nil {
		format = string(*params.Disk)
		if !man.Disk.Has(format) {
			e = &api.Error{Code: "invalid_argument", Message: fmt.Sprintf("the %s backend cannot export the disk as %s", sb.Backend, format)}
		}
	}
	st := s.moveStateLocked()
	size, failAfter := st.exportSize, st.failExport
	s.mu.Unlock()
	if e != nil {
		writeAPIError(w, e)
		return
	}
	withTemplate := params.Template == nil || *params.Template
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	out := io.Writer(w)
	if failAfter >= 0 {
		// Send the header first, so that the client sees a stream that
		// breaks, not a request that fails.
		_ = http.NewResponseController(w).Flush()
		out = &breakWriter{w: w, left: failAfter}
	}
	if err := writeBundle(out, man, withTemplate, format, size); err != nil {
		// Break the connection, as the daemon does, so that the client
		// sees a stream that is not complete.
		panic(http.ErrAbortHandler)
	}
}

// errExportBroken is the error of breakWriter.
var errExportBroken = errors.New("the export stream is broken")

// breakWriter writes at most left bytes, then fails.
type breakWriter struct {
	w    io.Writer
	left int64
}

func (b *breakWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		n, _ := b.w.Write(p[:b.left])
		b.left = 0
		return n, errExportBroken
	}
	n, err := b.w.Write(p)
	b.left -= int64(n)
	return n, err
}

// writeBundle writes the bundle of an export.
func writeBundle(w io.Writer, man *move.Manifest, withTemplate bool, format string, size int64) error {
	bw := move.NewWriter(w)
	if err := bw.Manifest(man); err != nil {
		return err
	}
	if withTemplate {
		blob := fakeBlob(man.Sandbox.Template.Ref)
		sum := sha256.Sum256(blob)
		files := []struct {
			name string
			data []byte
		}{
			{layoutstage.LayoutFile, []byte(`{"imageLayoutVersion":"1.0.0"}`)},
			{layoutstage.IndexFile, []byte(`{"schemaVersion":2,"manifests":[]}`)},
			{"blobs/sha256/" + hex.EncodeToString(sum[:]), blob},
		}
		for _, f := range files {
			if err := bw.TemplateFile(f.name, int64(len(f.data)), bytes.NewReader(f.data)); err != nil {
				return err
			}
		}
	}
	if format == move.DiskFormatImage {
		if err := bw.DiskExtent(0, move.ExtentAlign, bytes.NewReader(make([]byte, move.ExtentAlign))); err != nil {
			return err
		}
	} else {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: moveLayerFile, Mode: 0o644, Size: size}
		if err := bw.RootfsEntry(hdr, io.LimitReader(zeroReader{}, size)); err != nil {
			return err
		}
	}
	return bw.Close()
}

// zeroReader reads zero bytes with no end.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// importOptions are the options of an import plan.
type importOptions struct {
	name, workspace, backend string
	dropMounts               bool
	allowSensitive           bool
}

// planImportLocked makes the import plan of a manifest. Its rules are
// simpler than the rules of the daemon:
//
//   - The name is the name of the options or of the manifest, with at
//     most 63 bytes (400). A sandbox, or an import that has not ended,
//     with that name gives name_taken.
//   - A clone sandbox becomes a mountless sandbox, with a warning.
//   - A sandbox in the mode direct or review needs a workspace that
//     exists on this host (workspace_missing), and that no sandbox of the
//     same agent and mode uses (workspace_in_use). The other modes refuse
//     a workspace (400).
//   - review_changes in the manifest gives review_changes.
//   - Each extra mount needs its source on this host (mount_missing),
//     unless the options drop the mounts.
//   - The backend is the backend of the options, or the backend of the
//     manifest when Info has it, or the default backend. It must be
//     available (backend_unavailable).
//   - A microVM backend reads the disk image of a host of the same
//     architecture. The other backends read the layer (format_unknown
//     when the bundle does not have it).
//   - The plan needs the template, unless Templates has its digest.
//   - Each kit of a kit extension must be in the kits of the fake
//     (kit_missing): the fake has no registry to pull from. The plan warns
//     that kit volumes, host-mount folders and kit options do not move.
//     The fake has no grants, so it asks for no approval. An extension
//     that the fake does not know gives format_unknown.
//
// The problems of SetImportProblems come last. The caller holds s.mu.
func (s *Server) planImportLocked(man *move.Manifest, o importOptions) (*api.SandboxImportPlan, *api.Error) {
	p := &api.SandboxImportPlan{Problems: []api.ImportProblem{}}
	var warnings []string
	problem := func(code, hint, format string, args ...any) {
		ip := api.ImportProblem{Code: code, Message: fmt.Sprintf(format, args...)}
		if hint != "" {
			ip.Hint = ptr(hint)
		}
		p.Problems = append(p.Problems, ip)
	}
	if ext := man.Extensions; ext != nil {
		if ext.Kit != nil {
			for _, r := range ext.Kit.Refs {
				ref, e := kitRef(r.Ref)
				if e != nil {
					return nil, e
				}
				if s.kitsOf().find(ref) == nil {
					problem(problemKitMissing, "Pull the kit on this host with: sandpit kit pull "+ref,
						"the kit %s is not in the kit store of this host", ref)
				}
			}
			warnings = append(warnings, "Kit volumes, kit host-mount folders and kit options do not move.")
		}
		if len(ext.Unknown) > 0 {
			problem(problemFormatUnknown, "Use the same version of Sandpit on the two hosts.",
				"the bundle has data that this version of Sandpit cannot read: %s", strings.Join(ext.Unknown, ", "))
		}
	}
	if d := man.Sandbox.Template.Digest; d != "" && !validDigest(d) {
		return nil, &api.Error{Code: "invalid_argument", Message: "the bundle has a template digest that is not valid"}
	}

	name := o.name
	if name == "" {
		name = man.Sandbox.Name
	}
	if len(name) > maxMoveName || strings.ContainsAny(name, "/ \x00") {
		return nil, &api.Error{Code: "invalid_argument", Message: fmt.Sprintf("the sandbox name %q is not valid", name),
			Hint: ptr("Give another name with --name. Use 2 to 63 letters, digits, hyphens and periods.")}
	}
	p.Name = name
	st := s.moveStateLocked()
	if s.find(name) != nil || s.importPendingLocked(name) {
		problem(problemNameTaken, "Give another name with --name.", "the name %s is taken on this host", name)
	}

	mode := api.WorkspaceMode(man.Sandbox.Mode)
	if mode == api.Clone {
		mode = api.Mountless
		warnings = append(warnings, "The sandbox was in clone mode. On this host it is a mountless sandbox: the clone stays on its disk, with its history.")
	}
	p.Mode = mode
	switch {
	case mode == api.Direct || mode == api.Review:
		ws := o.workspace
		if ws == "" {
			ws = man.Sandbox.Workspace
		}
		const hint = "Give the workspace on this host with --workspace PATH."
		if ws == "" || !filepath.IsAbs(ws) {
			problem(problemWorkspaceMissing, hint, "the workspace %q is not a path on this host", ws)
			break
		}
		if _, err := os.Stat(ws); err != nil {
			problem(problemWorkspaceMissing, hint, "the workspace %s is not on this host", ws)
			break
		}
		for _, other := range s.Sandboxes {
			if other.Agent == man.Sandbox.Agent && other.Mode == mode && other.Workspace != nil && sameFolder(*other.Workspace, ws) {
				problem(problemWorkspaceInUse, "Remove that sandbox, or give another workspace with --workspace.",
					"sandbox %s of the agent %s uses the workspace %s", other.Name, other.Agent, ws)
				break
			}
		}
	case o.workspace != "":
		return nil, &api.Error{Code: "invalid_argument", Message: fmt.Sprintf("a %s sandbox has no workspace", mode),
			Hint: ptr("Give --workspace only for a sandbox in the mode direct or review.")}
	}
	if man.ReviewChanges > 0 {
		problem(problemReviewChanges, "Apply or discard the changes on the source host first: sandpit diff "+man.Sandbox.Name,
			"the sandbox has %d changes in review mode that are not applied", man.ReviewChanges)
	}
	if o.dropMounts {
		if n := len(man.Sandbox.Mounts); n > 0 {
			warnings = append(warnings, fmt.Sprintf("The %d extra mounts of the sandbox are left out.", n))
		}
	} else {
		for i, mt := range man.Sandbox.Mounts {
			if mt.Review {
				continue
			}
			if _, err := os.Stat(mt.Source); !filepath.IsAbs(mt.Source) || err != nil {
				problem(problemMountMissing, "Make the folder on this host, or leave out the extra mounts with --drop-mounts.",
					"the source %q of mount %d is not on this host", mt.Source, i+1)
			}
		}
	}

	be := o.backend
	if be == "" {
		for _, b := range s.Info.Backends {
			if b.Name == man.Source.Backend {
				be = b.Name
			}
		}
	}
	if be == "" {
		be = s.Info.DefaultBackend
	}
	p.Backend = be
	available := false
	for _, b := range s.Info.Backends {
		if b.Name == be && b.Available {
			available = true
		}
	}
	if !available {
		problem(problemBackendUnavailable, "Choose another backend with --backend.", "the backend %s is not available on this host", be)
	} else {
		switch {
		case s.microVM(be) && man.Disk.Has(move.DiskFormatImage) && man.Source.Arch == s.Info.Arch:
			p.DiskFormat = ptr(move.DiskFormatImage)
		case man.Disk.Has(move.DiskFormatLayer):
			p.DiskFormat = ptr(move.DiskFormatLayer)
		default:
			problem(problemFormatUnknown, "Move the sandbox to a host with a microVM backend of the same architecture.",
				"the %s backend cannot read the disk of the bundle, which has only the form %s", be, strings.Join(man.Disk.Formats, " and "))
		}
	}

	needs := true
	if d := man.Sandbox.Template.Digest; d != "" {
		for _, t := range s.Templates {
			if t.Digest == d {
				needs = false
			}
		}
	}
	p.NeedsTemplate = ptr(needs)
	if man.Source.Arch != s.Info.Arch {
		warnings = append(warnings, fmt.Sprintf("The sandbox comes from a %s host, and this host is %s. The programs in the sandbox may not run here.",
			man.Source.Arch, s.Info.Arch))
	}
	var services []string
	for _, svc := range man.Services {
		if _, ok := s.Secrets["global/"+svc]; !ok {
			services = append(services, svc)
		}
	}
	if len(services) > 0 {
		warnings = append(warnings, "Secret values never move. These credential services have no global secret on this host: "+
			strings.Join(services, ", ")+". Set them with: sandpit secret set NAME")
	}
	if len(man.SandboxSecrets) > 0 {
		warnings = append(warnings, "Secret values never move. Set the secrets of the sandbox scope again on this host: "+
			strings.Join(man.SandboxSecrets, ", ")+".")
	}
	warnings = append(warnings, "MCP servers of the sandbox scope do not move. If the sandbox had them, add them again on this host.")
	p.Warnings = &warnings
	p.Problems = append(p.Problems, st.problems...)
	p.Ok = len(p.Problems) == 0
	return p, nil
}

// importPendingLocked tells if an import of the name has not ended.
func (s *Server) importPendingLocked(name string) bool {
	st := s.moveStateLocked()
	id, ok := st.pending[name]
	if !ok {
		return false
	}
	if op := s.Operations[id]; op != nil && op.FinishedAt == nil &&
		(op.State == api.OperationStatePending || op.State == api.OperationStateRunning) {
		return true
	}
	delete(st.pending, name)
	return false
}

// validDigest tells if d is "sha256:" and 64 lower-case hexadecimal
// digits.
func validDigest(d string) bool {
	h, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil && strings.ToLower(h) == h
}

// planError returns the error of a plan with problems, as the daemon
// does: the code comes from the first problem.
func planError(p *api.SandboxImportPlan) *api.Error {
	if len(p.Problems) == 0 {
		return nil
	}
	first := p.Problems[0]
	code := "invalid_argument"
	switch first.Code {
	case problemNameTaken, problemWorkspaceInUse, problemReviewChanges:
		code = "conflict"
	case problemBackendUnavailable, problemNoSpace:
		code = "unavailable"
	case problemKitMissing:
		code = "conflict"
	}
	msg := first.Message
	if n := len(p.Problems) - 1; n > 0 {
		msg += fmt.Sprintf(" (and %d more problems)", n)
	}
	return &api.Error{Code: code, Message: msg, Hint: first.Hint}
}

// CheckSandboxImport implements api.ServerInterface.
func (s *Server) CheckSandboxImport(w http.ResponseWriter, r *http.Request, _ api.CheckSandboxImportParams) {
	var req struct {
		Manifest   json.RawMessage `json:"manifest"`
		Name       *string         `json:"name"`
		Workspace  *string         `json:"workspace"`
		DropMounts *bool           `json:"drop_mounts"`
		Allow      *bool           `json:"allow_sensitive_folders"`
		Backend    *string         `json:"backend"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, move.MaxManifest+64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "invalid_argument", "the request body is too large", "")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	if len(req.Manifest) == 0 || string(req.Manifest) == "null" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request needs the manifest of the sandbox",
			"Get the manifest from the source daemon with GET /v1/sandboxes/{id}/export/manifest.")
		return
	}
	man, err := move.ParseManifest(req.Manifest)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the manifest is not valid: "+err.Error(),
			"Get the manifest again from the source daemon.")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	plan, e := s.planImportLocked(man, importOptions{
		name: deref(req.Name), workspace: deref(req.Workspace), backend: deref(req.Backend), dropMounts: deref(req.DropMounts), allowSensitive: deref(req.Allow),
	})
	if e != nil {
		writeAPIError(w, e)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// ImportSandbox implements api.ServerInterface.
func (s *Server) ImportSandbox(w http.ResponseWriter, r *http.Request, params api.ImportSandboxParams) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/x-tar" && mt != "application/octet-stream") {
			writeError(w, http.StatusUnsupportedMediaType, "invalid_argument",
				"the request body must be a tar stream (Content-Type: application/x-tar)", "")
			return
		}
	}
	if r.Body == nil || r.Body == http.NoBody {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is empty; send the move bundle as a tar stream", "")
		return
	}
	o := importOptions{
		name: deref(params.Name), workspace: deref(params.Workspace), backend: deref(params.Backend), dropMounts: deref(params.DropMounts), allowSensitive: deref(params.AllowSensitiveFolders),
	}
	s.mu.Lock()
	limit := s.moveStateLocked().limit
	s.mu.Unlock()
	body := &countReader{r: http.MaxBytesReader(w, r.Body, limit)}
	readErr := func(err error) {
		var mbe *http.MaxBytesError
		switch {
		case errors.As(body.err, &mbe):
			writeError(w, http.StatusRequestEntityTooLarge, "invalid_argument",
				fmt.Sprintf("the move bundle is larger than %d bytes", limit), "Export the sandbox again, and send only that bundle.")
		case body.err != nil:
			writeError(w, http.StatusServiceUnavailable, "unavailable", "the read of the bundle stream failed", "Try again.")
		default:
			writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "Export the sandbox again, and send the whole bundle.")
		}
	}
	mr := move.NewReader(body, move.DefaultLimits())
	first, err := mr.Next()
	if err != nil {
		readErr(err)
		return
	}
	s.mu.Lock()
	plan, e := s.planImportLocked(first.Manifest, o)
	if e == nil {
		e = planError(plan)
	}
	s.mu.Unlock()
	if e != nil {
		writeAPIError(w, e)
		return
	}
	template := false
	for {
		part, err := mr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			readErr(err)
			return
		}
		if part.Kind == move.PartTemplate {
			template = true
		}
		if _, err := io.Copy(io.Discard, part.Data); err != nil {
			readErr(err)
			return
		}
	}
	format := mr.End().DiskFormat
	switch {
	case format == "":
		writeError(w, http.StatusBadRequest, "invalid_argument", "the bundle has no disk", "Export the sandbox again.")
		return
	case format != deref(plan.DiskFormat):
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the bundle has the disk as %s, but this host reads it as %s", format, deref(plan.DiskFormat)),
			"Export the sandbox again with the form of the import plan.")
		return
	case deref(plan.NeedsTemplate) && !template:
		writeError(w, http.StatusBadRequest, "invalid_argument", "the bundle has no template, and this host does not have it",
			"Export the sandbox again with its template.")
		return
	}
	var apiMan api.SandboxBundleManifest
	if data, err := move.EncodeManifest(first.Manifest); err == nil {
		_ = json.Unmarshal(data, &apiMan)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// The state can change while the fake reads the bundle.
	plan, e = s.planImportLocked(first.Manifest, o)
	if e == nil {
		e = planError(plan)
	}
	if e != nil {
		writeAPIError(w, e)
		return
	}
	st := s.moveStateLocked()
	start := deref(params.Start)
	st.imports = append(st.imports, SandboxImport{
		Name: o.name, Workspace: o.workspace, Backend: o.backend, DropMounts: o.dropMounts, AllowSensitive: o.allowSensitive, Start: start,
		Manifest: apiMan, Plan: *plan, DiskFormat: format, Template: template, Bytes: body.n,
	})
	sb := s.importedSandbox(first.Manifest, plan, o)
	fail := st.fail
	op := s.newOp(api.OperationKindSandboxImport, plan.Name, func(op *api.Operation) {
		delete(st.pending, sb.Name)
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		if s.find(sb.Name) != nil {
			op.State = api.OperationStateFailed
			op.Error = &api.Error{Code: "conflict", Message: fmt.Sprintf("the name %s is taken on this host", sb.Name)}
			return
		}
		sb.State = api.SandboxStateStopped
		if start {
			sb.State = api.SandboxStateRunning
		}
		if d := movedKitData(first.Manifest); d != nil {
			s.sandboxKits()[sb.Name] = d
			sb.Kit = &api.SandboxKitSummary{Refs: kitRefNames(d.refs)}
		}
		created := s.addSandbox(sb)
		op.Sandbox = opSandbox(created)
	})
	st.pending[plan.Name] = op.Id
	writeJSON(w, http.StatusAccepted, op)
}

// importedSandbox makes the sandbox of an import. The caller holds s.mu.
func (s *Server) importedSandbox(man *move.Manifest, plan *api.SandboxImportPlan, o importOptions) api.Sandbox {
	st := s.moveStateLocked()
	sb := api.Sandbox{
		Id:       fmt.Sprintf("%012x", 0xfeed000000+len(st.imports)),
		Name:     plan.Name,
		Agent:    man.Sandbox.Agent,
		Mode:     plan.Mode,
		Backend:  plan.Backend,
		Template: api.TemplateRef{Ref: man.Sandbox.Template.Ref},
		Resources: api.Resources{
			Cpus:        ptrIfNonZero(man.Sandbox.Resources.CPUs),
			MemoryBytes: ptrIfNonZero(man.Sandbox.Resources.MemoryBytes),
			DiskBytes:   ptrIfNonZero(man.Sandbox.Resources.DiskBytes),
		},
		Mounts:   []api.Mount{},
		Warnings: ptr(slices.Clone(deref(plan.Warnings))),
	}
	if d := man.Sandbox.Template.Digest; d != "" {
		sb.Template.Digest = ptr(d)
	}
	if len(man.Sandbox.Labels) > 0 {
		sb.Labels = ptr(maps.Clone(man.Sandbox.Labels))
	}
	if len(man.Services) > 0 {
		sb.Services = ptr(slices.Clone(man.Services))
	}
	if sb.Mode == api.Direct || sb.Mode == api.Review {
		ws := o.workspace
		if ws == "" {
			ws = man.Sandbox.Workspace
		}
		sb.Workspace = ptr(ws)
		m := api.Mount{Source: realPath(ws), Destination: guestPath(ws)}
		if sb.Mode == api.Review {
			m.ReadOnly, m.Review = ptr(true), ptr(true)
			sb.Review = &api.ReviewInfo{Files: ptr(0)}
		}
		sb.Mounts = append(sb.Mounts, m)
	}
	if !o.dropMounts {
		for _, mt := range man.Sandbox.Mounts {
			if mt.Review {
				continue
			}
			am := api.Mount{Source: realPath(mt.Source), Destination: mt.Destination}
			if mt.ReadOnly {
				am.ReadOnly = ptr(true)
			}
			sb.Mounts = append(sb.Mounts, am)
		}
	}
	return sb
}

// movedKitData returns the kit data of the sandbox of an import, or nil
// for a sandbox with no kits. The phase stays, as in the daemon when the
// kits have the same permissions on the two hosts.
func movedKitData(man *move.Manifest) *sandboxKitData {
	if man.Extensions == nil || man.Extensions.Kit == nil {
		return nil
	}
	ext := man.Extensions.Kit
	d := &sandboxKitData{reject: slices.Clone(ext.Rejected), phase: ext.Phase}
	for _, r := range ext.Refs {
		ra := api.KitRefArgs{Ref: r.Ref}
		if ref, e := kitRef(r.Ref); e == nil {
			ra.Ref = ref
		}
		if len(r.Args) > 0 {
			args := make(map[string]string, len(r.Args))
			for k := range r.Args {
				// The fake keeps no value.
				args[k] = redactedValue
			}
			ra.Args = &args
		}
		d.refs = append(d.refs, ra)
	}
	return d
}

// ptrIfNonZero returns a pointer to v, or nil for zero.
func ptrIfNonZero[T int | int64](v T) *T {
	if v == 0 {
		return nil
	}
	return &v
}
