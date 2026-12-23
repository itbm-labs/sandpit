//go:build linux

package agent

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// An export VM reads no config, runs no boot steps and serves only hello,
// health, shutdown and the layer export.
func TestExportVMServesOnlyTheExport(t *testing.T) {
	dir := t.TempDir()
	g := startGuest(t, guestproto.Config{}, func(o *options) {
		o.export = &exportTarget{dir: dir}
		o.configPath = filepath.Join(dir, "no-config.json") // an export VM reads no config
	})
	for _, op := range []string{guestproto.OpHello, guestproto.OpHealth} {
		resp := g.call(guestproto.Request{Op: op})
		if slices.Contains(resp.Features, guestproto.FeatureDiskBuild) {
			t.Fatalf("%s of an export VM lists %q", op, resp.Features)
		}
	}
	for _, req := range []guestproto.Request{
		{Op: guestproto.OpExecStart, ExecID: "x", Argv: []string{"/bin/true"}},
		{Op: guestproto.OpFilesGet, Path: "/etc/passwd"},
		{Op: guestproto.OpReviewList},
		{Op: guestproto.OpDiskBuild, Layers: []guestproto.Layer{{MediaType: "m", Size: 1}}},
	} {
		_, err := g.client.Call(req)
		if err == nil || err.Error() != "an export VM does not serve "+req.Op {
			t.Errorf("%s in an export VM: %v", req.Op, err)
		}
	}
	if strings.Contains(g.log.String(), "read the config") {
		t.Errorf("the export VM read a config:\n%s", g.log.String())
	}
}
