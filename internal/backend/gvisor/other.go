//go:build !linux

package gvisor

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
)

var errNeedsLinux = errors.New("the gVisor backend needs Linux")

// driver on other systems only tells that the backend needs Linux.
type driver struct{}

func newDriver(Options) (backend.Driver, error) { return driver{}, nil }

func (driver) Name() string { return Name }

func (driver) Check(context.Context) backend.Check {
	return backend.Check{Name: Name, Reason: errNeedsLinux.Error()}
}

func (driver) Prepare(context.Context, *backend.Spec) error      { return errNeedsLinux }
func (driver) Start(context.Context, *backend.Spec) error        { return errNeedsLinux }
func (driver) Stop(context.Context, string, time.Duration) error { return errNeedsLinux }
func (driver) Remove(context.Context, string) error              { return errNeedsLinux }
func (driver) Status(context.Context, string) (backend.Status, error) {
	return backend.Status{}, errNeedsLinux
}
func (driver) DialHelper(context.Context, string) (net.Conn, error) { return nil, errNeedsLinux }
func (driver) DialGuest(context.Context, string) (net.Conn, error)  { return nil, errNeedsLinux }
func (driver) DiskUsage(context.Context, string) (int64, error)     { return 0, errNeedsLinux }
func (driver) UnpackLayers(context.Context, []string, string) error { return errNeedsLinux }

// RemoveTree removes a folder that can hold files of subordinate IDs. It
// needs Linux.
func (driver) RemoveTree(context.Context, string) error { return errNeedsLinux }

// ExportChanges writes the changes of a stopped sandbox as one OCI layer.
// It needs Linux.
func (driver) ExportChanges(context.Context, string, backend.ExportOptions, io.Writer) (backend.ExportStats, error) {
	return backend.ExportStats{}, errNeedsLinux
}

// ReviewList writes the entries of the review overlay of a stopped sandbox.
// It needs Linux.
func (driver) ReviewList(context.Context, string, io.Writer) error { return errNeedsLinux }

// ReviewGet writes a tar stream of entries of the review overlay of a
// stopped sandbox. It needs Linux.
func (driver) ReviewGet(context.Context, string, []string, io.Writer) error { return errNeedsLinux }
