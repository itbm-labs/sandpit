package sandbox

import (
	"slices"

	"github.com/itbm/sandpit/internal/backend"
)

// runLimited returns the limited features of a sandbox after a start with
// the backend status st. The resource-limits feature follows the start:
// the backend can fail to apply the CPU, memory and process limits of one
// sandbox on a host where Check said that they apply, and a later start
// can apply them. When the backend does not tell, limited stays.
func runLimited(limited []string, st backend.Status) []string {
	if st.LimitsApplied == nil {
		return limited
	}
	out := slices.DeleteFunc(slices.Clone(limited), func(f string) bool { return f == backend.FeatureResourceLimits })
	if !*st.LimitsApplied {
		out = append(out, backend.FeatureResourceLimits)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
