//go:build !unix

package paths

import "os"

func ownedByMe(os.FileInfo) bool { return true }
