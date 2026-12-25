package clienttest

import (
	"net/http"
	"slices"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// SetPackageCaches sets the package caches of the server.
func (s *Server) SetPackageCaches(list ...api.PackageCache) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.packageCaches = list
}

// PackageCaches returns the package caches of the server.
func (s *Server) PackageCaches() []api.PackageCache {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.packageCaches)
}

// createCacheOptions sets the package caches of a new sandbox.
func createCacheOptions(req *api.SandboxCreate, sb *api.Sandbox) {
	if req.Caches == nil || len(*req.Caches) == 0 {
		return
	}
	sb.Caches = &api.SandboxCaches{Names: *req.Caches, Scope: api.PackageCacheScopeProject}
	if req.CacheScope != nil {
		sb.Caches.Scope = *req.CacheScope
	}
	if sb.Caches.Scope == api.PackageCacheScopeProject {
		sb.Caches.Project = req.Workspace
	}
}

// ListPackageCaches implements api.ServerInterface.
func (s *Server) ListPackageCaches(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, api.PackageCacheList{Items: append([]api.PackageCache{}, s.PackageCaches()...)})
}

// RemovePackageCache implements api.ServerInterface.
func (s *Server) RemovePackageCache(w http.ResponseWriter, _ *http.Request, cache string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.packageCaches, func(c api.PackageCache) bool { return c.Id == cache })
	switch {
	case i < 0:
		writeError(w, http.StatusNotFound, "not_found", "no package cache "+cache, "List the package caches with: sandpit cache ls")
	case s.packageCaches[i].InUse:
		writeError(w, http.StatusConflict, "conflict", "a sandbox uses the package cache "+cache, "Stop the sandbox first: sandpit stop NAME")
	default:
		s.packageCaches = slices.Delete(slices.Clone(s.packageCaches), i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}
