//go:build !linux

package diskcopy

import (
	"context"
	"errors"
)

// Tree is one folder to copy.
type Tree struct {
	// Src is the folder to copy.
	Src string `json:"src"`
	// Dst is the new folder. Its parent folder must exist.
	Dst string `json:"dst"`
}

// CopyTrees works only on Linux, the one system with a backend that keeps
// the disk of a sandbox in folders.
func CopyTrees(context.Context, []Tree, Options) (Result, error) {
	return Result{}, errors.New("a copy of a folder tree needs Linux")
}
