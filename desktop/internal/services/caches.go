package services

import (
	"context"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The package caches that sandboxes share. A sandbox gets a cache only when
// the user selects it for a new sandbox (SandboxCreate.Caches).

// PackageCaches lists the package caches. The daemon finds the size of each
// one, so the call can take some seconds.
func (s *SystemService) PackageCaches(ctx context.Context) ([]api.PackageCache, error) {
	list, err := s.d.Client.ListPackageCaches(ctx)
	if err != nil {
		return nil, cachesError(err)
	}
	return list, nil
}

// RemovePackageCache removes a package cache and its files. The daemon does
// not remove a cache that a running sandbox uses.
func (s *SystemService) RemovePackageCache(ctx context.Context, id string) error {
	if err := checkID("package cache", id); err != nil {
		return err
	}
	return cachesError(s.d.Client.RemovePackageCache(ctx, id))
}

// cachesError explains the error of a daemon that has no package caches.
func cachesError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon has no package caches", Hint: "Update the daemon, and start it again."}
	}
	return err
}
