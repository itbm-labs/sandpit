package sandbox

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Template save: see the section "Template save" of the package
// documentation.

const (
	// defaultSaveTimeout limits a template save, with the stop and the
	// restart of the sandbox.
	defaultSaveTimeout = 3 * time.Hour
	// saveFreeMargin is the free disk space that a save needs in the
	// templates folder, more than the disk usage of the sandbox.
	saveFreeMargin = 1 << 30
	// maxSaveExcludes is the largest number of paths in
	// SaveRequest.Exclude.
	maxSaveExcludes = 64
	// maxLabelExcludes is the largest number of paths that the save reads
	// from the label templates.LabelSaveExclude.
	maxLabelExcludes = 256
	// maxLabelExcludeLen is the largest value of the label
	// templates.LabelSaveExclude that the save reads.
	maxLabelExcludeLen = 64 << 10
	// maxShownFindings is the largest number of paths in the error of a
	// save that found secret material.
	maxShownFindings = 20
	// maxShownDropped is the largest number of paths in the warning about
	// the entries that a template cannot hold.
	maxShownDropped = 5
	// maxFindingsText limits the error message of a save that found
	// secret material. It names up to maxShownFindings paths, so it is
	// longer than maxErrText.
	maxFindingsText = 8 << 10
	// maxShownSavePath limits each path in a message of a save.
	maxShownSavePath = 256
	// minSecretLen is the shortest secret value that the scanner looks
	// for. A shorter value would match too much data.
	minSecretLen = 8
	// placeholderTail is the number of characters at the end of a
	// placeholder that the scanner also looks for. Claude Code keeps the
	// last 20 characters of a key in its files.
	placeholderTail = 16
	// placeholderAlnum is the number of random characters of a
	// placeholder of package credentials.
	placeholderAlnum = 32
	// minPrefixLen is the shortest placeholder prefix of the generic
	// pattern.
	minPrefixLen = 4
	// saveProgressStep is the number of exported bytes between two
	// progress lines.
	saveProgressStep = 64 << 20
	// mirrorHostsFile and mirrorHostsMarker name the registry mirror
	// file that sandpit-init writes in the guest.
	mirrorHostsFile   = "/etc/docker/certs.d/_default/hosts.toml"
	mirrorHostsMarker = "# written by sandpit-init"
)

var (
	// errSaveStep is the error that one step of the save pipeline gives
	// to the step before it or after it, when it stops. It never shows.
	errSaveStep = errors.New("another step of the template save stopped")
	// errSaveTimeout is the cause of the context of a save that took
	// longer than saveTimeout.
	errSaveTimeout = errors.New("the template save took too long")
)

// saveSystemPaths are the guest paths that a template never holds: the
// mount points and the files that Sandpit and sandpit-init make in the
// guest. sandpit-init writes them again at each start.
var saveSystemPaths = []string{
	"/proc", "/sys", "/dev", "/run", "/var/run", "/tmp", "/var/tmp",
	"/.sandpit", "/run/sandpit", guestproto.SSHAgentSocketDir, guestproto.BrowserSocketDir,
	guestproto.ReviewDir, cloneSourceParent,
	"/etc/resolv.conf", "/etc/hosts", "/etc/hostname",
	"/var/lib/docker", "/var/lib/sandpit", "/var/log/sandpit-dockerd.log",
	"/etc/sudoers.d/sandpit-agent",
	"/usr/local/share/ca-certificates/sandpit.crt", "/etc/ssl/certs/sandpit.pem",
	"/etc/pki/ca-trust/source/anchors/sandpit.pem",
}

// saveHistoryFiles are the shell and tool history files in a home folder.
// A template never holds them.
var saveHistoryFiles = []string{
	".bash_history", ".zsh_history", ".ash_history", ".sh_history", ".local/share/fish/fish_history",
	".python_history", ".node_repl_history", ".irb_history", ".php_history",
	".psql_history", ".mysql_history", ".mariadb_history", ".sqlite_history", ".rediscli_history", ".valkeycli_history",
	".lesshst", ".viminfo", ".wget-hsts", ".sudo_as_admin_successful",
}

func (m *manager) saveTemplate(_ context.Context, req SaveRequest) (*Operation, error) {
	e, xerr := m.lookup(req.Sandbox)
	if xerr != nil {
		return nil, xerr
	}
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	ref, xerr := m.saveRef(req.Ref)
	if xerr != nil {
		return nil, xerr
	}
	extra, xerr := checkSaveExcludes(req.Exclude)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := checkSave(sb, req, isRunningState(sb.State)); xerr != nil {
		return nil, xerr
	}
	if _, xerr := m.saveExporter(sb); xerr != nil {
		return nil, xerr
	}
	return m.runOp(OpTemplateSave, ref, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		return m.runSave(ctx, opID, e, ref, req, extra)
	})
}

// saveRef checks the reference of a saved template, and returns its
// normal form, for example "docker.io/library/my-template:1".
func (m *manager) saveRef(ref string) (string, *Error) {
	const hint = "Give a template name such as my-template:1."
	r := strings.TrimSpace(ref)
	if r == "" {
		return "", errInvalid(hint, "no template reference; name the new template")
	}
	if xerr := checkShortName(r); xerr != nil {
		return "", xerr
	}
	if strings.HasPrefix(r, "oci-layout:") || strings.HasPrefix(r, "docker-archive:") {
		return "", errInvalid(hint, "a saved template needs a registry reference, not %q", cleanText(r, 256))
	}
	norm, err := templates.NormaliseRef(r)
	if err != nil || strings.HasPrefix(norm, "oci-layout:") || strings.HasPrefix(norm, "docker-archive:") {
		return "", errInvalid(hint, "bad template reference %q", cleanText(r, 256))
	}
	if strings.Contains(norm, "@") {
		return "", errInvalid(hint, "the reference of a saved template must not have a digest: %q", cleanText(r, 256))
	}
	if _, _, ok := officialtemplates.ParseRef(norm); ok || strings.HasPrefix(norm, officialtemplates.Registry+"/") {
		return "", errInvalid("The daemon makes the official templates. Give another name, such as my-template:1.",
			"%q is the name of an official template", cleanText(r, 256))
	}
	if slices.ContainsFunc(baseImages(m.settings()), func(b string) bool {
		n, err := templates.NormaliseRef(b)
		return err == nil && n == norm
	}) {
		return "", errInvalid("The official templates are built on the base image. Give another name, such as my-template:1.",
			"%q is the base image of the official templates", cleanText(r, 256))
	}
	return norm, nil
}

// checkSave checks the mode and the state of a sandbox for a save. running
// tells if the sandbox runs.
func checkSave(sb *Sandbox, req SaveRequest, running bool) *Error {
	switch {
	case req.IncludeWorkspace && sb.Mode != ModeMountless && sb.Mode != ModeClone:
		return errInvalid("Only a sandbox in mountless or clone mode has its workspace on the sandbox disk.",
			"sandbox %s is in %s mode, so a save cannot include its workspace", sb.Name, sb.Mode)
	case sb.State == StateCreating:
		return newError(CodeConflict, "Wait for the create, then try again.", "sandbox %s is not created yet", sb.Name)
	case sb.State == StateRemoving:
		return newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	case running && !req.Stop:
		return newError(CodeConflict, "Stop it first, or use --stop.", "sandbox %s is running", sb.Name)
	}
	return checkRepair(sb)
}

// isRunningState tells if a sandbox in the state s runs, or is about to
// run or to stop.
func isRunningState(s State) bool {
	return s == StateRunning || s == StateStarting || s == StateStopping
}

// saveExporter returns the driver of a sandbox as a ChangeExporter.
func (m *manager) saveExporter(sb *Sandbox) (backend.ChangeExporter, *Error) {
	drv := m.drivers[sb.Backend]
	if drv == nil {
		return nil, newError(CodeUnavailable, "Run: sandpit doctor", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	if exp, ok := drv.(backend.ChangeExporter); ok {
		return exp, nil
	}
	var names []string
	for name, d := range m.drivers {
		if _, ok := d.(backend.ChangeExporter); ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	hint := ""
	if len(names) > 0 {
		hint = "Save a sandbox of the " + strings.Join(names, " or ") + " backend."
	}
	return nil, newError(CodeNotImplemented, hint, "the %s backend cannot save a sandbox as a template", sb.Backend)
}

// checkSaveExcludes checks the paths of SaveRequest.Exclude, and returns
// them clean.
func checkSaveExcludes(list []string) ([]string, *Error) {
	const hint = `Give absolute guest paths, or paths that start with "~/", for example ~/.cache.`
	if len(list) > maxSaveExcludes {
		return nil, errInvalid("", "too many paths to exclude: %d (the limit is %d)", len(list), maxSaveExcludes)
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		if !validSavePath(p) {
			return nil, errInvalid(hint, "bad path to exclude %q", cleanText(p, 256))
		}
		out = append(out, p)
	}
	return out, nil
}

// validSavePath tells if p is a valid path of a save exclusion: a clean
// absolute guest path that is not "/", or "~/" and a clean relative path.
func validSavePath(p string) bool {
	if p == "" || len(p) > savelayer.MaxPath || !utf8.ValidString(p) || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return rest != "" && rest != "." && rest != ".." && !strings.HasPrefix(rest, "../") &&
			!path.IsAbs(rest) && path.Clean(rest) == rest
	}
	return path.IsAbs(p) && p != "/" && path.Clean(p) == p
}

// labelExcludes returns the valid paths of the label
// templates.LabelSaveExclude. It skips a value that is not a JSON array of
// strings, and each path that is not valid.
func labelExcludes(labels map[string]string) []string {
	v := labels[templates.LabelSaveExclude]
	if v == "" || len(v) > maxLabelExcludeLen {
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(v), &list); err != nil {
		return nil
	}
	var out []string
	for _, p := range list {
		if len(out) >= maxLabelExcludes {
			break
		}
		if validSavePath(p) {
			out = append(out, p)
		}
	}
	return out
}

func (m *manager) runSave(ctx context.Context, opID string, e *entry, ref string, req SaveRequest, extra []string) (*Sandbox, *templates.Template, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, m.saveTimeout, errSaveTimeout)
	defer cancel()
	if err := lockEntry(ctx, e); err != nil {
		return nil, nil, saveContextError(ctx, err)
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, nil, xerr
	}
	sb, _ := m.snapshot(e)
	exp, xerr := m.saveExporter(sb)
	if xerr != nil {
		return sb, nil, xerr
	}
	running := m.saveRunning(ctx, e, sb)
	if xerr := checkSave(sb, req, running); xerr != nil {
		return sb, nil, xerr
	}
	if xerr := m.checkRestoring(sb); xerr != nil {
		return sb, nil, xerr
	}
	progress := m.progress(opID, sb.Name)
	stopped := false
	if running {
		progress("stopping the sandbox")
		// The context of the daemon, not of the operation: a cancel
		// during the stop does not leave the sandbox half stopped. The
		// save then stops, and the sandbox starts again.
		// Also when the daemon stops before the save ends (startAgain).
		m.update(e, func(s *Sandbox) { s.StartAgain = true })
		defer m.dropStartAgain(e)
		m.checkAtStop(m.ctx, e, defaultStopTimeout, cloneStopTimeout, progress)
		if err := m.doStop(m.ctx, e, defaultStopTimeout); err != nil {
			out, _ := m.snapshot(e)
			return out, nil, err
		}
		stopped = true
	}
	tpl, warnings, err := m.saveLayer(ctx, e, exp, ref, req, extra, progress)
	m.mu.Lock()
	removing := e.removeWanted
	m.mu.Unlock()
	if stopped && !removing {
		// Not the context of the operation: a cancelled or failed save
		// starts the sandbox again too. Not m.ctx either: a daemon stop
		// during the save cancels m.ctx, and the sandbox must run after
		// the restart of the daemon. Close waits for the operations, so
		// the start ends before the daemon stops. A sandbox that a
		// forced remove waits for does not start again.
		progress("starting the sandbox again")
		sctx, scancel := context.WithTimeout(context.WithoutCancel(m.ctx), defaultStartTimeout)
		serr := m.doStart(sctx, e, opID)
		scancel()
		if serr != nil {
			msg := asError(serr, CodeInternal).Message
			warnings = append(warnings, "The sandbox did not start again after the save: "+msg)
			m.log.Warn("sandbox did not start again after a template save", "sandbox", sb.Name, "err", msg)
		}
	}
	out, _ := m.snapshot(e)
	out.Warnings = append(out.Warnings, warnings...)
	if err != nil {
		return out, nil, err
	}
	m.log.Info("template saved", "sandbox", sb.Name, "ref", ref, "template", tpl.ID)
	return out, tpl, nil
}

// saveRunning tells if a sandbox runs: its state, its runtime or its
// driver tells so.
func (m *manager) saveRunning(ctx context.Context, e *entry, sb *Sandbox) bool {
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if rt != nil || isRunningState(sb.State) {
		return true
	}
	if drv := m.drivers[sb.Backend]; drv != nil {
		if st, err := drv.Status(ctx, sb.ID); err == nil && st.State == backend.StateRunning {
			return true
		}
	}
	return false
}

// saveLayer exports the changes of the stopped sandbox e, filters them and
// commits the new template. It returns the warnings of the save. The
// caller holds the operation lock.
func (m *manager) saveLayer(ctx context.Context, e *entry, exp backend.ChangeExporter, ref string,
	req SaveRequest, extra []string, progress func(string)) (*templates.Template, []string, error) {
	sb, _ := m.snapshot(e)
	// A forced remove of the sandbox stops the save, as it stops a pull:
	// it does not wait for the end of the save.
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return nil, nil, newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	}
	defer done()
	ctx = cctx
	if xerr := m.checkSaveSpace(ctx, e, sb); xerr != nil {
		return nil, nil, xerr
	}
	base, err := m.tpl.Get(sb.Template.Digest)
	if sb.Template.Digest == "" || err != nil {
		return nil, nil, newError(CodeConflict, "", "the template of sandbox %s is not in the template store", sb.Name)
	}
	exclude := m.saveExcludes(sb, base, req, extra)
	scanner := m.saveScanner(sb)
	maxBytes := m.saveMaxBytes(ctx, e, sb, savelayer.DefaultMaxBytes)
	fo := savelayer.Options{
		Exclude:    exclude,
		Scrubbers:  m.saveScrubbers(ctx, sb),
		Scanner:    scanner,
		MaxBytes:   maxBytes,
		MaxEntries: savelayer.DefaultMaxEntries,
	}
	eo := backend.ExportOptions{Exclude: exclude, MaxBytes: maxBytes, MaxEntries: savelayer.DefaultMaxEntries}
	progress("exporting the changes of the sandbox")
	r := runSavePipeline(ctx, saveSteps{
		export: func(ctx context.Context, w io.Writer) (backend.ExportStats, error) {
			return exp.ExportChanges(ctx, sb.ID, eo, w)
		},
		filter: func(ctx context.Context, r io.Reader, w io.Writer) (savelayer.Result, error) {
			c := &saveCounter{r: r, next: saveProgressStep, report: func(n int64) {
				progress("exporting the changes of the sandbox: " + formatSize(n))
			}}
			return savelayer.Filter(ctx, c, w, fo)
		},
		commit: func(ctx context.Context, layer io.Reader) (*templates.Template, error) {
			return m.tpl.Commit(ctx, templates.CommitOptions{
				Base:      base.Digest,
				Ref:       ref,
				Layer:     layer,
				Labels:    req.labels,
				CreatedBy: req.createdBy,
				Artefacts: m.pullOptions(ctx, e),
			}, progress)
		},
	})
	if err := saveResultError(ctx, sb.Name, scanner, r); err != nil {
		return nil, nil, err
	}
	return r.tpl, droppedWarnings(scanner, r.stats.Skipped, r.res), nil
}

// checkSaveSpace checks that the templates folder has room for the
// template: the disk usage of the sandbox plus saveFreeMargin. When the
// free space is not known, the save goes on.
func (m *manager) checkSaveSpace(ctx context.Context, e *entry, sb *Sandbox) *Error {
	dir := m.paths.TemplatesDir()
	free, err := m.diskFree(dir)
	if err != nil {
		m.log.Info("free disk space is not known; the template save goes on", "dir", dir, "err", cleanText(err.Error(), maxErrText))
		return nil
	}
	var usage int64
	if drv := m.drivers[sb.Backend]; drv != nil {
		usage = m.measure(ctx, e, drv, sb.ID)
	}
	need := max(usage, 0) + saveFreeMargin
	if free < need {
		return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
			"not enough free disk space to save sandbox %s: %s free in %s, %s needed (the disk usage of the sandbox and 1 GiB)",
			sb.Name, formatSize(free), dir, formatSize(need))
	}
	return nil
}

// saveHomes returns the home folders that a "~/" path stands for: the
// home of the agent user, the home of the user that runs the agent, and
// /root.
func (m *manager) saveHomes(sb *Sandbox) []string {
	_, home, _, _ := m.agentIdentity(sb)
	homes := []string{agentHome, "/root", home}
	slices.Sort(homes)
	return slices.Compact(homes)
}

// saveExcludes returns the guest paths that the template leaves out,
// sorted and with no duplicates.
func (m *manager) saveExcludes(sb *Sandbox, base *templates.Template, req SaveRequest, extra []string) []string {
	homes := m.saveHomes(sb)
	var out []string
	keep := func(p string) {
		// savelayer and the drivers refuse a path that is not clean, and
		// "/" would leave out the whole layer.
		if c := path.Clean(p); path.IsAbs(c) && c != "/" && len(c) <= savelayer.MaxPath && strings.IndexByte(c, 0) < 0 {
			out = append(out, c)
		}
	}
	add := func(p string) {
		switch {
		case p == "":
		case strings.HasPrefix(p, "~/"):
			for _, h := range homes {
				keep(path.Join(h, p[2:]))
			}
		default:
			keep(p)
		}
	}
	for _, p := range saveSystemPaths {
		add(p)
	}
	for _, h := range homes {
		for _, f := range saveHistoryFiles {
			add(path.Join(h, f))
		}
	}
	for _, mt := range sb.Mounts {
		add(mt.Destination)
	}
	for _, s := range sb.Shadows {
		add(s)
	}
	if (sb.Mode == ModeMountless || sb.Mode == ModeClone) && !req.IncludeWorkspace {
		add(sb.Workdir)
		if sb.Clone != nil {
			add(sb.Clone.Path)
		}
	}
	if ag, ok := sb.adapter(nil); ok {
		for _, p := range ag.StatePaths {
			add(p)
		}
	}
	if base != nil {
		for _, p := range labelExcludes(base.Config.Labels) {
			add(p)
		}
	}
	for _, p := range extra {
		add(p)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// saveScrubbers returns the scrubbers of the files that sandpit-init
// writes: the Sandpit CA in the CA bundles, the host Git identity in the
// .gitconfig files, the configuration of the user for the agent, and the
// registry mirror file.
func (m *manager) saveScrubbers(ctx context.Context, sb *Sandbox) []savelayer.Scrubber {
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
	out := []savelayer.Scrubber{savelayer.CABundleScrubber(der)}
	if name, email := m.gitIdentityFor(ctx, sb); name != "" || email != "" {
		for _, h := range m.saveHomes(sb) {
			out = append(out, savelayer.GitIdentityScrubber(h, name, email))
		}
	}
	return append(out, agentConfigScrub(m.saveHomes(sb)), savelayer.MarkerFileScrubber(mirrorHostsFile, mirrorHostsMarker))
}

// saveScanner returns the scanner of the save of a sandbox. Its patterns
// are, in this order:
//
//  1. Each placeholder of the sandbox, and its last placeholderTail
//     characters.
//  2. The value of each secret that the sandbox binds, of the sandbox
//     scope and of the global scope, when it has minSecretLen bytes or
//     more. For an OAuth record, the tokens; for an AWS key, its parts.
//  3. The prefix of each placeholder format of the credential services
//     and of the custom secrets, then placeholderAlnum characters. This
//     finds the placeholders of other sandboxes.
//  4. Each OAuth placeholder of the daemon, and its last placeholderTail
//     characters.
//
// The names of the patterns never hold a value. The secret values stay
// in memory only: the bytes that the store gave are cleared after the
// scanner copied them.
func (m *manager) saveScanner(sb *Sandbox) *savelayer.Scanner {
	var ps scanPatterns
	add := ps.add
	addPlaceholder := func(what, p string) {
		add("placeholder of "+what, p, 0)
		if len(p) > placeholderTail {
			add("end of a placeholder of "+what, p[len(p)-placeholderTail:], 0)
		}
	}
	var bindings []credentials.Binding
	if sb.Creds != nil {
		bindings = sb.Creds.Bindings
	}
	// 1. The placeholders of the sandbox.
	for _, b := range bindings {
		what := bindingName(b)
		addPlaceholder(what, b.Placeholder)
		vars := make([]string, 0, len(b.Vars))
		for k := range b.Vars {
			vars = append(vars, k)
		}
		sort.Strings(vars)
		for _, k := range vars {
			addPlaceholder(what, b.Vars[k])
		}
	}
	// 2. The secret values that the sandbox binds.
	if m.sec != nil {
		scopes := []string{secrets.ScopeGlobal}
		if secrets.ScopeSandbox(sb.Name) != "" {
			scopes = []string{sb.Name, secrets.ScopeGlobal}
		}
		for _, a := range sb.Accounts {
			if s := secrets.AccountScope(a); !slices.Contains(scopes, s) {
				scopes = append(scopes, s)
			}
		}
		for _, b := range bindings {
			what := bindingName(b)
			name := b.Service
			if b.Kit != nil {
				// The binding of a kit credential has the name of the
				// secret in Kit.
				name = b.Kit.Secret
			}
			for _, scope := range scopes {
				v, err := m.sec.Get(scope, name)
				if err != nil || len(v) == 0 {
					continue
				}
				ps.addSecret(what, v)
			}
		}
	}
	// 3. The placeholders of all sandboxes.
	// 4. The OAuth placeholders.
	m.addPlaceholders(&ps, sb.Name)
	return ps.scanner()
}

// scanPatterns collects the patterns of a scanner. It keeps each value one
// time.
type scanPatterns struct {
	pats []savelayer.Pattern
	seen map[string]bool
	raw  [][]byte
}

func (ps *scanPatterns) add(name, v string, alnum int) {
	if v == "" || ps.seen[v] {
		return
	}
	if ps.seen == nil {
		ps.seen = map[string]bool{}
	}
	ps.seen[v] = true
	ps.pats = append(ps.pats, savelayer.Pattern{Name: name, Value: []byte(v), Alnum: alnum})
}

// addSecret adds the parts of a stored secret. what names the secret.
// scanner clears v.
func (ps *scanPatterns) addSecret(what string, v []byte) {
	ps.raw = append(ps.raw, v)
	for _, s := range secretParts(v) {
		if len(s) >= minSecretLen {
			ps.add("secret value of "+what, s, 0)
		}
	}
}

// scanner makes the scanner, and clears the values.
func (ps *scanPatterns) scanner() *savelayer.Scanner {
	s := savelayer.NewScanner(ps.pats)
	for i := range ps.pats {
		clear(ps.pats[i].Value)
	}
	for _, v := range ps.raw {
		clear(v)
	}
	return s
}

// addPlaceholders adds the forms of the placeholders of all sandboxes, and
// the OAuth placeholders. sandbox is the sandbox of a save, or "".
func (m *manager) addPlaceholders(ps *scanPatterns, sandbox string) {
	for _, p := range placeholderPrefixes(m.custom) {
		ps.add("placeholder of a sandbox", p, placeholderAlnum)
	}
	var known []string
	if m.oauthAll != nil {
		known = append(known, m.oauthAll()...)
	}
	if m.oauth != nil && sandbox != "" {
		known = append(known, m.oauth.Placeholders(sandbox)...)
	}
	for _, p := range known {
		ps.add("OAuth placeholder", p, 0)
		if len(p) > placeholderTail {
			ps.add("end of an OAuth placeholder", p[len(p)-placeholderTail:], 0)
		}
	}
}

// bindingName names the service or the custom secret of a binding for a
// pattern name.
func bindingName(b credentials.Binding) string {
	if b.Kit != nil {
		return "the kit credential " + b.Kit.Secret
	}
	if b.Custom {
		return "the custom secret " + b.Service
	}
	return "the " + b.Service + " service"
}

// secretParts returns the values in a stored secret that must not go into
// a template: the tokens of an OAuth record, the parts of an AWS key, or
// the value with no white space at its start and end.
func secretParts(v []byte) []string {
	if oauth.IsToken(v) {
		t, err := oauth.ParseToken(v)
		if err != nil {
			return nil
		}
		return []string{t.AccessToken, t.RefreshToken, t.IDToken}
	}
	v = bytes.TrimSpace(v)
	if len(v) > 0 && v[0] == '{' {
		if a, err := credentials.ParseAWSSecret(v); err == nil {
			return []string{a.AccessKeyID, a.SecretAccessKey, a.SessionToken}
		}
	}
	return []string{string(v)}
}

// placeholderPrefixes returns the fixed start of the placeholders of each
// credential service and of each custom secret. A format whose random
// part is not at its end gives no prefix.
func placeholderPrefixes(custom customStore) []string {
	var out []string
	add := func(format string) {
		p, ok := strings.CutSuffix(format, "%s")
		if !ok && !strings.Contains(format, "%") {
			p, ok = format, true
		}
		if ok && !strings.Contains(p, "%") && len(p) >= minPrefixLen {
			out = append(out, p)
		}
	}
	for _, svc := range credentials.Services() {
		add(svc.PlaceholderFormat)
		for _, f := range svc.VarFormats {
			add(f)
		}
	}
	add(credentials.DefaultCustomPrefix + "%s")
	add(credentials.KitPlaceholderFormat)
	if custom != nil {
		for _, c := range custom.List() {
			add(c.Prefix + "%s")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// saveSteps are the steps of the save pipeline.
type saveSteps struct {
	export func(ctx context.Context, w io.Writer) (backend.ExportStats, error)
	filter func(ctx context.Context, r io.Reader, w io.Writer) (savelayer.Result, error)
	commit func(ctx context.Context, layer io.Reader) (*templates.Template, error)
}

// saveResult is the result of the save pipeline.
type saveResult struct {
	stats     backend.ExportStats
	exportErr error
	// exportStopped tells that the filter stopped the export, so that
	// exportErr is a result of that stop.
	exportStopped bool
	res           savelayer.Result
	filterErr     error
	tpl           *templates.Template
	commitErr     error
}

// runSavePipeline runs the three steps of a save at the same time: the
// export writes the layer of the driver to a pipe, the filter reads it and
// writes the filtered layer to a second pipe, and the commit reads that.
// When a step stops, it closes its pipes with an error, so that the other
// steps stop too. The commit gets the end of its layer only when the
// export and the filter succeeded: with any error, the store never
// records the template, and it removes the part of the layer that it
// wrote. The end of ctx closes both pipes.
func runSavePipeline(ctx context.Context, s saveSteps) saveResult {
	var r saveResult
	exportR, exportW := io.Pipe()
	layerR, layerW := io.Pipe()
	stop := context.AfterFunc(ctx, func() {
		cause := context.Cause(ctx)
		exportR.CloseWithError(cause)
		layerR.CloseWithError(cause)
	})
	defer stop()

	exportDone := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r.stats, r.exportErr = s.export(ctx, exportW)
		// Before the pipe gives the error to the filter, so that the
		// filter sees the end of the export.
		close(exportDone)
		if r.exportErr != nil {
			exportW.CloseWithError(r.exportErr)
		} else {
			_ = exportW.Close()
		}
	}()
	go func() {
		defer wg.Done()
		r.res, r.filterErr = s.filter(ctx, exportR, layerW)
		if r.filterErr != nil {
			select {
			case <-exportDone:
			default:
				r.exportStopped = true
			}
			exportR.CloseWithError(errSaveStep)
		}
		<-exportDone
		switch {
		case r.filterErr != nil:
			layerW.CloseWithError(r.filterErr)
		case r.exportErr != nil:
			layerW.CloseWithError(r.exportErr)
		default:
			_ = layerW.Close()
		}
	}()
	r.tpl, r.commitErr = s.commit(ctx, layerR)
	layerR.CloseWithError(errSaveStep)
	wg.Wait()
	if r.commitErr == nil && (r.exportErr != nil || r.filterErr != nil) {
		// Not possible: the commit reads its layer to the end. Never
		// report a template of a layer that is not complete.
		r.commitErr = errSaveStep
	}
	return r
}

// saveResultError returns the error of a save, or nil when it succeeded.
// The order: secret material, the end of the context, then the first step
// that failed on its own.
func saveResultError(ctx context.Context, name string, sc *savelayer.Scanner, r saveResult) error {
	if len(r.res.Findings) > 0 || r.res.FindingFiles > 0 {
		return findingsError(name, sc, r.res)
	}
	if r.commitErr == nil && r.tpl != nil {
		// The store recorded the template, so the save succeeded, also
		// when the context ended after the commit.
		return nil
	}
	if ctx.Err() != nil {
		return saveContextError(ctx, ctx.Err())
	}
	limitHint := "Exclude large folders with --exclude PATH, or remove files in the sandbox."
	if r.exportErr != nil && !r.exportStopped && !errors.Is(r.exportErr, errSaveStep) {
		msg := saveText(sc, r.exportErr.Error())
		switch {
		case errors.Is(r.exportErr, overlay.ErrLimit):
			return newError(CodeConflict, limitHint, "cannot save sandbox %s: %s", name, msg)
		case errors.Is(r.exportErr, overlay.ErrRedirect):
			return newError(CodeConflict, "", "cannot save sandbox %s: %s", name, msg)
		}
		return newError(CodeInternal, "", "cannot export the changes of sandbox %s: %s", name, msg)
	}
	if r.filterErr != nil && !errors.Is(r.filterErr, errSaveStep) {
		msg := saveText(sc, r.filterErr.Error())
		switch {
		case errors.Is(r.filterErr, savelayer.ErrLimit):
			return newError(CodeConflict, limitHint, "cannot save sandbox %s: %s", name, msg)
		case errors.Is(r.filterErr, savelayer.ErrInvalid):
			return newError(CodeConflict, "", "cannot save sandbox %s: %s", name, msg)
		case isDiskFull(r.filterErr):
			return newError(CodeUnavailable, diskspace.Hint, "cannot save sandbox %s: %s: %s", name, diskspace.Message, msg)
		}
		return newError(CodeInternal, "", "cannot save sandbox %s: %s", name, msg)
	}
	if r.commitErr != nil {
		var xerr *Error
		if errors.As(r.commitErr, &xerr) {
			return xerr
		}
		msg := saveText(sc, r.commitErr.Error())
		if isDiskFull(r.commitErr) {
			return newError(CodeUnavailable, diskspace.Hint, "cannot save sandbox %s: %s: %s", name, diskspace.Message, msg)
		}
		return newError(CodeInternal, "", "cannot save sandbox %s: %s", name, msg)
	}
	return nil
}

// saveContextError returns the error of a save whose context ended. A
// cancel gives errOpCancelled, which runOp shows as a cancel.
func saveContextError(ctx context.Context, err error) error {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errOpCancelled):
		return cause
	case errors.Is(cause, errSaveTimeout):
		return newError(CodeUnavailable, "Exclude large folders with --exclude PATH, then try again.",
			"the template save took longer than %s", defaultSaveTimeout)
	case errors.Is(cause, errPullRemoved):
		return newError(CodeConflict, "", "the template save stopped: %v", errPullRemoved)
	}
	return asError(err, CodeUnavailable)
}

// saveText makes the text of an error safe to show: with no control
// characters, cut to maxErrText, and with no text at all when the scanner
// finds a pattern in it. The text can quote a guest path. The scanner
// reads the text before the cut, so that a cut never shows a part of a
// value.
func saveText(sc *savelayer.Scanner, s string) string {
	if sc != nil && len(sc.Find([]byte(s))) > 0 {
		return "the text of the error has secret material, so it does not show"
	}
	return cleanText(s, maxErrText)
}

// savePath makes a guest path from the layer safe to show. When the
// scanner finds a pattern in the path, the path shows up to the folder
// before the first name with the pattern. The scanner reads the path
// before the cut to maxShownSavePath, so that a cut never shows a part of
// a value.
func savePath(sc *savelayer.Scanner, p string) string {
	dir, hidden := savelayer.HidePath(sc, p)
	if !hidden {
		return cleanText(p, maxShownSavePath)
	}
	return cleanText(dir, maxShownSavePath) + "/" + savelayer.HiddenName
}

// findingsError returns the error of a save whose layer has secret
// material.
func findingsError(name string, sc *savelayer.Scanner, res savelayer.Result) *Error {
	return newError(CodeConflict, "Remove these files in the sandbox, or exclude them with --exclude PATH.",
		"%s", findingsText("the disk of sandbox "+name, sc, res))
}

// findingsText tells which files of an image or a disk have secret
// material. what names the image or the disk. It names at most
// maxShownFindings paths, each with the names of its patterns, and never a
// value.
func findingsText(what string, sc *savelayer.Scanner, res savelayer.Result) string {
	type item struct {
		path   string
		kinds  []string // in the order of the findings
		byKind map[string][]string
	}
	var items []*item
	byPath := map[string]*item{}
	for _, f := range res.Findings {
		p := savePath(sc, f.Path)
		it := byPath[p]
		if it == nil {
			it = &item{path: p, byKind: map[string][]string{}}
			byPath[p] = it
			items = append(items, it)
		}
		if _, ok := it.byKind[f.Kind]; !ok {
			it.kinds = append(it.kinds, f.Kind)
		}
		if !slices.Contains(it.byKind[f.Kind], f.Name) {
			it.byKind[f.Kind] = append(it.byKind[f.Kind], f.Name)
		}
	}
	n := max(res.FindingFiles, int64(len(items)))
	var b strings.Builder
	fmt.Fprintf(&b, "%s has secret material in %d %s: ", what, n, plural(n, "file", "files"))
	shown := min(len(items), maxShownFindings)
	for i, it := range items[:shown] {
		if i > 0 {
			b.WriteString(", ")
		}
		var what []string
		for _, kind := range it.kinds {
			for _, pn := range simplifyFindings(it.byKind[kind]) {
				what = append(what, pn+findingPlace(kind))
			}
		}
		fmt.Fprintf(&b, "%s (%s)", it.path, strings.Join(what, ", "))
	}
	if rest := n - int64(shown); rest > 0 {
		fmt.Fprintf(&b, ", and %d more", rest)
	}
	return cleanText(b.String(), maxFindingsText)
}

// simplifyFindings removes the pattern names that a more exact name of the
// same part of an entry makes unnecessary: the end of a placeholder when
// the whole placeholder is there, and the placeholder of any sandbox when
// a named placeholder is there.
func simplifyFindings(names []string) []string {
	var out []string
	for _, n := range names {
		switch {
		case strings.HasPrefix(n, "end of a placeholder of ") && slices.Contains(names, strings.TrimPrefix(n, "end of a ")):
			continue
		case n == "end of an OAuth placeholder" && slices.Contains(names, "OAuth placeholder"):
			continue
		case n == "placeholder of a sandbox" && slices.ContainsFunc(names, func(o string) bool {
			return o != n && (strings.HasPrefix(o, "placeholder of ") || o == "OAuth placeholder")
		}):
			continue
		}
		out = append(out, n)
	}
	return out
}

// findingPlace tells where in an entry a finding of the kind is.
func findingPlace(kind string) string {
	switch kind {
	case savelayer.FindingName:
		return " in the name"
	case savelayer.FindingLink:
		return " in the link target"
	case savelayer.FindingXattr:
		return " in an extended attribute"
	}
	return ""
}

// droppedWarnings returns the warning about the entries that the export
// skipped and that the filter dropped, or nil when there are none.
func droppedWarnings(sc *savelayer.Scanner, skipped []string, res savelayer.Result) []string {
	n := int64(len(skipped)) + max(res.DroppedCount, int64(len(res.Dropped)))
	if n == 0 {
		return nil
	}
	var shown []string
	for _, p := range append(slices.Clone(skipped), res.Dropped...) {
		if len(shown) >= maxShownDropped {
			break
		}
		shown = append(shown, savePath(sc, p))
	}
	msg := fmt.Sprintf("The template does not have %d %s that a template cannot hold, for example sockets and devices: %s",
		n, plural(n, "entry", "entries"), strings.Join(shown, ", "))
	if int64(len(shown)) < n {
		msg += ", ..."
	}
	return []string{cleanText(msg+".", maxErrText)}
}

// plural returns one when n is 1, else many.
func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// formatSize formats a number of bytes, for example "1.2 GiB".
func formatSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 5; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// saveCounter counts the bytes that the filter reads, and reports the
// count after each saveProgressStep bytes.
type saveCounter struct {
	r      io.Reader
	n      int64
	next   int64
	report func(int64)
}

func (c *saveCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n >= c.next {
		c.report(c.n)
		c.next = c.n + saveProgressStep
	}
	return n, err
}
