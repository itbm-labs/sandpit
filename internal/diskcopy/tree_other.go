//go:build !linux

package diskcopy

import (
	"context"
	"errors"
)

// Tree is one folder to copy, or one regular file (a shadow file).
type Tree struct {
	// Src is the folder or the file to copy.
	Src string `json:"src"`
	// Dst is the new folder or file. Its parent folder must exist.
	Dst string `json:"dst"`
}

// CopyTrees works only on Linux, the one system with a backend that keeps
// the disk of a sandbox in folders.
func CopyTrees(context.Context, []Tree, Options) (Result, error) {
	return Result{}, errors.New("a copy of a folder tree needs Linux")
}
