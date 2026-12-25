package client

import (
	"context"
	"io"
	"net/http"
	"slices"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls of review mode. In review mode, the writes of a
// sandbox go to an overlay, and the host gets them only when you apply
// them. The paths, link targets and patches come from the guest, so they
// are untrusted data. Show them only as escaped text.

// DiffOptions select the changes that SandboxDiff lists.
type DiffOptions struct {
	// Paths selects the changes at these paths, or in these folders. A
	// path is relative to the workspace, or absolute in the workspace.
	// Empty means all changes.
	Paths []string
	// Stat counts the added and deleted lines of each text file.
	Stat bool
	// Git and Ignored also list the changes in the .git folders and the
	// changes of the paths that .gitignore ignores. Without them, the
	// ReviewDiff only counts these changes (Git and Ignored). An older
	// daemon always lists them, and its ReviewDiff has no Git and no
	// Ignored.
	Git, Ignored bool
}

// PatchOptions select the changes that SandboxPatch writes.
type PatchOptions struct {
	// Paths selects the changes at these paths, or in these folders, as
	// for DiffOptions. Empty means all changes.
	Paths []string
	// Context is the number of context lines around each change, from 0
	// to 100. Nil means the default of the daemon, 3 lines.
	Context *int
	// Binary puts the content of the binary files in the patch, so that
	// "git apply" can apply them. An older daemon ignores it: the patch then
	// has a "Binary files ... differ" line for each binary file.
	Binary bool
	// Git and Ignored select the changes, as for DiffOptions. Give the
	// options of the diff that you took Expect from.
	Git, Ignored bool
	// Expect holds the digests of the changes that you saw, from the
	// ReviewDiff of SandboxDiff. With items, the call uses POST, and the
	// daemon gives a conflict when the changes of the patch are not
	// exactly these changes. Send the same items in the expect list of
	// ApplySandboxChanges: the apply then writes only the content that
	// the patch showed.
	Expect []api.ReviewExpect
}

// SandboxDiff lists the changes of a sandbox in review mode. opts can be
// nil. A sandbox in another mode gives an *Error with the code
// invalid_argument.
func (c *Client) SandboxDiff(ctx context.Context, sandbox string, opts *DiffOptions) (*api.ReviewDiff, error) {
	params := &api.GetSandboxDiffParams{}
	if opts != nil {
		if len(opts.Paths) > 0 {
			p := slices.Clone(opts.Paths)
			params.Path = &p
		}
		params.Stat = ptrIfTrue(opts.Stat)
		params.Git, params.Ignored = ptrIfTrue(opts.Git), ptrIfTrue(opts.Ignored)
	}
	resp, err := c.api.GetSandboxDiffWithResponse(ctx, sandbox, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// SandboxPatch returns the changes of a sandbox in review mode as a patch
// in the format of git diff (text/x-diff). opts can be nil. The caller must
// close the stream. The daemon finds the changes and reads the first 4 MiB
// of the patch before it sends the patch, so almost all errors come from
// this call. When a larger patch fails after that, the daemon breaks the
// connection, and a read of the stream returns an error. Do not use a
// patch whose read failed.
//
// The patch comes from the guest. Before you show it on a terminal, escape
// the control characters.
func (c *Client) SandboxPatch(ctx context.Context, sandbox string, opts *PatchOptions) (io.ReadCloser, error) {
	var resp *http.Response
	var err error
	if opts != nil && len(opts.Expect) > 0 {
		ex := slices.Clone(opts.Expect)
		body := api.ReviewPatch{Expect: &ex}
		if len(opts.Paths) > 0 {
			p := slices.Clone(opts.Paths)
			body.Paths = &p
		}
		if opts.Context != nil {
			n := *opts.Context
			body.Context = &n
		}
		body.Binary = ptrIfTrue(opts.Binary)
		body.Git, body.Ignored = ptrIfTrue(opts.Git), ptrIfTrue(opts.Ignored)
		resp, err = c.api.PostSandboxPatch(ctx, sandbox, body)
	} else {
		params := &api.GetSandboxPatchParams{}
		if opts != nil {
			if len(opts.Paths) > 0 {
				p := slices.Clone(opts.Paths)
				params.Path = &p
			}
			if opts.Context != nil {
				n := *opts.Context
				params.Context = &n
			}
			params.Binary = ptrIfTrue(opts.Binary)
			params.Git, params.Ignored = ptrIfTrue(opts.Git), ptrIfTrue(opts.Ignored)
		}
		resp, err = c.api.GetSandboxPatch(ctx, sandbox, params)
	}
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// ApplySandboxChanges copies the selected changes of a sandbox in review
// mode to the host workspace, or discards them (req.Discard). The answer
// tells the status of each change. A refused change or a change in
// conflict with the host is not an error: see the Refused and Conflicts
// counts. When any change is in conflict, the daemon writes nothing, unless
// req.Overwrite, req.Merge or req.SkipConflicts is true.
func (c *Client) ApplySandboxChanges(ctx context.Context, sandbox string, req api.ReviewApply) (*api.ReviewApplyResult, error) {
	return withRetry(ctx, func(key string) (*api.ReviewApplyResult, error) {
		resp, err := c.api.ApplySandboxChangesWithResponse(ctx, sandbox, &api.ApplySandboxChangesParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON200 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON200, nil
	})
}
