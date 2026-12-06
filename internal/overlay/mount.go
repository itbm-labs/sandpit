package overlay

import (
	"strconv"
	"strings"
)

// MountOptions gives the mount options of a review overlay:
//
//	lowerdir=/proc/self/fd/<lowerFD>,upperdir=<upper>,workdir=<work>,
//	redirect_dir=nofollow,metacopy=off,index=off[,userxattr]
//
// (on one line). The lower layer is an open file descriptor, so the path of
// the workspace can have any character. The caller must keep lowerFD open
// until the mount is done, and /proc must be mounted. MountOptions puts a
// backslash before each comma, colon and backslash in upper and work, as
// overlayfs expects.
//
// redirect_dir=nofollow and metacopy=off make sure that attributes in the
// upper layer cannot pull in other data of the lower layer. A rename of a
// lower folder then fails with EXDEV, and programs copy the folder.
func MountOptions(lowerFD int, upper, work string, userXattr bool) string {
	opts := "lowerdir=/proc/self/fd/" + strconv.Itoa(lowerFD) +
		",upperdir=" + escapeOption(upper) +
		",workdir=" + escapeOption(work) +
		",redirect_dir=nofollow,metacopy=off,index=off"
	if userXattr {
		opts += ",userxattr"
	}
	return opts
}

// optionEscaper puts a backslash before the characters that overlayfs
// reads as separators in a mount option.
var optionEscaper = strings.NewReplacer(`\`, `\\`, `,`, `\,`, `:`, `\:`)

// escapeOption escapes a path for an overlayfs mount option.
func escapeOption(p string) string { return optionEscaper.Replace(p) }
