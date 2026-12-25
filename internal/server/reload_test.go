package server

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestReloadDaemon(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "POST", "/v1/system/reload", nil)

	rep := ReloadReport{Parts: []ReloadPart{{Name: ReloadSettings}, {Name: ReloadPolicy, Detail: "preset balanced, 2 rules"}}}
	h.srv.opts.Reload = func() ReloadReport { return rep }
	var res api.ReloadResult
	h.expect(http.StatusOK, "POST", "/v1/system/reload", nil, &res)
	if !res.Ok || len(res.Parts) != 2 || !res.Parts[0].Ok || res.Parts[0].Detail != nil || deref(res.Parts[1].Detail) != "preset balanced, 2 rules" ||
		res.RestartKeys == nil || len(res.RestartKeys) != 0 || res.Warnings == nil {
		t.Errorf("result %+v", res)
	}

	// An error of one part is a result, and not an error of the request.
	rep.Parts[1] = ReloadPart{Name: ReloadPolicy, Err: errors.New("line 3: unknown field")}
	rep.RestartKeys = []string{"backend"}
	rep.Warnings = []string{"check the proxy"}
	h.expect(http.StatusOK, "POST", "/v1/system/reload", nil, &res)
	if res.Ok || !res.Parts[0].Ok || res.Parts[1].Ok || deref(res.Parts[1].Error) != "line 3: unknown field" ||
		!slices.Equal(res.RestartKeys, []string{"backend"}) || !slices.Equal(res.Warnings, []string{"check the proxy"}) {
		t.Errorf("result %+v", res)
	}
}
