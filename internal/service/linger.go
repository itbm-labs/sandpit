package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Lingerer is a Manager that knows if the services of the user keep running
// after the last session of the user ends. Only the Manager of systemd is
// one: with no lingering, systemd stops the daemon and the sandboxes when
// the user logs out.
type Lingerer interface {
	// Linger tells if lingering is on. known is false when the host does
	// not tell.
	Linger(ctx context.Context) (on, known bool)
	// EnableLinger turns lingering on for the user. The host can need the
	// rights of an administrator for this: then EnableLinger gives an
	// error, and it does not ask for a password.
	EnableLinger(ctx context.Context) error
}

func (m *systemdManager) Linger(ctx context.Context) (on, known bool) {
	out, err := m.o.Run.Run(ctx, "loginctl", "show-user", strconv.Itoa(m.o.UID), "--property=Linger")
	if err != nil {
		return false, false
	}
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Linger="); ok {
			return v == "yes", true
		}
	}
	return false, false
}

func (m *systemdManager) EnableLinger(ctx context.Context) error {
	if _, err := m.o.run(ctx, "loginctl", "--no-ask-password", "enable-linger", strconv.Itoa(m.o.UID)); err != nil {
		return fmt.Errorf("turn on lingering: %w", err)
	}
	if on, known := m.Linger(ctx); known && !on {
		return errors.New("turn on lingering: loginctl gave no error, but lingering is still off")
	}
	return nil
}
