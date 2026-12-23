package sandbox

import (
	"fmt"
	"os"

	"github.com/itbm-labs/sandpit/internal/workspace"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The official agent templates are not published. The CLI builds each one
// on the computer of the user at its first use (sandpit run, sandpit
// create, sandpit template build --official). The daemon does not build
// templates, and it never pulls a reference with an official name: the
// registry host of the name does not resolve.

// checkOfficial returns an error when ref is the name of an official agent
// template that the template store does not have. base is the base image
// of the settings. A reference that is not an official name gives nil.
func (m *manager) checkOfficial(ref, base string) *Error {
	if _, _, ok := officialtemplates.ParseRef(ref); !ok {
		return nil
	}
	if m.tpl != nil {
		if _, err := m.tpl.Get(ref); err == nil {
			return nil
		}
	}
	return officialMissing(ref, base)
}

// checkOfficialWorktree is checkOfficial for a create with the worktree
// branch of the repository repo. It runs before git makes the worktree, so
// that a refused create leaves no worktree and no branch. When the worktree
// exists, a sandbox for it can exist too, so it returns nil: create then
// checks the template after the reuse lookup. It also returns nil for a
// branch name that makeWorktree refuses, so that the user gets that error.
func (m *manager) checkOfficialWorktree(ref, base string, repo workspace.Info, branch string) *Error {
	xerr := m.checkOfficial(ref, base)
	if xerr == nil || !plausibleBranch(branch) {
		return nil
	}
	if fi, err := os.Stat(predictWorktree(repo, branch)); err == nil && fi.IsDir() {
		return nil
	}
	return xerr
}

// refuseOfficialPull returns an error when ref is the name of an official
// agent template: the daemon never pulls such a name. It returns nil for
// any other reference.
func refuseOfficialPull(ref, base string) *Error {
	if _, _, ok := officialtemplates.ParseRef(ref); !ok {
		return nil
	}
	return officialMissing(ref, base)
}

// officialMissing returns the error for the official agent template ref
// that the store does not have.
func officialMissing(ref, base string) *Error {
	name, _, _ := officialtemplates.ParseRef(ref)
	tp, _ := officialtemplates.Lookup(name)
	shown := cleanText(ref, 256)
	if officialtemplates.IsCurrent(ref, base) {
		return newError(CodeNotFound,
			fmt.Sprintf("Build it once with the CLI: sandpit run %s, or sandpit template build --official %s", tp.Agent, tp.Name),
			"the official template %s is not built on this host; the daemon does not build templates", shown)
	}
	return newError(CodeNotFound,
		fmt.Sprintf("Use the %s template of this Sandpit version: remove the template reference, or build it with sandpit template build --official %s", tp.Name, tp.Name),
		"the official template %s is not on this host; the name is not the one of this Sandpit version and base image", shown)
}
