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
	// DefaultMaxPatchBytes, or DefaultMaxBinaryPatchBytes with Binary.
	MaxBytes int64
	// Binary puts the content of the binary files in the patch, as "git
	// diff --binary" does. Stat does not use it.
	Binary bool
	// MaxBinaryBytes is the largest size of a file of which the patch has
	// the content with Binary. Zero or less means DefaultMaxBinaryBytes.
	MaxBinaryBytes int64
	// SHA256 tells that the Git repository of the workspace uses SHA-256
	// object IDs, and not SHA-1.
	SHA256 bool
}

// limits gives the limits of o, with the defaults. maxRead is the largest
// size of a file that WritePatch reads.
func (o PatchOptions) limits() (maxFile, maxRead, maxPatch int64) {
	maxFile, maxPatch = o.MaxFileBytes, o.MaxBytes
	if maxFile <= 0 {
		maxFile = DefaultMaxFileBytes
	}
	if maxPatch <= 0 {
		maxPatch = DefaultMaxPatchBytes
		if o.Binary {
			maxPatch = DefaultMaxBinaryPatchBytes
		}
	}
	maxRead = maxFile
	if o.Binary {
		maxRead = o.MaxBinaryBytes
		if maxRead <= 0 {
			maxRead = DefaultMaxBinaryBytes
		}
		maxRead = max(maxRead, maxFile)
	}
	return maxFile, maxRead, maxPatch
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
// "Binary files ... differ", or the content of both sides with o.Binary. It
// quotes the names with QuotePath, so a name from the guest cannot add a
// line to the patch.
//
// Each part has an "index" line with the full Git object IDs of both sides.
// "git apply" needs it for a binary file. It refuses a patch that shows a
// binary file with no content, and does not leave the file out silently.
// For a file that is too large to read, the patch has no index line: it
// then has a mode line in its place, because "git apply" does not see a
// part with neither of them.
//
// When the text or the binary content of a file does not fit in
// o.MaxBytes, the patch shows only that the file is different. When even
// that does not fit, WritePatch stops and returns ErrPatchLimit. The lines
// of a file come from the guest as they are: show them on a terminal only
// in an escaped form.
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
	maxFile, maxRead, maxPatch := o.limits()
	pw := &patchWriter{
		w:       w,
		h:       newHostFS(ctx, root),
		context: o.Context,
		maxFile: maxFile,
		maxRead: maxRead,
		left:    maxPatch,
		full:    o.Binary,
		sha256:  o.SHA256,
	}
	changes := textChanges(d)
	return forEachContent(ctx, changes, f, maxRead, pw.needs, pw.write)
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
	o.Binary = false
	maxFile, _, _ := o.limits()
	pw := &patchWriter{h: newHostFS(ctx, root), maxFile: maxFile, maxRead: maxFile}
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
	// maxFile is the largest size of a file that the patch shows as text,
	// and maxRead the largest size of a file that the patchWriter reads.
	maxFile, maxRead int64
	// left is the number of bytes that the patch can still have.
	left int64
	// full puts the content of the binary files in the patch.
	full bool
	// sha256 tells the hash of the object IDs.
	sha256 bool
}

// needs tells if the change c needs the content of the sandbox file.
func (pw *patchWriter) needs(c *Change) bool {
	n, o := c.New, c.Old
	if n == nil || n.Type != TypeFile || n.Size == 0 || n.Size > pw.maxRead || c.entry == nil {
		return false
	}
	if o != nil && o.Type == TypeFile {
		if o.Size > pw.maxRead {
			// The patch shows no content in any case.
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
	// oldLost and newLost tell that old or new is not the content of the
	// side, because the file is too large or the daemon cannot read it.
	oldLost, newLost bool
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
		if c.Old.Size > pw.maxRead {
			t.oldBinary, t.oldLost = true, true
			break
		}
		data, ok, err := pw.h.readHost(c.Path, pw.maxRead)
		if err != nil {
			return t, err
		}
		if !ok {
			// The host file changed into a large file or another type,
			// or the daemon cannot read it.
			t.oldBinary, t.oldLost = true, true
			break
		}
		t.old = data
		t.oldBinary = pw.isBinary(data)
	case TypeSymlink:
		t.old = []byte(c.Old.Link)
	}
	switch t.newType {
	case TypeFile:
		switch {
		case c.New.Size > pw.maxRead:
			t.newBinary, t.newLost = true, true
		case c.New.Size == 0:
			t.new = []byte{}
		case guest != nil:
			t.new = guest
			t.newBinary = pw.isBinary(guest)
		case t.oldType == TypeFile && c.New.SHA256 != "" && c.New.SHA256 == c.Old.SHA256:
			// The content is the same, so the sandbox side is binary
			// when the host side is.
			t.newBinary, t.newLost = t.oldBinary, true
		default:
			t.newBinary, t.newLost = true, true
		}
	case TypeSymlink:
		t.new = []byte(c.New.Link)
	}
	switch {
	case t.oldType != t.newType:
	case t.oldType == TypeFile && c.Old.SHA256 != "" && c.Old.SHA256 == c.New.SHA256 && c.Old.Size == c.New.Size:
		t.same = true
	case !t.oldLost && !t.newLost && bytes.Equal(t.old, t.new):
		t.same = true
	}
	return t, nil
}

// isBinary tells if the patch shows no line diff for a file with the
// content data.
func (pw *patchWriter) isBinary(data []byte) bool {
	return int64(len(data)) > pw.maxFile || hasNUL(data)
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
		del.newType, del.new, del.newBinary, del.newLost, del.same = "", nil, false, false, false
		add := t
		add.oldType, add.old, add.oldBinary, add.oldLost, add.same = "", nil, false, false, false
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
	if !t.same {
		switch {
		case t.oldLost || t.newLost:
			if old != nil && new != nil && oldMode == newMode {
				fmt.Fprintf(&head, "old mode %s\nnew mode %s\n", oldMode, newMode)
			}
		default:
			oldID, newID := zeroID(pw.sha256), zeroID(pw.sha256)
			if old != nil {
				oldID = blobID(t.old, pw.sha256)
			}
			if new != nil {
				newID = blobID(t.new, pw.sha256)
			}
			fmt.Fprintf(&head, "index %s..%s", oldID, newID)
			if oldMode == newMode {
				fmt.Fprintf(&head, " %s", oldMode)
			}
			head.WriteByte('\n')
		}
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
		if pw.full && !t.oldLost && !t.newLost &&
			int64(head.Len())+binaryPatchSize(int64(len(t.old)), int64(len(t.new))) <= pw.left {
			return pw.writeOut(head.Bytes(), func(w io.Writer) error { return writeBinaryPatch(w, t.old, t.new) })
		}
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
	return pw.writeOut(head.Bytes(), func(w io.Writer) error {
		_, err := w.Write(body)
		return err
	})
}

// writeOut writes the header of a part, and then its body with the
// function body. It counts the bytes.
func (pw *patchWriter) writeOut(head []byte, body func(io.Writer) error) error {
	cw := &countWriter{w: pw.w}
	defer func() { pw.left -= cw.n }()
	if _, err := cw.Write(head); err != nil {
		return err
	}
	return body(cw)
}

// countWriter counts the bytes that it writes to w.
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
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
