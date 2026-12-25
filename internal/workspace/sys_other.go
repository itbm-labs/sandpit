//go:build !unix && !windows

package workspace

import (
	"io/fs"
	"os"
)

// noBlock is 0: this system has no such flag.
const noBlock = 0

func openNoBlock(name string) (*os.File, error) { return os.Open(name) }

func linkCount(fs.FileInfo) uint64           { return 1 }
func deviceOf(string) (uint64, bool)         { return 0, false }
func fileID(fs.FileInfo) ([2]uint64, bool)   { return [2]uint64{}, false }
func fileOwner(fs.FileInfo) (int, int, bool) { return 0, 0, false }
func networkFS(string) (string, bool)        { return "", false }

func pathLinkCount(string, fs.FileInfo) uint64           { return 1 }
func pathFileID(string, fs.FileInfo) ([2]uint64, bool)   { return [2]uint64{}, false }
func rootFileID(*os.Root, fs.FileInfo) ([2]uint64, bool) { return [2]uint64{}, false }
