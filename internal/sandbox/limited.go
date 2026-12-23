package sandbox

import (
	"slices"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The limited features of a sandbox (Sandbox.Limited) come from three
// sources:
//   - the Check of the backend, at create time (for example "docker" on
//     gVisor), and the start of the backend (runLimited);
//   - the guest agent, in its hello and health answers (guestLimited);
//   - the daemon itself: LimitedFileEvents when the file event watch gets
//     to its cap (fileEventsLimited).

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

// guestLimitedNames are the limited features that a guest agent can
// report in Response.Limited.
var guestLimitedNames = []string{guestproto.LimitedDockerNetwork}

// guestLimited returns limited with the features that the guest agent
// reports replaced by the features of guest, the Response.Limited of a
// hello or health answer. The guest answer is untrusted: only the names of
// guestLimitedNames count, each one once, so that a guest cannot add other
// text to the sandbox. The other features of limited stay, in their order.
// The new names come at the end. The result is nil when it is empty, and
// limited does not change.
func guestLimited(limited, guest []string) []string {
	out := slices.DeleteFunc(slices.Clone(limited), func(f string) bool { return slices.Contains(guestLimitedNames, f) })
	for _, name := range guestLimitedNames {
		if slices.Contains(guest, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// fileEventsLimited returns limited with LimitedFileEvents at the end when
// on is true, and without it when on is false. The other features stay in
// their order. The result is nil when it is empty, and limited does not
// change.
func fileEventsLimited(limited []string, on bool) []string {
	out := slices.DeleteFunc(slices.Clone(limited), func(f string) bool { return f == LimitedFileEvents })
	if on {
		out = append(out, LimitedFileEvents)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
