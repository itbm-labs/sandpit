package tui

import (
	"slices"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// resourceAlerts are the kinds of the alerts about the disk and the memory.
// The user must act on them before a sandbox stops, so the dashboard shows
// them at once.
var resourceAlerts = []string{
	events.AlertHostDisk, events.AlertDiskUsage, events.AlertDiskLimit,
	events.AlertMemoryUsage, events.AlertMemoryLimit,
}

// noteAlerts shows the last alert about the disk or the memory in evs in the
// banner.
func (e *env) noteAlerts(evs []api.Event) {
	for _, ev := range slices.Backward(evs) {
		if ev.Type != events.TypeAlert {
			continue
		}
		kind, _ := ev.Data["kind"].(string)
		msg, _ := ev.Data["message"].(string)
		if msg != "" && slices.Contains(resourceAlerts, kind) {
			e.banner = termtext.OneLine(msg, maxErrorText)
			return
		}
	}
}
