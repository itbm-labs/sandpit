//go:build !windows

package client

import (
	"archive/tar"
	"errors"
	"strings"
	"syscall"
	"testing"
)

// impossibleLink returns a stream with a link that the system refuses, the
// name of this link, and the function that knows the refusal.
func impossibleLink(t *testing.T) (entries []entry, name string, refusal func(error) (string, bool)) {
	t.Helper()
	// The target is not longer than maxNameLen, but symlink(2) refuses a
	// target of PATH_MAX bytes.
	long := strings.Repeat("x/", maxNameLen/2-1) + "xx"
	if len(long) != maxNameLen {
		t.Fatalf("target length %d", len(long))
	}
	return []entry{{name: "long", typ: tar.TypeSymlink, link: long}}, "long", func(err error) (string, bool) {
		return "this file system cannot keep this link", errors.Is(err, syscall.ENAMETOOLONG)
	}
}
