//go:build (dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd

package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"
)

// secretServiceName is the D-Bus name of the Secret Service.
const secretServiceName = "org.freedesktop.secrets"

// probeKeychain tells if the Secret Service is available. It never starts a
// session bus: with no bus address, the answer is "not available". It
// returns quickly when there is no Secret Service, and in all cases within
// about two keychainProbeTimeout periods.
func probeKeychain() error {
	addr, fromEnv := sessionBusAddress()
	if addr == "" {
		return errors.New("no D-Bus session bus")
	}
	ctx, cancel := context.WithTimeout(context.Background(), keychainProbeTimeout)
	defer cancel()
	if err := withTimeout(keychainProbeTimeout, func() error { return hasSecretService(ctx, addr) }); err != nil {
		return err
	}
	if !fromEnv {
		// go-keyring connects with the address in the environment. Without
		// it, the D-Bus library can try to start a new session bus.
		if err := os.Setenv("DBUS_SESSION_BUS_ADDRESS", addr); err != nil {
			return err
		}
	}
	// The service can be on the bus but not work, for example when it
	// waits for a password prompt that no one can see.
	return probeKeychainItem()
}

// sessionBusAddress finds the session bus with no autolaunch.
func sessionBusAddress() (addr string, fromEnv bool) {
	if a := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" && a != "autolaunch:" && !strings.HasPrefix(a, "autolaunch:") {
		return a, true
	}
	var dirs []string
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	dirs = append(dirs, fmt.Sprintf("/run/user/%d", os.Getuid()))
	for _, d := range dirs {
		p := filepath.Join(d, "bus")
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return "unix:path=" + dbus.EscapeBusAddressValue(p), false
		}
	}
	return "", false
}

// hasSecretService connects to the bus and asks if a program owns the
// Secret Service name or if the bus can start one.
func hasSecretService(ctx context.Context, addr string) error {
	conn, err := dbus.Connect(addr, dbus.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("connect to the D-Bus session bus: %w", err)
	}
	defer conn.Close()
	bus := conn.BusObject()
	var owned bool
	if err := bus.CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, secretServiceName).Store(&owned); err != nil {
		return fmt.Errorf("ask the D-Bus session bus: %w", err)
	}
	if owned {
		return nil
	}
	var names []string
	if err := bus.CallWithContext(ctx, "org.freedesktop.DBus.ListActivatableNames", 0).Store(&names); err != nil {
		return fmt.Errorf("ask the D-Bus session bus: %w", err)
	}
	if slices.Contains(names, secretServiceName) {
		return nil
	}
	return errors.New("no Secret Service (" + secretServiceName + ") on the D-Bus session bus")
}
