package mcpserve

import (
	"context"
	"io"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The review tools: review_diff and review_apply. They work on a sandbox
// in review mode, whose writes stay in the sandbox until they are applied
// to the host workspace.

// Limits of the review tools.
const (
	maxChanges    = 500
	maxPatchBytes = 1 << 20
	maxPaths      = 1000
)

func init() {
	register("review_diff", ScopeRead, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "review_diff",
			Description: "List the changes of a sandbox in review or clone mode: the files that the sandbox changed and the host does not have yet. " +
				"In clone mode, these are the commits that the host does not have outside the remote of the sandbox, and the files that are not committed. " +
				"With patch, the result also has the changes as a patch in the format of git diff, at most 1 MiB. " +
				"The patch needs the run scope. " +
				"The changes in .git folders and of the paths that .gitignore ignores are not in the list: git and ignored count them.",
			Annotations: readOnly("Review changes"),
		}, s.reviewDiff)
	})
	register("review_apply", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "review_apply",
			Description: "Copy the changes of a sandbox in review mode to the host workspace, or discard them. " +
				"When a change is in conflict with the host, the call writes nothing, unless merge or skip_conflicts helps. " +
				"The call leaves out the changes in .git folders, and the changes of ignored paths unless ignored is true. " +
				"Give the digests of review_diff in expect to apply only the content that you saw. Use dry_run to see the plan first.",
			Annotations: changes("Apply changes", true, false),
		}, s.reviewApply)
	})
}

type reviewDiffIn struct {
	Name    string   `json:"name" jsonschema:"The name or the ID of a sandbox in review or clone mode."`
	Paths   []string `json:"paths,omitempty" jsonschema:"Show only the changes at these paths or in these folders, relative to the workspace. Empty shows all changes."`
	Stat    bool     `json:"stat,omitempty" jsonschema:"Count the added and the deleted lines of each text file."`
	Patch   bool     `json:"patch,omitempty" jsonschema:"Also return the changes as a patch, at most 1 MiB. This needs the run scope."`
	Context int      `json:"context,omitempty" jsonschema:"The number of context lines in the patch, from 0 to 100. The default is 3."`
	Git     bool     `json:"git,omitempty" jsonschema:"List also the changes in .git folders. The daemon never applies them."`
	Ignored bool     `json:"ignored,omitempty" jsonschema:"List also the changes of the paths that .gitignore ignores, for example node_modules."`
}

type reviewChange struct {
	Path         string   `json:"path"`
	Kind         string   `json:"kind" jsonschema:"added, modified, deleted or type_changed."`
	Binary       bool     `json:"binary,omitempty"`
	Conflict     string   `json:"conflict,omitempty" jsonschema:"Why the change is in conflict with the host."`
	Refused      string   `json:"refused,omitempty" jsonschema:"Why the daemon never applies the change."`
	Notes        []string `json:"notes,omitempty"`
	LinesAdded   int      `json:"lines_added,omitempty"`
	LinesDeleted int      `json:"lines_deleted,omitempty"`
	OldDigest    string   `json:"old_digest,omitempty" jsonschema:"The digest of the host entry, for expect of review_apply."`
	NewDigest    string   `json:"new_digest,omitempty" jsonschema:"The digest of the sandbox entry, for expect of review_apply."`
}

type reviewTotals struct {
	Files        int `json:"files"`
	Added        int `json:"added"`
	Modified     int `json:"modified"`
	Deleted      int `json:"deleted"`
	TypeChanged  int `json:"type_changed"`
	Conflicts    int `json:"conflicts"`
	Refused      int `json:"refused"`
	LinesAdded   int `json:"lines_added"`
	LinesDeleted int `json:"lines_deleted"`
}

type reviewGit struct {
	Changes        int  `json:"changes"`
	Commits        int  `json:"commits" jsonschema:"The number of commits that the host does not have."`
	CommitsUnknown bool `json:"commits_unknown,omitempty" jsonschema:"True when the sandbox can have more commits than commits."`
	Stash          bool `json:"stash,omitempty" jsonschema:"True when the sandbox has a new Git stash."`
}

type reviewIgnored struct {
	Changes   int      `json:"changes"`
	Paths     []string `json:"paths" jsonschema:"The ignored paths with the most changes."`
	MorePaths int      `json:"more_paths,omitempty" jsonschema:"The number of ignored paths that are not in paths."`
}

// hiddenChanges converts the counts of the changes that are not in the
// list. It gives nil for no changes, and for an older daemon.
func hiddenChanges(g *api.ReviewGitChanges, ig *api.ReviewIgnoredChanges) (*reviewGit, *reviewIgnored) {
	var git *reviewGit
	if g != nil && g.Changes > 0 {
		git = &reviewGit{Changes: g.Changes, Commits: g.Commits, CommitsUnknown: g.CommitsUnknown, Stash: g.Stash}
	}
	var ignored *reviewIgnored
	if ig != nil && ig.Changes > 0 {
		ignored = &reviewIgnored{Changes: ig.Changes, Paths: []string{}, MorePaths: ig.MorePaths}
		for _, p := range ig.Paths {
			ignored.Paths = append(ignored.Paths, cleanText(p.Path, 4096))
		}
	}
	return git, ignored
}

// cloneRange tells what the diff of a sandbox in clone mode compares.
type cloneRange struct {
	Base        string `json:"base,omitempty" jsonschema:"The newest commit that the host also has."`
	Head        string `json:"head,omitempty" jsonschema:"The commit of HEAD in the clone."`
	Branch      string `json:"branch,omitempty"`
	Commits     int    `json:"commits" jsonschema:"The number of commits from base to head."`
	Uncommitted bool   `json:"uncommitted" jsonschema:"True when changes also has the files that are not committed. False for a stopped sandbox."`
}

type reviewDiffOut struct {
	Sandbox        string         `json:"sandbox"`
	Workspace      string         `json:"workspace"`
	Totals         reviewTotals   `json:"totals"`
	Changes        []reviewChange `json:"changes"`
	Truncated      bool           `json:"truncated,omitempty" jsonschema:"True when the sandbox has more changes than the daemon lists. Give paths to see the others."`
	OmittedChanges int            `json:"omitted_changes,omitempty" jsonschema:"The number of listed changes that the result does not have, because it has at most 500."`
	Git            *reviewGit     `json:"git,omitempty" jsonschema:"The changes in .git folders that are not in changes. The Git data is private to the sandbox."`
	Ignored        *reviewIgnored `json:"ignored,omitempty" jsonschema:"The changes of ignored paths that are not in changes."`
	Clone          *cloneRange    `json:"clone,omitempty" jsonschema:"Set for a sandbox in clone mode."`
	Warnings       []string       `json:"warnings,omitempty"`
	Patch          string         `json:"patch,omitempty"`
	PatchTruncated bool           `json:"patch_truncated,omitempty" jsonschema:"True when the patch is larger than 1 MiB, so the result has only its start."`
}

func (s *Server) reviewDiff(ctx context.Context, in reviewDiffIn) (reviewDiffOut, error) {
	if err := checkName(in.Name); err != nil {
		return reviewDiffOut{}, err
	}
	if len(in.Paths) > maxPaths {
		return reviewDiffOut{}, toolError("paths has more than %d items", maxPaths)
	}
	if in.Context < 0 || in.Context > 100 {
		return reviewDiffOut{}, toolError("context must be from 0 to 100")
	}
	// The daemon gives the patch (getSandboxPatch) only to the run scope,
	// because it holds the content of the changed files.
	if in.Patch && scopeRank(s.scope) < scopeRank(ScopeRun) {
		return reviewDiffOut{}, toolError("patch needs the run scope, and this server has the %s scope: leave patch false", s.scope)
	}
	d, err := s.c.SandboxDiff(ctx, in.Name, &client.DiffOptions{Paths: in.Paths, Stat: in.Stat, Git: in.Git, Ignored: in.Ignored})
	if err != nil {
		return reviewDiffOut{}, err
	}
	t := d.Totals
	out := reviewDiffOut{
		Sandbox:   cleanText(d.Sandbox, maxName),
		Workspace: cleanText(d.Workspace, 4096),
		Totals: reviewTotals{
			Files: t.Files, Added: t.Added, Modified: t.Modified, Deleted: t.Deleted, TypeChanged: t.TypeChanged,
			Conflicts: t.Conflicts, Refused: t.Refused, LinesAdded: t.LinesAdded, LinesDeleted: t.LinesDeleted,
		},
		Changes:   []reviewChange{},
		Truncated: deref(d.Truncated),
		Warnings:  cleanList(deref(d.Warnings), 2048),
	}
	out.Git, out.Ignored = hiddenChanges(d.Git, d.Ignored)
	if c := d.Clone; c != nil {
		out.Clone = &cloneRange{Base: cleanText(c.Base, 64), Head: cleanText(c.Head, 64), Branch: cleanText(deref(c.Branch), 256),
			Commits: c.Commits, Uncommitted: c.Uncommitted}
	}
	for _, c := range d.Changes {
		if len(out.Changes) == maxChanges {
			out.OmittedChanges = len(d.Changes) - maxChanges
			break
		}
		out.Changes = append(out.Changes, reviewChange{
			Path:         cleanText(c.Path, 4096),
			Kind:         string(c.Kind),
			Binary:       deref(c.Binary),
			Conflict:     cleanText(deref(c.Conflict), 1024),
			Refused:      cleanText(deref(c.Refused), 1024),
			Notes:        cleanList(deref(c.Notes), 64),
			LinesAdded:   deref(c.LinesAdded),
			LinesDeleted: deref(c.LinesDeleted),
			OldDigest:    cleanText(deref(c.OldDigest), 128),
			NewDigest:    cleanText(deref(c.NewDigest), 128),
		})
	}
	if !in.Patch {
		return out, nil
	}
	opts := &client.PatchOptions{Paths: in.Paths, Ignored: in.Ignored}
	if in.Context > 0 {
		opts.Context = ptr(in.Context)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rc, err := s.c.SandboxPatch(ctx, in.Name, opts)
	if err != nil {
		return reviewDiffOut{}, err
	}
	defer rc.Close()
	patch, err := io.ReadAll(io.LimitReader(rc, maxPatchBytes+1))
	if err != nil {
		return reviewDiffOut{}, toolError("cannot read the patch: %v", cleanErr(err))
	}
	if len(patch) > maxPatchBytes {
		patch, out.PatchTruncated = trimPartialRune(patch[:maxPatchBytes]), true
	}
	out.Patch = cleanOutput(patch)
	return out, nil
}

type reviewExpect struct {
	Path      string `json:"path"`
	OldDigest string `json:"old_digest,omitempty"`
	NewDigest string `json:"new_digest,omitempty"`
}

type reviewApplyIn struct {
	Name    string         `json:"name" jsonschema:"The name or the ID of a sandbox in review mode."`
	Paths   []string       `json:"paths,omitempty" jsonschema:"Apply only the changes at these paths or in these folders, relative to the workspace. Empty applies all changes."`
	Discard bool           `json:"discard,omitempty" jsonschema:"Discard the selected changes, and do not apply them."`
	DryRun  bool           `json:"dry_run,omitempty" jsonschema:"Tell what the call would do, and write nothing."`
	Ignored bool           `json:"ignored,omitempty" jsonschema:"Select also the changes of the paths that .gitignore ignores."`
	Merge   bool           `json:"merge,omitempty" jsonschema:"Merge the text files that the host and the sandbox changed. A file with changes to the same lines stays in conflict."`
	Skip    bool           `json:"skip_conflicts,omitempty" jsonschema:"Leave out the changes that are in conflict, and apply the others."`
	Expect  []reviewExpect `json:"expect,omitempty" jsonschema:"The path and the digests of each change that you saw in review_diff. With expect, the call writes nothing when a selected change is not exactly a change of the list."`
}

type reviewItem struct {
	Path   string `json:"path"`
	Action string `json:"action" jsonschema:"write, merge, mkdir, symlink, delete, chmod or discard."`
	Status string `json:"status" jsonschema:"applied, planned, refused, conflict or skipped."`
	Reason string `json:"reason,omitempty"`
}

type reviewApplyOut struct {
	Applied      int          `json:"applied"`
	Conflicts    int          `json:"conflicts"`
	Refused      int          `json:"refused"`
	DryRun       bool         `json:"dry_run"`
	Items        []reviewItem `json:"items"`
	OmittedItems int          `json:"omitted_items,omitempty" jsonschema:"The number of items that the result does not have, because it has at most 500."`

	Git     *reviewGit     `json:"git,omitempty" jsonschema:"The changes in .git folders, which the call left out."`
	Ignored *reviewIgnored `json:"ignored,omitempty" jsonschema:"The changes of ignored paths, which the call left out."`
}

func (s *Server) reviewApply(ctx context.Context, in reviewApplyIn) (reviewApplyOut, error) {
	if err := checkName(in.Name); err != nil {
		return reviewApplyOut{}, err
	}
	if len(in.Paths) > maxPaths || len(in.Expect) > maxPaths {
		return reviewApplyOut{}, toolError("paths and expect have at most %d items each", maxPaths)
	}
	req := api.ReviewApply{}
	if len(in.Paths) > 0 {
		req.Paths = ptr(slices.Clone(in.Paths))
	}
	if in.Discard {
		req.Discard = ptr(true)
	}
	if in.DryRun {
		req.DryRun = ptr(true)
	}
	if in.Ignored {
		req.Ignored = ptr(true)
	}
	if in.Merge {
		req.Merge = ptr(true)
	}
	if in.Skip {
		req.SkipConflicts = ptr(true)
	}
	if len(in.Expect) > 0 {
		ex := make([]api.ReviewExpect, 0, len(in.Expect))
		for _, e := range in.Expect {
			item := api.ReviewExpect{Path: e.Path}
			if e.OldDigest != "" {
				item.OldDigest = ptr(e.OldDigest)
			}
			if e.NewDigest != "" {
				item.NewDigest = ptr(e.NewDigest)
			}
			ex = append(ex, item)
		}
		req.Expect = &ex
	}
	res, err := s.c.ApplySandboxChanges(ctx, in.Name, req)
	if err != nil {
		return reviewApplyOut{}, err
	}
	out := reviewApplyOut{Applied: res.Applied, Conflicts: res.Conflicts, Refused: res.Refused, DryRun: res.DryRun, Items: []reviewItem{}}
	out.Git, out.Ignored = hiddenChanges(res.Git, res.Ignored)
	for _, it := range res.Items {
		if len(out.Items) == maxChanges {
			out.OmittedItems = len(res.Items) - maxChanges
			break
		}
		out.Items = append(out.Items, reviewItem{
			Path:   cleanText(it.Path, 4096),
			Action: string(it.Action),
			Status: string(it.Status),
			Reason: cleanText(deref(it.Reason), 1024),
		})
	}
	return out, nil
}
