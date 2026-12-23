package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// maxGitFile limits the size of a ".git" file and of a "commondir" file.
const maxGitFile = 4096

func inspect(p string) (Info, error) {
	if p == "" {
		return Info{}, errors.New("empty workspace path")
	}
	if strings.IndexByte(p, 0) >= 0 {
		return Info{}, errors.New("the workspace path contains a NUL byte")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return Info{}, fmt.Errorf("workspace %s: %w", p, err)
	}
	fi, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}, fmt.Errorf("workspace %s does not exist", abs)
	}
	if err != nil {
		return Info{}, fmt.Errorf("workspace %s: %w", abs, err)
	}
	if !fi.IsDir() {
		return Info{}, fmt.Errorf("workspace %s is not a folder", abs)
	}
	real, err := realpath.Eval(abs)
	if err != nil {
		return Info{}, fmt.Errorf("workspace %s: %w", abs, err)
	}
	info := Info{Path: abs, RealPath: real}
	info.WorkTree, info.GitDir, info.CommonDir = findGit(real)
	return info, nil
}

// findGit finds the Git directory of the work tree that holds dir, as Git
// does: it looks for ".git" in dir and in each parent folder, and it stops
// at a file system boundary. It returns the top folder of the work tree,
// the Git directory and, for a linked worktree, the main Git directory.
func findGit(dir string) (workTree, gitDir, commonDir string) {
	startDev, haveDev := deviceOf(dir)
	for {
		if gd, cd, ok := gitDirAt(dir); ok {
			return dir, gd, cd
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", ""
		}
		if haveDev {
			if d, ok := deviceOf(parent); ok && d != startDev {
				return "", "", ""
			}
		}
		dir = parent
	}
}

// gitDirAt checks dir/.git.
func gitDirAt(dir string) (gitDir, commonDir string, ok bool) {
	dotGit := filepath.Join(dir, ".git")
	fi, err := os.Lstat(dotGit)
	if err != nil {
		return "", "", false
	}
	switch {
	case fi.IsDir():
		if !isGitDir(dotGit) {
			return "", "", false
		}
		gitDir = dotGit
	case realpath.MayLink(fi.Mode()):
		target, err := realpath.Eval(dotGit)
		if err != nil || !isGitDir(target) {
			return "", "", false
		}
		gitDir = target
	case fi.Mode().IsRegular():
		gd, err := readGitFile(dotGit)
		if err != nil || !isGitDir(gd) {
			return "", "", false
		}
		gitDir = gd
	default:
		return "", "", false
	}
	if cd := readCommonDir(gitDir); cd != "" && cd != gitDir {
		commonDir = cd
	}
	return gitDir, commonDir, true
}

// readGitFile reads a ".git" file with "gitdir: <path>". A relative path
// is relative to the folder of the file.
func readGitFile(name string) (string, error) {
	b, err := readSmall(name)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	line = strings.TrimRight(line, "\r")
	p, ok := strings.CutPrefix(line, "gitdir: ")
	if !ok || p == "" {
		return "", fmt.Errorf("%s is not a gitdir file", name)
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(name), p)
	}
	return filepath.Clean(p), nil
}

// readCommonDir reads <gitDir>/commondir. A relative path is relative to
// gitDir.
func readCommonDir(gitDir string) string {
	b, err := readSmall(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	p := strings.TrimRight(strings.SplitN(string(b), "\n", 2)[0], "\r")
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(gitDir, p)
	}
	p = filepath.Clean(p)
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		return ""
	}
	return p
}

// isGitDir tells if p looks like a Git directory: it has a HEAD file.
func isGitDir(p string) bool {
	fi, err := os.Stat(filepath.Join(p, "HEAD"))
	return err == nil && fi.Mode().IsRegular()
}

func readSmall(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGitFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxGitFile {
		return nil, fmt.Errorf("%s is too large", name)
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return nil, fmt.Errorf("%s contains a NUL byte", name)
	}
	return b, nil
}
