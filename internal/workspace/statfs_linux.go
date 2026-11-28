//go:build linux

package workspace

import "golang.org/x/sys/unix"

// networkMagics are the statfs magic numbers of network, cluster and FUSE
// file systems. FUSE covers sshfs, rclone, GlusterFS and many sync tools.
var networkMagics = map[int64]string{
	0x6969:     "NFS",
	0xFF534D42: "CIFS",
	0x517B:     "SMB",
	0xFE534D42: "SMB2",
	0x65735546: "FUSE",
	0x01021997: "9P",
	0x5346414F: "AFS",
	0x6B414653: "AFS",
	0x00C36400: "Ceph",
	0x0BD00BD0: "Lustre",
	0x01161970: "GFS2",
	0x7461636F: "OCFS2",
	0x73757245: "Coda",
	0x564C:     "NCP",
	0x786F4256: "VirtualBox shared folder",
	0x47504653: "GPFS",
	0x013111A8: "IBRIX",
	0x6E667364: "NFS daemon",
}

// networkFS tells if p is on network or FUSE storage, and gives the name
// of the file system.
func networkFS(p string) (string, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return "", false
	}
	name, ok := networkMagics[int64(st.Type)&0xFFFFFFFF]
	return name, ok
}
