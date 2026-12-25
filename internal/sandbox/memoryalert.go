package sandbox

import (
	"fmt"
	"strconv"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The memory of a gVisor sandbox near its limit. At the limit, the kernel of
// the host first frees the file cache of the sandbox that nobody used for
// some time, and then kills its processes. So the helper tells the memory
// without that cache (helperproto.ControlResponse.MemoryWorkingSet), and the
// manager sends one memory-usage alert when it reaches memoryAlertLevel. A
// microVM has its own kernel and its own limit, and its helper does not tell
// the value.

const (
	// memoryAlertLevel is the part of the memory limit, in percent, at
	// which the user gets a memory-usage alert.
	memoryAlertLevel = 90
	// memoryLevelBack is how far, in percent of the limit, the memory must
	// go below the level before it can send an alert again.
	memoryLevelBack = 10
)

// workingSet returns the memory of a sandbox that the kernel cannot free, in
// the answer resp of a helper to OpStats, or 0. The answer is untrusted.
func workingSet(resp helperproto.ControlResponse) int64 {
	n := resp.MemoryWorkingSet
	if resp.MemorySource != helperproto.MemorySourceCgroup || n <= 0 || n > resp.MemoryBytes || n > maxMemoryUsage {
		return 0
	}
	return n
}

// memoryAlerts decides when the memory use of one run of a sandbox is news
// for the user.
type memoryAlerts struct{ high bool }

// due tells if an alert is due for n bytes of memory and the limit limit. A
// value of 0 means that nobody knows it.
func (a *memoryAlerts) due(n, limit int64) bool {
	if n <= 0 || limit <= 0 {
		return false
	}
	used := float64(n) / float64(limit) * 100
	was := a.high
	switch {
	case used >= memoryAlertLevel:
		a.high = true
	case used < memoryAlertLevel-memoryLevelBack:
		a.high = false
	}
	return a.high && !was
}

// alertMemory sends the alert for a sandbox that uses n bytes of memory,
// near its limit limit.
func (m *manager) alertMemory(name string, n, limit int64) {
	percent := min(int(float64(n)/float64(limit)*100), 100)
	m.log.Warn("a sandbox nears its memory limit", "sandbox", name, "bytes", n, "limit", limit)
	m.alert(name, events.AlertMemoryUsage, fmt.Sprintf(
		"Sandbox %[1]s uses %[2]s of memory, %[3]d percent of its limit of %[4]s. At the limit, the kernel of the host stops processes in the sandbox. Close programs in the sandbox that you do not need. To give it more memory, run: sandpit update %[1]s --memory SIZE. Then run: sandpit restart %[1]s",
		name, termtext.Size(n), percent, termtext.Size(limit)), map[string]string{
		"sandbox": name,
		"bytes":   strconv.FormatInt(n, 10),
		"limit":   strconv.FormatInt(limit, 10),
		"percent": strconv.Itoa(percent),
	})
}
