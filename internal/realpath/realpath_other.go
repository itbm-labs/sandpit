//go:build !windows

package realpath

import "path/filepath"

func eval(p string) (string, error) { return filepath.EvalSymlinks(p) }
