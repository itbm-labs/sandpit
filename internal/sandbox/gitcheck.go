package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Limits of the Git files that the manager reads in a workspace. The files
// are untrusted: an agent can write them.
const (
	maxGitSmallFile  = 4096
	maxGitConfigFile = 4 << 20
	maxWorktreeScan  = 1024
)

// gitConfigFiles are the config files in a Git directory that Git reads.
var gitConfigFiles = []string{"config", "config.worktree"}

// worktreeSafe tells if the git commands of workspace.CreateWorktree never run
// the program of the dangerous Git config key. They turn core.fsmonitor and
// core.hooksPath off on the command line. The other keys are only for
// commands that they do not run.
func worktreeSafe(key string) bool {
	key = strings.ToLower(key)
	switch key {
	case "core.fsmonitor", "core.hookspath", "init.templatedir", "imap.tunnel", "svn.authorsprog":
		return true
	}
	return strings.HasPrefix(key, "tar.") || strings.HasPrefix(key, "instaweb.")
}

// trustedCommonDir returns the main Git directory of a linked worktree. The
// ".git" file and the "commondir" file are in the workspace, so an agent
// can write them. The manager mounts the main Git directory read-write, so
// it accepts only a real linked worktree:
//
//   - The Git directory is outside the work tree.
//   - The Git directory is <main Git directory>/worktrees/<name>.
//   - <Git directory>/gitdir points back to <work tree>/.git.
//   - The main Git directory has HEAD, objects/ and refs/.
//
// ok is false when ws has a common directory that does not pass the
// checks. common is "" when ws is not a linked worktree.
func trustedCommonDir(ws workspace.Info) (common string, ok bool) {
	if ws.CommonDir == "" {
		return "", true
	}
	if ws.GitDir == "" || ws.WorkTree == "" {
		return "", false
	}
	gitReal, err := realpath.Eval(ws.GitDir)
	if err != nil {
		return "", false
	}
	commonReal, err := realpath.Eval(ws.CommonDir)
	if err != nil {
		return "", false
	}
	treeReal, err := realpath.Eval(ws.WorkTree)
	if err != nil {
		return "", false
	}
	if within(gitReal, treeReal) || within(gitReal, ws.RealPath) || within(commonReal, treeReal) {
		return "", false
	}
	if filepath.Dir(gitReal) != filepath.Join(commonReal, "worktrees") {
		return "", false
	}
	back, err := readGitSmall(filepath.Join(gitReal, "gitdir"))
	if err != nil {
		return "", false
	}
	p := firstLine(back)
	if p == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(gitReal, p)
	}
	backReal, err := realpath.Eval(filepath.Clean(p))
	if err != nil {
		return "", false
	}
	wantReal, err := realpath.Eval(filepath.Join(treeReal, ".git"))
	if err != nil || backReal != wantReal {
		return "", false
	}
	if !isMainGitDir(commonReal) {
		return "", false
	}
	return ws.CommonDir, true
}

// isMainGitDir tells if p has the files of a main Git directory.
func isMainGitDir(p string) bool {
	if fi, err := os.Stat(filepath.Join(p, "HEAD")); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	for _, d := range []string{"objects", "refs"} {
		if fi, err := os.Stat(filepath.Join(p, d)); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// firstLine returns the first line of a Git file, with no line end.
func firstLine(b []byte) string {
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimRight(line, "\r")
}

// readGitSmall reads a small Git file, such as "gitdir" or "HEAD".
func readGitSmall(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxGitSmallFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxGitSmallFile || bytes.IndexByte(b, 0) >= 0 {
		return nil, fmt.Errorf("%s is not a Git file", name)
	}
	return b, nil
}

// forgedCommonDirWarning is the warning for a workspace whose Git files
// name a main Git directory that the manager does not trust.
func forgedCommonDirWarning(ws workspace.Info) string {
	return fmt.Sprintf("The Git files of the workspace name the main Git directory %s, but the workspace is not a linked worktree of it. "+
		"Sandpit does not mount that folder, so Git may not work in the sandbox. Examine %s.",
		ws.CommonDir, filepath.Join(ws.WorkTree, ".git"))
}

// checkWorktreeRepo refuses to run git worktree add in a repository whose
// configuration can run commands. A checkout runs the filter commands of
// the repository configuration (for example filter.<name>.smudge), and the
// git command line can turn off only keys with no wildcard. An agent with a
// mount of the repository can write that configuration.
func checkWorktreeRepo(ws workspace.Info) *Error {
	if ws.GitDir == "" {
		return errInvalid("Give a folder in a Git work tree.", "the workspace %s is not in a Git work tree", ws.Path)
	}
	if _, ok := trustedCommonDir(ws); !ok {
		return newError(CodeForbidden, "Examine "+filepath.Join(ws.WorkTree, ".git")+".",
			"the Git files of the workspace name the main Git directory %s, but the workspace is not a linked worktree of it", ws.CommonDir)
	}
	dirs := []string{ws.GitDir}
	if ws.CommonDir != "" {
		dirs = append(dirs, ws.CommonDir)
	}
	for _, d := range dirs {
		for _, name := range gitConfigFiles {
			file := filepath.Join(d, name)
			data, err := readGitConfig(file)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return newError(CodeForbidden, "Examine the file.", "cannot check the Git configuration %s: %s", file, cleanText(err.Error(), maxErrText))
			}
			var keys []string
			for _, k := range workspace.DangerousKeys(data) {
				if !worktreeSafe(k) {
					keys = append(keys, k)
				}
			}
			if len(keys) > 0 {
				return newError(CodeForbidden,
					"Examine these keys, and remove each key that you did not add (git config --unset KEY). Or make the worktree yourself with git worktree add, and give it as the workspace.",
					"the Git configuration %s has keys that can run commands on the host, or make Git write files outside the work tree, when Sandpit makes the worktree: %s",
					file, cleanText(strings.Join(keys, ", "), maxErrText))
			}
		}
	}
	return nil
}

// readGitConfig reads a Git config file. It follows a symbolic link, as
// Git does.
func readGitConfig(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxGitConfigFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxGitConfigFile {
		return nil, errors.New("the file is too large")
	}
	return b, nil
}

// predictWorktree returns the folder that workspace.CreateWorktree uses for
// branch: the linked worktree that has the branch, or
// "<main work tree>.worktrees/<branch>". It reads the Git files and runs no git
// command, so that the manager can check a create before it makes a
// worktree.
func predictWorktree(ws workspace.Info, branch string) string {
	common := ws.CommonDir
	if common == "" {
		common = ws.GitDir
	}
	if common != "" {
		dir := filepath.Join(common, "worktrees")
		if f, err := os.Open(dir); err == nil {
			names, _ := f.Readdirnames(maxWorktreeScan)
			f.Close()
			slices.Sort(names)
			for _, n := range names {
				head, err := readGitSmall(filepath.Join(dir, n, "HEAD"))
				if err != nil || strings.TrimSpace(string(head)) != "ref: refs/heads/"+branch {
					continue
				}
				back, err := readGitSmall(filepath.Join(dir, n, "gitdir"))
				if err != nil {
					continue
				}
				p := firstLine(back)
				if p == "" {
					continue
				}
				if !filepath.IsAbs(p) {
					p = filepath.Join(dir, n, p)
				}
				wt := filepath.Dir(filepath.Clean(p))
				if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
					return wt
				}
			}
		}
	}
	return workspace.WorktreeFolder(ws, branch)
}
