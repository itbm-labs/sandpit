package gvisor

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
)

func newTestChecker() *checker {
	return &checker{c: backend.Check{Limited: []string{"docker"}, Details: map[string]string{}}}
}

func TestCheckLandlock(t *testing.T) {
	k := newTestChecker()
	checkLandlock(k, 4)
	if k.c.Details["landlock"] != "ABI 4" || !slices.Equal(k.c.Limited, []string{"docker"}) {
		t.Errorf("with Landlock: details %v, limited %v", k.c.Details, k.c.Limited)
	}
	k = newTestChecker()
	checkLandlock(k, 0)
	if d := k.c.Details["landlock"]; !strings.HasPrefix(d, "not available") || !strings.Contains(d, "5.13") {
		t.Errorf("with no Landlock: landlock detail = %q", d)
	}
	if !slices.Equal(k.c.Limited, []string{"docker", FeatureHelperJail}) {
		t.Errorf("with no Landlock: limited = %v", k.c.Limited)
	}
}

func TestCheckRootOwnership(t *testing.T) {
	k := newTestChecker()
	checkRootOwnership(k)
	if !slices.Equal(k.c.Limited, []string{"docker", FeatureFileOwnership}) {
		t.Errorf("limited = %v", k.c.Limited)
	}
	if d := k.c.Details["file_ownership"]; !strings.Contains(d, "belong to root on the host") || !strings.Contains(d, "setuid") {
		t.Errorf("file_ownership detail = %q", d)
	}
}
