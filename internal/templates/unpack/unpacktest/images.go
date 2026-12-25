// Package unpacktest has made-up images for the tests of the code that
// unpacks an image in several parts, and compares the result with the result
// of one pass.
package unpacktest

import (
	"archive/tar"
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"testing"
	"time"
)

// Entry is one entry of a made-up layer.
type Entry struct {
	Name string
	// Type is the type flag of the tar entry.
	Type byte
	Body string
	// Link is the target of a symbolic link or a hard link.
	Link string
	// Mode is the mode of the file. Zero means 0644, or 0755 for a folder.
	Mode     int64
	UID, GID int
	Xattrs   map[string]string
}

var layerTime = time.Unix(1_700_000_000, 0)

// Tar returns the tar stream of a layer.
func Tar(t testing.TB, ents []Entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for i, e := range ents {
		h := &tar.Header{
			Name: e.Name, Typeflag: e.Type, Linkname: e.Link, Size: int64(len(e.Body)), Mode: e.Mode,
			Uid: e.UID, Gid: e.GID, ModTime: layerTime.Add(time.Duration(i) * time.Second), Format: tar.FormatPAX,
		}
		if e.Type == tar.TypeDir {
			h.Name += "/"
		}
		if h.Mode == 0 {
			h.Mode = 0o644
			if e.Type == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		for k, v := range e.Xattrs {
			if h.PAXRecords == nil {
				h.PAXRecords = map[string]string{}
			}
			h.PAXRecords["SCHILY.xattr."+k] = v
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.Body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Dir is a folder with the mode 0755.
func Dir(name string) Entry { return Entry{Name: name, Type: tar.TypeDir} }

// File is a regular file with the mode 0644.
func File(name, body string) Entry { return Entry{Name: name, Type: tar.TypeReg, Body: body} }

// Link is a hard link to the file target.
func Link(name, target string) Entry { return Entry{Name: name, Type: tar.TypeLink, Link: target} }

// Gone is the whiteout of the file or folder name.
func Gone(name string) Entry {
	return Entry{Name: path.Join(path.Dir(name), ".wh."+path.Base(name)), Type: tar.TypeReg}
}

// Opaque makes a folder hide the files of the lower layers.
func Opaque(dir string) Entry { return Entry{Name: dir + "/.wh..wh..opq", Type: tar.TypeReg} }

// Image is a made-up image.
type Image struct {
	Name   string
	Layers [][]Entry
}

// Tars returns the tar streams of the layers.
func (i Image) Tars(t testing.TB) [][]byte {
	t.Helper()
	var out [][]byte
	for _, l := range i.Layers {
		out = append(out, Tar(t, l))
	}
	return out
}

// Merge returns one image with the files of all the images, each in a folder
// of its own.
func Merge(images []Image) Image {
	var out Image
	for n, img := range images {
		dir := fmt.Sprintf("image%d", n)
		for i, l := range img.Layers {
			if i == len(out.Layers) {
				out.Layers = append(out.Layers, nil)
			}
			for _, e := range l {
				e.Name = path.Join(dir, e.Name)
				if e.Type == tar.TypeLink {
					e.Link = path.Join(dir, e.Link)
				}
				out.Layers[i] = append(out.Layers[i], e)
			}
		}
	}
	return out
}

// Images returns an image for each kind of change that a layer can make to
// the files of the layers below it.
func Images() []Image {
	base := []Entry{
		Dir("etc"), File("etc/passwd", "root"), File("etc/gone", "x"),
		{Name: "etc/shadow", Type: tar.TypeReg, Body: "secret", Mode: 0o640, GID: 42},
		Dir("usr"), Dir("usr/lib"), File("usr/lib/a", "a"), File("usr/lib/b", "b"),
		{Name: "usr/bin", Type: tar.TypeDir, Mode: 0o755},
		{Name: "usr/bin/sudo", Type: tar.TypeReg, Body: "sudo", Mode: 0o4755},
		Link("usr/bin/sudoedit", "usr/bin/sudo"),
		{Name: "bin", Type: tar.TypeSymlink, Link: "usr/bin"},
		{Name: "tmp", Type: tar.TypeDir, Mode: 0o1777},
		{Name: "home/agent", Type: tar.TypeDir, Mode: 0o750, UID: 1000, GID: 1000},
		{Name: "home/agent/.profile", Type: tar.TypeReg, Body: "p", Mode: 0o600, UID: 1000, GID: 1000, Xattrs: map[string]string{"user.note": "one"}},
		{Name: "var/spool", Type: tar.TypeDir, Mode: 0o2775, GID: 8},
		Dir("var/cache"), Dir("var/cache/deep"), File("var/cache/deep/f", "f"), File("var/cache/g", "g"),
	}
	return []Image{
		{"add and replace", [][]Entry{base,
			{File("etc/passwd", "root and agent"), File("etc/new", "n"), File("opt/tool/bin/run", "run")},
			{File("etc/passwd", "third"), {Name: "opt/tool", Type: tar.TypeDir, Mode: 0o700, UID: 1000, GID: 1000}}}},
		{"whiteouts", [][]Entry{base,
			{Gone("etc/gone"), Gone("usr/lib"), Gone("not/there"), Gone("etc/never")},
			{Dir("usr/lib"), File("usr/lib/c", "c")},
			{Gone("usr/lib/c"), File("etc/gone", "back")}}},
		{"whiteout and new entry in one layer", [][]Entry{base,
			{File("etc/gone", "new"), Gone("etc/gone"), Gone("usr/lib"), File("usr/lib/z", "z")}}},
		{"opaque folders", [][]Entry{base,
			{Dir("var/cache"), Opaque("var/cache"), File("var/cache/new", "new")},
			{File("usr/lib/late", "late"), Opaque("usr/lib")},
			{Opaque("not/there"), Opaque("etc"), File("var/cache/deep/again", "again")}}},
		{"types", [][]Entry{base,
			{File("usr/lib", "a file now"), Dir("bin"), File("bin/sh", "sh"), Dir("etc/passwd"), File("etc/passwd/x", "x")},
			{Dir("usr/lib"), File("usr/lib/q", "q"), {Name: "bin", Type: tar.TypeSymlink, Link: "usr/bin"}}}},
		{"hard links across the layers", [][]Entry{base,
			{Link("etc/passwd-", "etc/passwd"), Link("usr/bin/visudo", "usr/bin/sudo"), Link("lnk", "bin")},
			{Link("etc/again", "etc/passwd-"), File("etc/passwd", "new"), Link("home/agent/p", "home/agent/.profile")},
			{Gone("etc/passwd"), Gone("usr/bin/sudo")}}},
		{"modes and owners and attributes", [][]Entry{base,
			{{Name: "home/agent", Type: tar.TypeDir, Mode: 0o700, UID: 1000, GID: 100, Xattrs: map[string]string{"user.dir": "d"}},
				{Name: "tmp", Type: tar.TypeDir, Mode: 0o755}, File("var/spool/job", "job"), Dir("var/spool/sub")},
			{File("home/agent/x", "x"), {Name: "usr/bin/sudo", Type: tar.TypeReg, Body: "sudo2", Mode: 0o755, Xattrs: map[string]string{"user.overlay.opaque": "y", "user.v": "2"}}},
			{{Name: "etc", Type: tar.TypeDir, Mode: 0o555}, File("etc/late", "late")}}},
		{"special files", [][]Entry{base,
			{{Name: "dev/pipe", Type: tar.TypeFifo, Mode: 0o600}, {Name: "etc/gone", Type: tar.TypeChar, Mode: 0o600}},
			{{Name: "dev/pipe", Type: tar.TypeFifo, Mode: 0o666}, File("etc/gone2", "x")}}},
		{"empty layer", [][]Entry{base, nil, {File("a", "a")}}},
		{"root entry", [][]Entry{base, {{Name: ".", Type: tar.TypeDir, Mode: 0o700, UID: 7}, File("a", "a")}}},
	}
}

// Random makes an image from a small set of names, so that the layers often
// change the same files. Some images are not valid: a hard link can name a
// file that is gone.
func Random(r *rand.Rand) Image {
	files := map[string]bool{} // the files that a hard link can name
	drop := func(p string) {
		for f := range files {
			if f == p || strings.HasPrefix(f, p+"/") {
				delete(files, f)
			}
		}
	}
	dir := func() string {
		p := fmt.Sprintf("d%d", r.IntN(3))
		for range r.IntN(3) {
			p += fmt.Sprintf("/d%d", r.IntN(3))
		}
		return p
	}
	out := Image{Name: "random"}
	for range 2 + r.IntN(4) {
		var ents []Entry
		for range 1 + r.IntN(14) {
			d := dir()
			f := path.Join(d, fmt.Sprintf("f%d", r.IntN(4)))
			own := []int{0, 0, 1000, 33}[r.IntN(4)]
			switch n := r.IntN(100); {
			case n < 45:
				drop(f)
				files[f] = true
				ents = append(ents, Entry{Name: f, Type: tar.TypeReg, Body: fmt.Sprint(r.IntN(1000)), UID: own, GID: own,
					Mode: []int64{0o644, 0o755, 0o4755, 0o600, 0o400}[r.IntN(5)], Xattrs: map[string]string{"user.n": fmt.Sprint(r.IntN(9))}})
			case n < 60:
				ents = append(ents, Entry{Name: d, Type: tar.TypeDir, UID: own, GID: own, Mode: []int64{0o755, 0o700, 0o1777, 0o2755}[r.IntN(4)]})
			case n < 70:
				if names := slices.Sorted(maps.Keys(files)); len(names) > 0 {
					target := names[r.IntN(len(names))]
					if target != f {
						drop(f)
						files[f] = true
						ents = append(ents, Link(f, target))
					}
				}
			case n < 80:
				drop(f)
				ents = append(ents, Gone(f))
			case n < 87:
				drop(d)
				ents = append(ents, Gone(d))
			case n < 93:
				// A whiteout keeps the files of its own layer. The model
				// does not know them, so it forgets them.
				drop(d)
				ents = append(ents, Opaque(d))
			case n < 98:
				drop(f)
				ents = append(ents, Entry{Name: f, Type: tar.TypeSymlink, Link: "../f0", UID: own, GID: own})
			default:
				drop(d)
				ents = append(ents, File(d, "a file in the place of a folder"))
			}
		}
		out.Layers = append(out.Layers, ents)
	}
	return out
}
