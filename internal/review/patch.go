package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// PatchOptions are the options of WritePatch and Stat.
type PatchOptions struct {
	// Context is the number of context lines around each change, from 0
	// to MaxContext. Stat does not use it.
	Context int
	// MaxFileBytes is the largest size of a file that the patch shows as
	// text. Zero or less means DefaultMaxFileBytes.
	MaxFileBytes int64
	// MaxBytes is the largest size of the patch. Zero or less means
	// DefaultMaxPatchBytes.
	MaxBytes int64
}

// limits gives the limits of o, with the defaults.
func (o PatchOptions) limits() (maxFile, maxPatch int64) {
	maxFile, maxPatch = o.MaxFileBytes, o.MaxBytes
	if maxFile <= 0 {
		maxFile = DefaultMaxFileBytes
	}
	if maxPatch <= 0 {
		maxPatch = DefaultMaxPatchBytes
	}
	return maxFile, maxPatch
}

// WritePatch writes the changes of d to w as a patch in the format of "git
// diff", so that "git apply" can read it. root is the host workspace, and f
// gets the content of the sandbox files.
//
// The patch has a part for each change of a file or a symbolic link that
// apply can copy. It leaves out folders, other entries and refused changes,
// because the patch must not do what apply refuses. A symbolic link shows
// its target as its content, with no newline at the end, as Git does. A
// change between a file and a symbolic link has two parts: a deletion and
// an addition. A file is binary when it is larger than o.MaxFileBytes, or
// has a NUL byte in its first BinaryProbeBytes bytes. The patch then shows
// "Binary files ... differ". It quotes the names with QuotePath, so a name
// from the guest cannot add a line to the patch.
//
// The patch has no "index" lines, because Sandpit has no Git object IDs of
// the files. When the text of a file does not fit in o.MaxBytes, the patch
// shows the file as binary. When even that does not fit, WritePatch stops
// and returns ErrPatchLimit. The lines of a file come from the guest as
// they are: show them on a terminal only in an escaped form.
func WritePatch(ctx context.Context, w io.Writer, d *Diff, root *os.Root, f Fetcher, o PatchOptions) error {
	if o.Context < 0 || o.Context > MaxContext {
		return fmt.Errorf("the number of context lines must be from 0 to %d", MaxContext)
	}
	if d == nil {
		return nil
	}
	if root == nil {
		return errors.New("the patch needs the host workspace")
	}
	maxFile, maxPatch := o.limits()
	pw := &patchWriter{
		w:       w,
		h:       newHostFS(ctx, root),
		context: o.Context,
		maxFile: maxFile,
		left:    maxPatch,
	}
	changes := textChanges(d)
	return forEachContent(ctx, changes, f, maxFile, pw.needs, pw.write)
}

// Stat reads the content of the changes of d, like WritePatch, and sets
// Binary, LinesAdded and LinesDeleted of each change of a file or a
// symbolic link that is not refused. A change between a file and a
// symbolic link counts all lines of both sides. o.Context does not change
// the result.
func Stat(ctx context.Context, d *Diff, root *os.Root, f Fetcher, o PatchOptions) error {
	if d == nil {
		return nil
	}
	if root == nil {
		return errors.New("the line count needs the host workspace")
	}
	maxFile, _ := o.limits()
	pw := &patchWriter{h: newHostFS(ctx, root), maxFile: maxFile}
	return forEachContent(ctx, textChanges(d), f, maxFile, pw.needs, func(c *Change, guest []byte) error {
		t, err := pw.texts(c, guest)
		if err != nil {
			return err
		}
		c.Binary = t.binary()
		c.LinesAdded, c.LinesDeleted = 0, 0
		if t.binary() || t.same {
			return nil
		}
		if t.oldType != "" && t.newType != "" && t.oldType != t.newType {
			_, _, c.LinesDeleted = unified(t.old, nil, 0)
			_, c.LinesAdded, _ = unified(nil, t.new, 0)
			return nil
		}
		_, c.LinesAdded, c.LinesDeleted = unified(t.old, t.new, 0)
		return nil
	})
}

// textChanges gives the changes of d that are not refused and have a file
// or a symbolic link on a side. They are in the order of d, but a change
// from a folder to a file or a link comes after the removal of the entries
// of the folder, so that a tool that applies the parts in order can do so.
func textChanges(d *Diff) []*Change {
	var out []*Change
	for i := range d.Changes {
		c := &d.Changes[i]
		if c.Refused != "" {
			continue
		}
		if textType(c.Old) != "" || textType(c.New) != "" {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b *Change) int {
		return strings.Compare(patchKey(a), patchKey(b))
	})
	return out
}

// patchKey gives the sort key of a change in the patch: pathKey, with a
// change from a folder after the entries under the folder.
func patchKey(c *Change) string {
	k := pathKey(c.Path)
	if c.Old != nil && c.Old.Type == TypeDir {
		k += "\xff"
	}
	return k
}

// textType gives the type of a side when the patch shows its content: a
// file or a symbolic link. It gives "" for no side, a folder and another
// entry.
func textType(s *Side) string {
	if s != nil && (s.Type == TypeFile || s.Type == TypeSymlink) {
		return s.Type
	}
	return ""
}

// patchWriter writes the parts of a patch.
type patchWriter struct {
	w       io.Writer
	h       *hostFS
	context int
	maxFile int64
	// left is the number of bytes that the patch can still have.
	left int64
}

// needs tells if the change c needs the content of the sandbox file.
func (pw *patchWriter) needs(c *Change) bool {
	n, o := c.New, c.Old
	if n == nil || n.Type != TypeFile || n.Size == 0 || n.Size > pw.maxFile || c.entry == nil {
		return false
	}
	if o != nil && o.Type == TypeFile {
		if o.Size > pw.maxFile {
			// The change is binary in any case.
			return false
		}
		if n.SHA256 != "" && n.SHA256 == o.SHA256 && n.Size == o.Size {
			// The content is the same; only the mode changed.
			return false
		}
	}
	return true
}

// texts holds the content of both sides of a change.
type texts struct {
	oldType, newType string
	old, new         []byte
	// oldBinary and newBinary tell that the patch shows no line diff of
	// the side.
	oldBinary, newBinary bool
	// same tells that the content of both sides is the same.
	same bool
}

// binary tells that the patch shows no line diff.
func (t texts) binary() bool { return t.oldBinary || t.newBinary }

// texts reads the content of both sides of c. guest is the content of the
// sandbox file, or nil when pw.needs gives false.
func (pw *patchWriter) texts(c *Change, guest []byte) (texts, error) {
	t := texts{oldType: textType(c.Old), newType: textType(c.New)}
	switch t.oldType {
	case TypeFile:
		if c.Old.Size > pw.maxFile {
			t.oldBinary = true
			break
		}
		data, ok, err := pw.h.readHost(c.Path, pw.maxFile)
		if err != nil {
			return t, err
		}
		if !ok {
			// The host file changed into a large file or another type,
			// or the daemon cannot read it.
			t.oldBinary = true
			break
		}
		t.old = data
		t.oldBinary = hasNUL(data)
	case TypeSymlink:
		t.old = []byte(c.Old.Link)
	}
	switch t.newType {
	case TypeFile:
		switch {
		case c.New.Size > pw.maxFile:
			t.newBinary = true
		case c.New.Size == 0:
			t.new = []byte{}
		case guest != nil:
			t.new = guest
			t.newBinary = hasNUL(guest)
		case t.oldType == TypeFile && c.New.SHA256 != "" && c.New.SHA256 == c.Old.SHA256:
			// The content is the same, so the sandbox side is binary
			// when the host side is.
			t.newBinary = t.oldBinary
		default:
			t.newBinary = true
		}
	case TypeSymlink:
		t.new = []byte(c.New.Link)
	}
	switch {
	case t.oldType != t.newType:
	case t.oldType == TypeFile && c.Old.SHA256 != "" && c.Old.SHA256 == c.New.SHA256 && c.Old.Size == c.New.Size:
		t.same = true
	case !t.binary() && bytes.Equal(t.old, t.new):
		t.same = true
	}
	return t, nil
}

// hasNUL tells if the first BinaryProbeBytes bytes of b have a NUL byte.
func hasNUL(b []byte) bool {
	return bytes.IndexByte(b[:min(len(b), BinaryProbeBytes)], 0) >= 0
}

// write writes the parts of the change c.
func (pw *patchWriter) write(c *Change, guest []byte) error {
	t, err := pw.texts(c, guest)
	if err != nil {
		return err
	}
	switch {
	case t.oldType == "" && t.newType == "":
		return nil
	case t.oldType != "" && t.newType != "" && t.oldType != t.newType:
		// Git shows a change between a file and a symbolic link as a
		// deletion and an addition.
		del := t
		del.newType, del.new, del.newBinary, del.same = "", nil, false, false
		add := t
		add.oldType, add.old, add.oldBinary, add.same = "", nil, false, false
		if err := pw.part(c.Path, c.Old, nil, del); err != nil {
			return err
		}
		return pw.part(c.Path, nil, c.New, add)
	case t.oldType == "":
		return pw.part(c.Path, nil, c.New, t)
	case t.newType == "":
		return pw.part(c.Path, c.Old, nil, t)
	}
	return pw.part(c.Path, c.Old, c.New, t)
}

// part writes one part of the patch for the path p. old or new is nil for
// an addition or a deletion.
func (pw *patchWriter) part(p string, old, new *Side, t texts) error {
	a, b := QuotePath("a/"+p), QuotePath("b/"+p)
	oldMode, newMode := gitMode(old, nil), gitMode(new, old)
	if old != nil && new != nil && t.same && oldMode == newMode {
		return nil
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "diff --git %s %s\n", a, b)
	switch {
	case old == nil:
		fmt.Fprintf(&head, "new file mode %s\n", newMode)
	case new == nil:
		fmt.Fprintf(&head, "deleted file mode %s\n", oldMode)
	case oldMode != newMode:
		fmt.Fprintf(&head, "old mode %s\nnew mode %s\n", oldMode, newMode)
	}
	la, lb := a, b
	if old == nil {
		la = "/dev/null"
	}
	if new == nil {
		lb = "/dev/null"
	}
	binary := fmt.Sprintf("Binary files %s and %s differ\n", la, lb)
	var body []byte
	switch {
	case t.same:
	case t.binary():
		body = []byte(binary)
	default:
		hunks, _, _ := unified(t.old, t.new, pw.context)
		if len(hunks) > 0 {
			var bb bytes.Buffer
			fmt.Fprintf(&bb, "--- %s%s\n+++ %s%s\n", la, labelTab(la), lb, labelTab(lb))
			bb.Write(hunks)
			body = bb.Bytes()
		}
	}
	if int64(head.Len()+len(body)) > pw.left && !t.same && !t.binary() {
		// The text does not fit: show the file as binary.
		body = []byte(binary)
	}
	if int64(head.Len()+len(body)) > pw.left {
		return ErrPatchLimit
	}
	pw.left -= int64(head.Len() + len(body))
	if _, err := pw.w.Write(head.Bytes()); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := pw.w.Write(body); err != nil {
			return err
		}
	}
	return nil
}

// labelTab gives the tab that Git writes after a "---" or "+++" label with
// a space, so that the end of the name is clear.
func labelTab(label string) string {
	if strings.ContainsRune(label, ' ') {
		return "\t"
	}
	return ""
}

// gitMode gives the mode of a side in the form of Git: 120000 for a
// symbolic link, 100755 for a file with the execute bit of the owner, else
// 100644. When the host keeps no modes, a modified file keeps the mode of
// the host side other, so the patch shows no mode change.
func gitMode(s, other *Side) string {
	if s == nil {
		return ""
	}
	if s.Type == TypeSymlink {
		return "120000"
	}
	if !hostModes && other != nil && other.Type == TypeFile {
		return gitMode(other, nil)
	}
	if s.Mode&0o100 != 0 {
		return "100755"
	}
	return "100644"
}
