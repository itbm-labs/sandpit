package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Package caches.
//
// A package cache keeps the downloads of a package manager on the host, so
// that a new sandbox does not get them again. It is off until the user asks
// for it at create (CreateRequest.Caches). It is one folder of the host that
// more than one sandbox mounts read-write:
//
//	PackageCachesDir()/<key>/<name>/<part>/
//
// The record of the cache is the file <name>.json next to its folder.
//
//   - <key> comes from the scope of the cache (newPackageCaches). In the
//     scope project, all sandboxes of one repository share the cache. In the
//     scope all, each sandbox with this scope shares it.
//   - <name> is the package manager, for example npm (cacheKinds).
//   - <part> is one folder that the package manager uses. A cache has only
//     the folders with downloads and build results. The folders with
//     settings, tokens and installed programs stay in the sandbox.
//
// A sandbox can change the files of a cache, and another sandbox then uses
// them. So a sandbox can attack each sandbox that shares its cache. This is
// why the scope is one project by default. The host never uses the files.
//
// The locks of the package managers do not work between two sandboxes: the
// kernel of each guest keeps them. npm, pip, uv and Go write a new file and
// then rename it, so they need no lock. The other caches have
// cacheKind.single: only one running sandbox gets the cache, and the others
// start without it (PackageCaches.Skipped).
//
// A cache never stops a start: a cache that the daemon cannot mount goes to
// PackageCaches.Skipped with the reason.
//
// The guest writes the folders, so they are untrusted. The daemon reads them
// only through os.Root, and deletes them as it deletes a kit volume.

// CacheScope tells which sandboxes share a package cache.
type CacheScope string

// Cache scopes.
const (
	// CacheScopeProject shares a cache between the sandboxes of one
	// project: a Git repository with its linked worktrees, or a folder.
	CacheScopeProject CacheScope = "project"
	// CacheScopeAll shares a cache between all sandboxes with this scope.
	CacheScopeAll CacheScope = "all"
)

// cachePart is one folder of a package cache.
type cachePart struct {
	// name is the name of the folder on the host.
	name string
	// dir returns the folder of the package manager in the guest. env gives
	// the environment of the guest.
	dir func(env func(string) string, home string) string
}

// cacheKind is the cache of one package manager.
type cacheKind struct {
	name string
	// single tells that only one running sandbox can use the cache.
	single bool
	parts  []cachePart
}

// cacheKinds are the package caches, in the sequence of the documentation.
var cacheKinds = []cacheKind{
	{name: "npm", parts: []cachePart{
		// _npx next to it has installed programs, so it stays out.
		{"cacache", func(env func(string) string, home string) string {
			return path.Join(firstText(env("npm_config_cache"), env("NPM_CONFIG_CACHE"), home+"/.npm"), "_cacache")
		}},
	}},
	{name: "pip", parts: []cachePart{
		{"cache", func(env func(string) string, home string) string {
			return firstText(env("PIP_CACHE_DIR"), userCache(env, home)+"/pip")
		}},
	}},
	{name: "uv", parts: []cachePart{
		{"cache", func(env func(string) string, home string) string {
			return firstText(env("UV_CACHE_DIR"), userCache(env, home)+"/uv")
		}},
	}},
	{name: "go", parts: []cachePart{
		// Only the downloads of the module cache: Go needs its lock when
		// it unpacks a module next to them.
		{"mod", func(env func(string) string, home string) string {
			gopath, _, _ := strings.Cut(env("GOPATH"), ":")
			return path.Join(firstText(env("GOMODCACHE"), path.Join(firstText(gopath, home+"/go"), "pkg/mod")), "cache/download")
		}},
		{"build", func(env func(string) string, home string) string {
			return firstText(env("GOCACHE"), userCache(env, home)+"/go-build")
		}},
	}},
	{name: "cargo", single: true, parts: []cachePart{
		// CARGO_HOME also has credentials.toml and bin.
		{"registry", func(env func(string) string, home string) string {
			return path.Join(firstText(env("CARGO_HOME"), home+"/.cargo"), "registry")
		}},
		{"git", func(env func(string) string, home string) string {
			return path.Join(firstText(env("CARGO_HOME"), home+"/.cargo"), "git")
		}},
	}},
	{name: "maven", single: true, parts: []cachePart{
		// ~/.m2 also has settings.xml, which can have passwords.
		{"repository", func(_ func(string) string, home string) string { return home + "/.m2/repository" }},
	}},
	{name: "gradle", single: true, parts: []cachePart{
		// The Gradle home also has gradle.properties and init.d.
		{"caches", func(env func(string) string, home string) string {
			return path.Join(firstText(env("GRADLE_USER_HOME"), home+"/.gradle"), "caches")
		}},
		{"wrapper", func(env func(string) string, home string) string {
			return path.Join(firstText(env("GRADLE_USER_HOME"), home+"/.gradle"), "wrapper")
		}},
	}},
}

// PackageCacheNames returns the names of the package caches.
func PackageCacheNames() []string {
	out := make([]string, 0, len(cacheKinds))
	for _, k := range cacheKinds {
		out = append(out, k.name)
	}
	return out
}

// firstText returns the first text that is not empty.
func firstText(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return ""
}

// userCache returns the cache folder of the agent user.
func userCache(env func(string) string, home string) string {
	return firstText(env("XDG_CACHE_HOME"), home+"/.cache")
}

func cacheKindOf(name string) (cacheKind, bool) {
	i := slices.IndexFunc(cacheKinds, func(k cacheKind) bool { return k.name == name })
	if i < 0 {
		return cacheKind{}, false
	}
	return cacheKinds[i], true
}

// PackageCaches are the package caches of a sandbox. The create sets them,
// and each start sets Mounted and Skipped.
type PackageCaches struct {
	// Names are the names of the caches, in the sequence of cacheKinds.
	Names []string   `json:"names"`
	Scope CacheScope `json:"scope"`
	// Project is the host folder of the project in the scope project.
	Project string `json:"project,omitempty"`
	// Key is the folder of the caches in paths.PackageCachesDir.
	Key string `json:"key"`
	// Mounted are the caches of the current or the last start.
	Mounted []string `json:"mounted,omitempty"`
	// Skipped are the caches that this start could not give.
	Skipped []SkippedCache `json:"skipped,omitempty"`
}

// SkippedCache is a package cache that a start did not mount.
type SkippedCache struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

func (c *PackageCaches) clone() *PackageCaches {
	if c == nil {
		return nil
	}
	n := *c
	n.Names, n.Mounted, n.Skipped = slices.Clone(c.Names), slices.Clone(c.Mounted), slices.Clone(c.Skipped)
	return &n
}

// Warnings returns a text for the user for each skipped cache.
func (c *PackageCaches) Warnings() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, s := range c.Skipped {
		out = append(out, fmt.Sprintf("The sandbox started without the package cache %s: %s", s.Name, s.Reason))
	}
	return out
}

// PackageCache is a package cache on the host.
type PackageCache struct {
	// ID is the name and the key: "npm-0123456789abcdef".
	ID   string
	Name string
	// Scope and Project are as in PackageCaches.
	Scope   CacheScope
	Project string
	// Bytes is the size of the files, or -1 when it is not known.
	Bytes     int64
	CreatedAt time.Time
	// UsedAt is the time of the last start of a sandbox with the cache.
	UsedAt time.Time
	// Sandboxes are the names of the sandboxes that have the cache.
	Sandboxes []string
	// InUse tells that a running sandbox uses the cache.
	InUse bool
}

const (
	// cacheRecordVersion is the version of a cache record.
	cacheRecordVersion = 1
	// maxCacheEntries is the largest number of entries that the daemon
	// reads to get the size of a cache.
	maxCacheEntries = 3_000_000
	// cacheListHint is the hint of an unknown cache.
	cacheListHint = "List the package caches with: sandpit cache ls"
)

// cacheMu serialises the changes of the package caches of all managers of
// the process: a start chooses and makes its caches, and a removal checks
// the use and takes the folder away, each in one step. Take it before
// manager.mu.
var cacheMu sync.Mutex

// cacheRecord is the record of a package cache.
type cacheRecord struct {
	Version   int        `json:"version"`
	Name      string     `json:"name"`
	Scope     CacheScope `json:"scope"`
	Project   string     `json:"project,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UsedAt    time.Time  `json:"used_at"`
}

func (r *cacheRecord) check(name string) error {
	switch {
	case r.Version != cacheRecordVersion:
		return fmt.Errorf("version %d", r.Version)
	case r.Name != name:
		return errors.New("the name does not match the file")
	case r.Scope != CacheScopeProject && r.Scope != CacheScopeAll:
		return errors.New("the scope is not valid")
	case len(r.Project) > maxStoragePath || !plainRecordText(r.Project):
		return errors.New("the project is not valid")
	}
	return nil
}

// checkCacheNames checks the caches and the scope of a create request, and
// returns the names in the sequence of cacheKinds, each one time.
func checkCacheNames(names []string, scope CacheScope) ([]string, CacheScope, *Error) {
	if len(names) == 0 {
		if scope != "" {
			return nil, "", errInvalid("Give at least one cache with --cache.", "a cache scope needs a package cache")
		}
		return nil, "", nil
	}
	for _, n := range names {
		if _, ok := cacheKindOf(n); !ok {
			return nil, "", errInvalid("Use one of: "+strings.Join(PackageCacheNames(), ", "), "unknown package cache %q", cleanText(n, 80))
		}
	}
	switch scope {
	case "":
		scope = CacheScopeProject
	case CacheScopeProject, CacheScopeAll:
	default:
		return nil, "", errInvalid("Use project or all.", "unknown cache scope %q", cleanText(string(scope), 80))
	}
	out := PackageCacheNames()
	return slices.DeleteFunc(out, func(n string) bool { return !slices.Contains(names, n) }), scope, nil
}

// cacheProject returns the folder that names the project of a workspace: the
// main work tree of a linked worktree, else the workspace itself. The files
// that make a linked worktree are in the workspace, so a sandbox can change
// them. trustedCommonDir accepts only a real one: a sandbox must not get the
// caches of another project.
func cacheProject(ws workspace.Info) string {
	common, ok := trustedCommonDir(ws)
	if !ok || common == "" {
		return ws.RealPath
	}
	real, err := realpath.Eval(common)
	if err != nil {
		return ws.RealPath
	}
	if filepath.Base(real) == ".git" {
		return filepath.Dir(real)
	}
	return real
}

// newPackageCaches returns the caches names of the new sandbox sb, or nil
// for no names.
func (m *manager) newPackageCaches(sb *Sandbox, names []string, scope CacheScope, ws workspace.Info) *PackageCaches {
	if len(names) == 0 {
		return nil
	}
	c := &PackageCaches{Names: names, Scope: scope}
	text := string(scope)
	if scope == CacheScopeProject {
		c.Project = cacheProject(ws)
		text += "\x00" + c.Project
	}
	if m.uid == 0 {
		// The agents of a root daemon can have different users, and one
		// cannot change the files of the other.
		uid, _ := m.cacheOwner(sb)
		text += fmt.Sprintf("\x00uid=%d", uid)
	}
	c.Key = shortHash(text)
	return c
}

// cacheOwner returns the owner of the cache folders of sb for a root
// daemon: the agent user.
func (m *manager) cacheOwner(sb *Sandbox) (uid, gid int) {
	user, _, uid, gid := m.agentIdentity(sb)
	if user != "root" && uid == 0 {
		return guestproto.DefaultAgentUID, guestproto.DefaultAgentGID
	}
	return uid, gid
}

// checkReuseCaches checks the caches of a create request against the sandbox
// that the request finds.
func checkReuseCaches(sb *Sandbox, names []string, scope CacheScope) *Error {
	if len(names) == 0 || sb.Caches != nil && slices.Equal(sb.Caches.Names, names) && sb.Caches.Scope == scope {
		return nil
	}
	return newError(CodeConflict,
		"The package caches are fixed at create. Remove the sandbox (sandpit rm "+sb.Name+") and make it again, or give another name.",
		"sandbox %s exists with other package caches", sb.Name)
}

// mountPackageCaches adds the package caches of the sandbox e to the spec of
// a start, and records them as in use. The state of the sandbox is
// StateStarting. The caller holds the operation lock.
func (m *manager) mountPackageCaches(e *entry, spec *backend.Spec) {
	sb, _ := m.snapshot(e)
	if sb.Caches == nil {
		return
	}
	c := sb.Caches
	c.Mounted, c.Skipped = nil, nil
	cacheMu.Lock()
	defer cacheMu.Unlock()
	busy := m.cachesInUse(c.Key, e)
	env := guestEnvLookup(spec)
	for _, name := range c.Names {
		mounts, reason := m.packageCacheMounts(sb, spec, name, env, busy[name])
		if reason != "" {
			c.Skipped = append(c.Skipped, SkippedCache{Name: name, Reason: reason})
			m.log.Warn("a sandbox starts without a package cache", "sandbox", sb.Name, "cache", name, "reason", reason)
			continue
		}
		c.Mounted = append(c.Mounted, name)
		spec.Mounts = append(spec.Mounts, mounts...)
		for _, mt := range mounts {
			spec.Guest.MountParents = append(spec.Guest.MountParents, mt.Destination)
		}
		if name == "uv" && env("UV_LINK_MODE") == "" {
			// uv cannot make a hard link from the cache to a virtual
			// environment on another file system, and warns each time.
			spec.Guest.Env["UV_LINK_MODE"] = "copy"
		}
	}
	m.update(e, func(s *Sandbox) { s.Caches = c })
}

// guestEnvLookup returns the environment of the agent: the image
// environment, then the environment of the guest configuration.
func guestEnvLookup(spec *backend.Spec) func(string) string {
	return func(k string) string {
		if v, ok := spec.Guest.Env[k]; ok {
			return v
		}
		for _, kv := range spec.Image.Env {
			if n, v, _ := strings.Cut(kv, "="); n == k {
				return v
			}
		}
		return ""
	}
}

// cachesInUse returns the caches of the key that a sandbox other than not
// uses now, with the name of that sandbox.
func (m *manager) cachesInUse(key string, not *entry) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for _, e := range m.byID {
		c := e.sb.Caches
		if e == not || e.gone || c == nil || c.Key != key {
			continue
		}
		switch e.sb.State {
		case StateStarting, StateRunning, StateStopping:
			for _, n := range c.Mounted {
				if old, ok := out[n]; !ok || e.sb.Name < old {
					out[n] = e.sb.Name
				}
			}
		}
	}
	return out
}

// packageCacheMounts makes the folders of the cache name, and returns its
// mounts, or the reason why the sandbox cannot have it. user is the sandbox
// that uses the cache now, or empty. The caller holds cacheMu.
func (m *manager) packageCacheMounts(sb *Sandbox, spec *backend.Spec, name string, env func(string) string, user string) ([]backend.Mount, string) {
	kind, ok := cacheKindOf(name)
	if !ok {
		return nil, "this version of Sandpit does not have this cache."
	}
	if kind.single && user != "" {
		return nil, fmt.Sprintf("only one running sandbox can use it, and sandbox %s uses it now. The downloads go to the disk of this sandbox.", user)
	}
	if usesBaseDisk(m.drivers[sb.Backend]) && len(spec.Mounts)+len(kind.parts) > guestproto.MaxBootShares {
		return nil, fmt.Sprintf("the sandbox has too many mounts; the %s backend shares at most %d folders.", sb.Backend, guestproto.MaxBootShares)
	}
	dir := filepath.Join(m.paths.PackageCachesDir(), sb.Caches.Key)
	var mounts []backend.Mount
	for _, p := range kind.parts {
		dst := path.Clean(p.dir(env, spec.Guest.AgentHome))
		if reason := cachePathProblem(spec, dst); reason != "" {
			return nil, reason
		}
		mounts = append(mounts, backend.Mount{Source: filepath.Join(dir, name, p.name), Destination: dst})
	}
	if err := m.makePackageCache(sb, dir, kind); err != nil {
		return nil, "the daemon cannot make its folder: " + cleanText(err.Error(), maxErrText) + "."
	}
	return mounts, ""
}

// cachePathProblem tells why a cache cannot be at the guest path dst: the
// path is not valid, or it overlaps another folder of the sandbox. It
// returns "" for a good path.
func cachePathProblem(spec *backend.Spec, dst string) string {
	text := cleanText(dst, 256)
	if !validGuestPath(dst) || checkDestination(dst) != nil {
		return "its folder " + text + " is not a folder that a mount can use. Correct the environment variable that sets it."
	}
	overlaps := func(p string) bool { return guestWithin(p, dst) || guestWithin(dst, p) }
	for _, mt := range spec.Mounts {
		if overlaps(mt.Destination) {
			return fmt.Sprintf("its folder %s and the mount at %s overlap.", text, cleanText(mt.Destination, 256))
		}
	}
	for _, s := range spec.Shadows {
		if overlaps(s.GuestPath) {
			return fmt.Sprintf("its folder %s and the shadow folder %s overlap.", text, cleanText(s.GuestPath, 256))
		}
	}
	if spec.Docker && overlaps(guestDockerDir) {
		return fmt.Sprintf("its folder %s and the Docker folder %s overlap.", text, guestDockerDir)
	}
	if spec.Guest.Workdir != "" && guestWithin(spec.Guest.Workdir, dst) {
		return fmt.Sprintf("its folder %s holds the working folder.", text)
	}
	return ""
}

// makePackageCache makes the folders of the cache kind in dir that do not
// exist, and writes its record with the time of now. A folder with no record
// comes from a crash, and it is usable. The caller holds cacheMu.
func (m *manager) makePackageCache(sb *Sandbox, dir string, kind cacheKind) error {
	base := filepath.Join(dir, kind.name)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	for _, p := range kind.parts {
		d := filepath.Join(base, p.name)
		fi, err := os.Lstat(d)
		switch {
		case err == nil && !fi.IsDir():
			return fmt.Errorf("%s is not a folder", d)
		case err == nil:
			continue
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		if err := m.makeCacheFolder(sb, d); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	rec := cacheRecord{Version: cacheRecordVersion, Name: kind.name, Scope: sb.Caches.Scope, Project: sb.Caches.Project, CreatedAt: now, UsedAt: now}
	file := filepath.Join(dir, kind.name+recordSuffix)
	if old, err := readCacheRecord(file, kind.name); err == nil {
		rec.CreatedAt = old.CreatedAt
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeFileAtomic(file, data)
}

// makeCacheFolder makes the folder d that the agent user of sb can write.
// The folders above it have mode 0700, so no other host user can reach it.
func (m *manager) makeCacheFolder(sb *Sandbox, d string) error {
	if err := os.Mkdir(d, 0o700); err != nil {
		return err
	}
	chown, perm := storageDirAccess(hostOS, m.uid)
	if chown {
		uid, gid := m.cacheOwner(sb)
		if err := os.Lchown(d, uid, gid); err != nil {
			_ = os.Remove(d)
			return err
		}
	}
	if err := os.Chmod(d, perm); err != nil {
		_ = os.Remove(d)
		return err
	}
	return nil
}

func readCacheRecord(file, name string) (cacheRecord, error) {
	var rec cacheRecord
	if err := readRecord(file, &rec); err != nil {
		return rec, err
	}
	return rec, rec.check(name)
}

// PackageCaches returns the package caches on the host, sorted by project
// and name. The caches of the scope all come first.
func (m *Manager) PackageCaches(ctx context.Context) ([]PackageCache, error) {
	return m.impl.packageCaches(ctx)
}

// RemovePackageCache removes the package cache id and its files. A cache
// that a running sandbox uses gives CodeConflict, and an unknown cache gives
// CodeNotFound. A sandbox that has the cache starts with an empty one.
func (m *Manager) RemovePackageCache(ctx context.Context, id string) error {
	return m.impl.removePackageCache(ctx, id)
}

func (m *manager) packageCaches(ctx context.Context) ([]PackageCache, error) {
	base := m.paths.PackageCachesDir()
	keys, err := os.ReadDir(base)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, newError(CodeInternal, "Run: sandpit doctor", "cannot read the package caches: %s", cleanText(err.Error(), maxErrText))
	}
	out := []PackageCache{}
	for _, k := range keys {
		if !k.IsDir() || !validVolumeName(k.Name()) {
			continue
		}
		busy, users := m.cachesInUse(k.Name(), nil), m.cacheUsers(k.Name())
		for _, kind := range cacheKinds {
			dir := filepath.Join(base, k.Name(), kind.name)
			rec, err := readCacheRecord(dir+recordSuffix, kind.name)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					m.log.Warn("the record of a package cache is not valid; the daemon skips it", "cache", kind.name+"-"+k.Name(), "err", cleanText(err.Error(), maxErrText))
				}
				continue
			}
			n, ok := folderUsage(ctx, dir, maxCacheEntries)
			if err := ctx.Err(); err != nil {
				return nil, asError(err, CodeUnavailable)
			}
			if !ok {
				n = -1
			}
			out = append(out, PackageCache{
				ID: kind.name + "-" + k.Name(), Name: kind.name, Scope: rec.Scope, Project: rec.Project, Bytes: n,
				CreatedAt: rec.CreatedAt, UsedAt: rec.UsedAt, Sandboxes: users[kind.name], InUse: busy[kind.name] != "",
			})
		}
	}
	slices.SortStableFunc(out, func(a, b PackageCache) int { return strings.Compare(a.Project, b.Project) })
	return out, nil
}

// cacheUsers returns the names of the sandboxes that have a cache with the
// key, for each cache name.
func (m *manager) cacheUsers(key string) map[string][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	for _, e := range m.byID {
		if c := e.sb.Caches; !e.gone && c != nil && c.Key == key {
			for _, n := range c.Names {
				out[n] = append(out[n], e.sb.Name)
			}
		}
	}
	for _, l := range out {
		slices.Sort(l)
	}
	return out
}

func (m *manager) removePackageCache(ctx context.Context, id string) error {
	name, key, _ := strings.Cut(id, "-")
	if _, ok := cacheKindOf(name); !ok || !validVolumeName(key) {
		return errInvalid(cacheListHint, "%q is not the ID of a package cache", cleanText(id, 80))
	}
	dir := filepath.Join(m.paths.PackageCachesDir(), key)
	trash, xerr := m.takePackageCache(id, dir, name, key)
	if xerr != nil {
		return xerr
	}
	m.log.Info("package cache removed", "cache", id)
	if trash != "" {
		if err := m.removeStorageTree(ctx, trash); err != nil {
			return newError(CodeInternal, "Remove the folder yourself: "+trash, "cannot delete the files of the package cache %s: %s", id, cleanText(err.Error(), maxErrText))
		}
	}
	// A removal that the end of the daemon cut leaves its trash folder.
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), storageTrashPrefix) {
				_ = m.removeStorageTree(ctx, filepath.Join(dir, e.Name()))
			}
		}
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	// Only an empty folder goes.
	_ = os.Remove(dir)
	return nil
}

// takePackageCache removes the record of the cache id and moves its folder
// away, and returns the new path, or "" when there was no folder. The delete
// of many files takes time, so the caller does it later, and no start waits
// for it.
func (m *manager) takePackageCache(id, dir, name, key string) (string, *Error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if user := m.cachesInUse(key, nil)[name]; user != "" {
		return "", newError(CodeConflict, "Stop the sandbox first: sandpit stop "+user, "sandbox %s uses the package cache %s", user, id)
	}
	// The record goes first, as for a kit volume: a folder with no record is
	// never shown, and the next start with this cache uses it.
	rerr := os.Remove(filepath.Join(dir, name+recordSuffix))
	if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		return "", newError(CodeInternal, "", "cannot remove the record of the package cache %s: %s", id, cleanText(rerr.Error(), maxErrText))
	}
	trash, err := moveToTrash(dir, name)
	switch {
	case err == nil:
		return trash, nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", newError(CodeInternal, "", "cannot remove the package cache %s: %s", id, cleanText(err.Error(), maxErrText))
	case rerr != nil:
		return "", newError(CodeNotFound, cacheListHint, "no package cache %s", id)
	}
	return "", nil
}

// PackageCacheUsage returns the size of the package caches in bytes. A cache
// with a size that is not known does not count.
func (m *Manager) PackageCacheUsage(ctx context.Context) int64 {
	list, err := m.impl.packageCaches(ctx)
	if err != nil {
		return 0
	}
	var n int64
	for _, c := range list {
		n += max(c.Bytes, 0)
	}
	return n
}
