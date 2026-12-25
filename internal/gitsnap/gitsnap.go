// Package gitsnap keeps copies of a workspace in a private Git repository.
//
// A Store is a bare repository in a folder of the daemon. Save copies the
// files of a workspace folder to it as one commit with no parent, under the
// ref refs/checkpoints/<name>. Restore writes the files of such a commit
// back. Changes and Patch compare two commits.
//
// The workspace can be a Git work tree or a plain folder. An agent can
// change the workspace, and also its Git directory, at any time, so:
//
//   - No git command uses the repository of the workspace. The commands use
//     the private repository, with no config of the user or the system, no
//     hooks, no filters, no attributes and no file system monitor. Save
//     only reads a copy of the index of the user, so that a file that Git
//     tracks and .gitignore names is in the copy too.
//   - Go code reads and writes the files of the workspace, one folder name
//     at a time with os.Root. No symbolic link leads it to another place.
//   - Restore never writes a path that a host can read as ".git". It never
//     changes a branch, HEAD, the index or a stash of the user.
//   - Restore changes a file only when it is still the file that the last
//     Save read. So the user can always go back with that copy.
//
// The copy has the files that Git tracks and the new files that Git does not
// ignore. It does not have ignored files, empty folders, other Git
// repositories in the workspace, sockets and devices. Save lists what it
// left out.
package gitsnap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrNoGit tells that the host has no git command.
var ErrNoGit = errors.New("the git command is not on this computer")

// ErrTooLarge tells that a workspace is over the limits of a Save.
var ErrTooLarge = errors.New("the workspace is too large")

const (
	// refPrefix starts the refs of the copies.
	refPrefix = "refs/checkpoints/"
	// maxErrText is the longest text of a git command in an error.
	maxErrText = 500
	// commandTimeout limits a short git command.
	commandTimeout = 2 * time.Minute
	// CompactTimeout limits Compact.
	CompactTimeout = 30 * time.Minute
)

// storeConfig is the config of a private repository. The hash is SHA-1 also
// where another hash is the default of Git.
var storeConfig = []string{
	"core.fsmonitor=false",
	"core.untrackedCache=false",
	"core.autocrlf=false",
	"core.protectHFS=true",
	"core.protectNTFS=true",
	"core.bigFileThreshold=16m",
	"core.compression=1",
	"pack.windowMemory=128m",
	"pack.threads=2",
	"gc.auto=0",
	"fastimport.unpackLimit=1",
}

// Store is a private repository. A Store is not safe for concurrent use:
// the caller serialises the calls.
type Store struct {
	dir string
	git string
}

// Open opens the store in the folder dir. It makes the store when the folder
// does not exist. It removes the files that a stopped git command left, so
// no other process may use the store.
func Open(ctx context.Context, dir string) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("bad folder %q", dir)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, ErrNoGit
	}
	s := &Store{dir: dir, git: git}
	if fi, err := os.Lstat(filepath.Join(dir, "HEAD")); err == nil && fi.Mode().IsRegular() {
		s.clean()
		return s, nil
	}
	// A crash in the middle of an init leaves a folder with no HEAD.
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".new-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	n := &Store{dir: tmp, git: git}
	if _, err := n.run(ctx, nil, "init", "--quiet", "--bare", "--template="); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "info"), 0o700); err != nil {
		return nil, err
	}
	// The attributes of this file win over each .gitattributes file.
	if err := os.WriteFile(filepath.Join(tmp, "info", "attributes"), []byte("* -text -filter -ident -working-tree-encoding\n"), 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return nil, err
	}
	return s, nil
}

// clean removes the lock files and the temporary files that a stopped git
// command left.
func (s *Store) clean() {
	for _, pat := range []string{"*.lock", "fast_import_crash_*", "index-*", filepath.Join("objects", "pack", "tmp_*"), filepath.Join("refs", "checkpoints", "*.lock")} {
		names, _ := filepath.Glob(filepath.Join(s.dir, pat))
		for _, n := range names {
			_ = os.Remove(n)
		}
	}
}

// env returns the environment of a git command: the environment of the
// daemon with no GIT_ variable, no config of the user and no config of the
// system.
func (s *Store) env(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k = strings.ToUpper(k); {
		case strings.HasPrefix(k, "GIT_"), k == "HOME", k == "XDG_CONFIG_HOME", k == "LC_ALL", k == "LANGUAGE":
			continue
		}
		env = append(env, kv)
	}
	return append(append(env,
		"HOME="+s.dir, "XDG_CONFIG_HOME="+s.dir, "LC_ALL=C",
		"GIT_DIR="+s.dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_DEFAULT_HASH=sha1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1",
	), extra...)
}

// command returns a git command on the store.
func (s *Store) command(ctx context.Context, args ...string) *exec.Cmd {
	full := make([]string, 0, 2*len(storeConfig)+len(args)+2)
	full = append(full, "-c", "core.hooksPath="+os.DevNull)
	for _, c := range storeConfig {
		full = append(full, "-c", c)
	}
	cmd := exec.CommandContext(ctx, s.git, append(full, args...)...)
	cmd.Dir = s.dir
	cmd.Env = s.env()
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// run runs a short git command and returns its output of at most 1 MiB.
func (s *Store) run(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := s.command(ctx, args...)
	cmd.Stdin = stdin
	out, stderr := capBuffer{limit: 1 << 20}, capBuffer{limit: 4 << 10}
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return out.String(), gitError(ctx, args[0], err, stderr.String())
	}
	return out.String(), nil
}

// gitError makes the error of a git command. The end of ctx comes first.
func gitError(ctx context.Context, command string, err error, stderr string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	stderr = strings.Join(strings.Fields(stderr), " ")
	if len(stderr) > maxErrText {
		stderr = stderr[:maxErrText]
	}
	if stderr != "" {
		return fmt.Errorf("git %s: %w: %s", command, err, stderr)
	}
	return fmt.Errorf("git %s: %w", command, err)
}

// capBuffer keeps the first limit bytes of what it gets.
type capBuffer struct {
	bytes.Buffer
	limit int
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// checkName checks the name of a copy: 1 to 64 lower-case letters, digits
// and hyphens.
func checkName(name string) error {
	if name == "" || len(name) > 64 || name[0] == '-' ||
		strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return fmt.Errorf("bad name %q", name)
	}
	return nil
}

// Names returns the names of the copies.
func (s *Store) Names(ctx context.Context) ([]string, error) {
	out, err := s.run(ctx, nil, "for-each-ref", "--format=%(refname)", refPrefix)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Fields(out) {
		if n, ok := strings.CutPrefix(l, refPrefix); ok && checkName(n) == nil {
			names = append(names, n)
		}
	}
	return names, nil
}

// Delete removes copies. Their files stay in the store until Compact. A copy
// that does not exist is not an error.
func (s *Store) Delete(ctx context.Context, names ...string) error {
	var in strings.Builder
	for _, n := range names {
		if err := checkName(n); err != nil {
			return err
		}
		fmt.Fprintf(&in, "delete %s%s\n", refPrefix, n)
	}
	if in.Len() == 0 {
		return nil
	}
	_, err := s.run(ctx, strings.NewReader(in.String()), "update-ref", "--stdin")
	return err
}

// Rename gives the copy from the name to.
func (s *Store) Rename(ctx context.Context, from, to string) error {
	id, err := s.resolve(ctx, from)
	if err != nil {
		return err
	}
	if err := checkName(to); err != nil {
		return err
	}
	_, err = s.run(ctx, strings.NewReader(fmt.Sprintf("create %s%s %s\ndelete %s%s\n", refPrefix, to, id, refPrefix, from)), "update-ref", "--stdin")
	return err
}

// Compact makes one pack of the files that a copy uses, and removes the
// other files.
func (s *Store) Compact(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, CompactTimeout)
	defer cancel()
	cmd := s.command(ctx, "repack", "-a", "-d", "-q")
	stderr := capBuffer{limit: 4 << 10}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		s.clean()
		return gitError(ctx, "repack", err, stderr.String())
	}
	return nil
}

// Usage returns the bytes of the files of the store.
func (s *Store) Usage() int64 { return DirUsage(s.dir) }

// DirUsage returns the bytes of the files of the store in the folder dir. It
// does not open the store, so another process can use it.
func DirUsage(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // A file that goes during the walk has no size.
		}
		if e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// resolve returns the commit of the copy name.
func (s *Store) resolve(ctx context.Context, name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	out, err := s.run(ctx, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", refPrefix+name+"^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("the store has no copy %s: %w", name, fs.ErrNotExist)
	}
	id := strings.TrimSpace(out)
	if !validObjectID(id) {
		return "", errors.New("git rev-parse gave a bad object ID")
	}
	return id, nil
}

// validObjectID tells if id is a SHA-1 object ID.
func validObjectID(id string) bool {
	return len(id) == 40 && strings.Trim(id, "0123456789abcdef") == ""
}
