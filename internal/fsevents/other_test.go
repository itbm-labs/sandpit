//go:build !linux && !(darwin && cgo) && !windows

package fsevents

import (
	"errors"
	"testing"
)

func TestNewUnsupported(t *testing.T) {
	if s, err := New(); s != nil || !errors.Is(err, ErrUnsupported) {
		t.Errorf("New() = %v, %v; want ErrUnsupported", s, err)
	}
}
