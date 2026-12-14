package server

import (
	"net/http"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
)

func TestTemplateImportStub(t *testing.T) {
	expectStubs(t, "Moving a sandbox", []stubRoute{
		{"POST", "/v1/templates/import?format=docker-archive", []byte("not a tar stream")},
	})
}

func TestTemplateImportHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "fillSettingsImport", func() {
		var got api.DaemonSettings
		h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
		if got.TemplatesBaseImage != nil || got.Agents != nil || got.Backend == "" {
			t.Errorf("settings %+v", got)
		}
	})
	rec.expect(t, "fillSettingsImport", func() {
		h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"backend": "gvisor"}, nil)
	})
}
