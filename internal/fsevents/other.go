//go:build !linux && !(darwin && cgo) && !windows

package fsevents

// New returns ErrUnsupported on this OS. On macOS, the FSEvents source
// (fsevents_darwin.go) needs cgo. A build with CGO_ENABLED=0 gets this
// file.
func New() (Source, error) { return nil, ErrUnsupported }
