package sandbox

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/ownership"
	"github.com/itbm-labs/sandpit/internal/shellquote"
)

// Files of guest root in the workspace. On gVisor with no root, they belong to
// a subordinate ID, so the user cannot delete them (package ownership). The
// manager gives them back when the sandbox stops, and again before a remove.
//
// It leaves the files of the other guest users alone, for example of a
// database in a container: the next session of the sandbox needs them. The
// remove tells the user about them.

// Time limits of a walk through the host folders of a sandbox.
const (
	giveBackStopLimit   = 15 * time.Second
	giveBackRemoveLimit = 30 * time.Second
)

// writableFolders returns the host folders that a sandbox can write, and the
// host folders in them that a shadow folder hides from the sandbox.
func writableFolders(sb *Sandbox) (roots, skip []string) {
	for _, mt := range sb.Mounts {
		if mt.ReadOnly || mt.Review {
			continue
		}
		if fi, err := os.Stat(mt.Source); err == nil && fi.IsDir() {
			roots = append(roots, mt.Source)
		}
	}
	return roots, shadowedFolders(sb)
}

// sharesFolder tells if a and b have the same host folder, or a folder in a
// folder of the other.
func sharesFolder(a, b *Sandbox) bool {
	return slices.ContainsFunc(a.Mounts, func(x backend.Mount) bool {
		return !x.ReadOnly && slices.ContainsFunc(b.Mounts, func(y backend.Mount) bool {
			return !y.ReadOnly && (within(x.Source, y.Source) || within(y.Source, x.Source))
		})
	})
}

// folderPeers returns the time when the first sandbox with a folder of sb was
// created, and tells if there is another one than sb.
func (m *manager) folderPeers(sb *Sandbox) (first time.Time, shared bool) {
	first = sb.CreatedAt
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byID {
		if e.gone || e.sb.ID == sb.ID || !sharesFolder(e.sb, sb) {
			continue
		}
		shared = true
		if e.sb.CreatedAt.Before(first) {
			first = e.sb.CreatedAt
		}
	}
	return first, shared
}

// giveBack gives the files that guest root made in the host folders of sb back
// to the user. An older file is not from a sandbox: the subordinate IDs also
// belong to rootless Podman and Docker.
func (m *manager) giveBack(ctx context.Context, sb *Sandbox, limit time.Duration) (rep ownership.Report, shared bool) {
	d, ok := m.drivers[sb.Backend].(backend.OwnerFixer)
	if !ok {
		return rep, false
	}
	roots, skip := writableFolders(sb)
	if len(roots) == 0 {
		return rep, false
	}
	first, shared := m.folderPeers(sb)
	// The clock of a file system can be some milliseconds late.
	o := ownership.Options{RootOnly: true, Since: first.Add(-time.Second), Skip: skip, Timeout: limit}
	ctx, cancel := context.WithTimeout(ctx, limit+5*time.Second)
	defer cancel()
	rep, err := d.GiveBack(ctx, roots, o)
	switch {
	case err != nil:
		m.log.Warn("cannot give the files of root in a sandbox back to the user", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
	case rep.Given+rep.Failed > 0 || rep.Incomplete:
		m.log.Info("gave the files of root in a sandbox back to the user", "sandbox", sb.Name,
			"files", rep.Given, "failed", rep.Failed, "incomplete", rep.Incomplete, "err", cleanText(rep.Error, maxErrText))
	}
	return rep, shared
}

// giveBackAtStop is giveBack for a sandbox that stopped. The caller holds the
// operation lock.
func (m *manager) giveBackAtStop(ctx context.Context, e *entry) {
	sb, _ := m.snapshot(e)
	m.giveBack(ctx, sb, giveBackStopLimit)
}

// giveBackAtRemove is giveBack before the remove of sb. It returns a warning
// for the files that stay with an owner that the user cannot change.
func (m *manager) giveBackAtRemove(ctx context.Context, sb *Sandbox) []string {
	rep, shared := m.giveBack(ctx, sb, giveBackRemoveLimit)
	// Another sandbox with the folder can need the files of its users.
	if shared {
		rep.Other = 0
	}
	n := rep.Failed + rep.Other
	if n == 0 {
		return nil
	}
	// The first folder that has such a file is enough for the command.
	example := append(slices.Clone(rep.FailedPaths), rep.OtherPaths...)
	if len(example) == 0 {
		return nil
	}
	folder := example[0]
	roots, _ := writableFolders(sb)
	for _, r := range roots {
		if within(example[0], r) {
			folder = r
		}
	}
	w := fmt.Sprintf("%s in %s %s to other users of the sandbox, for example %s. Your user cannot delete them.",
		cloneinfo.Count(n, "file", "files"), folder, map[bool]string{true: "belongs", false: "belong"}[n == 1], cleanText(example[0], maxAlertText))
	return []string{w + " To take them, run: sandpit fix-ownership " + shellquote.Word(folder)}
}

// giveBackTree gives all files of a folder that Sandpit is about to delete to
// the user, also those of other guest users.
func (m *manager) giveBackTree(ctx context.Context, name, dir string) {
	d, ok := m.drivers[name].(backend.OwnerFixer)
	if !ok {
		return
	}
	if _, err := d.GiveBack(ctx, []string{dir}, ownership.Options{Timeout: giveBackRemoveLimit}); err != nil {
		m.log.Warn("cannot give the files of a folder to the user", "folder", dir, "err", cleanText(err.Error(), maxErrText))
	}
}
