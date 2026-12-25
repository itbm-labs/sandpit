//go:build !linux && !darwin

package update

import "errors"

func renameExchange(string, string) error { return errors.ErrUnsupported }
