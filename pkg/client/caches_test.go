package client

import (
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPackageCaches(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := t.Context()
	srv.SetPackageCaches(
		api.PackageCache{Id: "npm-0123456789abcdef", Name: "npm", Scope: api.PackageCacheScopeAll, InUse: true, Sandboxes: []string{"box"}},
		api.PackageCache{Id: "pip-0123456789abcdef", Name: "pip", Scope: api.PackageCacheScopeAll, Sandboxes: []string{}},
	)
	list, err := c.ListPackageCaches(ctx)
	if err != nil || len(list) != 2 || list[0].Id != "npm-0123456789abcdef" {
		t.Fatalf("caches = %+v, %v", list, err)
	}
	if err := c.RemovePackageCache(ctx, "npm-0123456789abcdef"); err == nil {
		t.Error("the server removed a cache that is in use")
	}
	if err := c.RemovePackageCache(ctx, "pip-0123456789abcdef"); err != nil {
		t.Error(err)
	}
	if err := c.RemovePackageCache(ctx, "pip-0123456789abcdef"); err == nil {
		t.Error("a second remove gives no error")
	}
}
