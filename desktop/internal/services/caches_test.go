package services

import (
	"context"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestPackageCaches(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.set.System
	e.srv.SetPackageCaches(
		api.PackageCache{Id: "npm-0123456789abcdef", Name: api.PackageCacheNpm, Scope: api.PackageCacheScopeAll, InUse: true},
		api.PackageCache{Id: "go-0123456789abcdef", Name: api.PackageCacheGo, Scope: api.PackageCacheScopeAll},
	)
	list, err := s.PackageCaches(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("PackageCaches = %+v, %v", list, err)
	}
	if err := s.RemovePackageCache(ctx, "go-0123456789abcdef"); err != nil {
		t.Errorf("RemovePackageCache = %v", err)
	}
	if err := s.RemovePackageCache(ctx, "npm-0123456789abcdef"); errCode(err) != CodeConflict {
		t.Errorf("a cache in use: %v", err)
	}
	if err := s.RemovePackageCache(ctx, "a\nb"); errCode(err) != CodeInvalid {
		t.Errorf("a bad ID: %v", err)
	}
	if left := e.srv.PackageCaches(); len(left) != 1 || left[0].Name != api.PackageCacheNpm {
		t.Errorf("the daemon has %+v", left)
	}
	old := &client.Error{Status: 404, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/caches"}
	if err := cachesError(old); errCode(err) != CodeNotImplemented {
		t.Errorf("an old daemon: %v", err)
	}
}
