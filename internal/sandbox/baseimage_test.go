package sandbox

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/signing"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// TestBaseImage checks that a create with a base image makes the template of
// the agent on that image, and not on the one of the settings.
func TestBaseImage(t *testing.T) {
	oe := newOfficialEnv(t)
	image := strings.Replace(oe.base, "sandpit/base:1", "project/dev:2", 1)
	r, err := name.ParseReference(image)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, testImage(t, map[string]string{"version": "project"}, "/")); err != nil {
		t.Fatal(err)
	}
	// The agent has its own template in the settings, which does not count.
	oe.setAgent("kiro", config.Agent{Template: "example.com/other:1"})
	sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, BaseImage: image})
	want, err := officialtemplates.RefFor("kiro", image)
	if err != nil {
		t.Fatal(err)
	}
	tm, err := oe.tpl.Get(sb.Template.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if sb.Template.Ref != want || tm.Config.Labels["version"] != "project" || tm.Config.User != "agent" {
		t.Fatalf("template %+v with the config %+v, want %s", sb.Template, tm.Config, want)
	}
	// The next create needs no registry.
	oe.down.Store(http.StatusServiceUnavailable)
	if sb = oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "two", BaseImage: image}); sb.Template.Ref != want {
		t.Errorf("template %+v", sb.Template)
	}
	for _, bad := range []CreateRequest{{BaseImage: image, Template: "slim"}, {BaseImage: "Bad Ref"}, {BaseImage: want}} {
		bad.Agent, bad.Mode, bad.Name = "kiro", ModeMountless, "bad"
		_, err := oe.m.Create(bg, bad)
		wantCode(t, err, CodeInvalid)
	}
	// A rule for the image also counts for a template on it.
	oe.setSettings(func(s *config.Settings) {
		s.Signatures = []signing.Rule{{Images: []string{"**"}, Keys: []string{newSignKey(t).line}}}
	})
	unsigned := CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "unsigned", BaseImage: image}
	oe.wantFailed(opOf(oe.m.Create(bg, unsigned)), CodeForbidden, "")
	if _, err := oe.m.Get(bg, "unsigned"); err == nil {
		t.Error("the refused create left a sandbox")
	}
}
