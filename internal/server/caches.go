package server

import (
	"context"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The package caches that sandboxes share (internal/sandbox/pkgcache.go).
//
// Scopes: listPackageCaches needs read, and removePackageCache needs run.

// cacheManager is the part of the sandbox manager that the cache endpoints
// use. *sandbox.Manager implements it. A manager without it gives 501.
type cacheManager interface {
	PackageCaches(ctx context.Context) ([]sandbox.PackageCache, error)
	RemovePackageCache(ctx context.Context, id string) error
	PackageCacheUsage(ctx context.Context) int64
}

var _ cacheManager = (*sandbox.Manager)(nil)

// cacheManager returns the manager of the cache endpoints, or writes an
// error.
func (s *server) cacheManager(w http.ResponseWriter, r *http.Request) (cacheManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	cm, ok := m.(cacheManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon has no package caches"))
		return nil, false
	}
	return cm, true
}

// ListPackageCaches implements api.ServerInterface.
func (s *server) ListPackageCaches(w http.ResponseWriter, r *http.Request) {
	m, ok := s.cacheManager(w, r)
	if !ok {
		return
	}
	list, err := m.PackageCaches(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.PackageCacheList{Items: make([]api.PackageCache, 0, len(list))}
	for _, c := range list {
		out.Items = append(out.Items, apiPackageCache(c))
	}
	writeJSON(w, http.StatusOK, out)
}

// RemovePackageCache implements api.ServerInterface.
func (s *server) RemovePackageCache(w http.ResponseWriter, r *http.Request, cache string) {
	m, ok := s.cacheManager(w, r)
	if !ok {
		return
	}
	if err := m.RemovePackageCache(r.Context(), cache); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiPackageCache converts a package cache of the manager.
func apiPackageCache(c sandbox.PackageCache) api.PackageCache {
	out := api.PackageCache{
		Id:        c.ID,
		Name:      api.PackageCacheName(c.Name),
		Scope:     api.PackageCacheScope(c.Scope),
		Project:   ptrIf(c.Project),
		InUse:     c.InUse,
		Sandboxes: append([]string{}, c.Sandboxes...),
		CreatedAt: c.CreatedAt.UTC(),
		UsedAt:    c.UsedAt.UTC(),
	}
	if n := c.Bytes; n >= 0 {
		out.SizeBytes = &n
	}
	return out
}

// fillSandboxCaches sets the package caches of a sandbox. A cache that the
// last start did not give also makes a warning.
func fillSandboxCaches(out *api.Sandbox, sb *sandbox.Sandbox) {
	c := sb.Caches
	if c == nil {
		return
	}
	sc := api.SandboxCaches{Names: cacheNames(c.Names), Scope: api.PackageCacheScope(c.Scope), Project: ptrIf(c.Project)}
	if len(c.Skipped) > 0 {
		type skipped = struct {
			Name   api.PackageCacheName `json:"name"`
			Reason string               `json:"reason"`
		}
		var l []skipped
		for _, s := range c.Skipped {
			l = append(l, skipped{Name: api.PackageCacheName(s.Name), Reason: s.Reason})
		}
		sc.Skipped = &l
		out.Warnings = slicePtr(append(append([]string{}, sb.Warnings...), c.Warnings()...))
	}
	out.Caches = &sc
}

func cacheNames(names []string) []api.PackageCacheName {
	out := make([]api.PackageCacheName, 0, len(names))
	for _, n := range names {
		out = append(out, api.PackageCacheName(n))
	}
	return out
}
