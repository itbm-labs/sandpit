package sandbox

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The settings of a sandbox that Update changes, and that only a start
// gives to the guest (Settings). A sandbox that runs keeps the settings of
// its start in Sandbox, because the Git guard, the replay of file events,
// the review and the copies need to know what the guest has now. The new
// settings wait in Sandbox.Pending, and applyPending moves them when the
// sandbox stopped.

const (
	// maxShadowDirs is the number of different shadow folders and files that one
	// sandbox can have in its life (guestproto.MaxBootShadows).
	maxShadowDirs = 64
	// updateWait is the time that Update waits for another operation of
	// the sandbox.
	updateWait = 10 * time.Second
)

// Settings are the settings of a sandbox that a start gives to the guest,
// and that Update can change.
type Settings struct {
	Resources  backend.Resources `json:"resources"`
	Env        map[string]string `json:"env,omitempty"`
	Mounts     []backend.Mount   `json:"mounts"`
	GitDirs    []string          `json:"git_dirs,omitempty"`
	Shadows    []string          `json:"shadows,omitempty"`
	ShadowDirs []string          `json:"shadow_dirs,omitempty"`
	// ShadowFiles are the items of Shadows and ShadowDirs that are files.
	ShadowFiles []string `json:"shadow_files,omitempty"`
	// EnvNames are the names of the variables of Env that are not the same
	// in the run. The values can be private, so clients see only the names.
	EnvNames []string `json:"env_names,omitempty"`
}

// UpdateRequest is the input of Update. A zero value changes nothing.
type UpdateRequest struct {
	// Resources are the new limits. A value of 0 does not change the limit.
	// On a driver with a disk device (backend.DeviceDiskLimit), the disk
	// can only grow. On the other drivers, the disk limit applies at once.
	Resources backend.Resources
	// Env are variables to set, and RemoveEnv are names to remove.
	Env       map[string]string
	RemoveEnv []string
	// AddMounts are extra mounts. A mount at the guest path of an extra
	// mount replaces that mount. RemoveMounts are guest paths of extra
	// mounts. Neither can change the mounts of the workspace.
	AddMounts    []backend.Mount
	RemoveMounts []string
	// AllowSensitive accepts a mount of AddMounts that is the home folder
	// of the user, or that has keys or logins (sensitive.go).
	AllowSensitive bool
	// AddShadows and RemoveShadows are paths in the workspace, as in
	// CreateRequest.Shadows. AddShadows can have patterns, which match the
	// files that the workspace has now. A removed shadow keeps its data.
	AddShadows    []string
	RemoveShadows []string
	// The other settings apply at once. Nil does not change the setting.
	RestartPolicy *RestartPolicy
	IdleTimeout   *time.Duration
	AutoRemove    *bool
	// Labels are labels to set, and RemoveLabels are keys to remove. The
	// other labels stay. CheckLabels checks the result.
	Labels       map[string]string
	RemoveLabels []string
}

// currentSettings returns the settings that sb has now.
func (sb *Sandbox) currentSettings() Settings {
	return Settings{Resources: sb.Resources, Env: sb.Env, Mounts: sb.Mounts, GitDirs: sb.GitDirs,
		Shadows: sb.Shadows, ShadowDirs: sb.ShadowDirs, ShadowFiles: sb.ShadowFiles}
}

// setSettings gives sb the settings s.
func (sb *Sandbox) setSettings(s Settings) {
	sb.Resources, sb.Env, sb.Mounts, sb.GitDirs = s.Resources, s.Env, s.Mounts, s.GitDirs
	sb.Shadows, sb.ShadowDirs, sb.ShadowFiles = s.Shadows, s.ShadowDirs, s.ShadowFiles
	if sb.Mounts == nil {
		sb.Mounts = []backend.Mount{}
	}
}

// applyPending gives sb the settings that wait for a start.
func (sb *Sandbox) applyPending() {
	if sb.Pending != nil {
		sb.setSettings(*sb.Pending)
		sb.Pending = nil
	}
}

func (s Settings) clone() Settings {
	s.Env = maps.Clone(s.Env)
	s.Mounts = slices.Clone(s.Mounts)
	s.GitDirs = slices.Clone(s.GitDirs)
	s.Shadows = slices.Clone(s.Shadows)
	s.ShadowDirs = slices.Clone(s.ShadowDirs)
	s.ShadowFiles = slices.Clone(s.ShadowFiles)
	s.EnvNames = slices.Clone(s.EnvNames)
	return s
}

// same tells if a guest gets the same from s and t.
func (s Settings) same(t Settings) bool {
	return s.Resources == t.Resources && maps.Equal(s.Env, t.Env) && slices.Equal(s.Mounts, t.Mounts) &&
		slices.Equal(s.Shadows, t.Shadows) && slices.Equal(s.shadowFiles(), t.shadowFiles())
}

// check checks the settings of a state file.
func (s Settings) check() error {
	for _, m := range s.Mounts {
		if !filepath.IsAbs(m.Source) || !isAbsClean(m.Destination) {
			return errors.New("a mount has a path that is not absolute")
		}
	}
	for _, p := range slices.Concat(s.Shadows, s.ShadowDirs) {
		if !isAbsClean(p) {
			return errors.New("a shadow folder has a path that is not absolute")
		}
	}
	for _, p := range s.Shadows {
		if !slices.Contains(s.shadowDirs(), p) {
			return errors.New("a shadow folder has no folder number")
		}
	}
	for _, p := range s.ShadowFiles {
		if !slices.Contains(s.shadowDirs(), p) {
			return errors.New("a shadow file is not in the list of the shadows")
		}
	}
	for _, d := range s.GitDirs {
		if !filepath.IsAbs(d) {
			return errors.New("a Git folder has a path that is not absolute")
		}
	}
	if s.Resources.CPUs < 0 || s.Resources.MemoryBytes < 0 || s.Resources.DiskBytes < 0 {
		return errors.New("negative resource limits")
	}
	return nil
}

// baseMounts returns the number of mounts at the start of sb.Mounts that
// come from the workspace: the workspace, and the main Git folder of a
// linked worktree. Update never changes them.
func baseMounts(sb *Sandbox) int {
	switch {
	case !hasWorkspace(sb.Mode) || len(sb.Mounts) == 0:
		return 0
	case sb.BaseMounts > 0:
		return sb.BaseMounts
	case len(sb.Mounts) > 1 && gitDirMount(sb, sb.Mounts[1]):
		// The state file of an older daemon.
		return 2
	}
	return 1
}

// shadowDirs returns the guest paths of the folders shadow/<n>, by n.
func (s Settings) shadowDirs() []string {
	if s.ShadowDirs != nil {
		return s.ShadowDirs
	}
	return s.Shadows
}

// isShadowFile tells if the shadow at the guest path p is or was a file.
func (s Settings) isShadowFile(p string) bool { return slices.Contains(s.ShadowFiles, p) }

// shadowFiles returns the items of Shadows that are files.
func (s Settings) shadowFiles() []string { return ShadowFilesOf(s.Shadows, s.ShadowFiles) }

// ShadowFilesOf returns the items of shadows that are files. files is
// ShadowFiles of the sandbox or of the settings, and can have more paths.
func ShadowFilesOf(shadows, files []string) []string {
	return slices.DeleteFunc(slices.Clone(shadows), func(p string) bool { return !slices.Contains(files, p) })
}

// shadowIndex returns the number of the shadow at the guest path p.
func (sb *Sandbox) shadowIndex(p string) int {
	return slices.Index(sb.currentSettings().shadowDirs(), p)
}

// updateSettings changes the settings of a sandbox (Manager.Update).
func (m *manager) updateSettings(ctx context.Context, key string, req UpdateRequest) (*Sandbox, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	lctx, cancel := context.WithTimeout(ctx, updateWait)
	defer cancel()
	sb, _ := m.snapshot(e)
	if err := lockEntry(lctx, e); err != nil {
		if ctx.Err() != nil {
			return nil, asError(ctx.Err(), CodeUnavailable)
		}
		return nil, newError(CodeConflict, "Wait for its end, then try again.", "another operation changes sandbox %s", sb.Name)
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, xerr
	}
	sb, _ = m.snapshot(e)
	switch {
	case sb.Helper != nil:
		return nil, newError(CodeConflict, "Change the MCP server in place of its sandbox. Run: sandpit mcp --help", "sandbox %s runs an MCP server, and the daemon manages it", sb.Name)
	case sb.Builder != nil:
		return nil, newError(CodeConflict, "", "sandbox %s builds images, and the daemon manages its settings", sb.Name)
	case sb.State == StateRemoving:
		return nil, newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	case sb.State == StateCreating:
		return nil, newError(CodeConflict, "Wait for the create, then try again.", "sandbox %s is not created yet", sb.Name)
	case sb.Repair != "" && sb.Repair != RepairRecreate:
		// A recreate uses the settings of the sandbox. The other repairs
		// do not.
		return nil, checkRepair(sb)
	}
	policy, idle, remove := sb.RestartPolicy, sb.IdleTimeout, sb.AutoRemove
	if req.RestartPolicy != nil {
		policy = *req.RestartPolicy
	}
	if req.IdleTimeout != nil {
		idle = *req.IdleTimeout
	}
	if req.AutoRemove != nil {
		remove = *req.AutoRemove
	}
	if xerr := checkLifecycle(policy, idle, remove); xerr != nil {
		return nil, xerr
	}
	labels, xerr := newLabels(sb.Labels, req)
	if xerr != nil {
		return nil, xerr
	}
	next, warnings, xerr := m.newSettings(ctx, e, sb, req)
	if xerr != nil {
		return nil, xerr
	}
	runs := m.keepsSettings(ctx, e)
	drv := m.drivers[sb.Backend]
	liveDisk := drv != nil && !deviceDiskLimit(drv)
	m.mu.Lock()
	s := e.sb
	old := *s
	s.RestartPolicy, s.IdleTimeout, s.AutoRemove = normalPolicy(policy), idle, remove
	s.Labels = labels
	if liveDisk && s.Resources.DiskBytes != next.Resources.DiskBytes {
		// diskLoop reads the limit at each check. newSettings refused a
		// limit below the use, so no margin is necessary.
		s.Resources.DiskBytes, s.DiskStop = next.Resources.DiskBytes, 0
	}
	switch now := s.currentSettings(); {
	case !runs:
		s.setSettings(next)
		s.Pending = nil
	case now.same(next):
		// The user took the change back. The folders of new shadow
		// folders do not exist, so their numbers are free again.
		s.Pending = nil
	default:
		next.EnvNames = changedNames(now.Env, next.Env)
		s.Pending = &next
	}
	m.mu.Unlock()
	if err := m.save(e); err != nil {
		// The next daemon would not know the settings, so the update fails
		// and changes nothing.
		m.mu.Lock()
		s.RestartPolicy, s.IdleTimeout, s.AutoRemove = old.RestartPolicy, old.IdleTimeout, old.AutoRemove
		s.Labels = old.Labels
		s.DiskStop, s.Pending = old.DiskStop, old.Pending
		s.setSettings(old.currentSettings())
		m.mu.Unlock()
		return nil, errStateWrite(sb.Name, err)
	}
	sb, _ = m.snapshot(e)
	m.log.Info("the settings of a sandbox changed", "sandbox", sb.Name, "restart_needed", sb.Pending != nil)
	// A client that shows the sandbox reads it again.
	m.publishState(sb.ID, sb.Name, string(sb.State), sb.Error)
	sb, err := m.get(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	sb.Warnings = append(sb.Warnings, warnings...)
	return sb, nil
}

// keepsSettings tells if a guest can run with the settings that the sandbox of
// e has now, so that an update must wait for a start. A sandbox with the state
// error can have a guest too, for example when the driver plug-in of the
// sandbox does not run. The caller holds the operation lock.
func (m *manager) keepsSettings(ctx context.Context, e *entry) bool {
	m.mu.Lock()
	id, state, rt, drv := e.sb.ID, e.sb.State, e.rt, m.drivers[e.sb.Backend]
	m.mu.Unlock()
	switch {
	case rt != nil, state == StateRunning:
		return true
	case state != StateError:
		return false
	case drv == nil:
		return true
	}
	st, err := drv.Status(ctx, id)
	return err != nil || st.State == backend.StateRunning
}

// newLabels returns the labels of a sandbox with the labels have after req.
func newLabels(have map[string]string, req UpdateRequest) (map[string]string, *Error) {
	if len(req.Labels)+len(req.RemoveLabels) == 0 {
		return have, nil
	}
	for _, k := range reservedLabels {
		if _, ok := req.Labels[k]; ok || slices.Contains(req.RemoveLabels, k) {
			return nil, errReservedLabel(k)
		}
	}
	next := map[string]string{}
	maps.Copy(next, have)
	for _, k := range req.RemoveLabels {
		if _, ok := req.Labels[k]; ok {
			return nil, errInvalid("", "the label %q is to set and to remove", cleanText(k, 64))
		}
		delete(next, k)
	}
	maps.Copy(next, req.Labels)
	return checkLabels(next)
}

// changedNames returns the names of the variables that are not the same in
// a and b, sorted.
func changedNames(a, b map[string]string) []string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok || v != w {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// newSettings returns the settings of sb after req. It starts from the
// settings that wait for a start, so that two updates of a running sandbox
// add up. It also returns warnings for the user. The caller holds the operation
// lock.
func (m *manager) newSettings(ctx context.Context, e *entry, sb *Sandbox, req UpdateRequest) (Settings, []string, *Error) {
	next := sb.currentSettings()
	if sb.Pending != nil {
		next = *sb.Pending
	}
	next = next.clone()
	next.EnvNames = nil
	drv := m.drivers[sb.Backend]
	if xerr := m.newResources(ctx, e, sb, &next, req.Resources, drv); xerr != nil {
		return next, nil, xerr
	}
	if xerr := newEnv(&next, req); xerr != nil {
		return next, nil, xerr
	}
	files := len(req.AddMounts)+len(req.RemoveMounts)+len(req.AddShadows)+len(req.RemoveShadows) > 0
	if files && sb.Kit != nil {
		return next, nil, newError(CodeConflict, "Remove the sandbox (sandpit rm "+sb.Name+") and make it again with the mounts.",
			"the mounts and the shadow folders of sandbox %s cannot change, because it has kits", sb.Name)
	}
	if xerr := m.newMounts(sb, &next, req); xerr != nil {
		return next, nil, xerr
	}
	warnings, xerr := newShadows(ctx, sb, &next, req)
	if xerr != nil {
		return next, nil, xerr
	}
	if files {
		if sb.Backend == backendOpenVMM {
			if xerr := checkOpenVMMMounts(next.Mounts); xerr != nil {
				return next, nil, xerr
			}
		}
		if drv != nil && usesBaseDisk(drv) && (sb.Docker == nil || *sb.Docker) {
			if xerr := checkDockerDir(next.Mounts, next.Shadows); xerr != nil {
				return next, nil, xerr
			}
		}
	}
	return next, warnings, nil
}

// newResources changes the resources of next to the values of want that are
// not 0.
func (m *manager) newResources(ctx context.Context, e *entry, sb *Sandbox, next *Settings, want backend.Resources, drv backend.Driver) *Error {
	if want == (backend.Resources{}) {
		return nil
	}
	// The checks of a create, for the new values only: a value of the
	// sandbox can be from a host with more CPUs.
	if _, xerr := resolveResources(want, m.settings()); xerr != nil {
		return xerr
	}
	if want.CPUs > 0 {
		next.Resources.CPUs = want.CPUs
	}
	if want.MemoryBytes > 0 {
		next.Resources.MemoryBytes = want.MemoryBytes
	}
	if want.DiskBytes <= 0 || want.DiskBytes == next.Resources.DiskBytes {
		return nil
	}
	if drv == nil {
		return newError(CodeUnavailable, "Run: sandpit doctor", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	if deviceDiskLimit(drv) {
		if now := sb.Resources.DiskBytes; want.DiskBytes < now {
			return errInvalid("Give a size above "+termtext.Size(now)+". To get a smaller disk, make a new sandbox.",
				"the disk of sandbox %s cannot get smaller on the %s backend", sb.Name, sb.Backend)
		}
		if g, ok := drv.(backend.DiskGrower); !ok || !g.GrowsDisk() {
			return newError(CodeNotImplemented, "Make a new sandbox with a larger --disk.", "the %s backend cannot change the disk of a sandbox", sb.Backend)
		}
	} else {
		mctx, cancel := context.WithTimeout(ctx, usageWait)
		n := m.measure(mctx, e, drv, sb.ID)
		cancel()
		if n > want.DiskBytes {
			return errInvalid("Give a larger size, or delete files in the sandbox first.",
				"the disk of sandbox %s uses %s, more than the new limit of %s", sb.Name, termtext.Size(n), termtext.Size(want.DiskBytes))
		}
	}
	next.Resources.DiskBytes = want.DiskBytes
	return nil
}

// newEnv changes the user environment of next.
func newEnv(next *Settings, req UpdateRequest) *Error {
	for _, k := range req.RemoveEnv {
		if _, ok := next.Env[k]; !ok {
			return errInvalid("Give the name of a variable that --env set.", "the sandbox has no environment variable %q", cleanText(k, 64))
		}
		if _, ok := req.Env[k]; ok {
			return errInvalid("", "the environment variable %s is to set and to remove", k)
		}
		delete(next.Env, k)
	}
	if len(req.Env) == 0 {
		return nil
	}
	if next.Env == nil {
		next.Env = map[string]string{}
	}
	maps.Copy(next.Env, req.Env)
	_, xerr := checkEnv(next.Env)
	return xerr
}

// newMounts changes the extra mounts of next, and the Git folders that the
// Git guard watches.
func (m *manager) newMounts(sb *Sandbox, next *Settings, req UpdateRequest) *Error {
	if len(req.AddMounts)+len(req.RemoveMounts) == 0 {
		return nil
	}
	n := baseMounts(sb)
	base, extra := next.Mounts[:n:n], slices.Clone(next.Mounts[n:])
	at := func(list []backend.Mount, dst string) int {
		return slices.IndexFunc(list, func(mt backend.Mount) bool { return mt.Destination == dst })
	}
	_, home, _, _ := m.agentIdentity(sb)
	for _, dst := range req.RemoveMounts {
		c := cleanGuestPath(dst)
		if rest, ok := strings.CutPrefix(c, "~/"); ok {
			c = home + "/" + rest
		}
		if at(base, c) >= 0 {
			return errInvalid("Only the mounts that --mount or a second PATH added can go. To use another workspace, make another sandbox.",
				"the mount at %s is part of the workspace of sandbox %s", c, sb.Name)
		}
		i := at(extra, c)
		if i < 0 {
			return errInvalid("Give the path in the sandbox of an extra mount. To see the mounts, run: sandpit inspect "+sb.Name, "sandbox %s has no mount at %q", sb.Name, cleanText(dst, 256))
		}
		extra = slices.Delete(extra, i, i+1)
	}
	add, xerr := m.checkMounts(req.AddMounts, home)
	if xerr != nil {
		return xerr
	}
	if xerr := m.checkSensitive(CreateRequest{AllowSensitive: req.AllowSensitive}, "", add); xerr != nil {
		return xerr
	}
	if sb.Mode == ModeReview {
		if xerr := checkReviewMounts(add); xerr != nil {
			return xerr
		}
	}
	for i, mt := range add {
		if at(base, mt.Destination) >= 0 || at(add[:i], mt.Destination) >= 0 {
			return errInvalid("Give each mount its own guest path.", "mount %d: another mount has the guest path %s", i+1, mt.Destination)
		}
		if j := at(extra, mt.Destination); j >= 0 {
			extra[j] = mt
		} else {
			extra = append(extra, mt)
		}
	}
	if len(extra) > maxMounts {
		return errInvalid("Remove a mount first.", "too many mounts: %d (the limit is %d)", len(extra), maxMounts)
	}
	next.Mounts = slices.Concat(base, extra)
	if sb.Mode == ModeReview {
		// The guest cannot change a Git folder of the host.
		return nil
	}
	// The Git folders of the mounts that go, go too.
	next.GitDirs = slices.DeleteFunc(next.GitDirs, func(d string) bool { return !inMounts(d, next.Mounts) })
	next.GitDirs = extraGitDirs(next.GitDirs, next.Mounts, add)
	return nil
}

// cleanGuestPath returns p with no slash at its end.
func cleanGuestPath(p string) string {
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// newShadows changes the shadow folders and files of next. It returns
// warnings for the user.
func newShadows(ctx context.Context, sb *Sandbox, next *Settings, req UpdateRequest) (warnings []string, xerr *Error) {
	if len(req.AddShadows)+len(req.RemoveShadows) == 0 {
		return nil, nil
	}
	if sb.Mode != ModeDirect && sb.Mode != ModeReview || len(sb.Mounts) == 0 {
		return nil, errInvalid("Shadow folders and files work only in the modes direct and review.", "a sandbox in %s mode cannot have shadow folders", sb.Mode)
	}
	ws := workspace.Info{Path: sb.Workspace, RealPath: sb.Mounts[0].Source}
	// The numbers of the folders and files before the change.
	dirs := slices.Clone(next.shadowDirs())
	for _, s := range req.RemoveShadows {
		// The host does not tell the type of a shadow that goes.
		p, xerr := shadowGuestPath(strings.TrimSuffix(s, shadowFileSuffix), ws)
		if xerr != nil {
			return nil, xerr
		}
		i := slices.Index(next.Shadows, p)
		if i < 0 {
			return nil, errInvalid("To see the shadow folders and files, run: sandpit inspect "+sb.Name, "sandbox %s has no shadow folder or file %s", sb.Name, p)
		}
		next.Shadows = slices.Delete(next.Shadows, i, i+1)
	}
	paths, patterns, xerr := splitShadows(req.AddShadows, ws)
	if xerr != nil {
		return nil, xerr
	}
	add, xerr := resolveShadows(paths, ws)
	if xerr != nil {
		return nil, xerr
	}
	// The shadows after the change. The patterns do not search the shadows that
	// the sandbox has.
	all := shadowSet{paths: slices.Clone(add.paths), files: slices.Clone(add.files)}
	for _, p := range next.Shadows {
		if !slices.Contains(all.paths, p) {
			all.paths = append(all.paths, p)
			if next.isShadowFile(p) {
				all.files = append(all.files, p)
			}
		}
	}
	for _, p := range add.paths {
		// The host has no such path, and the request does not tell the type:
		// the type of a shadow that the sandbox has or had stays.
		if !next.isShadowFile(p) || slices.Contains(add.files, p) {
			continue
		}
		rel := strings.TrimPrefix(p, guestPath(ws.Path)+"/")
		if _, err := os.Lstat(filepath.Join(shadowBase(ws), filepath.FromSlash(rel))); err != nil {
			all.files = append(all.files, p)
		}
	}
	if warnings, xerr = all.addMatches(ctx, patterns, ws); xerr != nil {
		return nil, xerr
	}
	if len(all.paths) > maxShadows {
		return nil, errInvalid("", "too many shadow paths: %d (the limit is %d)", len(all.paths), maxShadows)
	}
	if xerr := all.sort(); xerr != nil {
		return nil, xerr
	}
	// Each shadow keeps the number that it has or had.
	for _, p := range all.paths {
		file := slices.Contains(all.files, p)
		i := slices.Index(dirs, p)
		if i >= 0 && file != next.isShadowFile(p) {
			// The data on the disk has the other type.
			dirs[i], i = oldShadowPath(i), -1
		}
		if i < 0 {
			dirs = append(dirs, p)
		}
		if file && !next.isShadowFile(p) {
			next.ShadowFiles = append(next.ShadowFiles, p)
		} else if !file {
			next.ShadowFiles = slices.DeleteFunc(next.ShadowFiles, func(f string) bool { return f == p })
		}
	}
	if len(dirs) > maxShadowDirs {
		return nil, errInvalid("Make a new sandbox with these shadow paths.", "sandbox %s had %d different shadow folders and files, and the limit is %d", sb.Name, len(dirs), maxShadowDirs)
	}
	next.Shadows, next.ShadowDirs = all.paths, dirs
	return warnings, nil
}

// oldShadowPath is the path in Settings.ShadowDirs of a folder or file
// shadow/<i> that no shadow can use any more. No workspace can be there.
func oldShadowPath(i int) string { return "/run/sandbox/old-shadow/" + strconv.Itoa(i) }

// exportShadowDirs returns Sandbox.ShadowDirs for a manifest. A manifest does
// not tell the type of a removed shadow, so its file does not come back on the
// other host.
func exportShadowDirs(sb *Sandbox) []string {
	dirs := slices.Clone(sb.ShadowDirs)
	for i, p := range dirs {
		if sb.isShadowFile(p) && !slices.Contains(sb.Shadows, p) {
			dirs[i] = oldShadowPath(i)
		}
	}
	return dirs
}

// inMounts tells if the real path p is in the source of one of mounts.
func inMounts(p string, mounts []backend.Mount) bool {
	return slices.ContainsFunc(mounts, func(mt backend.Mount) bool { return within(p, mt.Source) })
}
