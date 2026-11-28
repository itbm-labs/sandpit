//go:build !linux

package fsevents

// New returns ErrUnsupported on this OS. The FSEvents source for macOS
// comes with the vz backend. It changes the build constraint of this file
// to exclude darwin.
func New() (Source, error) { return nil, ErrUnsupported }
