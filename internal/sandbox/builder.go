package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Builder sandboxes (see the section Builder sandboxes of the package
// documentation).

const (
	// BuilderNamePrefix starts the name of each builder sandbox. 6 hex
	// digits follow.
	BuilderNamePrefix = "sandpit-build-"
	// MinLease and MaxLease limit BuilderRequest.LeaseTime.
	MinLease = 10 * time.Second
	MaxLease = time.Hour
	// builderStopTimeout is the time that a kept builder gets to stop. The
	// Docker Engine must write its data: a microVM that the daemon kills
	// can lose the last layers of the cache.
	builderStopTimeout = 30 * time.Second
	// maxBuilders limits the builder sandboxes that exist at the same
	// time, so that a client that does not end its builds cannot fill the
	// host.
	maxBuilders = 64
	// maxKeptBuilders limits the kept builders of all build caches. Each
	// project has its own one, so without a limit the builders of old
	// projects collect until the size limit.
	maxKeptBuilders = 16
)

var (
	// builderCacheKey is the form of BuilderRequest.Cache.
	builderCacheKey = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	// builderLease is the form of a lease ID.
	builderLease = regexp.MustCompile(`^[0-9a-f]{16,64}$`)
)

// BuilderRequest makes a create request the request for a builder sandbox.
type BuilderRequest struct {
	// Cache is the key of the build cache: 1 to 32 lower-case letters,
	// digits and hyphens. The builders with the same key, template and
	// backend share a cache, and a build can change it for the next one. So
	// use one key for each project and each setup of the Docker Engine.
	// Empty means no cache: the builder goes at the end of the build.
	Cache string
	// Lease is the ID of the lease, 16 to 64 lower-case hex digits. The
	// client makes it from random bytes. RenewLease and ReleaseBuilder need
	// it.
	Lease string
	// LeaseTime is how long the builder stays with no RenewLease, from
	// MinLease to MaxLease.
	LeaseTime time.Duration
	// LocalImages lets the registry mirror give the builder the images of
	// the template store (gateway.Sandbox.LocalImages), so that a FROM of
	// a template that the host has needs no download.
	LocalImages bool

	// limit is the size limit of the build cache in the settings.
	limit int64
}

// check checks the values of the request.
func (b *BuilderRequest) check() *Error {
	switch {
	case b.Cache != "" && !builderCacheKey.MatchString(b.Cache):
		return errInvalid("Use 1 to 32 lower-case letters, digits and hyphens.", "the cache key of the builder is not valid")
	case !builderLease.MatchString(b.Lease):
		return errInvalid("Use 16 to 64 lower-case hex digits from random bytes.", "the lease ID of the builder is not valid")
	case b.LeaseTime < MinLease || b.LeaseTime > MaxLease:
		return errInvalid("", "the lease time of the builder must be from %d to %d seconds", int(MinLease/time.Second), int(MaxLease/time.Second))
	}
	return nil
}

// BuilderInfo tells that a sandbox is a builder sandbox. Nobody changes a
// BuilderInfo that a Sandbox points to: a change makes a new one.
type BuilderInfo struct {
	// Cache is the key of the build cache of the builder. Empty means that
	// the builder goes at the end of the build.
	Cache string `json:"cache,omitempty"`
	// InUse tells that a build uses the builder.
	InUse bool `json:"in_use,omitempty"`
	// Lease is the ID of the lease of that build. It is the proof that a
	// client can end the lease, so operations, events and the API never
	// show it.
	Lease string `json:"lease,omitempty"`
	// LeaseSeconds is BuilderRequest.LeaseTime.
	LeaseSeconds int `json:"lease_seconds,omitempty"`
	// LocalImages is BuilderRequest.LocalImages.
	LocalImages bool `json:"local_images,omitempty"`
	// CacheLimit is the size limit of the build cache at the start of the
	// build (templates.build_cache_size), in bytes. The tools in the
	// builder must keep their cache smaller: the daemon can only remove a
	// complete builder. Zero for a builder with no cache.
	CacheLimit int64 `json:"cache_limit,omitempty"`
	// UsedAt is the end of the last build, or the start of the first one.
	UsedAt time.Time `json:"used_at,omitzero"`
}

// busy tells if a build uses the builder.
func (b *BuilderInfo) busy() bool { return b != nil && b.InUse }

// clone returns a copy of b, or nil.
func (b *BuilderInfo) clone() *BuilderInfo {
	if b == nil {
		return nil
	}
	c := *b
	return &c
}

// checkBuilderState checks the builder fields of a state file.
func checkBuilderState(sb *Sandbox) error {
	b := sb.Builder
	switch {
	case b == nil:
		return nil
	case sb.Mode != ModeMountless || sb.Helper != nil || sb.Kit != nil:
		return errors.New("a builder sandbox must be mountless, with no kits")
	case b.Cache != "" && !builderCacheKey.MatchString(b.Cache):
		return errors.New("the builder sandbox has a bad cache key")
	case b.InUse != (b.Lease != "") || b.InUse && !builderLease.MatchString(b.Lease):
		return errors.New("the builder sandbox has a bad lease")
	case b.InUse && (b.LeaseSeconds < int(MinLease/time.Second) || b.LeaseSeconds > int(MaxLease/time.Second)):
		return errors.New("the builder sandbox has a bad lease time")
	}
	return nil
}

// checkBuilderRequest checks a create request with a Builder, and sets the
// fields that each builder has.
func checkBuilderRequest(req *CreateRequest) *Error {
	if xerr := req.Builder.check(); xerr != nil {
		return xerr
	}
	if req.Agent == "" {
		req.Agent = "shell"
	}
	if req.Agent != "shell" || req.BaseImage != "" || req.Model != nil || req.Ask != nil || req.Name != "" || req.Workspace != "" || (req.Mode != "" && req.Mode != ModeMountless) ||
		req.Worktree != "" || req.Workdir != "" || len(req.Mounts) > 0 || len(req.Shadows) > 0 || len(req.Ports) > 0 ||
		len(req.Labels) > 0 || len(req.Env) > 0 || len(req.AgentArgs) > 0 || len(req.AllowNetwork) > 0 || len(req.DenyNetwork) > 0 ||
		len(req.Kits) > 0 || req.SSHAgent != nil || !req.Display.IsZero() || req.helper != nil ||
		normalPolicy(req.RestartPolicy) != "" || req.IdleTimeout != 0 || req.AutoRemove {
		return errInvalid("Give only the agent shell, the template, the backend, the resources and pull.",
			"a builder sandbox cannot have a name, a workspace, mounts, ports, labels, variables, network rules, kits, an SSH agent, a display, a restart policy, an idle timeout or an automatic removal")
	}
	req.Mode, req.Start = ModeMountless, true
	// A RUN step of a build must not use the secrets of the user, and it
	// has no use for the MCP gateway.
	req.NoCredentials, req.NoMCP = true, true
	return nil
}

// createBuilder is Create for a builder sandbox. It uses the kept builder
// of the cache when no build uses it, else it makes a new builder.
func (m *manager) createBuilder(ctx context.Context, req CreateRequest) (*Operation, error) {
	if xerr := checkBuilderRequest(&req); xerr != nil {
		return nil, xerr
	}
	s := m.settings()
	if req.Builder.limit = s.BuildCacheMaxBytes(); req.Builder.limit <= 0 {
		req.Builder.Cache = ""
	}
	if req.Template == "" {
		req.Template = s.BaseImage()
	}
	ref, err := templates.NormaliseRef(req.Template)
	if err != nil {
		return nil, errInvalid("Use an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar.",
			"bad template reference %q: %s", cleanText(req.Template, 256), cleanText(err.Error(), maxErrText))
	}
	if req.Builder.Cache != "" {
		be, _, _, xerr := m.resolveBackend(ctx, req.Backend, s)
		if xerr != nil {
			return nil, xerr
		}
		res, xerr := resolveResources(req.Resources, s)
		if xerr != nil {
			return nil, xerr
		}
		op, err := m.takeBuilder(req.Builder, ref, be, res)
		if op != nil || err != nil {
			return op, err
		}
	}
	m.mu.Lock()
	n := 0
	for _, e := range m.byID {
		if !e.gone && e.sb.Builder != nil {
			n++
		}
	}
	if n >= maxBuilders {
		m.mu.Unlock()
		return nil, newError(CodeTooManyRequests, "Wait for the end of a build, then try again.", "too many builder sandboxes: %d", n)
	}
	name := ""
	for range 32 {
		if c := BuilderNamePrefix + randHex(3); m.byName[c] == nil {
			name = c
			break
		}
	}
	m.mu.Unlock()
	if name == "" {
		return nil, newError(CodeConflict, "Try again.", "cannot find a free name for the builder sandbox")
	}
	req.Name = name
	return m.createWith(ctx, req, nil)
}

// takeBuilder gives the kept builder of a cache to the build with the
// request b, and starts it. It returns no operation when no kept builder is
// free. A kept builder whose template is not the current one for ref goes:
// its cache belongs to another version of Docker.
//
// The builder of a base template that the registry does not have runs from
// the full one (baseFallback), so its template is the full one until the
// store has ref.
func (m *manager) takeBuilder(b *BuilderRequest, ref, be string, res backend.Resources) (*Operation, error) {
	digest, instead := m.storeDigest(ref), insteadRef(ref)
	insteadDigest := ""
	if instead != "" {
		insteadDigest = m.storeDigest(instead)
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosed()
	}
	var found *entry
	var stale []*entry
	for _, e := range m.byID {
		if !e.idleBuilderLocked() || e.sb.Builder.Cache != b.Cache || e.sb.Backend != be {
			continue
		}
		want := digest
		switch e.sb.Template.Ref {
		case ref:
		case instead:
			if want == "" {
				want = insteadDigest
			}
		default:
			continue
		}
		switch {
		case want != "" && e.sb.Template.Digest != want, e.sb.State == StateError:
			stale = append(stale, e)
		case found == nil || e.sb.Builder.UsedAt.After(found.sb.Builder.UsedAt):
			found = e
		}
	}
	var id, name string
	restart := false
	if found != nil {
		id, name = found.sb.ID, found.sb.Name
		r := found.sb.Resources
		restart = found.sb.Builder.LocalImages != b.LocalImages || r.CPUs != res.CPUs || r.MemoryBytes != res.MemoryBytes
		// The disk keeps its size: it holds the cache.
		found.sb.Resources.CPUs, found.sb.Resources.MemoryBytes = res.CPUs, res.MemoryBytes
		found.sb.Builder = b.info()
		m.armLeaseLocked(found)
	}
	m.mu.Unlock()
	for _, e := range stale {
		m.dropBuilder(e, "its template changed, or it has an error")
	}
	if found == nil {
		return nil, nil
	}
	if err := m.save(found); err != nil {
		m.freeBuilder(found, b.Lease)
		return nil, newError(CodeInternal, "", "cannot write the state of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	op, err := m.runOp(OpCreate, id, name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		return m.runTakeBuilder(ctx, found, b.Lease, restart, opID)
	})
	if err != nil {
		m.freeBuilder(found, b.Lease)
		return nil, err
	}
	return op, nil
}

// insteadRef returns the reference of the base template that the daemon uses
// when the registry does not have the base template ref, or "".
func insteadRef(ref string) string {
	if b, ok := officialtemplates.BaseByRef(ref); ok {
		if full, ok := b.Fallback(); ok {
			return full.Ref
		}
	}
	return ""
}

// info returns the BuilderInfo of a builder that starts to work for b.
func (b *BuilderRequest) info() *BuilderInfo {
	info := &BuilderInfo{Cache: b.Cache, InUse: true, Lease: b.Lease, LeaseSeconds: int(b.LeaseTime / time.Second),
		LocalImages: b.LocalImages, UsedAt: time.Now().UTC()}
	if b.Cache != "" {
		info.CacheLimit = b.limit
	}
	return info
}

// newBuilderInfoLocked returns the BuilderInfo of a new builder with the
// template ref on the backend be. When another builder has the cache of
// the request, the new builder gets no cache: it is a temporary builder for
// a build that runs at the same time. The caller holds m.mu.
func (m *manager) newBuilderInfoLocked(b *BuilderRequest, ref, be string) *BuilderInfo {
	info, instead := b.info(), insteadRef(ref)
	for _, e := range m.byID {
		if o := e.sb.Builder; !e.gone && o != nil && o.busy() && info.Cache != "" && o.Cache == info.Cache &&
			e.sb.Backend == be && (e.sb.Template.Ref == ref || e.sb.Template.Ref == instead) {
			info.Cache, info.CacheLimit = "", 0
		}
	}
	return info
}

// runTakeBuilder is the create operation of a kept builder. A builder that
// does not start goes: its disk can be damaged. The error then has the
// reason ReasonBuilderLost, and the next request makes a new builder.
func (m *manager) runTakeBuilder(ctx context.Context, e *entry, lease string, restart bool, opID string) (*Sandbox, *templates.Template, error) {
	if err := lockEntry(ctx, e); err != nil {
		return nil, nil, err
	}
	defer unlockEntry(e)
	lost := func() *Error {
		return &Error{Code: CodeConflict, Reason: ReasonBuilderLost, Hint: "Try again.",
			Message: "the builder sandbox of the build cache is not usable"}
	}
	if m.checkGone(e) != nil || !m.hasLease(e, lease) {
		return nil, nil, lost()
	}
	m.progress(opID, "")("using the build cache of " + m.nameOf(e))
	if restart {
		if err := m.doStop(ctx, e, builderStopTimeout); err != nil {
			m.log.Warn("cannot stop a builder sandbox", "err", err)
		}
	}
	err := m.doStart(ctx, e, opID)
	var xerr *Error
	switch {
	case err == nil:
		return m.answer(e), nil, nil
	case ctx.Err() != nil, errors.As(err, &xerr) && xerr.Code == CodeForbidden:
		// The daemon stops, or the organisation policy does not allow the
		// start. The cache stays.
		m.freeBuilder(e, lease)
		return nil, nil, err
	}
	m.log.Warn("a kept builder sandbox does not start; the manager removes it", "sandbox", m.nameOf(e), "err", err)
	if _, rerr := m.doRemove(ctx, e, true); rerr != nil {
		m.log.Warn("cannot remove a builder sandbox", "sandbox", m.nameOf(e), "err", rerr)
	}
	return nil, nil, lost()
}

// nameOf returns the name of the sandbox of e.
func (m *manager) nameOf(e *entry) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.sb.Name
}

// storeDigest returns the digest of the template ref in the store, or "".
func (m *manager) storeDigest(ref string) string {
	if m.tpl == nil {
		return ""
	}
	t, err := m.tpl.Get(ref)
	if err != nil {
		return ""
	}
	return t.Digest
}

// idleBuilderLocked tells if e is a kept builder that no build uses. The
// caller holds manager.mu.
func (e *entry) idleBuilderLocked() bool {
	return !e.gone && e.sb.Builder != nil && !e.sb.Builder.busy() &&
		e.sb.State != StateRemoving && e.sb.State != StateCreating && !e.removeWanted
}

// hasLease tells if the builder e has the lease.
func (m *manager) hasLease(e *entry, lease string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !e.gone && e.sb.Builder.busy() && e.sb.Builder.Lease == lease
}

// endLease ends the lease of the builder e and changes its builder part to
// info. It returns false when the builder does not have the lease any more:
// the lease timer and a release of the client can run at the same time, and
// only one of them ends the lease.
func (m *manager) endLease(e *entry, lease string, info func(old BuilderInfo) *BuilderInfo) bool {
	ok := false
	m.update(e, func(sb *Sandbox) {
		if !sb.Builder.busy() || sb.Builder.Lease != lease {
			return
		}
		ok = true
		sb.Builder = info(*sb.Builder)
		m.stopLeaseLocked(e)
	})
	return ok
}

// freeBuilder ends the lease of a kept builder and keeps the builder.
func (m *manager) freeBuilder(e *entry, lease string) bool {
	return m.endLease(e, lease, func(b BuilderInfo) *BuilderInfo {
		b.InUse, b.Lease, b.UsedAt = false, "", time.Now().UTC()
		return &b
	})
}

// dropBuilder removes an idle builder in the background.
func (m *manager) dropBuilder(e *entry, why string) {
	name := m.nameOf(e)
	m.log.Info("removing a kept builder sandbox", "sandbox", name, "reason", why)
	m.goBackground(func() {
		if _, err := m.removeIdleBuilder(m.ctx, e); err != nil {
			m.log.Warn("cannot remove a builder sandbox", "sandbox", name, "err", err)
		}
	})
}

// armLeaseLocked starts the lease time of the builder e again. The caller
// holds m.mu.
func (m *manager) armLeaseLocked(e *entry) {
	d := time.Duration(e.sb.Builder.LeaseSeconds) * m.leaseSecond
	e.leaseUntil = time.Now().Add(d)
	if e.leaseTimer == nil {
		e.leaseTimer = time.AfterFunc(d, func() { m.leaseTimeout(e) })
		return
	}
	e.leaseTimer.Reset(d)
}

// stopLeaseLocked stops the lease timer of e. The caller holds m.mu.
func (m *manager) stopLeaseLocked(e *entry) {
	if e.leaseTimer != nil {
		e.leaseTimer.Stop()
	}
}

// leaseTimeout runs at the end of the lease time of a builder: its client
// stopped with no release, for example because its terminal closed.
func (m *manager) leaseTimeout(e *entry) {
	m.mu.Lock()
	if m.closed || e.gone || !e.sb.Builder.busy() {
		m.mu.Unlock()
		return
	}
	if left := time.Until(e.leaseUntil); left > 0 {
		// A renewal came while the timer fired.
		e.leaseTimer.Reset(left)
		m.mu.Unlock()
		return
	}
	lease, name := e.sb.Builder.Lease, e.sb.Name
	m.mu.Unlock()
	m.log.Info("the client of a builder sandbox does not answer; the build ends", "sandbox", name)
	if _, err := m.releaseEntry(e, lease, false); err != nil {
		m.log.Warn("cannot end the lease of a builder sandbox", "sandbox", name, "err", err)
	}
}

// errNoLease is the error for a lease that a builder does not have.
func errNoLease(name string) *Error {
	return newError(CodeConflict, "Start the build again.", "the lease of the builder sandbox %s ended", name)
}

// renewLease starts the lease time of a builder again.
func (m *manager) renewLease(key, lease string) error {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return xerr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.gone || !e.sb.Builder.busy() || e.sb.Builder.Lease != lease {
		return errNoLease(e.sb.Name)
	}
	m.armLeaseLocked(e)
	return nil
}

// releaseBuilder ends the lease of a builder at the end of its build.
func (m *manager) releaseBuilder(key, lease string, keep bool) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	return m.releaseEntry(e, lease, keep)
}

// releaseEntry ends the lease of the builder e. With keep, the builder
// becomes an ordinary sandbox and runs on. A builder with a cache stops and
// stays for the next build. Another builder goes.
func (m *manager) releaseEntry(e *entry, lease string, keep bool) (*Operation, error) {
	m.mu.Lock()
	id, name, state, cache := e.sb.ID, e.sb.Name, e.sb.State, ""
	ok := !e.gone && e.sb.Builder.busy() && e.sb.Builder.Lease == lease
	if ok {
		cache = e.sb.Builder.Cache
	}
	m.mu.Unlock()
	if !ok {
		return nil, errNoLease(name)
	}
	if keep {
		return m.runOp(OpBuilderRelease, id, name, func(ctx context.Context, _ string) (*Sandbox, *templates.Template, error) {
			if err := lockEntry(ctx, e); err != nil {
				return nil, nil, err
			}
			defer unlockEntry(e)
			if !m.endLease(e, lease, func(BuilderInfo) *BuilderInfo { return nil }) {
				return nil, nil, errNoLease(name)
			}
			return m.answer(e), nil, nil
		})
	}
	if state == StateCreating || state == StateError || cache == "" || m.settings().BuildCacheMaxBytes() <= 0 {
		// With no cache key, no other build takes it. When the remove
		// fails, pruneBuildCache and the next daemon try again.
		if !m.endLease(e, lease, func(BuilderInfo) *BuilderInfo { return &BuilderInfo{UsedAt: time.Now().UTC()} }) {
			return nil, errNoLease(name)
		}
		// A forced remove cancels a pull that runs.
		return m.remove(m.ctx, id, true)
	}
	// The builder is free from now on: the next build can take it before
	// the stop, and then it does not stop.
	if !m.freeBuilder(e, lease) {
		return nil, errNoLease(name)
	}
	return m.runOp(OpBuilderRelease, id, name, func(ctx context.Context, _ string) (*Sandbox, *templates.Template, error) {
		return nil, nil, m.parkBuilder(ctx, e)
	})
}

// parkBuilder stops a kept builder that no build uses, and then applies the
// size limit of the build cache.
func (m *manager) parkBuilder(ctx context.Context, e *entry) error {
	if err := lockEntry(ctx, e); err != nil {
		return err
	}
	m.mu.Lock()
	idle := e.idleBuilderLocked()
	m.mu.Unlock()
	if !idle {
		unlockEntry(e)
		return nil
	}
	err := m.doStop(ctx, e, builderStopTimeout)
	if err != nil && ctx.Err() == nil {
		// It does not stop, so its cache is not safe to use again.
		_, err = m.doRemove(ctx, e, true)
	}
	unlockEntry(e)
	m.goBackground(m.trimBuildCache)
	return err
}

// recoverBuilder continues the work of an earlier daemon with the builder e:
// a build that still runs renews its lease, and a builder with no build
// stops. recover calls it.
func (m *manager) recoverBuilder(e *entry) {
	m.mu.Lock()
	b, state, be := e.sb.Builder, e.sb.State, e.sb.Backend
	if b.busy() {
		m.armLeaseLocked(e)
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	switch {
	case m.drivers[be] == nil:
		// Nothing can stop or remove it before its backend is back.
	case b.Cache == "" || state == StateError:
		m.dropBuilder(e, "no build uses it")
	case state != StateStopped:
		m.goBackground(func() {
			if err := m.parkBuilder(m.ctx, e); err != nil {
				m.log.Warn("cannot stop a builder sandbox", "sandbox", m.nameOf(e), "err", err)
			}
		})
	}
}

// idleBuilders returns the kept builders that no build uses, the one with
// the oldest use first.
func (m *manager) idleBuilders() []*entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*entry
	for _, e := range m.byID {
		if e.idleBuilderLocked() {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b *entry) int {
		return cmp.Or(a.sb.Builder.UsedAt.Compare(b.sb.Builder.UsedAt), cmp.Compare(a.sb.ID, b.sb.ID))
	})
	return out
}

// trimBuildCache removes the kept builders whose template is not in the
// store with the same digest any more, and then the builders with the
// oldest use until the build cache is not larger than
// templates.build_cache_size and has at most maxKeptBuilders builders.
func (m *manager) trimBuildCache() {
	m.trimMu.Lock()
	defer m.trimMu.Unlock()
	max := m.settings().BuildCacheMaxBytes()
	type kept struct {
		e    *entry
		size int64
	}
	var list []kept
	var total int64
	for _, e := range m.idleBuilders() {
		m.mu.Lock()
		id, ref, digest := e.sb.ID, e.sb.Template.Ref, e.sb.Template.Digest
		cache, drv := e.sb.Builder.Cache, m.drivers[e.sb.Backend]
		m.mu.Unlock()
		if drv == nil {
			// Nothing can remove it before its backend is back.
			continue
		}
		if cache == "" {
			m.dropBuilder(e, "no build uses it")
			continue
		}
		if d := m.storeDigest(ref); d != digest {
			m.dropBuilder(e, "its template changed")
			continue
		}
		size := m.measure(m.ctx, e, drv, id)
		list = append(list, kept{e, size})
		total += size
	}
	for i, k := range list {
		why := ""
		switch {
		case m.ctx.Err() != nil:
			return
		case total > max:
			why = fmt.Sprintf("the build cache is larger than %s", formatSize(max))
		case len(list)-i > maxKeptBuilders:
			why = fmt.Sprintf("the build cache has more than %d builder sandboxes", maxKeptBuilders)
		default:
			return
		}
		m.dropBuilder(k.e, why)
		total -= k.size
	}
}

// BuildCachePruned is the result of PruneBuildCache.
type BuildCachePruned struct {
	// Removed is the number of kept builders that the call removed, and
	// FreedBytes is their disk usage.
	Removed    int
	FreedBytes int64
	// InUse is the number of builders that a build uses. They stay.
	InUse int
}

// pruneBuildCache removes the kept builders that no build uses, and waits
// for the end of the removes.
func (m *manager) pruneBuildCache(ctx context.Context) (*BuildCachePruned, error) {
	out := &BuildCachePruned{}
	m.mu.Lock()
	for _, e := range m.byID {
		if !e.gone && e.sb.Builder.busy() {
			out.InUse++
		}
	}
	m.mu.Unlock()
	var errs []error
	for _, e := range m.idleBuilders() {
		size := m.usageFor(ctx, e, true)
		removed, err := m.removeIdleBuilder(ctx, e)
		switch {
		case err != nil:
			errs = append(errs, err)
		case removed:
			out.Removed++
			out.FreedBytes += size
		default:
			out.InUse++
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, asError(err, CodeInternal)
	}
	return out, nil
}

// removeIdleBuilder removes the builder e, unless a build took it. The
// remove does not end with ctx: a remove that stops half-way leaves a
// sandbox with an error.
func (m *manager) removeIdleBuilder(ctx context.Context, e *entry) (bool, error) {
	if err := lockEntry(ctx, e); err != nil {
		return false, err
	}
	defer unlockEntry(e)
	m.mu.Lock()
	idle := e.idleBuilderLocked()
	m.mu.Unlock()
	if !idle {
		return false, nil
	}
	_, err := m.doRemove(m.ctx, e, true)
	return err == nil, err
}

// dropBuildersOf removes the kept builders that use the template with this
// digest, so that the build cache does not stop the remove of a template.
func (m *manager) dropBuildersOf(ctx context.Context, digest string) {
	for _, e := range m.idleBuilders() {
		m.mu.Lock()
		same := e.sb.Template.Digest == digest
		m.mu.Unlock()
		if !same {
			continue
		}
		if _, err := m.removeIdleBuilder(ctx, e); err != nil {
			m.log.Warn("cannot remove a builder sandbox", "sandbox", m.nameOf(e), "err", err)
		}
	}
}

// buildCacheUsage returns the disk usage of the builders with a cache.
func (m *manager) buildCacheUsage(ctx context.Context) int64 {
	m.mu.Lock()
	var es []*entry
	for _, e := range m.byID {
		if !e.gone && e.sb.Builder != nil {
			es = append(es, e)
		}
	}
	m.mu.Unlock()
	var n int64
	for _, e := range es {
		n += m.usageFor(ctx, e, true)
	}
	return n
}
