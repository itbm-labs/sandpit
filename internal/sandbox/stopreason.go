package sandbox

import (
	"fmt"
	"strconv"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
)

// Reasons why a sandbox stopped with no request of a user
// (Sandbox.StopReason). A client can act on a reason, so its value does not
// change. A later version can have more reasons.
const (
	// StopReasonDiskLimit: the disk of the sandbox used more than its
	// limit, and the daemon stopped the sandbox.
	StopReasonDiskLimit = "disk-limit"
	// StopReasonMemoryLimit: the sandbox needed more than its memory
	// limit, and the kernel of the host killed it.
	StopReasonMemoryLimit = backend.StopReasonMemoryLimit
	// StopReasonHostMemory: the host had no free memory, and its kernel
	// killed the sandbox.
	StopReasonHostMemory = backend.StopReasonHostMemory
)

// endedBy returns the reason and the error text of the sandbox sb that
// ended with the status st, and no request of a user. The reason is empty
// when nobody knows it.
func endedBy(sb *Sandbox, st backend.Status) (reason, msg string) {
	switch st.StopReason {
	case backend.StopReasonMemoryLimit:
		limit := "its memory limit"
		if n := sb.Resources.MemoryBytes; n > 0 {
			limit += " of " + formatLimit(n)
		}
		return StopReasonMemoryLimit, "the sandbox needed more than " + limit + ", so the kernel of the host stopped it; start it again with sandpit start " +
			sb.Name + ", or make a new one with a larger --memory"
	case backend.StopReasonHostMemory:
		return StopReasonHostMemory, "the host had no free memory, so its kernel stopped the sandbox; close other programs, then start it again with sandpit start " + sb.Name
	}
	msg = "the sandbox stopped"
	if st.Message != "" {
		msg += ": " + cleanText(st.Message, 256)
	}
	return "", msg
}

// alertEnded sends the alert of a sandbox that ended with reason and msg
// (endedBy).
func (m *manager) alertEnded(sb *Sandbox, reason, msg string) {
	switch reason {
	case StopReasonMemoryLimit, StopReasonHostMemory:
	default:
		return
	}
	m.log.Warn("the kernel of the host stopped a sandbox because of the memory", "sandbox", sb.Name, "reason", reason, "limit", sb.Resources.MemoryBytes)
	m.alert(sb.Name, events.AlertMemoryLimit, "Sandbox "+sb.Name+" stopped: "+msg+".", map[string]string{
		"sandbox": sb.Name, "reason": reason, "limit": strconv.FormatInt(sb.Resources.MemoryBytes, 10),
	})
}

// formatLimit formats a limit, which is often a full number of a unit: "256
// MiB" and not "256.0 MiB".
func formatLimit(n int64) string {
	for _, u := range []struct {
		size int64
		name string
	}{{1 << 40, "TiB"}, {1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if n >= u.size && n%u.size == 0 {
			return fmt.Sprintf("%d %s", n/u.size, u.name)
		}
	}
	return formatSize(n)
}
