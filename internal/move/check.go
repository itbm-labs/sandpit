package move

import (
	"archive/tar"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// layerName checks the name of a layer entry with the type typ. A folder
// can have a "/" at the end. The name must be clean and relative, with no
// ".." element. The top folder of the layer is not allowed: it belongs to
// the template.
func layerName(name string, typ byte) error {
	switch {
	case name == "":
		return errors.New("has an empty name")
	case len(name) > MaxPath:
		return errors.New("has a name that is too long")
	case strings.IndexByte(name, 0) >= 0:
		return errors.New("has a NUL byte in its name")
	}
	n := name
	if strings.HasSuffix(n, "/") {
		if typ != tar.TypeDir {
			return errors.New("has a name that ends with \"/\" but is not a folder")
		}
		n = n[:len(n)-1]
	}
	switch {
	case n == "" || n == ".":
		return errors.New("is the top folder of the layer")
	case n[0] == '/':
		return errors.New("has an absolute name")
	case n == ".." || strings.HasPrefix(n, "../"):
		return errors.New(`has a ".." element in its name`)
	case path.Clean(n) != n:
		return errors.New("has a name that is not clean")
	}
	return nil
}

// layerEntry checks the type, the size and the link target of a layer
// entry. The error text does not quote the entry, because the name and the
// link target come from the guest.
func layerEntry(hdr *tar.Header) error {
	if err := layerName(hdr.Name, hdr.Typeflag); err != nil {
		return err
	}
	switch hdr.Typeflag {
	case tar.TypeReg:
		if hdr.Size < 0 {
			return errors.New("has a negative size")
		}
		return nil
	case tar.TypeDir, tar.TypeFifo, tar.TypeChar, tar.TypeBlock:
	case tar.TypeSymlink:
		switch {
		case hdr.Linkname == "":
			return errors.New("is a symbolic link with no target")
		case len(hdr.Linkname) > MaxPath:
			return errors.New("is a symbolic link with a target that is too long")
		case strings.IndexByte(hdr.Linkname, 0) >= 0:
			return errors.New("is a symbolic link with a NUL byte in its target")
		}
	case tar.TypeLink:
		if layerName(hdr.Linkname, tar.TypeReg) != nil {
			return errors.New("is a hard link with a target that is not a clean relative name in the layer")
		}
	default:
		return fmt.Errorf("has the tar type %q, which a layer cannot have", hdr.Typeflag)
	}
	if hdr.Size != 0 {
		return errors.New("is not a regular file but has data")
	}
	return nil
}

// templateLimit returns the limit of a template file that is not a blob,
// or 0 for a blob.
func templateLimit(name string) int64 {
	switch name {
	case layoutstage.IndexFile:
		return layoutstage.MaxIndex
	case layoutstage.LayoutFile:
		return layoutstage.MaxLayoutFile
	}
	return 0
}

// extentName returns the member name of the extent at off.
func extentName(off int64) string { return fmt.Sprintf("%s%016x", DiskPrefix, off) }

// parseExtentName parses the 16 lower-case hex digits of the name of an
// extent, without DiskPrefix.
func parseExtentName(s string) (int64, error) {
	if len(s) != 16 {
		return 0, errors.New("the name of a disk extent must have 16 hex digits")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return 0, errors.New("the name of a disk extent must have 16 lower-case hex digits")
		}
	}
	u, err := strconv.ParseUint(s, 16, 64)
	if err != nil || u > uint64(MaxDiskBytes) {
		return 0, errors.New("the offset of a disk extent is too large")
	}
	return int64(u), nil
}

// checkExtent checks the extent at off with size bytes. next is the end of
// the extent before it, or 0. image is the length of the disk image.
func checkExtent(off, size, next, image int64) error {
	switch {
	case off < 0 || off%ExtentAlign != 0:
		return fmt.Errorf("the disk extent at %d does not start on a %d-byte boundary", off, ExtentAlign)
	case size <= 0 || size%ExtentAlign != 0:
		return fmt.Errorf("the disk extent at %d has %d bytes, which is not a positive multiple of %d", off, size, ExtentAlign)
	case off < next:
		return fmt.Errorf("the disk extent at %d is not after the extent before it", off)
	case size > image || off > image-size:
		return fmt.Errorf("the disk extent at %d ends after the end of the disk image (%d bytes)", off, image)
	}
	return nil
}
