package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

const (
	// defaultCheckLimit is the number of files that Check walks when the
	// caller gives no limit.
	defaultCheckLimit = 50000
	// maxHardLinkExamples is the number of file names in the hard link
	// warning.
	maxHardLinkExamples = 5
)

// cloudFolders are folders under the home folder that sync tools upload.
// A name that ends with "*" matches each folder that starts with it.
var cloudFolders = []string{
	"Dropbox",
	"OneDrive*",
	"Google Drive",
	"My Drive",
	"Library/CloudStorage",
	"Library/Mobile Documents",
	"iCloud Drive",
	"iCloudDrive",
	"Box",
	"Box Sync",
	"Nextcloud",
	"ownCloud",
	"pCloudDrive",
}

func check(ctx context.Context, p string, shadows []string, limit int) []Warning {
	if limit <= 0 {
		limit = defaultCheckLimit
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	root := abs
	if real, err := realpath.Eval(abs); err == nil {
		root = real
	}
	var out []Warning
	if w, ok := networkWarning(abs, root); ok {
		out = append(out, w)
	}
	if w, ok := hardLinkWarning(ctx, abs, root, shadows, limit); ok {
		out = append(out, w)
	}
	return out
}

// networkWarning checks the file system type and the cloud-synced folders.
func networkWarning(abs, root string) (Warning, bool) {
	if name, ok := networkFS(root); ok {
		return Warning{
			Kind: events.AlertNetworkFolder,
			Message: fmt.Sprintf("The workspace %s is on %s storage. Each read and write of the agent crosses the network, "+
				"so work is slow, and file events can be missing.", abs, name),
		}, true
	}
	if folder, ok := cloudFolder(abs, root); ok {
		return Warning{
			Kind: events.AlertNetworkFolder,
			Message: fmt.Sprintf("The workspace %s is in the cloud-synced folder %s. The sync tool uploads each change of the agent, "+
				"and it can change files while the agent works.", abs, folder),
		}, true
	}
	return Warning{}, false
}

// cloudFolder tells if abs or root is in a cloud-synced folder.
func cloudFolder(abs, root string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	homes := []string{filepath.Clean(home)}
	if real, err := realpath.Eval(home); err == nil && real != homes[0] {
		homes = append(homes, real)
	}
	for _, h := range homes {
		for _, p := range []string{abs, root} {
			rel, err := filepath.Rel(h, p)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			for _, f := range cloudFolders {
				if matchFolder(rel, f) {
					return filepath.Join(h, strings.TrimSuffix(firstElems(rel, f), "*")), true
				}
			}
		}
	}
	return "", false
}

// matchFolder tells if the relative path rel is in folder f (a path
// relative to the home folder, with an optional "*" at the end).
func matchFolder(rel, f string) bool {
	fe := strings.Split(f, "/")
	re := strings.Split(filepath.ToSlash(rel), "/")
	if len(re) < len(fe) {
		return false
	}
	for i, e := range fe {
		if pre, ok := strings.CutSuffix(e, "*"); ok && i == len(fe)-1 {
			if !strings.HasPrefix(re[i], pre) {
				return false
			}
			continue
		}
		if re[i] != e {
			return false
		}
	}
	return true
}

// firstElems returns the elements of rel that match f.
func firstElems(rel, f string) string {
	n := len(strings.Split(f, "/"))
	re := strings.Split(filepath.ToSlash(rel), "/")
	return filepath.FromSlash(strings.Join(re[:n], "/"))
}

var errStopWalk = errors.New("stop walk")

// hardLinkWarning walks the workspace and finds regular files with more
// than one link.
func hardLinkWarning(ctx context.Context, abs, root string, shadows []string, limit int) (Warning, bool) {
	skip := map[string]bool{}
	for _, s := range shadows {
		if s == "" {
			continue
		}
		if filepath.IsAbs(s) {
			// A shadow is a guest path, and the guest sees the workspace
			// at abs.
			if rel, err := filepath.Rel(abs, s); err == nil && !strings.HasPrefix(rel, "..") {
				s = rel
			} else {
				continue
			}
		}
		skip[filepath.Join(root, s)] = true
	}

	var count, linked int
	var examples []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errStopWalk
		}
		if err != nil {
			if d != nil && d.IsDir() && p != root {
				return fs.SkipDir
			}
			return nil
		}
		if p != root && (d.Name() == ".git" || skip[p]) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		count++
		if count > limit {
			return errStopWalk
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil || pathLinkCount(p, fi) <= 1 {
			return nil
		}
		linked++
		if len(examples) < maxHardLinkExamples {
			rel, _ := filepath.Rel(root, p)
			examples = append(examples, strconv.Quote(filepath.ToSlash(rel)))
		}
		return nil
	})
	if linked == 0 {
		return Warning{}, false
	}
	more := ""
	if linked > len(examples) {
		more = ", and others"
	}
	noun := "files have"
	if linked == 1 {
		noun = "file has"
	}
	return Warning{
		Kind: events.AlertHardLink,
		Message: fmt.Sprintf("%d workspace %s more than one hard link: %s%s. A hard link to a file outside the workspace "+
			"lets the agent change that file.", linked, noun, strings.Join(examples, ", "), more),
	}, true
}
