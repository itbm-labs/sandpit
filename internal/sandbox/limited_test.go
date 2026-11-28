package sandbox

import (
	"slices"
	"testing"

	"github.com/itbm/sandpit/internal/backend"
)

func TestRunLimited(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name    string
		limited []string
		applied *bool
		want    []string
	}{
		{"unknown keeps", []string{"docker", "resource-limits"}, nil, []string{"docker", "resource-limits"}},
		{"not applied adds", []string{"docker"}, &no, []string{"docker", "resource-limits"}},
		{"not applied once", []string{"resource-limits"}, &no, []string{"resource-limits"}},
		{"applied removes", []string{"resource-limits", "docker"}, &yes, []string{"docker"}},
		{"applied, nothing left", []string{"resource-limits"}, &yes, nil},
	}
	for _, tt := range tests {
		in := slices.Clone(tt.limited)
		got := runLimited(in, backend.Status{State: backend.StateRunning, LimitsApplied: tt.applied})
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: runLimited(%v) = %v, want %v", tt.name, tt.limited, got, tt.want)
		}
		if !slices.Equal(in, tt.limited) {
			t.Errorf("%s: runLimited changed its input to %v", tt.name, in)
		}
	}
}
