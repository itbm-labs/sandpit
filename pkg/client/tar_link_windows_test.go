package client

import (
	"archive/tar"
	"fmt"
	"testing"
)

// maxNTFSLinks is the most names of one file on NTFS.
const maxNTFSLinks = 1024

// impossibleLink returns a stream with a link that the system refuses, the
// name of this link, and the function that knows the refusal. Windows
// accepts each link target that ExtractTar accepts, so the stream has one
// hard link more than NTFS allows.
func impossibleLink(t *testing.T) (entries []entry, name string, refusal func(error) (string, bool)) {
	t.Helper()
	entries = []entry{{name: "f", typ: tar.TypeReg, body: "f"}}
	for i := 1; i < maxNTFSLinks; i++ {
		entries = append(entries, entry{name: fmt.Sprintf("l%d", i), typ: tar.TypeLink, link: "f"})
	}
	entries = append(entries, entry{name: "over", typ: tar.TypeLink, link: "f"})
	return entries, "over", windowsLinkRefusal
}
