package sandbox

import (
	"archive/tar"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
	"github.com/itbm-labs/sandpit/internal/version"
)

// daemonIDDigits is the length of a daemon ID: 32 lower-case hex digits.
const daemonIDDigits = 32

// checkMovable refuses a sandbox that cannot move: an MCP helper sandbox,
// and a sandbox that is not created yet or is being removed. A kit sandbox
// moves with the kit extension of the manifest (move_kit.go).
func checkMovable(sb *Sandbox) *Error {
	switch {
	case sb.Helper != nil:
		return newError(CodeConflict, "Move its parent sandbox. A helper comes back at the first use of its MCP server.",
			"sandbox %s is an MCP helper sandbox, which cannot move", sb.Name)
	case sb.AutoRemove:
		// A move stops the sandbox before it reads the disk, so the source
		// would be gone.
		return newError(CodeConflict, "Turn the automatic removal off first: sandpit update "+sb.Name+" --rm=false",
			"the daemon removes sandbox %s when it stops, so it cannot move", sb.Name)
	case sb.State == StateCreating:
		return newError(CodeConflict, "Wait for the create, then try again.", "sandbox %s is not created yet", sb.Name)
	case sb.State == StateRemoving:
		return newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	}
	return checkRepair(sb)
}

func (m *manager) exportManifest(ctx context.Context, key string) (*move.Manifest, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := checkMovable(sb); xerr != nil {
		return nil, xerr
	}
	man, xerr := m.buildManifest(ctx, e, sb, false)
	if xerr != nil {
		return nil, xerr
	}
	// The export would fail with the same error after the stop.
	if man.ReviewChanges == 0 && man.Disk.Has(move.DiskFormatImage) {
		if _, xerr := m.movedPrune(e, sb); xerr != nil {
			return nil, xerr
		}
	}
	return man, nil
}

// buildManifest returns the manifest of the sandbox e, with the snapshot
// sb. locked tells if the caller holds the operation lock of e.
func (m *manager) buildManifest(ctx context.Context, e *entry, sb *Sandbox, locked bool) (*move.Manifest, *Error) {
	daemonID, err := readDaemonIDFile(m.paths.DaemonIDFile())
	if err != nil {
		m.log.Warn("cannot read the daemon ID for a sandbox export", "path", m.paths.DaemonIDFile(), "err", cleanText(err.Error(), maxErrText))
		return nil, newError(CodeUnavailable, "Restart the daemon. It makes a new ID at the start.", "the daemon has no valid ID")
	}
	drv := m.drivers[sb.Backend]
	if drv == nil {
		return nil, newError(CodeUnavailable, "Run: sandpit doctor", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	var formats []string
	if _, ok := drv.(backend.ChangeExporter); ok {
		formats = append(formats, move.DiskFormatLayer)
	}
	var imageBytes int64
	if dm, ok := drv.(backend.DiskMover); ok {
		if n, err := diskImageSize(dm, sb.ID); err == nil {
			formats = append(formats, move.DiskFormatImage)
			imageBytes = n
		} else {
			m.log.Info("the disk image of a sandbox cannot move", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		}
	}
	if len(formats) == 0 {
		return nil, newError(CodeNotImplemented, "", "the %s backend cannot export the disk of sandbox %s", sb.Backend, sb.Name)
	}
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	tplBytes, xerr := m.templateBytes(ctx, sb)
	if xerr != nil {
		return nil, xerr
	}
	services, custom, own, xerr := m.secretNames(sb)
	if xerr != nil {
		return nil, xerr
	}
	man := &move.Manifest{
		Format: move.Format,
		Source: move.Source{
			DaemonID: daemonID,
			Version:  version.String(),
			OS:       goruntime.GOOS,
			Arch:     goruntime.GOARCH,
			Backend:  sb.Backend,
		},
		Sandbox: move.Sandbox{
			Name:      sb.Name,
			Agent:     sb.Agent,
			Mode:      string(sb.Mode),
			Mounts:    extraMounts(sb),
			Shadows:   slices.Clone(sb.Shadows),
			Workdir:   sb.Workdir,
			StartDir:  sb.StartDir,
			Template:  move.TemplateRef{Ref: sb.Template.Ref, Digest: sb.Template.Digest},
			Resources: move.Resources{CPUs: sb.Resources.CPUs, MemoryBytes: sb.Resources.MemoryBytes, DiskBytes: sb.Resources.DiskBytes},
			Labels:    maps0(sb.Labels),
			Accounts:  maps.Clone(sb.Accounts),
			Env:       maps0(sb.Env),
			AgentArgs: slices.Clone(sb.AgentArgs),
			CreatedAt: sb.CreatedAt,

			ShadowDirs:         exportShadowDirs(sb),
			RestartPolicy:      string(sb.RestartPolicy),
			IdleTimeoutSeconds: int64(sb.IdleTimeout / time.Second),
		},
		Services:       services,
		CustomSecrets:  custom,
		SandboxSecrets: own,
		Rules:          m.scopeRules(sb.Name),
		Disk: move.Disk{
			Formats:    formats,
			LayerBytes: max(m.measure(ctx, e, drv, sb.ID), 0),
			ImageBytes: imageBytes,
		},
		TemplateBytes: tplBytes,
		DockerData:    sb.Docker != nil && *sb.Docker,
	}
	man.Sandbox.ShadowFiles = sb.currentSettings().shadowFiles()
	if hasWorkspace(sb.Mode) {
		man.Sandbox.Workspace = sb.Workspace
	}
	if sb.Clone != nil && sb.Clone.Path != "" {
		man.Sandbox.Workdir = sb.Clone.Path
	}
	if c := sb.SSHAgent; c != nil && c.Enabled {
		man.Sandbox.SSHAgent = &move.SSHAgent{Enabled: true, Keys: slices.Clone(c.Keys), Confirm: c.Confirm}
	}
	if !sb.Display.IsZero() {
		man.Sandbox.Display = &move.Display{Width: sb.Display.Width, Height: sb.Display.Height}
	}
	for _, p := range sb.Ports {
		if p.Auto {
			// The target daemon applies its own ports.auto_publish.
			continue
		}
		mp := move.Port{HostPort: int(p.HostPort), GuestPort: int(p.GuestPort), Protocol: p.Protocol}
		if p.HostIP.IsValid() {
			mp.HostIP = p.HostIP.String()
		}
		man.Sandbox.Ports = append(man.Sandbox.Ports, mp)
	}
	if sb.Mode == ModeReview {
		man.ReviewChanges = m.reviewChanges(ctx, e, locked)
	}
	if sb.Kit != nil {
		ext, xerr := m.kitExtension(e, sb)
		if xerr != nil {
			return nil, xerr
		}
		man.Extensions = &move.Extensions{Kit: ext}
	}
	if sb.NoCredentials || sb.NoMCP {
		if man.Extensions == nil {
			man.Extensions = &move.Extensions{}
		}
		man.Extensions.Access = &move.AccessExtension{NoCredentials: sb.NoCredentials, NoMCP: sb.NoMCP}
	}
	if ext := agentExtension(sb); ext != nil {
		if man.Extensions == nil {
			man.Extensions = &move.Extensions{}
		}
		man.Extensions.Agent = ext
	}
	if err := man.Validate(); err != nil {
		return nil, newError(CodeInternal, "", "cannot make the manifest of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	return man, nil
}

// maps0 returns a copy of a map, or nil for an empty map.
func maps0(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// readDaemonIDFile reads the daemon ID file: 32 lower-case hex digits. It
// reads only a regular file, with the checks of the daemon.
func readDaemonIDFile(p string) (string, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("the daemon ID file is not a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if ofi, err := f.Stat(); err != nil || !os.SameFile(fi, ofi) {
		return "", errors.New("the daemon ID file changed while the manager read it")
	}
	data, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if !validDaemonID(id) {
		return "", errors.New("the daemon ID file does not hold 32 hexadecimal digits")
	}
	return id, nil
}

// validDaemonID tells if s is a daemon ID.
func validDaemonID(s string) bool {
	return len(s) == daemonIDDigits && strings.Trim(s, "0123456789abcdef") == ""
}

// diskImageSize returns the length of the disk image of the sandbox id,
// when the image can move: a regular file whose length is a multiple of
// move.ExtentAlign and at most move.MaxDiskBytes.
func diskImageSize(dm backend.DiskMover, id string) (int64, error) {
	p, err := dm.DiskFile(id)
	if err != nil {
		return 0, err
	}
	fi, err := os.Lstat(p)
	switch {
	case err != nil:
		return 0, err
	case !fi.Mode().IsRegular():
		return 0, errors.New("the disk image is not a regular file")
	case fi.Size() <= 0 || fi.Size()%move.ExtentAlign != 0 || fi.Size() > move.MaxDiskBytes:
		return 0, fmt.Errorf("the disk image has %d bytes, which a move bundle cannot hold", fi.Size())
	}
	return fi.Size(), nil
}

// openDiskImage opens the disk image p for reading. It opens only a
// regular file, and never through a link.
func openDiskImage(p string) (*os.File, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("the disk image is not a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	if ofi, err := f.Stat(); err != nil || !os.SameFile(fi, ofi) {
		f.Close()
		return nil, errors.New("the disk image changed while the manager opened it")
	}
	return f, nil
}

// templateBytes returns the sum of the sizes of the blobs of the template
// of sb.
func (m *manager) templateBytes(ctx context.Context, sb *Sandbox) (int64, *Error) {
	var n int64
	err := errors.New("no digest")
	if sb.Template.Digest != "" {
		err = m.tpl.ExportBlobs(ctx, sb.Template.Digest, func(b templates.Blob) error {
			if strings.HasPrefix(b.Name, "blobs/") {
				n += b.Size
			}
			return nil
		})
	}
	switch {
	case err == nil:
		return n, nil
	case ctx.Err() != nil:
		return 0, asError(ctx.Err(), CodeUnavailable)
	case errors.Is(err, templates.ErrNotFound) || sb.Template.Digest == "":
		return 0, newError(CodeConflict, "", "the template of sandbox %s is not in the template store", sb.Name)
	}
	return 0, newError(CodeInternal, "Pull the template again: sandpit template pull "+sb.Template.Ref,
		"cannot read the template of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
}

// secretNames returns the names of the credential services (for a kit
// credential, the name of its secret), of the custom secrets of the
// global scope, and of the secrets of the sandbox scope of sb. It never
// reads a value.
func (m *manager) secretNames(sb *Sandbox) (services, custom, own []string, xerr *Error) {
	if sb.Creds != nil {
		for _, b := range sb.Creds.Bindings {
			switch {
			case b.Kit != nil:
				// The binding of a kit credential has the name
				// "kit:SECRET". The target needs the secret SECRET, and
				// the first start there makes the binding again.
				services = append(services, b.Kit.Secret)
			case !b.Custom:
				services = append(services, b.Service)
			case m.custom != nil:
				if _, ok := m.custom.Get(secrets.ScopeGlobal, b.Service); ok {
					custom = append(custom, b.Service)
				}
			}
		}
	}
	if m.sec != nil {
		list, err := m.sec.List()
		if err != nil {
			return nil, nil, nil, newError(CodeUnavailable, "Run: sandpit doctor", "cannot list the secrets of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
		for _, en := range list {
			if en.Scope == sb.Name {
				own = append(own, en.Name)
			}
		}
	}
	sortUnique := func(l []string) []string {
		slices.Sort(l)
		return slices.Compact(l)
	}
	return sortUnique(services), sortUnique(custom), sortUnique(own), nil
}

// scopeRules returns the rules of the scope of the sandbox name that move:
// the user, approval and environment file rules that are not locked.
func (m *manager) scopeRules(name string) []move.Rule {
	if m.pol == nil {
		return nil
	}
	var out []move.Rule
	for _, r := range m.pol.Rules(name, false) {
		if r.Sandbox != name || r.Locked {
			continue
		}
		switch r.Source {
		case policy.SourceUser, policy.SourceApproval, policy.SourceEnv:
		default:
			continue
		}
		hosts := slices.Clone(r.Hosts)
		if r.Kind == policy.KindGroup {
			// The names move, and the target uses its hosts of the groups.
			hosts = []string{}
		}
		out = append(out, move.Rule{
			ID:       r.ID,
			Decision: string(r.Action),
			Kind:     string(r.Kind),
			Hosts:    hosts,
			Groups:   slices.Clone(r.Groups),
			Methods:  slices.Clone(r.Methods),
			Paths:    slices.Clone(r.Paths),
			Sandbox:  r.Sandbox,
			Source:   string(r.Source),
		})
	}
	return out
}

// extraMounts returns the mounts of sb that the user gave: the mounts
// with no workspace, no clone source and no main Git directory that the
// create added (buildMounts).
func extraMounts(sb *Sandbox) []move.Mount {
	var out []move.Mount
	for _, mt := range sb.Mounts[baseMounts(sb):] {
		out = append(out, move.Mount{Source: mt.Source, Destination: mt.Destination, ReadOnly: mt.ReadOnly, Review: mt.Review})
	}
	return out
}

// gitDirMount tells if mt, the second mount of sb, is the main Git
// directory of a linked worktree that the create added. The create adds
// it at the guest path of the main Git directory of the workspace.
func gitDirMount(sb *Sandbox, mt backend.Mount) bool {
	if slices.Contains(sb.GitDirs, mt.Source) && path.Base(mt.Destination) == ".git" {
		return true
	}
	if common := mainGitDir(sb.Workspace); common != "" {
		return mt.Destination == guestPath(common) || mt.Source == common
	}
	return false
}

// reviewChanges returns the number of changes of the sandbox e in review
// mode: a fresh check when the changes can be read, else the number of
// the last check. locked tells if the caller holds the operation lock.
func (m *manager) reviewChanges(ctx context.Context, e *entry, locked bool) int {
	sb, _ := m.snapshot(e)
	last := 0
	if sb.Review != nil {
		last = sb.Review.Pending
	}
	r, xerr := m.openReview(ctx, e, locked, false)
	if xerr != nil {
		return last
	}
	defer r.close()
	// The Git data and the ignored files of the sandbox move with its disk, so
	// they do not count.
	d, xerr := r.compare(ctx, compareOptions{})
	if xerr != nil {
		return last
	}
	r.observeDiff(ctx, d)
	n := len(d.Changes)
	if d.Truncated && n == 0 {
		n = 1
	}
	return n
}

// maxMovedPrune is the largest JSON size of Manifest.ReviewPrune, so that
// the other fields keep half of the manifest.
const maxMovedPrune = move.MaxManifest / 2

// movedPrune returns the entries that the next start of the sandbox e in
// review mode would remove from its overlay. The overlay is on the disk
// image, so the target must remove them: else the changes that the user
// discarded come back there.
func (m *manager) movedPrune(e *entry, sb *Sandbox) ([]guestproto.ReviewPrune, *Error) {
	if sb.Mode != ModeReview {
		return nil, nil
	}
	list := m.reviewState(e).PruneList()
	data, err := json.Marshal(list)
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot list the applied changes of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if len(data) > maxMovedPrune {
		return nil, newError(CodeConflict,
			"Stop the sandbox and start it again. The start removes these changes from the sandbox. Then run: sandpit diff "+sb.Name+", and move the sandbox again.",
			"sandbox %s still has %s that you applied or discarded, too many for a move", sb.Name, countChanges(len(list)))
	}
	return list, nil
}

func (m *manager) exportSandbox(ctx context.Context, key string, o ExportOptions, w io.Writer) error {
	if w == nil {
		return errInvalid("", "an export needs a writer")
	}
	switch o.Disk {
	case "", move.DiskFormatLayer, move.DiskFormatImage:
	default:
		return errInvalid("Use rootfs-layer or disk-image.", "unknown disk form %s", quoteKey(o.Disk))
	}
	e, xerr := m.lookup(key)
	if xerr != nil {
		return xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := checkMovable(sb); xerr != nil {
		return xerr
	}
	// The lock for the whole stream: no start, no other operation.
	if err := lockEntry(ctx, e); err != nil {
		return asError(err, CodeUnavailable)
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return xerr
	}
	sb, _ = m.snapshot(e)
	if xerr := checkMovable(sb); xerr != nil {
		return xerr
	}
	if m.saveRunning(ctx, e, sb) {
		return newError(CodeConflict, "Stop it first: sandpit stop "+sb.Name, "sandbox %s is running", sb.Name)
	}
	if xerr := m.checkRestoring(sb); xerr != nil {
		return xerr
	}
	man, xerr := m.buildManifest(ctx, e, sb, true)
	if xerr != nil {
		return xerr
	}
	if man.ReviewChanges > 0 {
		return newError(CodeConflict, "Apply or discard the changes first. Run: sandpit diff "+sb.Name,
			"sandbox %s has %s that are not applied", sb.Name, countChanges(man.ReviewChanges))
	}
	format := o.Disk
	if format == "" {
		format = man.Disk.Formats[0]
	}
	if !man.Disk.Has(format) {
		return errInvalid("Use the form "+strings.Join(man.Disk.Formats, " or ")+".",
			"the %s backend cannot export the disk of sandbox %s in the form %s", sb.Backend, sb.Name, format)
	}
	if format == move.DiskFormatImage {
		if man.ReviewPrune, xerr = m.movedPrune(e, sb); xerr != nil {
			return xerr
		}
	}
	// A forced remove of the sandbox stops the export.
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	}
	defer done()
	mw := move.NewWriter(ctxWriter{ctx: cctx, w: w})
	if err := mw.Manifest(man); err != nil {
		return m.exportError(cctx, sb.Name, err)
	}
	if !o.NoTemplate {
		err := m.tpl.ExportBlobs(cctx, sb.Template.Digest, func(b templates.Blob) error {
			rc, err := b.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			return mw.TemplateFile(b.Name, b.Size, rc)
		})
		if err != nil {
			return m.exportError(cctx, sb.Name, err)
		}
	}
	switch format {
	case move.DiskFormatLayer:
		if err := m.exportLayer(cctx, sb, mw); err != nil {
			return err
		}
	case move.DiskFormatImage:
		if err := m.exportDisk(sb, mw); err != nil {
			return m.exportError(cctx, sb.Name, err)
		}
	}
	if err := mw.Close(); err != nil {
		return m.exportError(cctx, sb.Name, err)
	}
	m.log.Info("sandbox exported", "sandbox", sb.Name, "disk", format, "template", !o.NoTemplate)
	return nil
}

// exportError maps an error of an export.
func (m *manager) exportError(ctx context.Context, name string, err error) error {
	var xerr *Error
	switch {
	case errors.As(err, &xerr):
		return xerr
	case errors.Is(context.Cause(ctx), errPullRemoved):
		return newError(CodeConflict, "", "the export of sandbox %s stopped: %v", name, errPullRemoved)
	case ctx.Err() != nil:
		return asError(ctx.Err(), CodeUnavailable)
	}
	return newError(CodeInternal, "", "cannot export sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
}

// moveExcludes returns the guest paths that a move in layer mode leaves
// out: the Sandpit guest files, the mounts and the shadow paths. The
// workspace on the sandbox disk and the history stay in.
func moveExcludes(sb *Sandbox) []string {
	var out []string
	add := func(p string) {
		// savelayer and the drivers refuse a path that is not clean, and
		// "/" would leave out the whole layer.
		if c := path.Clean(p); path.IsAbs(c) && c != "/" && len(c) <= savelayer.MaxPath && strings.IndexByte(c, 0) < 0 {
			out = append(out, c)
		}
	}
	for _, p := range saveSystemPaths {
		add(p)
	}
	for _, mt := range sb.Mounts {
		add(mt.Destination)
	}
	for _, s := range sb.Shadows {
		add(s)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// caScrubber returns the scrubber that removes the Sandpit CA from the CA
// bundles of the guest.
func (m *manager) caScrubber() savelayer.Scrubber {
	var der [][]byte
	for rest := m.caPEM; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(b.Bytes); err == nil {
			der = append(der, b.Bytes)
		}
	}
	return savelayer.CABundleScrubber(der)
}

// exportLayer writes the changes of the stopped sandbox sb as layer
// entries: the export of the driver, then savelayer.Filter with only the
// CA scrubber, then the move writer. The caller holds the operation lock.
func (m *manager) exportLayer(ctx context.Context, sb *Sandbox, mw *move.Writer) error {
	exp, ok := m.drivers[sb.Backend].(backend.ChangeExporter)
	if !ok {
		return newError(CodeNotImplemented, "", "the %s backend cannot export the changes of a sandbox", sb.Backend)
	}
	exclude := moveExcludes(sb)
	maxBytes := savelayer.DefaultMaxBytes
	if d := sb.Resources.DiskBytes; d > 0 && d < maxBytes {
		maxBytes = d
	}
	fo := savelayer.Options{
		Exclude:    exclude,
		Scrubbers:  []savelayer.Scrubber{m.caScrubber()},
		MaxBytes:   maxBytes,
		MaxEntries: savelayer.DefaultMaxEntries,
	}
	eo := backend.ExportOptions{Exclude: exclude, MaxBytes: maxBytes, MaxEntries: savelayer.DefaultMaxEntries}
	r := runSavePipeline(ctx, saveSteps{
		export: func(ctx context.Context, w io.Writer) (backend.ExportStats, error) {
			return exp.ExportChanges(ctx, sb.ID, eo, w)
		},
		filter: func(ctx context.Context, r io.Reader, w io.Writer) (savelayer.Result, error) {
			return savelayer.Filter(ctx, r, w, fo)
		},
		commit: func(ctx context.Context, layer io.Reader) (*templates.Template, error) {
			return nil, copyLayer(layer, mw)
		},
	})
	return m.exportLayerError(ctx, sb.Name, r)
}

// copyLayer writes the entries of the tar stream layer to mw, and reads
// the stream to its end. The first entry is the top folder, so that the
// bundle tells the form of the disk also for a layer with no entries.
func copyLayer(layer io.Reader, mw *move.Writer) error {
	if err := mw.RootfsEntry(&tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755}, nil); err != nil {
		return err
	}
	tr := tar.NewReader(layer)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := mw.RootfsEntry(hdr, tr); err != nil {
			return err
		}
	}
}

// exportLayerError returns the error of the layer pipeline of an export,
// or nil when it succeeded. The end of the context comes first, then the
// first step that failed on its own.
func (m *manager) exportLayerError(ctx context.Context, name string, r saveResult) error {
	if r.exportErr == nil && r.filterErr == nil && r.commitErr == nil {
		return nil
	}
	if ctx.Err() != nil {
		return m.exportError(ctx, name, ctx.Err())
	}
	limitHint := "Remove large files in the sandbox, or move it to a host with the same backend."
	if r.exportErr != nil && !r.exportStopped && !errors.Is(r.exportErr, errSaveStep) {
		return newError(CodeInternal, "", "cannot export the changes of sandbox %s: %s", name, cleanText(r.exportErr.Error(), maxErrText))
	}
	if r.filterErr != nil && !errors.Is(r.filterErr, errSaveStep) {
		msg := cleanText(r.filterErr.Error(), maxErrText)
		switch {
		case errors.Is(r.filterErr, savelayer.ErrLimit):
			return newError(CodeConflict, limitHint, "cannot export sandbox %s: %s", name, msg)
		case errors.Is(r.filterErr, savelayer.ErrInvalid):
			return newError(CodeConflict, "", "cannot export sandbox %s: %s", name, msg)
		}
		return newError(CodeInternal, "", "cannot export sandbox %s: %s", name, msg)
	}
	if r.commitErr != nil && !errors.Is(r.commitErr, errSaveStep) {
		return m.exportError(ctx, name, r.commitErr)
	}
	return newError(CodeInternal, "", "cannot export the changes of sandbox %s", name)
}

// exportDisk writes the extents of the disk image of the stopped sandbox
// sb. The caller holds the operation lock.
func (m *manager) exportDisk(sb *Sandbox, mw *move.Writer) error {
	dm, ok := m.drivers[sb.Backend].(backend.DiskMover)
	if !ok {
		return newError(CodeNotImplemented, "", "the %s backend has no disk image to move", sb.Backend)
	}
	p, err := dm.DiskFile(sb.ID)
	if err != nil {
		return err
	}
	f, err := openDiskImage(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return mw.DiskFile(f)
}

// ctxWriter stops writing when its context ends.
type ctxWriter struct {
	ctx context.Context
	w   io.Writer
}

func (c ctxWriter) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}
