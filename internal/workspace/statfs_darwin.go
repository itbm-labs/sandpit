//go:build darwin

package workspace

import (
	"strings"

	"golang.org/x/sys/unix"
)

// networkTypes are macOS file system type names of network and FUSE
// storage.
var networkTypes = map[string]string{
	"nfs":     "NFS",
	"smbfs":   "SMB",
	"afpfs":   "AFP",
	"webdav":  "WebDAV",
	"ftp":     "FTP",
	"macfuse": "FUSE",
	"osxfuse": "FUSE",
	"fusefs":  "FUSE",
	"fuse":    "FUSE",
}

// networkFS tells if p is on network or FUSE storage, and gives the name
// of the file system.
func networkFS(p string) (string, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return "", false
	}
	b := st.Fstypename[:]
	n := 0
	for n < len(b) && b[n] != 0 {
		n++
	}
	t := strings.ToLower(string(b[:n]))
	if name, ok := networkTypes[t]; ok {
		return name, true
	}
	if strings.Contains(t, "fuse") {
		return "FUSE", true
	}
	return "", false
}
