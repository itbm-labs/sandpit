//go:build !linux

package ownership

import "context"

// GiveBack returns ErrUnsupported.
func GiveBack(context.Context, string, []string, Options) (Report, error) {
	return Report{}, ErrUnsupported
}
