package skills

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentconfig"
)

// findDepth is the depth of the search for skills in a source, and
// findEntries is the largest number of entries that the search reads.
const (
	findDepth   = 5
	findEntries = 20000
)

// Find returns the folders of the skills in the folder dir, relative to it
// and with "/". The folder itself is ".". The search follows no link.
func Find(dir string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out []string
	left := findEntries
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "." {
				return err
			}
			return fs.SkipDir
		}
		if left--; left < 0 {
			return fs.SkipAll
		}
		if !d.IsDir() {
			return nil
		}
		if p != "." && (agentconfig.SkipName(d.Name()) || d.Name() == "node_modules" || strings.Count(p, "/") >= findDepth) {
			return fs.SkipDir
		}
		if fi, err := root.Lstat(filepath.Join(filepath.FromSlash(p), Manifest)); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
			return fs.SkipDir
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// Pack writes the skill in the folder dir to w as a tar stream, and returns
// notes about the files that it leaves out. It reads nothing outside dir: a
// link to a file must stay in dir. The names of logins and keys, and folders
// such as .git, stay out.
func Pack(dir string, w io.Writer) (notes []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if fi, err := root.Stat(Manifest); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: the folder %s has no file %s", ErrInvalid, dir, Manifest)
	}
	tw := tar.NewWriter(w)
	files, size := 0, int64(0)
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == ".":
			return nil
		case agentconfig.SkipName(d.Name()):
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case agentconfig.SecretName(d.Name()):
			notes = append(notes, p+" stays out, because it can hold a login or a key")
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir():
			return nil
		}
		// Stat and Open of root refuse a link that leaves the folder.
		name := filepath.FromSlash(p)
		fi, err := root.Stat(name)
		if err != nil || !fi.Mode().IsRegular() {
			notes = append(notes, p+" stays out, because it is not a file, or it is a link that leaves the skill")
			return nil
		}
		files++
		if size += fi.Size(); fi.Size() > MaxFile || files > MaxFiles || size > MaxBytes {
			return fmt.Errorf("%w: it has more than %d files or %d MiB, or a file of more than %d MiB (%s)", ErrInvalid, MaxFiles, MaxBytes>>20, MaxFile>>20, p)
		}
		return packFile(tw, root, name, p)
	})
	if err != nil {
		return nil, err
	}
	return notes, tw.Close()
}

// packFile writes one file to the stream.
func packFile(tw *tar.Writer, root *os.Root, name, p string) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New(p + " changed during the read")
	}
	mode := int64(0o644)
	if fi.Mode()&0o111 != 0 {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path.Clean(p), Size: fi.Size(), Mode: mode, ModTime: time.Unix(0, 0)}); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, f, fi.Size()); err != nil {
		return fmt.Errorf("%s changed during the read: %w", p, err)
	}
	return nil
}

// Inspect reads the tar stream of a skill and returns what the store would
// keep, with the source fields of sk. It writes nothing.
func Inspect(sk Skill, r io.Reader) (Skill, error) {
	err := readTar(r, &sk, func(_ string, _ bool, src io.Reader) error {
		_, err := io.Copy(io.Discard, src)
		return err
	})
	return sk, err
}
