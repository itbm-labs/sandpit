package cli

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// A kit can come from a Git repository: "sandpit kit build", --kit and the key
// kits of sandpit.yaml take a Git URL in the place of a kit folder. The CLI gets
// the commit into a temporary folder with the logins of the user, and builds the
// folder there. The reference of the kit has the commit
// (kits.GitBuildRef), so the lists and "env up" show which one a sandbox has.

// needsKitBuild tells if a --kit reference is a kit folder or a Git source, which
// the CLI builds before it calls the daemon.
func needsKitBuild(ref string) bool { return isFolderKit(ref) || gitsource.Is(ref) }

// kitFolder is a kit folder on this computer.
type kitFolder struct {
	dir string
	// commit is the full commit of a Git source, or "".
	commit string
	// cache is the URL and the folder of a Git source, or nil: the name of
	// the project for the build cache (projectCache), because each fetch has
	// another temporary folder.
	cache []string
	// clean removes the temporary files.
	clean func()
}

// openKitFolder returns the folder of src: a path, or a Git source, which it gets
// into a temporary folder.
func (a *app) openKitFolder(ctx context.Context, src string) (*kitFolder, error) {
	if !gitsource.Is(src) {
		dir, err := a.hostPath(src)
		if err != nil {
			return nil, err
		}
		return &kitFolder{dir: dir, clean: func() {}}, nil
	}
	git, err := gitsource.Parse(src)
	if err != nil {
		return nil, &cmdError{msg: "bad Git source of a kit: " + err.Error(),
			hint: "Use the form https://HOST/PATH#ref=COMMIT&path=FOLDER."}
	}
	tmp, err := os.MkdirTemp("", "sandpit-kit-")
	if err != nil {
		return nil, err
	}
	clean := func() { _ = os.RemoveAll(tmp) }
	// The build compares real paths, and the temporary folder can be a link.
	real, err := realpath.Eval(tmp)
	if err != nil {
		clean()
		return nil, err
	}
	a.infof("Get %s", kitLine(git.String()))
	repo := filepath.Join(real, gitKitName(git))
	commit, dir, err := fetchGit(ctx, git, repo)
	if err != nil {
		clean()
		return nil, &cmdError{msg: kitLine(err.Error()), hint: "Check the URL and the ref with: git ls-remote " + kitLine(git.URL)}
	}
	// The build does not need the Git data, and its files change with each
	// fetch.
	if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
		clean()
		return nil, err
	}
	a.infof("The kit is from the commit %s.", kitLine(commit))
	return &kitFolder{dir: dir, commit: commit, cache: []string{"git " + git.URL, git.Path}, clean: clean}, nil
}

// gitKitName returns the name of the folder of a repository. A build looks for
// the descriptor NAME.yaml, where NAME is the name of the folder.
func gitKitName(src gitsource.Source) string {
	name := strings.TrimSuffix(path.Base(strings.TrimRight(src.URL, "/")), ".git")
	ok := name != "" && len(name) <= 64 && !strings.HasPrefix(name, ".") && !strings.HasSuffix(name, ".") &&
		strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.") == ""
	if !ok || !filepath.IsLocal(name) {
		return "kit"
	}
	return name
}

// kitTag returns the default reference of the build of a kit.
func kitTag(stem, key, commit string) string {
	if commit != "" {
		return kits.GitBuildRef(stem, commit, key)
	}
	return kits.BuildRef(stem, key)
}
