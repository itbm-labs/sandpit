package sandbox

import (
	"fmt"
	"strconv"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/termtext"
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
	// StopReasonIdleTimeout: nobody used the sandbox for its idle timeout,
	// and the daemon stopped it (activity.go).
	StopReasonIdleTimeout = "idle-timeout"
)

// endedBy returns the reason and the error text of the sandbox sb that
// ended with the status st, and no request of a user. The reason is empty
// when nobody knows it.
func endedBy(sb *Sandbox, st backend.Status) (reason, msg string) {
	switch st.StopReason {
	case backend.StopReasonMemoryLimit:
		return StopReasonMemoryLimit, "the sandbox needed more than " + memoryLimitText(sb) + ", so the kernel of the host stopped it; start it again with sandpit start " +
			sb.Name + ", or first give it more memory with sandpit update " + sb.Name + " --memory SIZE"
	case backend.StopReasonHostMemory:
		return StopReasonHostMemory, "the host had no free memory, so its kernel stopped the sandbox; close other programs, then start it again with sandpit start " + sb.Name
	}
	msg = "the sandbox stopped"
	switch {
	case st.Unreachable:
		msg += ": another program removed its runtime files"
	case st.Message != "":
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

// memoryLimitText returns a text for the memory limit of sb.
func memoryLimitText(sb *Sandbox) string {
	if n := sb.Resources.MemoryBytes; n > 0 {
		return "its memory limit of " + termtext.Size(n)
	}
	return "its memory limit"
}

// MemoryKill tells about the processes in a running sandbox that the kernel
// of the host killed because of the memory. The kernel can kill one process
// of a program, and the sandbox then continues to run. When it kills the
// process of the sandbox itself, the sandbox stops with a stop reason.
type MemoryKill struct {
	// Reason is StopReasonMemoryLimit or StopReasonHostMemory.
	Reason string
	// Count is the number of killed processes since the sandbox started.
	Count int64
	// At is the time of the last one.
	At time.Time
}

// maxMemoryKills is the largest number of killed processes of a helper that
// the manager accepts. A larger value is not real.
const maxMemoryKills = 1 << 40

// memoryKill returns the killed processes in the answer resp of a helper to
// OpStats at the time now, or nil. The answer is untrusted.
func memoryKill(resp helperproto.ControlResponse, now time.Time) *MemoryKill {
	k := &MemoryKill{Count: resp.MemoryKills, At: time.UnixMilli(resp.MemoryKilledAt)}
	switch resp.MemoryKillReason {
	case helperproto.MemoryKillLimit:
		k.Reason = StopReasonMemoryLimit
	case helperproto.MemoryKillHost:
		k.Reason = StopReasonHostMemory
	default:
		return nil
	}
	if k.Count <= 0 || k.Count > maxMemoryKills || resp.MemoryKilledAt <= 0 {
		return nil
	}
	if k.At.After(now) {
		k.At = now
	}
	return k
}

// killAlertInterval is the shortest time between two alerts for killed
// processes in one run of a sandbox. A program can start again after each
// kill and reach the limit again.
const killAlertInterval = 10 * time.Minute

// killAlerts decides when killed processes are news for the user.
type killAlerts struct {
	// seen is the number of killed processes that the user knows, or that
	// are older than this runtime.
	seen int64
	last time.Time
}

// due tells if an alert for k is due at the time now, for a runtime that
// started at the time started. A daemon that adopts a running sandbox does
// not tell about old kills again.
func (a *killAlerts) due(k *MemoryKill, started, now time.Time) bool {
	switch {
	case k == nil || k.Count <= a.seen:
		return false
	case k.At.Before(started):
		a.seen = k.Count
		return false
	case !a.last.IsZero() && now.Sub(a.last) < killAlertInterval:
		return false
	}
	a.seen, a.last = k.Count, now
	return true
}

// alertKilled sends the alert for killed processes in the running sandbox sb.
func (m *manager) alertKilled(sb *Sandbox, k *MemoryKill) {
	what := "a process"
	if k.Count > 1 {
		what = fmt.Sprintf("%d processes", k.Count)
	}
	why := "the sandbox needed more than " + memoryLimitText(sb)
	next := fmt.Sprintf("To give it more memory, run: sandpit update %[1]s --memory SIZE. Then run: sandpit restart %[1]s", sb.Name)
	if k.Reason == StopReasonHostMemory {
		why, next = "the host had no free memory", "Close other programs on the host."
	}
	m.log.Warn("the kernel of the host killed processes in a sandbox because of the memory", "sandbox", sb.Name, "reason", k.Reason, "count", k.Count, "limit", sb.Resources.MemoryBytes)
	m.alert(sb.Name, events.AlertMemoryLimit, fmt.Sprintf("The kernel of the host stopped %s in sandbox %s, because %s. The sandbox continues to run. %s", what, sb.Name, why, next), map[string]string{
		"sandbox": sb.Name, "reason": k.Reason, "limit": strconv.FormatInt(sb.Resources.MemoryBytes, 10), "processes": strconv.FormatInt(k.Count, 10),
	})
}
