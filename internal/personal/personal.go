// Package personal prepares the personal setup of the user for the sandboxes
// (config.Personal): it reads the dotfiles, and has the scripts that install
// them. Package sandbox runs the scripts in a sandbox and keeps the result as
// an image.
package personal

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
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
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gitsource"
)

// Folder is the folder of the dotfiles in the home folder of the agent user.
const Folder = ".dotfiles"

// The limits of the dotfiles.
const (
	maxFiles = 10000
	maxBytes = 64 << 20
	// maxNotes is the largest number of notes about files that stay out.
	maxNotes = 5
)

// format is the version of the scripts and of the image that they make. A
// change of them needs a new number, so that the daemon makes the images
// again.
const format = 1

//go:embed packages.sh
var packagesScript string

//go:embed dotfiles.sh
var dotfilesScript string

// Setup is the part of the personal setup that goes into an image.
type Setup struct {
	Packages []string
	Shell    string
	Install  string
	// HasDotfiles tells that the image gets dotfiles.
	HasDotfiles bool
	// Source names the Git repository of the dotfiles with no URL: a hash.
	// It is empty for a folder of the host.
	Source string
	// Commit is the commit of the Git repository.
	Commit string

	src gitsource.Source
	// tree has the files of a folder of the host as a tar stream, and hash is
	// its SHA-256.
	tree  []byte
	hash  string
	notes []string
}

// Known returns the commit of the repository source that an earlier image
// used, or "".
type Known func(source string) string

// resolveTimeout limits the request for the newest commit of the dotfiles.
// Each create makes it, so a server that is slow must not stop a create.
const resolveTimeout = 10 * time.Second

// resolve is gitsource.Resolve. Tests replace it.
var resolve = gitsource.Resolve

// fetch is gitsource.Fetch. Tests replace it.
var fetch = gitsource.Fetch

// Load reads the personal setup p. For a Git repository, it asks only for the
// newest commit, and Files gets the files. When the server gives no answer, it
// uses the commit of known.
func Load(ctx context.Context, p config.Personal, known Known) (*Setup, error) {
	s := &Setup{Packages: slices.Clone(p.Packages), Shell: p.Shell, Install: strings.TrimSpace(p.Install), HasDotfiles: p.Dotfiles != ""}
	dir, err := p.DotfilesFolder()
	switch {
	case err != nil:
		return nil, err
	case !s.HasDotfiles:
		return s, nil
	case dir != "":
		if s.tree, s.notes, err = pack(dir); err != nil {
			return nil, fmt.Errorf("cannot read the dotfiles in %s: %w", dir, err)
		}
		sum := sha256.Sum256(s.tree)
		s.hash = hex.EncodeToString(sum[:])
		return s, nil
	}
	if s.src, err = gitsource.Parse(p.Dotfiles); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(s.src.String()))
	s.Source = hex.EncodeToString(sum[:8])
	rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	if s.Commit, err = resolve(rctx, s.src); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if s.Commit = known(s.Source); s.Commit == "" {
			return nil, err
		}
		s.notes = append(s.notes, fmt.Sprintf("Sandpit uses the dotfiles of an earlier sandbox, because it could not look for new ones: %v", err))
	}
	return s, nil
}

// Notes returns texts for the user, for example about files that stay out.
func (s *Setup) Notes() []string { return s.notes }

// Key names the image of the setup on the image base for a user with the home
// folder home. The same setup always gives the same key.
func (s *Setup) Key(base, user, home string) string {
	b, _ := json.Marshal(struct {
		Format                           int
		Base, User, Home, Shell, Install string
		Packages                         []string
		Dotfiles                         bool
		Hash, Source, Commit             string
		Scripts                          string
	}{format, base, user, home, s.Shell, s.Install, s.Packages, s.HasDotfiles, s.hash, s.Source, s.Commit, packagesScript + dotfilesScript})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Files returns the dotfiles as a tar stream with the names of Folder. It gets
// the files of a Git repository into a new folder in tmp first.
func (s *Setup) Files(ctx context.Context, tmp string) ([]byte, error) {
	if s.tree != nil || !s.HasDotfiles {
		return s.tree, nil
	}
	src := s.src
	src.Ref = s.Commit
	dir := filepath.Join(tmp, "dotfiles")
	defer os.RemoveAll(dir)
	_, folder, err := fetch(ctx, src, dir)
	if err != nil {
		return nil, err
	}
	tree, notes, err := pack(folder)
	if err != nil {
		return nil, fmt.Errorf("cannot read the dotfiles of %s: %w", s.src.URL, err)
	}
	s.notes = append(s.notes, notes...)
	return tree, nil
}

// Step is one command of the setup in the sandbox.
type Step struct {
	// Title is the status line.
	Title string
	Argv  []string
	// Root runs the command as root. The other commands run as the agent
	// user.
	Root bool
	// Dotfiles tells that the command needs the dotfiles.
	Dotfiles bool
}

// Steps returns the commands of the setup for the agent user user with the
// home folder home.
func (s *Setup) Steps(user, home string) []Step {
	var out []Step
	if len(s.Packages) > 0 || s.Shell != "" {
		names := slices.Clone(s.Packages)
		if s.Shell != "" && !slices.Contains(names, s.Shell) {
			names = append(names, s.Shell)
		}
		out = append(out, Step{
			Title: "installing your packages: " + strings.Join(names, ", "),
			Argv:  append([]string{"/bin/sh", "-c", packagesScript, "sandpit-packages", user, s.Shell}, s.Packages...),
			Root:  true,
		})
	}
	if !s.HasDotfiles && s.Install == "" {
		return out
	}
	st := Step{Title: "running your install command", Dotfiles: s.HasDotfiles}
	dir := home
	if s.HasDotfiles {
		st.Title, dir = "installing your dotfiles", path.Join(home, Folder)
	}
	st.Argv = []string{"/bin/sh", "-c", dotfilesScript, "sandpit-dotfiles", dir, s.Install}
	return append(out, st)
}

// pack returns the files of the folder dir as a tar stream, and notes about
// the files that stay out. It reads nothing outside dir. The names of logins
// and keys stay out, because the stream goes into an image.
func pack(dir string) ([]byte, []string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirHeader := func(p string) error {
		return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: path.Join(Folder, p) + "/", Mode: 0o755, ModTime: time.Unix(0, 0)})
	}
	var out []string
	files, size := 0, int64(0)
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if files++; files > maxFiles {
			return fmt.Errorf("the folder has more than %d files", maxFiles)
		}
		if p != "." && (d.Name() == ".git" || agentconfig.SecretName(d.Name())) {
			if d.Name() != ".git" {
				out = append(out, p+" (it can hold a login or a key)")
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := filepath.FromSlash(p)
		switch {
		case d.IsDir():
			return dirHeader(p)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := root.Readlink(name)
			if err != nil {
				return err
			}
			link = filepath.ToSlash(link)
			if to := path.Join(path.Dir(p), link); path.IsAbs(link) || to == ".." || strings.HasPrefix(to, "../") {
				out = append(out, p+" (a link that leaves the folder)")
				return nil
			}
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: path.Join(Folder, p), Linkname: link, Mode: 0o777, ModTime: time.Unix(0, 0)})
		case !d.Type().IsRegular():
			out = append(out, p+" (it is not a file)")
			return nil
		}
		n, err := packFile(tw, root, name, path.Join(Folder, p), maxBytes-size)
		size += n
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), notes(out), nil
}

// notes makes one note of the names of the files that stay out.
func notes(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	more := ""
	if n := len(names) - maxNotes; n > 0 {
		names, more = names[:maxNotes], fmt.Sprintf(" and %d more", n)
	}
	return []string{"These dotfiles stay out of the sandbox: " + strings.Join(names, ", ") + more}
}

func packFile(tw *tar.Writer, root *os.Root, name, to string, left int64) (int64, error) {
	f, err := root.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, errors.New(name + " changed during the read")
	}
	if fi.Size() > left {
		return 0, fmt.Errorf("the folder has more than %d MiB", maxBytes>>20)
	}
	mode := int64(0o644)
	if fi.Mode()&0o111 != 0 {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: to, Size: fi.Size(), Mode: mode, ModTime: time.Unix(0, 0)}); err != nil {
		return 0, err
	}
	if _, err := io.CopyN(tw, f, fi.Size()); err != nil {
		return 0, fmt.Errorf("%s changed during the read: %w", name, err)
	}
	return fi.Size(), nil
}
