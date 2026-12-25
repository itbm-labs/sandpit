//go:build !unix

package update

import "errors"

// Windows has no tarball of a release. The MSI file replaces the files.

func checkOwner(string) error { return errors.ErrUnsupported }

func lock(string) (func(), error) { return nil, errors.ErrUnsupported }
