// Package savelayer checks the layer of a template save before the store
// keeps it.
//
// A template save turns the upper layer of a sandbox into one OCI image
// layer: an uncompressed tar stream. The data of that layer comes from the
// sandbox, so the daemon treats it as untrusted, also when its own exporter
// wrote the tar. Filter reads the tar again and writes a new, normalised
// tar:
//
//   - It checks each name, type and size, and applies limits.
//   - It leaves out the excluded paths, for example the history files and
//     the credential files of an agent.
//   - Scrubbers remove what sandpit-init wrote at the start of the
//     sandbox: the Sandpit CA in the CA bundles, the Git identity of the
//     host user, and marked configuration files.
//   - A Scanner looks for placeholders and secret values in the content of
//     each file, in each link target, in each name and in each extended
//     attribute. A finding stops the save. The caller cannot turn this off.
//
// Findings and error messages hold the path and the name of a pattern,
// never the value that matched.
package savelayer

import (
	"archive/tar"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// Limits of Filter.
const (
	// DefaultMaxEntries is the default and the largest value of
	// Options.MaxEntries.
	DefaultMaxEntries int64 = 2_000_000
	// DefaultMaxBytes is the default and the largest value of
	// Options.MaxBytes: 64 GiB.
	DefaultMaxBytes int64 = 64 << 30
	// MaxPath is the largest length of a name or a link target in bytes.
	MaxPath = 4096
	// MaxScrubSize is the largest file that a scrubber reads. Filter
	// drops a larger file that a scrubber selects, and lists it in
	// Result.Dropped.
	MaxScrubSize = 8 << 20
	// MaxDropped is the largest number of paths in Result.Dropped.
	MaxDropped = 100
	// MaxFindings is the largest number of items in Result.Findings.
	MaxFindings = 100
)

// The kinds of a Finding: the part of the entry that has the pattern.
const (
	FindingContent = "content"
	FindingName    = "name"
	FindingLink    = "link"
	FindingXattr   = "xattr"
)

var (
	// ErrFindings tells that the scanner found a pattern in the layer.
	// Result.Findings then names the paths.
	ErrFindings = errors.New("the layer has secret material")
	// ErrLimit tells that the layer is larger than Options.MaxBytes or
	// Options.MaxEntries.
	ErrLimit = errors.New("the layer is larger than the limit")
	// ErrInvalid tells that the tar stream is not a valid layer, for
	// example because a name is not clean.
	ErrInvalid = errors.New("the layer is not a valid image layer")
)

// The names of the OCI whiteout files.
const (
	whiteoutPrefix = ".wh."
	whiteoutMeta   = ".wh..wh."
	opaqueMarker   = ".wh..wh..opq"
)

// paxCapability is the only PAX record that Filter keeps, other than the
// records that the tar writer makes for the name, the link target, the
// size and the time.
const paxCapability = "SCHILY.xattr.security.capability"

// maxID is the largest owner ID. Linux uses (uid_t)-1 as "no ID".
const maxID = 1<<32 - 2

// copyBuf is the size of the buffer that copies the content of a file.
const copyBuf = 64 << 10

// Options are the options of Filter.
type Options struct {
	// Exclude holds guest paths that Filter leaves out, with all entries
	// under them. A path is absolute ("/home/agent/.cache") or relative
	// to the root folder ("home/agent/.cache"). It must be clean. A
	// whiteout of an excluded path is left out too.
	Exclude []string
	// Scrubbers change or drop files before the scanner reads them. Each
	// scrubber whose Match selects a file gets the output of the one
	// before it.
	Scrubbers []Scrubber
	// Scanner finds the patterns. Nil means no scan.
	Scanner *Scanner
	// MaxBytes limits the size of the input tar stream and of the output
	// tar stream. Zero or less, or more than DefaultMaxBytes, means
	// DefaultMaxBytes. Give the disk limit of the sandbox when it is
	// smaller.
	MaxBytes int64
	// MaxEntries limits the number of entries of the input. Zero or less,
	// or more than DefaultMaxEntries, means DefaultMaxEntries.
	MaxEntries int64
}

// Finding is a pattern that the scanner found in an entry.
type Finding struct {
	// Path is the guest path of the entry, for example
	// "/home/agent/.config/tool.json". It comes from the sandbox: Filter
	// replaces control characters, bidi controls and bytes that are not
	// UTF-8 with "?", and cuts a long path.
	Path string `json:"path"`
	// Kind is the part of the entry that has the pattern: FindingContent,
	// FindingName, FindingLink or FindingXattr.
	Kind string `json:"kind"`
	// Name is the Pattern.Name of the pattern.
	Name string `json:"name"`
}

// Result is the result of Filter.
type Result struct {
	// Entries is the number of entries in the output.
	Entries int64 `json:"entries"`
	// Bytes is the size of the output tar stream in bytes.
	Bytes int64 `json:"bytes"`
	// Dropped holds the guest paths of the entries that a template cannot
	// hold, and that Filter left out: devices, sockets and other types,
	// bad whiteout files, hard links to an entry that is not in the
	// output, hard links at a path that a scrubber reads, and files that
	// are too large for a scrubber. It holds at
	// most MaxDropped paths, cleaned as Finding.Path. Excluded paths, and
	// files that a scrubber drops, are not in it.
	Dropped []string `json:"dropped,omitempty"`
	// DroppedCount is the number of dropped entries, also those that are
	// not in Dropped.
	DroppedCount int64 `json:"dropped_count,omitempty"`
	// Findings holds at most MaxFindings findings, in the order of the
	// entries.
	Findings []Finding `json:"findings,omitempty"`
	// FindingFiles is the number of entries with at least one finding,
	// also those that are not in Findings.
	FindingFiles int64 `json:"finding_files,omitempty"`
}

// Filter reads the uncompressed layer tar r, and writes a new, normalised
// tar to w. The rules:
//
//   - A name must be relative and clean, with no ".." element and no NUL,
//     and at most MaxPath bytes. Only a folder name can end with "/".
//     Filter returns an error that matches ErrInvalid for a bad name.
//   - Filter keeps regular files, folders, symbolic links, hard links and
//     FIFOs. A hard link must point to a regular file or a hard link
//     earlier in the output, and no scrubber may read its path. Filter
//     drops other types (devices, GNU sparse files) and lists them in
//     Result.Dropped.
//   - A whiteout ".wh.<name>" and an opaque marker ".wh..wh..opq" must be
//     empty regular files. Filter drops other ".wh." entries, and an
//     opaque marker of the root folder, which would hide the whole base.
//   - Each entry keeps its type, its permission bits (07777), its owner
//     IDs and its modification time in whole seconds. Filter drops the
//     owner names and all PAX records except a valid
//     "SCHILY.xattr.security.capability" of a regular file. The tar
//     writer makes the records for long names, large sizes and old times.
//   - The scanner reads all that goes into the output. A finding does not
//     stop the read: Filter reads the whole layer to find all findings,
//     but writes nothing more to w after the first one. It then returns an
//     error that matches ErrFindings.
//
// When the input or the output gets larger than o.MaxBytes, or the input
// has more than o.MaxEntries entries, Filter returns an error that matches
// ErrLimit. After an error, the data in w is not a valid layer.
func Filter(ctx context.Context, r io.Reader, w io.Writer, o Options) (Result, error) {
	f, err := newFilter(ctx, r, w, o)
	if err != nil {
		return Result{}, err
	}
	err = f.run()
	f.res.Bytes = f.out.n
	return f.res, err
}

// filter is the state of one Filter call.
type filter struct {
	ctx        context.Context
	maxEntries int64
	scrubbers  []Scrubber
	links      []LinkScrubber
	scanner    *Scanner
	content    *Stream // the content of the current file
	small      *Stream // names, link targets and attributes
	exclude    map[string]bool
	in         *countReader
	out        *limitWriter
	tr         *tar.Reader
	tw         *tar.Writer
	// files holds a hash of the name of each regular file and hard link
	// in the output, for the targets of hard links.
	files map[uint64]struct{}
	seed  maphash.Seed
	seen  int64 // input entries
	buf   []byte
	res   Result
	// flagged tells that the current entry has a finding.
	flagged bool
}

func newFilter(ctx context.Context, r io.Reader, w io.Writer, o Options) (*filter, error) {
	maxBytes := o.MaxBytes
	if maxBytes <= 0 || maxBytes > DefaultMaxBytes {
		maxBytes = DefaultMaxBytes
	}
	maxEntries := o.MaxEntries
	if maxEntries <= 0 || maxEntries > DefaultMaxEntries {
		maxEntries = DefaultMaxEntries
	}
	f := &filter{
		ctx:        ctx,
		maxEntries: maxEntries,
		scrubbers:  o.Scrubbers,
		scanner:    o.Scanner,
		exclude:    map[string]bool{},
		in:         &countReader{r: r, max: maxBytes},
		out:        &limitWriter{w: w, max: maxBytes},
		files:      map[uint64]struct{}{},
		seed:       maphash.MakeSeed(),
		buf:        make([]byte, copyBuf),
	}
	for _, s := range o.Scrubbers {
		if l, ok := s.(LinkScrubber); ok {
			f.links = append(f.links, l)
		}
	}
	if f.scanner != nil && f.scanner.Len() > 0 {
		f.content = f.scanner.NewStream()
		f.small = f.scanner.NewStream()
	} else {
		f.scanner = nil
	}
	for _, e := range o.Exclude {
		p, err := cleanExclude(e)
		if err != nil {
			return nil, err
		}
		f.exclude[p] = true
	}
	f.tr = tar.NewReader(f.in)
	f.tw = tar.NewWriter(f.out)
	return f, nil
}

// cleanExclude gives an exclusion as a clean relative path.
func cleanExclude(e string) (string, error) {
	p := strings.TrimLeft(e, "/")
	if p == "" || len(e) > MaxPath || strings.IndexByte(p, 0) >= 0 || path.Clean(p) != p ||
		p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("savelayer: invalid exclusion %s", quote(e))
	}
	return p, nil
}

func (f *filter) run() error {
	for {
		if err := f.ctx.Err(); err != nil {
			return err
		}
		hdr, err := f.tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return f.readErr(err)
		}
		f.seen++
		if f.seen > f.maxEntries {
			return fmt.Errorf("the layer has more than %d entries: %w", f.maxEntries, ErrLimit)
		}
		if err := f.entry(hdr); err != nil {
			return err
		}
	}
	// Read the rest, so that a writer of a pipe does not block. Data after
	// the end of the archive does not go into the output.
	if _, err := io.Copy(io.Discard, f.in); err != nil {
		return f.readErr(err)
	}
	if f.res.FindingFiles > 0 {
		return ErrFindings
	}
	if err := f.tw.Close(); err != nil {
		return f.writeErr(err)
	}
	return nil
}

// readErr wraps an error of the input.
func (f *filter) readErr(err error) error {
	switch {
	case errors.Is(err, ErrLimit), f.ctx.Err() != nil && errors.Is(err, f.ctx.Err()):
		return err
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, tar.ErrHeader), errors.Is(err, tar.ErrInsecurePath):
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return fmt.Errorf("read the layer: %w", err)
}

// writeErr wraps an error of the output.
func (f *filter) writeErr(err error) error {
	if errors.Is(err, ErrLimit) {
		return err
	}
	if strings.HasPrefix(err.Error(), "archive/tar:") {
		// The text of an error of the tar writer can quote a name or a
		// link target, which come from the sandbox.
		return fmt.Errorf("%w: the tar writer cannot write the entry number %d", ErrInvalid, f.seen)
	}
	return fmt.Errorf("write the layer: %w", err)
}

// invalid gives an ErrInvalid error for the entry with the name raw. The
// error names the entry by its number when the scanner finds a pattern in
// the name, so that no value goes into the error.
func (f *filter) invalid(raw, why string) error {
	id := quote(raw)
	if f.scanner != nil {
		f.small.Reset()
		_, _ = f.small.Write([]byte(raw))
		if len(f.small.Finish()) > 0 {
			id = fmt.Sprintf("number %d", f.seen)
		}
	}
	return fmt.Errorf("%w: the entry %s %s", ErrInvalid, id, why)
}

// entry handles one entry of the input.
func (f *filter) entry(hdr *tar.Header) error {
	if hdr.Typeflag == tar.TypeXGlobalHeader {
		return nil
	}
	name, slash, err := cleanName(hdr.Name)
	if err != nil {
		return f.invalid(hdr.Name, err.Error())
	}
	if name == "." {
		if hdr.Typeflag == tar.TypeDir {
			// The root folder belongs to the base template.
			return nil
		}
		return f.invalid(hdr.Name, "replaces the root folder")
	}
	if slash && hdr.Typeflag != tar.TypeDir {
		return f.invalid(hdr.Name, "has a name that ends with \"/\" but is not a folder")
	}
	gpath := "/" + name
	f.flagged = false
	dir, base := path.Split(name)
	if strings.HasPrefix(base, whiteoutPrefix) {
		return f.whiteout(hdr, name, gpath, strings.TrimSuffix(dir, "/"), base)
	}
	if f.isExcluded(name) {
		return nil
	}
	if hdr.Uid < 0 || int64(hdr.Uid) > maxID || hdr.Gid < 0 || int64(hdr.Gid) > maxID {
		return f.invalid(hdr.Name, "has a bad owner ID")
	}
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			f.drop(gpath)
			return nil
		}
	}
	out := &tar.Header{
		Name:    name,
		Mode:    hdr.Mode & 0o7777,
		Uid:     hdr.Uid,
		Gid:     hdr.Gid,
		ModTime: modTime(hdr.ModTime),
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		out.Typeflag = tar.TypeDir
		out.Name += "/"
	case tar.TypeReg:
		return f.file(hdr, out, gpath)
	case tar.TypeSymlink:
		return f.symlink(hdr, out, gpath)
	case tar.TypeLink:
		return f.hardLink(hdr, out, gpath)
	case tar.TypeFifo:
		out.Typeflag = tar.TypeFifo
	default:
		// Devices, sockets, GNU sparse files and unknown types.
		f.drop(gpath)
		return nil
	}
	f.scanSmall(gpath, FindingName, name)
	f.forget(name)
	return f.write(out)
}

// whiteout handles a whiteout entry or an opaque marker. dir is the
// folder of the entry, "" for the root folder.
func (f *filter) whiteout(hdr *tar.Header, name, gpath, dir, base string) error {
	if hdr.Typeflag != tar.TypeReg || hdr.Size != 0 {
		// Not a whiteout that an exporter writes, and a layer cannot
		// hold a file with this name.
		f.drop(gpath)
		return nil
	}
	target := dir
	switch {
	case base == opaqueMarker:
		if dir == "" {
			// It would hide all files of the base template.
			f.drop(gpath)
			return nil
		}
	case strings.HasPrefix(base, whiteoutMeta):
		// Other AUFS metadata, for example ".wh..wh.plnk".
		f.drop(gpath)
		return nil
	default:
		t := strings.TrimPrefix(base, whiteoutPrefix)
		if t == "" || t == "." || t == ".." {
			f.drop(gpath)
			return nil
		}
		target = path.Join(dir, t)
	}
	if f.isExcluded(target) {
		return nil
	}
	f.scanSmall(gpath, FindingName, name)
	return f.write(&tar.Header{Typeflag: tar.TypeReg, Name: name, ModTime: modTime(hdr.ModTime)})
}

// file handles a regular file.
func (f *filter) file(hdr, out *tar.Header, gpath string) error {
	out.Typeflag = tar.TypeReg
	if v, ok := hdr.PAXRecords[paxCapability]; ok && validCapability(v) {
		out.PAXRecords = map[string]string{paxCapability: v}
	}
	var scrubs []Scrubber
	for _, s := range f.scrubbers {
		if s.Match(gpath) {
			scrubs = append(scrubs, s)
		}
	}
	if len(scrubs) > 0 {
		return f.scrubbedFile(hdr, out, gpath, scrubs)
	}
	f.scanSmall(gpath, FindingName, out.Name)
	if v, ok := out.PAXRecords[paxCapability]; ok {
		f.scanSmall(gpath, FindingXattr, v)
	}
	out.Size = hdr.Size
	if err := f.write(out); err != nil {
		return err
	}
	if f.scanner != nil {
		f.content.Reset()
	}
	var n int64
	for {
		if err := f.ctx.Err(); err != nil {
			return err
		}
		k, err := f.tr.Read(f.buf)
		if k > 0 {
			n += int64(k)
			if f.scanner != nil {
				_, _ = f.content.Write(f.buf[:k])
			}
			if _, werr := f.tw.Write(f.buf[:k]); werr != nil {
				return f.writeErr(werr)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return f.readErr(err)
		}
	}
	if n != hdr.Size {
		return f.invalid(hdr.Name, "has less data than its size")
	}
	if f.scanner != nil {
		f.report(gpath, FindingContent, f.content.Finish())
	}
	f.remember(out.Name)
	return nil
}

// scrubbedFile handles a regular file that scrubbers selected.
func (f *filter) scrubbedFile(hdr, out *tar.Header, gpath string, scrubs []Scrubber) error {
	if hdr.Size > MaxScrubSize {
		f.drop(gpath)
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f.tr, MaxScrubSize+1))
	if err != nil {
		return f.readErr(err)
	}
	if int64(len(data)) != hdr.Size {
		return f.invalid(hdr.Name, "has less data than its size")
	}
	for _, s := range scrubs {
		var drop bool
		if data, drop = s.Scrub(gpath, data); drop {
			return nil
		}
	}
	f.scanSmall(gpath, FindingName, out.Name)
	if v, ok := out.PAXRecords[paxCapability]; ok {
		f.scanSmall(gpath, FindingXattr, v)
	}
	if f.scanner != nil {
		f.small.Reset()
		_, _ = f.small.Write(data)
		f.report(gpath, FindingContent, f.small.Finish())
	}
	out.Size = int64(len(data))
	if err := f.write(out); err != nil {
		return err
	}
	if _, err := f.tw.Write(data); err != nil {
		return f.writeErr(err)
	}
	f.remember(out.Name)
	return nil
}

// symlink handles a symbolic link.
func (f *filter) symlink(hdr, out *tar.Header, gpath string) error {
	link := hdr.Linkname
	if link == "" || len(link) > MaxPath || strings.IndexByte(link, 0) >= 0 {
		return f.invalid(hdr.Name, "has a bad link target")
	}
	for _, l := range f.links {
		if l.DropLink(gpath, link) {
			return nil
		}
	}
	out.Typeflag = tar.TypeSymlink
	out.Linkname = link
	f.scanSmall(gpath, FindingName, out.Name)
	f.scanSmall(gpath, FindingLink, link)
	f.forget(out.Name)
	return f.write(out)
}

// hardLink handles a hard link.
func (f *filter) hardLink(hdr, out *tar.Header, gpath string) error {
	target, slash, err := cleanName(hdr.Linkname)
	if err != nil || slash || target == "." {
		return f.invalid(hdr.Name, "has a bad link target")
	}
	if target == out.Name || !f.has(target) {
		// The target is excluded, dropped or not in the layer.
		f.drop(gpath)
		return nil
	}
	for _, s := range f.scrubbers {
		if s.Match(gpath) {
			// A scrubber must read the content at this path, but a hard
			// link gets the content of its target, which no scrubber
			// read. The file of the base template then stays.
			f.drop(gpath)
			return nil
		}
	}
	out.Typeflag = tar.TypeLink
	out.Linkname = target
	f.scanSmall(gpath, FindingName, out.Name)
	f.scanSmall(gpath, FindingLink, target)
	if err := f.write(out); err != nil {
		return err
	}
	f.remember(out.Name)
	return nil
}

// write writes one header to the output.
func (f *filter) write(hdr *tar.Header) error {
	if err := f.tw.WriteHeader(hdr); err != nil {
		return f.writeErr(err)
	}
	f.res.Entries++
	return nil
}

// isExcluded tells if the clean relative path name is an excluded path or
// is under one.
func (f *filter) isExcluded(name string) bool {
	if len(f.exclude) == 0 {
		return false
	}
	for p := name; ; {
		if f.exclude[p] {
			return true
		}
		i := strings.LastIndexByte(p, '/')
		if i < 0 {
			return false
		}
		p = p[:i]
	}
}

// drop records an entry that the output cannot hold.
func (f *filter) drop(gpath string) {
	f.res.DroppedCount++
	if len(f.res.Dropped) < MaxDropped {
		f.res.Dropped = append(f.res.Dropped, cleanPath(gpath))
	}
}

// scanSmall scans a short value of the current entry.
func (f *filter) scanSmall(gpath, kind, v string) {
	if f.scanner == nil {
		return
	}
	f.small.Reset()
	_, _ = f.small.Write([]byte(v))
	f.report(gpath, kind, f.small.Finish())
}

// report records the findings of one part of the current entry. After the
// first finding, the output goes to io.Discard.
func (f *filter) report(gpath, kind string, names []string) {
	if len(names) == 0 {
		return
	}
	if !f.flagged {
		f.flagged = true
		f.res.FindingFiles++
	}
	f.out.discard = true
	for _, n := range names {
		if len(f.res.Findings) >= MaxFindings {
			return
		}
		f.res.Findings = append(f.res.Findings, Finding{Path: cleanPath(gpath), Kind: kind, Name: n})
	}
}

func (f *filter) key(name string) uint64 { return maphash.String(f.seed, name) }

// remember records a regular file or a hard link in the output.
func (f *filter) remember(name string) { f.files[f.key(name)] = struct{}{} }

// forget removes a name that another type of entry now has.
func (f *filter) forget(name string) { delete(f.files, f.key(name)) }

// has tells if name is a regular file or a hard link in the output.
func (f *filter) has(name string) bool {
	_, ok := f.files[f.key(name)]
	return ok
}

// cleanName gives the clean relative path of a tar name, or "." for the
// root folder. slash tells that the name ends with "/".
func cleanName(raw string) (name string, slash bool, err error) {
	switch {
	case raw == "":
		return "", false, errors.New("has an empty name")
	case len(raw) > MaxPath:
		return "", false, errors.New("has a name that is too long")
	case strings.IndexByte(raw, 0) >= 0:
		return "", false, errors.New("has a NUL byte in its name")
	}
	n := raw
	if strings.HasSuffix(n, "/") {
		n, slash = n[:len(n)-1], true
	}
	switch {
	case n == "" || n == ".":
		return ".", slash, nil
	case n[0] == '/':
		return "", false, errors.New("has an absolute name")
	case n == ".." || strings.HasPrefix(n, "../"):
		return "", false, errors.New(`has a ".." element in its name`)
	case path.Clean(n) != n:
		return "", false, errors.New("has a name that is not clean")
	}
	return n, slash, nil
}

// modTime gives the time of an entry in whole seconds.
func modTime(t time.Time) time.Time { return t.Truncate(time.Second) }

// The revisions and sizes of a file capability (struct vfs_cap_data and
// vfs_ns_cap_data in linux/capability.h).
const (
	capRevisionMask = 0xff000000
	capRevision1    = 0x01000000
	capRevision2    = 0x02000000
	capRevision3    = 0x03000000
)

// validCapability tells if v is a file capability of a known revision and
// size.
func validCapability(v string) bool {
	if len(v) < 4 {
		return false
	}
	switch binary.LittleEndian.Uint32([]byte(v[:4])) & capRevisionMask {
	case capRevision1:
		return len(v) == 12
	case capRevision2:
		return len(v) == 20
	case capRevision3:
		return len(v) == 24
	}
	return false
}

// maxShownPath is the largest length of a path in a Finding or in
// Result.Dropped.
const maxShownPath = 512

// cleanPath makes a guest path safe to show: it replaces control
// characters, bidi controls and bytes that are not UTF-8 with "?", and
// cuts the path to at most maxShownPath bytes, with "..." at the end.
func cleanPath(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = '?'
		}
		if b.Len()+utf8.RuneLen(r) > maxShownPath {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// quote quotes untrusted text for an error message.
func quote(s string) string { return fmt.Sprintf("%q", cleanPath(s)) }

// countReader counts the bytes that it reads, and fails when there are more
// than max.
type countReader struct {
	r      io.Reader
	n, max int64
}

func (c *countReader) Read(p []byte) (int, error) {
	if c.n > c.max {
		return 0, fmt.Errorf("the layer has more than %s: %w", termtext.Size(c.max), ErrLimit)
	}
	if int64(len(p)) > c.max-c.n+1 {
		p = p[:c.max-c.n+1]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		return n, fmt.Errorf("the layer has more than %s: %w", termtext.Size(c.max), ErrLimit)
	}
	return n, err
}

// limitWriter counts the bytes that it writes to w. A write that goes over
// max fails with an error that matches ErrLimit, and writes nothing. When
// discard is set, it counts the bytes but does not write them.
type limitWriter struct {
	w       io.Writer
	n, max  int64
	discard bool
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.max-l.n {
		return 0, fmt.Errorf("the output has more than %s: %w", termtext.Size(l.max), ErrLimit)
	}
	if l.discard {
		l.n += int64(len(p))
		return len(p), nil
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}
