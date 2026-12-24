package guestproto

// OpStats asks the guest agent of a microVM for the CPU time and the memory
// that the guest uses. The guest answers with one Response frame with
// Response.Stats. The daemon uses it when the helper cannot measure the
// microVM: with Virtualization.framework, another process of macOS holds
// the guest. Feature: FeatureStats. A gVisor sandbox does not have the
// feature, because its helper always measures the sandbox.
const OpStats = "stats"

// FeatureStats tells that the guest agent serves OpStats.
const FeatureStats = "stats"

// Stats is what a guest uses. The values come from the guest, so the daemon
// shows them and does not use them for a decision.
type Stats struct {
	// MemoryBytes is the memory of the guest that is not available for
	// new programs. It does not include the page cache.
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
	// CPUNanos is the CPU time that all virtual CPUs used since the start
	// of the guest, in nanoseconds.
	CPUNanos int64 `json:"cpu_nanos,omitempty"`
}
