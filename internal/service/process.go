package service

import (
	"context"
	"fmt"
)

// processManager is the Manager when there is no per-user service
// manager. Start runs sandpitd in the background, and Stop calls
// Options.Stop. The daemon does not start at login.
type processManager struct {
	o      Options
	reason string
	spawn  spawnFunc
	// windows tells that the daemon path is a Windows path.
	windows bool
}

func (m *processManager) Kind() Kind { return KindProcess }

func (m *processManager) Install(context.Context) error {
	return fmt.Errorf("%w: %s", ErrNoServiceManager, m.reason)
}

func (m *processManager) Uninstall(context.Context) error { return nil }

func (m *processManager) Start(context.Context) error {
	return startDetached(&m.o, m.windows, m.spawn)
}

func (m *processManager) Stop(ctx context.Context) error { return m.o.stop(ctx) }

func (m *processManager) Status(ctx context.Context) (Status, error) {
	return Status{Kind: KindProcess, Running: m.o.running(ctx), Detail: m.reason}, nil
}
