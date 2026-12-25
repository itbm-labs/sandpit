package review

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// ApplyRequest selects the changes that Apply copies to the host or
// discards. It comes from a client.
type ApplyRequest struct {
	// Paths selects the changes at these paths or under these folders.
	// With no paths, Apply takes all changes. Each path is relative to the
	// workspace and must pass guestproto.CleanReviewPath after the removal
	// of a trailing "/". The path "." selects all changes.
	Paths []string `json:"paths,omitempty"`
	// Discard discards the selected changes, and does not copy them to the
	// host. Apply records them in State.Discarded: they leave the diff,
	// and the next start removes them from the sandbox.
	Discard bool `json:"discard,omitempty"`
	// DryRun tells what Apply would do. Apply then changes nothing.
	DryRun bool `json:"dry_run,omitempty"`
	// Overwrite applies also the changes that are in conflict with the
	// host.
	Overwrite bool `json:"overwrite,omitempty"`
	// Merge merges the text files that the host and the sandbox changed, as
	// "git merge-file" does. A file with changes to the same lines stays in
	// conflict.
	Merge bool `json:"merge,omitempty"`
	// ConflictMarkers writes also the merged files with changes to the same
	// lines: such a file has both versions, between conflict markers. It
	// needs Merge.
	ConflictMarkers bool `json:"conflict_markers,omitempty"`
	// SkipConflicts leaves out the changes in conflict, and applies the
	// others.
	SkipConflicts bool `json:"skip_conflicts,omitempty"`
	// Ignored selects also the changes of ignored paths. The caller gives it
	// to Compare (CompareOptions.Ignored).
	Ignored bool `json:"ignored,omitempty"`
	// Expect holds the digests of the changes that the client saw, one
	// item for each path at most. An item for a folder of Paths tells that
	// the client saw the changes in the folder: it must have an item for
	// each of them.
	Expect []Expect `json:"expect,omitempty"`
}

// Expect holds the digests of a change that the client saw, in the form of
// Change.OldDigest and Change.NewDigest. An empty digest is not checked.
type Expect struct {
	Path      string `json:"path"`
	OldDigest string `json:"old_digest,omitempty"`
	NewDigest string `json:"new_digest,omitempty"`
}

// ApplyOptions are the options of Apply.
type ApplyOptions struct {
	// State is the review state of the sandbox. Apply records the applied
	// and the discarded upper entries in it, and updates Pending and
	// AppliedAt. A discard needs it. With no State, Apply records nothing.
	State *State
	// MaxBytes is the largest number of bytes of file data that one Apply
	// call writes. Zero or less means DefaultMaxApplyBytes.
	MaxBytes int64
	// Now gives the time of the records. Nil means time.Now.
	Now func() time.Time
	// Save keeps the content of the written text files, which are the new
	// base records. Nil means that Apply saves no content.
	Save SaveFunc
	// Load gives the content that Save kept, for ApplyRequest.Merge. Nil
	// means that Apply knows no base.
	Load LoadFunc
}

// ApplyItem is the result of one change of an Apply call.
type ApplyItem struct {
	// Path is the path of the change. It comes from the guest, so show it
	// only in an escaped form.
	Path string `json:"path"`
	// Action is what Apply does with the change: ActionWrite and the
	// others.
	Action string `json:"action"`
	// Status is the result: StatusApplied and the others.
	Status string `json:"status"`
	// Reason tells why the change is refused, in conflict or skipped. For
	// an applied change, it can hold a note.
	Reason string `json:"reason,omitempty"`
	// MergeConflicts is the number of conflicts with markers in the merged
	// file (ApplyRequest.ConflictMarkers).
	MergeConflicts int `json:"merge_conflicts,omitempty"`
}

// ApplyResult is the result of Apply.
type ApplyResult struct {
	// Items holds one item for each change, sorted by path.
	Items []ApplyItem `json:"items"`
	// DryRun tells that Apply changed nothing.
	DryRun bool `json:"dry_run"`
	// Applied is the number of items with StatusApplied, or with
	// StatusPlanned in a dry run. For a discard, it is the number of
	// discarded changes.
	Applied int `json:"applied"`
	// Refused is the number of items with StatusRefused.
	Refused int `json:"refused"`
	// Conflicts is the number of items with StatusConflict.
	Conflicts int `json:"conflicts"`
	// Checkpoint is the ID of the checkpoint of the workspace from before
	// the apply, or "". Apply does not set it: the sandbox manager does.
	Checkpoint string `json:"checkpoint,omitempty"`
	// CheckpointWarning tells which changes a restore of the checkpoint does
	// not undo, or why there is no checkpoint. The sandbox manager sets it.
	CheckpointWarning string `json:"checkpoint_warning,omitempty"`
	// Git and Ignored count the changes that Compare left out of the diff,
	// so Apply did not look at them (Diff.Git and Diff.Ignored).
	Git     GitChanges     `json:"git,omitzero"`
	Ignored IgnoredChanges `json:"ignored,omitzero"`
}

// The actions of an ApplyItem.
const (
	// ActionWrite writes a file.
	ActionWrite = "write"
	// ActionMerge writes a file with the changes of the host and of the
	// sandbox.
	ActionMerge = "merge"
	// ActionDelete removes a host entry.
	ActionDelete = "delete"
	// ActionMkdir makes a folder.
	ActionMkdir = "mkdir"
	// ActionSymlink makes a symbolic link.
	ActionSymlink = "symlink"
	// ActionChmod changes only the permission bits.
	ActionChmod = "chmod"
	// ActionDiscard discards the change.
	ActionDiscard = "discard"
)

// The statuses of an ApplyItem.
const (
	// StatusApplied tells that Apply did the action.
	StatusApplied = "applied"
	// StatusPlanned tells that a dry run would do the action.
	StatusPlanned = "planned"
	// StatusSkipped tells that Apply did not do the action, because of
	// another change or of an error.
	StatusSkipped = "skipped"
	// StatusRefused tells that Apply never does the action.
	StatusRefused = "refused"
	// StatusConflict tells that the change is in conflict with the host,
	// or is not the change that the client saw.
	StatusConflict = "conflict"
)

// Limits of Apply.
const (
	// MaxApplyPaths is the largest number of paths, and of Expect items,
	// in an ApplyRequest.
	MaxApplyPaths = 100000
	// DefaultMaxApplyBytes is the default largest number of bytes of file
	// data of one Apply call.
	DefaultMaxApplyBytes int64 = 64 << 30
)

// tempPrefix is the start of the name of a temporary file of Apply. Apply
// writes each file and each symbolic link to such a name in the target
// folder, and then renames it.
const tempPrefix = ".sandpit-apply-"

// Errors of Apply.
var (
	// ErrInvalidRequest is the error of an ApplyRequest that is not valid.
	ErrInvalidRequest = errors.New("the apply request is not valid")
	// ErrNoChange is the error of a path of ApplyRequest.Paths that
	// selects no change.
	ErrNoChange = errors.New("no change matches the path")
	// ErrTruncated is the error of an apply of all changes of a diff that
	// is not complete.
	ErrTruncated = errors.New("the list of changes is not complete, so apply needs the paths of the changes")
)

// The reasons of the items. They quote paths with quote.
const (
	reasonSkipped        = "another change is in conflict, so apply writes nothing"
	reasonSkippedKeeps   = "the folder keeps %s, whose change is in conflict"
	reasonSkippedParent  = "the change of the parent folder %s is in conflict"
	reasonStopped        = "an error stopped the apply before this change"
	reasonFailed         = "an error stopped the apply at this change"
	reasonOverwrite      = "overwrite of a conflict: "
	reasonHostEdited     = "the host changed the file while the sandbox ran, before the sandbox wrote it; check that the sandbox version has the change of the host"
	noteRemoved          = "; apply removed the old host entry before this"
	conflictNewChanged   = "the sandbox entry is not the entry of the diff that you saw"
	conflictOldChanged   = "the host entry is not the entry of the diff that you saw"
	conflictGone         = "the change is not in the diff now"
	conflictUnseen       = "the change is not in the diff that you saw"
	conflictNotEmpty     = "the host folder has entries that the diff does not show"
	conflictDuring       = "the host entry changed during the apply"
	conflictGuestDuring  = "the sandbox changed the file during the apply"
	refusedSource        = "apply refuses the change of %s, which removes this entry"
	refusedSourceUnknown = "apply cannot check the change of %s, which removes this entry; name that path too"
	refusedKeeps         = "the folder keeps an entry that apply does not remove: %s"
	refusedParent        = "apply cannot make the parent folder %s"
	refusedParentHost    = "the parent %s is not a folder on the host"
	refusedCaseTwin      = "the host does not tell this name from %s, because it ignores case"
	refusedCaseHost      = "the host has %s, and it does not tell the two names apart, because it ignores case"
	refusedCaseUpper     = "the sandbox has %s, and the host does not tell the two names apart, because it ignores case"
	refusedDiscardPart   = "this change comes from %s; discard that path to discard it"
	refusedDiscardHash   = "the sandbox did not give the SHA-256 of the entry, so discard cannot identify it"
	refusedNoDigest      = "the sandbox did not give the SHA-256 of the file, so apply cannot check that it is the file of the diff that you saw"
	keepOpaque           = "the diff hides the change, but the next start does not undo it, because the sandbox removed and made again the folder %s"
	keepRedirect         = "the diff hides the change, but the next start does not undo it, because the overlay keeps the data of %s in another place"
	keepRawName          = "the diff hides the change, but the next start does not undo it, because the name is not valid UTF-8 or has a backslash"
)

// errParentChanged tells that a parent of a path is not a real folder now.
var errParentChanged = errors.New("a parent folder changed during the apply")

// errItemChanged tells that the sandbox changed a file during the apply.
// Apply then gets the remaining files again.
var errItemChanged = errors.New("the sandbox changed a file during the apply")

// CheckApplyRequest checks an ApplyRequest from a client:
//
//   - at most MaxApplyPaths paths and Expect items;
//   - each path passes guestproto.CleanReviewPath after the removal of a
//     trailing "/", or is ".";
//   - each Expect path passes guestproto.CleanReviewPath, and is in Expect
//     only one time;
//   - each digest is empty, DigestAbsent, "dir", "other" or "sha256:"
//     with 64 lower-case hex digits;
//   - Discard has no option for conflicts, Overwrite does not come with Merge
//     or SkipConflicts, and ConflictMarkers comes with Merge.
//
// The errors wrap ErrInvalidRequest.
func CheckApplyRequest(req ApplyRequest) error {
	if len(req.Paths) > MaxApplyPaths {
		return fmt.Errorf("%w: it has %d paths, more than %d", ErrInvalidRequest, len(req.Paths), MaxApplyPaths)
	}
	if len(req.Expect) > MaxApplyPaths {
		return fmt.Errorf("%w: it has %d expect items, more than %d", ErrInvalidRequest, len(req.Expect), MaxApplyPaths)
	}
	for i, p := range req.Paths {
		p = strings.TrimRight(p, "/")
		if p == "." {
			continue
		}
		if _, err := guestproto.CleanReviewPath(p); err != nil {
			return fmt.Errorf("%w: path %d: %w", ErrInvalidRequest, i, err)
		}
	}
	switch {
	case req.Discard && (req.Merge || req.ConflictMarkers || req.SkipConflicts):
		return fmt.Errorf("%w: a discard has no conflicts to merge or to skip", ErrInvalidRequest)
	case req.Overwrite && (req.Merge || req.SkipConflicts):
		return fmt.Errorf("%w: overwrite does not work with merge or with skip_conflicts", ErrInvalidRequest)
	case req.ConflictMarkers && !req.Merge:
		return fmt.Errorf("%w: conflict_markers needs merge", ErrInvalidRequest)
	}
	seen := make(map[string]bool, len(req.Expect))
	for i, e := range req.Expect {
		if _, err := guestproto.CleanReviewPath(e.Path); err != nil {
			return fmt.Errorf("%w: expect item %d: %w", ErrInvalidRequest, i, err)
		}
		if seen[e.Path] {
			return fmt.Errorf("%w: the path %s is in expect two times", ErrInvalidRequest, quote(e.Path))
		}
		seen[e.Path] = true
		if !validDigest(e.OldDigest) || !validDigest(e.NewDigest) {
			return fmt.Errorf("%w: expect item %d has a digest that is not valid", ErrInvalidRequest, i)
		}
	}
	return nil
}

// ErrNotSeen is the error of CheckSeen: the changes are not the changes
// that the client saw.
var ErrNotSeen = errors.New("the changes are not the changes of the diff that you saw")

// CheckSeen checks that the changes of d are the changes that the client
// saw: each change of d has an item in expect with the same digests, and
// each item of expect has a change in d. Each digest must be equal, also
// an empty one. A patch with expect items uses it, so that the patch shows
// only the changes that an apply with the same expect items writes: the
// guest tar stream of the patch must match the SHA-256 of the list. With
// no expect items, CheckSeen checks nothing. A bad expect list gives an
// error that wraps ErrInvalidRequest; another error wraps ErrNotSeen.
func CheckSeen(d *Diff, expect []Expect) error {
	if len(expect) == 0 {
		return nil
	}
	if d == nil {
		return errors.New("check the changes: there is no diff")
	}
	if err := CheckApplyRequest(ApplyRequest{Expect: expect}); err != nil {
		return err
	}
	left := make(map[string]Expect, len(expect))
	for _, e := range expect {
		left[e.Path] = e
	}
	for i := range d.Changes {
		c := &d.Changes[i]
		e, ok := left[c.Path]
		if !ok {
			return fmt.Errorf("%w: the change %s is not in that diff", ErrNotSeen, quote(c.Path))
		}
		if e.OldDigest != c.OldDigest || e.NewDigest != c.NewDigest {
			return fmt.Errorf("%w: the change %s is not the same now", ErrNotSeen, quote(c.Path))
		}
		delete(left, c.Path)
	}
	for _, e := range expect {
		if _, ok := left[e.Path]; ok {
			return fmt.Errorf("%w: the change %s is not in the diff now", ErrNotSeen, quote(e.Path))
		}
	}
	return nil
}

// validDigest tells if s has the form of a digest of a change, or is
// empty.
func validDigest(s string) bool {
	switch s {
	case "", DigestAbsent, "dir", "other":
		return true
	}
	sum, ok := strings.CutPrefix(s, "sha256:")
	if !ok || len(sum) != 64 {
		return false
	}
	for i := 0; i < len(sum); i++ {
		if c := sum[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Apply copies the selected changes of d from the sandbox to the host
// workspace root, or discards them. f gets the content of the sandbox
// files. d comes from Compare, with no CompareOptions.Paths or with the
// paths of req. Apply works in two phases.
//
// Phase 1 plans an item for each selected change, and changes nothing:
//
//   - A refused change (Change.Refused) is never applied.
//   - A change with an Expect item is refused when its sandbox side is a
//     file with no SHA-256 (Change.NewDigest is empty): Apply cannot check
//     that the content is the content that the client saw.
//   - A change is in conflict when Change.Conflict is set, or when its
//     Expect item has other digests. When a change is in conflict and
//     req.Overwrite is false, Apply writes nothing: all other items are
//     skipped. req.Overwrite applies a conflict with the host, but never a
//     sandbox entry that is not the entry of Expect.NewDigest.
//     req.Merge merges the text files in conflict. req.SkipConflicts leaves
//     out only the changes in conflict, and the changes that need them.
//   - A change in a selected folder is in conflict when Expect has an item
//     for the folder and none for the change: the sandbox made the change
//     after the client read the diff. req.Overwrite does not apply it.
//   - A change in a new folder needs the change that makes the folder, so
//     Apply adds that change.
//   - Each parent of a written path must be a real folder on the host,
//     not a symbolic link, or a folder that Apply makes.
//   - The removal of a host folder needs the removal of each entry in it.
//     When the folder has an entry that the diff does not show, the
//     change is in conflict.
//   - On a host that ignores case in names (macOS and Windows), Apply
//     refuses a name that the host cannot tell from another name.
//
// Phase 2 writes, in this order:
//
//  1. It removes host files, symbolic links and other entries.
//  2. It removes host folders, deepest first, with os.Root.Remove. It
//     never removes a folder with entries.
//  3. It makes folders, shallowest first. It sets the mode of each host
//     folder whose new mode lets the owner write in it.
//  4. It writes each file to a temporary name in the target folder with
//     O_EXCL, checks its SHA-256 against the list of the sandbox, sets the
//     permission bits without the setuid, setgid and sticky bits, and
//     renames it over the target. A symbolic link is made the same way. A
//     change of only the permission bits of a file changes the mode of the
//     open file, or writes the file again when it has more than one hard
//     link.
//  5. It sets the permission bits of the other folders, deepest first. A
//     folder that the host had keeps its setgid bit.
//
// All host access goes through root, and each parent folder is opened one
// name at a time: Apply never writes through a symbolic link. When the
// daemon runs as root, the new entries get the owner of the workspace
// folder. When the sandbox changes a file during the apply, or the host
// changes an entry (another type, size, file or modification time than at
// the end of phase 1), the item is in conflict and Apply goes on with the
// other items. req.Overwrite accepts another size, file or modification
// time.
//
// A discard records the upper entry of each selected change in
// o.State.Discarded. A change that comes from the upper entry of a parent
// folder (a removal under a removed folder) can be discarded only with the
// parent folder. When the next start cannot remove the upper entry, the
// item tells it in ApplyItem.Reason.
//
// Apply refuses a request that CheckApplyRequest refuses, a path of
// req.Paths that selects no change (ErrNoChange), and an apply of all
// changes of a truncated diff (ErrTruncated). It writes at most
// o.MaxBytes bytes of file data. When an I/O error stops the apply, Apply
// returns the result and the error: the result tells what Apply did, and
// o.State has the records of the applied items.
func Apply(ctx context.Context, d *Diff, root *os.Root, f Fetcher, req ApplyRequest, o ApplyOptions) (*ApplyResult, error) {
	if d == nil {
		return nil, errors.New("apply needs a diff")
	}
	if root == nil {
		return nil, errors.New("apply needs the host workspace")
	}
	if err := CheckApplyRequest(req); err != nil {
		return nil, err
	}
	if req.Discard && !req.DryRun && o.State == nil {
		return nil, errors.New("discard needs the review state of the sandbox")
	}
	a := &applier{
		ctx:      ctx,
		d:        d,
		root:     root,
		f:        f,
		load:     o.Load,
		req:      req,
		st:       o.State,
		maxBytes: o.MaxBytes,
		h:        newHostFS(ctx, root),
		byPath:   map[string]*item{},
		changeAt: make(map[string]*Change, len(d.Changes)),
		expect:   make(map[string]Expect, len(req.Expect)),
		listings: map[string]map[string][]string{},
		dirs:     &dirCache{root: root},
	}
	if a.maxBytes <= 0 {
		a.maxBytes = DefaultMaxApplyBytes
	}
	if a.st != nil {
		a.keep = &keeper{s: a.st, save: o.Save}
	}
	a.now = time.Now()
	if o.Now != nil {
		a.now = o.Now()
	}
	if err := a.plan(); err != nil {
		return nil, err
	}
	if req.DryRun {
		return a.result(), nil
	}
	defer a.dirs.close()
	err := a.run()
	a.updateState()
	return a.result(), err
}

// item is the plan and the result of one change.
type item struct {
	// c is the change. It is nil for an Expect item with no change.
	c      *Change
	path   string
	action string
	status string
	reason string
	// hard tells that the conflict is not one that Overwrite applies.
	hard bool
	// auto tells that Apply added the change for a selected change in the
	// folder.
	auto bool
	// synth tells that the change is not in the diff: Apply made it for a
	// parent folder.
	synth bool
	// sum is the hex SHA-256 of the written file. saved tells that
	// ApplyOptions.Save kept its content.
	sum   string
	saved bool
	// merged is the merge of the host file and the sandbox file, or nil.
	merged *merged
	// host is the host entry at the path at the end of phase 1, for a
	// change of a host entry that is not a folder. Phase 2 compares it
	// with the host entry then, to find a host change during the apply.
	host fs.FileInfo
	// keeps tells that the host folder, or a folder in it, has an entry
	// that the diff does not show, so phase 2 cannot remove the folder.
	keeps bool
	// removed tells that phase 2 removed the host entry for a change that
	// then makes a new entry.
	removed bool
}

// refuse marks the item as refused.
func (it *item) refuse(reason string) {
	it.status, it.reason, it.hard = StatusRefused, reason, false
}

// out tells that Apply does not do the item, for a reason that is final.
func (it *item) out() bool { return it.status == StatusRefused || it.status == StatusSkipped }

// blockedBy marks the item as skipped or refused, because it needs the item
// of the path q, which Apply does not do. A change in conflict only gives a
// skipped item (ApplyRequest.SkipConflicts).
func (it *item) blockedBy(q *item, skipped, refused string) {
	if q.status == StatusConflict || q.status == StatusSkipped {
		it.status, it.reason, it.hard = StatusSkipped, fmt.Sprintf(skipped, quote(q.path)), false
		return
	}
	it.refuse(fmt.Sprintf(refused, quote(q.path)))
}

// conflict marks the item as in conflict, unless it is refused or skipped.
func (it *item) conflict(reason string, hard bool) {
	if it.out() {
		return
	}
	if it.status == StatusConflict && it.hard && !hard {
		return
	}
	it.status, it.reason, it.hard = StatusConflict, reason, hard
}

// doable tells if Apply can do the item: it is planned, or in a conflict
// that Overwrite applies.
func (a *applier) doable(it *item) bool {
	return it.status == StatusPlanned || it.status == StatusConflict && !it.hard && !a.req.SkipConflicts
}

// writes tells if the item makes or changes an entry at its path.
func (it *item) writes() bool {
	return it.c != nil && it.c.New != nil && it.action != ActionDiscard
}

// deletes tells if the item only removes the host entry at its path.
func (it *item) deletes() bool {
	return it.c != nil && it.c.New == nil && it.action == ActionDelete
}

// applier is the state of one Apply call.
type applier struct {
	ctx      context.Context
	d        *Diff
	root     *os.Root
	f        Fetcher
	load     LoadFunc
	req      ApplyRequest
	st       *State
	maxBytes int64
	now      time.Time
	keep     *keeper
	h        *hostFS

	// all tells that the request selects all changes.
	all bool
	// reqPaths holds the request paths.
	reqPaths map[string]bool

	items    []*item
	byPath   map[string]*item
	changeAt map[string]*Change
	expect   map[string]Expect
	// listings holds the names of host folders for the case check, by
	// folder and then by foldKey.
	listings map[string]map[string][]string

	dirs  *dirCache
	owner owner
	// removedFold holds the foldKey of each path whose host entry phase 2
	// removed. On a host that ignores case, the host entry of a case twin
	// is then gone too.
	removedFold map[string]bool
}

// owner is the owner of new entries.
type owner struct {
	uid, gid int
	ok       bool
}

// makesDir tells if the change c makes a folder where the host has none.
func makesDir(c *Change) bool {
	return c.New != nil && c.New.Type == TypeDir && (c.Old == nil || c.Old.Type != TypeDir)
}

// removesDir tells if the change c removes a host folder.
func removesDir(c *Change) bool {
	return c.Old != nil && c.Old.Type == TypeDir && (c.New == nil || c.New.Type != TypeDir)
}

// removesFirst tells if phase 2 removes the host entry of c, which is not
// a folder, before it makes the new entry. A file or a symbolic link
// replaces the host entry with a rename, so only a removal and a change to
// a folder need it.
func removesFirst(c *Change) bool {
	return c.Old != nil && c.Old.Type != TypeDir && (c.New == nil || c.New.Type == TypeDir)
}

// sameContent tells if the file change c changes only the permission bits.
func sameContent(c *Change) bool {
	return c.Old != nil && c.New != nil && c.Old.Type == TypeFile && c.New.Type == TypeFile &&
		c.New.SHA256 != "" && c.New.SHA256 == c.Old.SHA256 && c.New.Size == c.Old.Size
}

// actionOf gives the action of the change c.
func actionOf(c *Change) string {
	switch {
	case c.New == nil:
		return ActionDelete
	case c.New.Type == TypeSymlink:
		return ActionSymlink
	case c.New.Type == TypeDir:
		if c.Old != nil && c.Old.Type == TypeDir {
			return ActionChmod
		}
		return ActionMkdir
	case sameContent(c):
		return ActionChmod
	}
	return ActionWrite
}

// expectAction gives the action of an Expect item with no change.
func expectAction(e Expect, discard bool) string {
	switch {
	case discard:
		return ActionDiscard
	case e.NewDigest == DigestAbsent:
		return ActionDelete
	case e.NewDigest == "dir":
		return ActionMkdir
	}
	return ActionWrite
}

// plan does phase 1.
func (a *applier) plan() error {
	a.reqPaths = map[string]bool{}
	a.all = len(a.req.Paths) == 0
	for _, p := range a.req.Paths {
		p = strings.TrimRight(p, "/")
		if p == "." {
			a.all = true
			continue
		}
		a.reqPaths[p] = true
	}
	if a.all {
		a.reqPaths = nil
	}
	if a.d.Truncated && a.all {
		return ErrTruncated
	}
	for i := range a.d.Changes {
		c := &a.d.Changes[i]
		if _, ok := a.changeAt[c.Path]; ok {
			return fmt.Errorf("the diff has two changes at %s", quote(c.Path))
		}
		a.changeAt[c.Path] = c
	}
	for _, e := range a.req.Expect {
		a.expect[e.Path] = e
	}
	matched := map[string]bool{}
	for i := range a.d.Changes {
		c := &a.d.Changes[i]
		if m, ok := a.selects(c.Path); ok {
			matched[m] = true
			if it := a.add(c, false, false); a.unseen(c.Path) {
				it.conflict(conflictUnseen, true)
			}
		}
	}
	for p := range a.reqPaths {
		if !matched[p] {
			return fmt.Errorf("%w %s", ErrNoChange, quote(p))
		}
	}
	for _, e := range a.req.Expect {
		if _, ok := a.changeAt[e.Path]; ok {
			continue
		}
		if _, ok := a.selects(e.Path); !ok {
			continue
		}
		it := &item{path: e.Path, action: expectAction(e, a.req.Discard)}
		it.conflict(conflictGone, true)
		a.items = append(a.items, it)
		a.byPath[e.Path] = it
	}
	if !a.req.Discard {
		if a.req.Merge {
			if err := a.merge(); err != nil {
				return err
			}
		}
		if err := a.addParents(); err != nil {
			return err
		}
		if err := a.checkParents(); err != nil {
			return err
		}
		if err := a.checkNames(); err != nil {
			return err
		}
		a.dropAuto()
	}
	slices.SortFunc(a.items, func(x, y *item) int { return strings.Compare(pathKey(x.path), pathKey(y.path)) })
	a.finish()
	var total int64
	for _, it := range a.items {
		if it.status == StatusPlanned && it.merged != nil {
			total += int64(len(it.merged.data))
		}
		if it.status == StatusPlanned && it.c != nil && it.c.New != nil && it.c.New.Type == TypeFile &&
			(it.action == ActionWrite || it.action == ActionChmod) {
			total += it.c.New.Size
		}
	}
	if total > a.maxBytes {
		return fmt.Errorf("the changes have %d bytes of file data, more than %d; name fewer paths", total, a.maxBytes)
	}
	if !a.req.DryRun && !a.req.Discard {
		return a.stampHost()
	}
	return nil
}

// stampHost reads the host entry of each planned item that changes a host
// entry that is not a folder. Phase 2 compares the host entry with it, so
// that a host change during the apply makes a conflict, also when the size
// stays the same.
func (a *applier) stampHost() error {
	for _, it := range a.items {
		if it.status != StatusPlanned || it.c == nil || it.c.Old == nil || it.c.Old.Type == TypeDir || it.host != nil {
			continue
		}
		fi, err := a.h.lstat(it.path)
		if err != nil {
			return err
		}
		it.host = fi
	}
	return nil
}

// selects tells if the request selects the path p. It gives the request
// path that selects p.
func (a *applier) selects(p string) (string, bool) {
	if a.all {
		return "", true
	}
	for q := p; ; q = parentPath(q) {
		if a.reqPaths[q] {
			return q, true
		}
		if q == "" {
			return "", false
		}
	}
}

// unseen tells if Expect has no item for the change at p, but has one for a
// folder of the request that selects p.
func (a *applier) unseen(p string) bool {
	if _, ok := a.expect[p]; ok {
		return false
	}
	for q := parentPath(p); q != ""; q = parentPath(q) {
		if _, ok := a.expect[q]; ok && a.reqPaths[q] {
			return true
		}
	}
	return false
}

// add adds an item for the change c, and sets its status.
func (a *applier) add(c *Change, auto, synth bool) *item {
	it := &item{c: c, path: c.Path, action: actionOf(c), status: StatusPlanned, auto: auto, synth: synth}
	a.items = append(a.items, it)
	a.byPath[c.Path] = it
	e, hasExpect := a.expect[c.Path]
	newChanged := hasExpect && e.NewDigest != "" && e.NewDigest != c.NewDigest
	if a.req.Discard {
		it.action = ActionDiscard
		a.discardStatus(it)
		if newChanged {
			it.conflict(conflictNewChanged, true)
		}
		return it
	}
	if c.Refused != "" {
		it.refuse(c.Refused)
		return it
	}
	if a.checkSource(it); it.status == StatusRefused {
		return it
	}
	switch {
	case newChanged:
		it.conflict(conflictNewChanged, true)
	case hasExpect && c.New != nil && c.New.Type == TypeFile && c.NewDigest == "":
		// With no SHA-256 from the guest, nothing ties the content that
		// the client saw to the content that Apply gets now.
		it.refuse(refusedNoDigest)
	case c.Conflict != "":
		it.conflict(c.Conflict, false)
	case hasExpect && e.OldDigest != "" && e.OldDigest != c.OldDigest:
		it.conflict(conflictOldChanged, false)
	}
	return it
}

// checkSource refuses the removal of a host entry under a host folder when
// the change that removes the folder is refused. For example, when the
// sandbox replaced a folder with a symbolic link that points out of the
// workspace, Apply does not remove the host entries in the folder.
func (a *applier) checkSource(it *item) {
	c := it.c
	if c.New != nil || c.src == c.Path {
		return
	}
	if sc, ok := a.changeAt[c.src]; ok {
		if sc.Refused != "" {
			it.refuse(fmt.Sprintf(refusedSource, quote(c.src)))
		}
		return
	}
	e, ok := a.d.entries[c.src]
	if !ok || e.Redirect || e.Type == guestproto.ReviewSymlink || e.Type == guestproto.ReviewOther {
		it.refuse(fmt.Sprintf(refusedSourceUnknown, quote(c.src)))
	}
}

// covers tells if the request selects the path p and each change under it.
func (a *applier) covers(p string) bool {
	_, ok := a.selects(p)
	return ok
}

// discardStatus sets the status of a discard item.
func (a *applier) discardStatus(it *item) {
	c := it.c
	src := c.src
	if src != c.Path && !a.covers(src) {
		it.refuse(fmt.Sprintf(refusedDiscardPart, quote(src)))
		return
	}
	e, ok := a.d.entries[src]
	if !ok || entryDigest(e) == "" {
		it.refuse(refusedDiscardHash)
		return
	}
	it.reason = a.keepReason(src)
}

// keepReason tells why the next start cannot remove the upper entry at
// src, or gives "". Prune keeps an entry with a redirect, an opaque folder
// and each entry under such a folder, and the prune list leaves out an
// entry with RawName.
func (a *applier) keepReason(src string) string {
	for q := src; ; q = parentPath(q) {
		if e, ok := a.d.entries[q]; ok {
			if e.Redirect {
				return fmt.Sprintf(keepRedirect, quote(q))
			}
			if e.Type == guestproto.ReviewDirectory && e.Opaque {
				return fmt.Sprintf(keepOpaque, quote(q))
			}
		}
		if q == "" {
			break
		}
	}
	if e, ok := a.d.entries[src]; ok && e.RawName {
		return keepRawName
	}
	return ""
}

// addParents adds the change that makes each new parent folder of a
// selected change that writes. When the diff does not have the change (a
// diff of some paths), it makes the change from the upper entry and the
// host.
func (a *applier) addParents() error {
	for _, it := range slices.Clone(a.items) {
		if !it.writes() || it.out() {
			continue
		}
		for q := parentPath(it.path); q != ""; q = parentPath(q) {
			if _, ok := a.byPath[q]; ok {
				continue
			}
			if pc, ok := a.changeAt[q]; ok {
				if makesDir(pc) {
					a.add(pc, true, false)
				}
				continue
			}
			if !a.d.filtered && !a.d.partial {
				continue
			}
			pc, err := a.parentChange(q)
			if err != nil {
				return err
			}
			if pc != nil {
				a.add(pc, true, true)
			}
		}
	}
	return nil
}

// parentChange gives the change that makes the parent folder q, for a diff
// that does not have it. It gives nil when the host has a real folder at q
// or the sandbox has no folder at q.
func (a *applier) parentChange(q string) (*Change, error) {
	e, ok := a.d.entries[q]
	if !ok || e.Type != guestproto.ReviewDirectory {
		return nil, nil
	}
	fi, err := a.h.lstat(q)
	if err != nil {
		return nil, err
	}
	if fi != nil && fi.IsDir() {
		return nil, nil
	}
	c := &Change{Path: q, Kind: KindAdded, New: entrySide(e), entry: e, src: q}
	if fi != nil {
		c.Kind = KindTypeChanged
		if c.Old, err = a.hostSide(q, fi); err != nil {
			return nil, err
		}
	}
	c.OldDigest = sideDigest(c.Old)
	c.NewDigest = sideDigest(c.New)
	c.Notes = notes(c)
	c.Conflict = a.st.conflictOf(c, fi, e.Since, DefaultSkew)
	return c, nil
}

// applied gives the record of Applied at p.
func (s *State) applied(p string) (Record, bool) {
	if s == nil {
		return Record{}, false
	}
	r, ok := s.Applied[p]
	return r, ok
}

// hostSide gives the side of the host entry p with the information fi.
func (a *applier) hostSide(p string, fi fs.FileInfo) (*Side, error) {
	m := fi.Mode()
	switch {
	case m.IsRegular():
		sum, err := a.h.hash(p, fi)
		if err != nil && !errors.Is(err, fs.ErrPermission) {
			return nil, err
		}
		return &Side{Type: TypeFile, Mode: modeBits(m), Size: fi.Size(), SHA256: sum}, nil
	case m&fs.ModeSymlink != 0:
		link, err := a.h.readlink(p)
		if err != nil {
			return nil, err
		}
		return &Side{Type: TypeSymlink, Link: link}, nil
	}
	return &Side{Type: TypeOther, Mode: modeBits(m)}, nil
}

// madeByApply tells if the item at q makes a folder.
func (a *applier) madeByApply(q string) (*item, bool) {
	it, ok := a.byPath[q]
	if ok && it.c != nil && makesDir(it.c) {
		return it, true
	}
	return nil, false
}

// checkParents refuses an item that writes when a parent on the host is
// not a real folder and Apply does not make it.
func (a *applier) checkParents() error {
	for _, it := range a.items {
		if !it.writes() || it.out() {
			continue
		}
		for q := parentPath(it.path); q != ""; q = parentPath(q) {
			if _, ok := a.madeByApply(q); ok {
				break
			}
			ok, err := a.h.isDir(q)
			if err != nil {
				return err
			}
			if !ok {
				it.refuse(fmt.Sprintf(refusedParentHost, quote(q)))
				break
			}
		}
	}
	return nil
}

// checkNames does checkCase, checkFolders and checkMkdirs. The result of
// each check can change the result of the others. For example, when the
// sandbox renamed the folder "docs" to "Docs" and the host folder keeps an
// entry, Apply cannot make "Docs". It must then keep each entry in "docs"
// too. So on a host that ignores case, checkNames repeats the checks until
// nothing changes.
func (a *applier) checkNames() error {
	if !caseFold {
		if err := a.checkFolders(); err != nil {
			return err
		}
		a.checkMkdirs()
		return nil
	}
	stopped := func() int {
		n := 0
		for _, it := range a.items {
			if it.out() {
				n++
			}
			if it.keeps {
				n++
			}
		}
		return n
	}
	for {
		before := stopped()
		if err := a.checkCase(); err != nil {
			return err
		}
		if err := a.checkFolders(); err != nil {
			return err
		}
		a.checkMkdirs()
		if stopped() == before {
			return nil
		}
	}
}

// checkCase refuses the names that a host that ignores case cannot tell
// apart:
//
//   - two written paths with the same name in a case-insensitive
//     comparison;
//   - a written path when the host folder has an entry with the same name
//     in such a comparison, and Apply does not remove that entry;
//   - the removal of a host entry when the sandbox has an entry with the
//     same name in such a comparison, and Apply does not write it. The
//     host can then hold the sandbox entry at the removed name.
func (a *applier) checkCase() error {
	groups := map[string][]*item{}
	for _, it := range a.items {
		if it.writes() && !it.out() {
			k := foldKey(it.path)
			groups[k] = append(groups[k], it)
		}
	}
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		for _, it := range g {
			other := g[0].path
			if other == it.path {
				other = g[1].path
			}
			it.refuse(fmt.Sprintf(refusedCaseTwin, quote(other)))
		}
	}
	upper := map[string][]string{}
	for p, e := range a.d.entries {
		if e.Type != guestproto.ReviewWhiteout {
			k := foldKey(p)
			upper[k] = append(upper[k], p)
		}
	}
	for k := range upper {
		slices.Sort(upper[k])
	}
	// The checks depend on each other, so repeat them until nothing
	// changes. Each round can only refuse items.
	for changed := true; changed; {
		changed = false
		for _, it := range a.items {
			if it.out() {
				continue
			}
			var reason string
			var err error
			switch {
			case it.writes():
				reason, err = a.caseHost(it)
			case it.deletes():
				reason = a.caseUpper(it, upper[foldKey(it.path)])
			}
			if err != nil {
				return err
			}
			if reason != "" {
				it.refuse(reason)
				changed = true
			}
		}
	}
	return nil
}

// caseHost checks a written path against the names of its host folder.
func (a *applier) caseHost(it *item) (string, error) {
	parent, base := parentPath(it.path), baseName(it.path)
	if _, ok := a.madeByApply(parent); ok {
		return "", nil
	}
	names, err := a.listing(parent)
	if err != nil {
		return "", err
	}
	same := names[foldKey(base)]
	if slices.ContainsFunc(same, func(n string) bool { return sameName(n, base) }) {
		return "", nil
	}
	for _, n := range same {
		q := joinPath(parent, n)
		if r, ok := a.byPath[q]; ok && r.deletes() && a.doable(r) && !r.keeps {
			continue
		}
		return fmt.Sprintf(refusedCaseHost, quote(q)), nil
	}
	return "", nil
}

// caseUpper checks a removed host path against the upper entries with the
// same name in a case-insensitive comparison.
func (a *applier) caseUpper(it *item, same []string) string {
	for _, q := range same {
		if q == it.path {
			continue
		}
		if w, ok := a.byPath[q]; ok && w.writes() && a.doable(w) {
			continue
		}
		return fmt.Sprintf(refusedCaseUpper, quote(q))
	}
	return ""
}

// listing gives the names of the host folder dir by foldKey, or nil when
// the host has no real folder there. The names of one key are sorted.
func (a *applier) listing(dir string) (map[string][]string, error) {
	if names, ok := a.listings[dir]; ok {
		return names, nil
	}
	ok, err := a.h.isDir(dir)
	if err != nil {
		return nil, err
	}
	var names map[string][]string
	if ok {
		list, _, err := a.h.readDir(dir)
		if err != nil {
			return nil, err
		}
		names = make(map[string][]string, len(list))
		for _, n := range list {
			k := foldKey(n)
			names[k] = append(names[k], n)
		}
	}
	a.listings[dir] = names
	return names, nil
}

// foldKey gives a key of p for a case-insensitive comparison: two paths
// have the same key when strings.EqualFold tells that their decomposed
// forms are equal. The file systems of macOS ignore the Unicode form of a
// name too: for them, "\u00e9" and "e\u0301" are one name. APFS also uses the
// full case folding of Unicode, so "\u00df" and "ss" have the same key.
func foldKey(p string) string {
	if strings.IndexFunc(p, func(r rune) bool { return r >= 0x80 }) >= 0 {
		p = norm.NFD.String(cases.Fold().String(norm.NFD.String(p)))
	}
	return strings.Map(func(r rune) rune {
		m := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			m = min(m, f)
		}
		return m
	}, p)
}

// sameName tells if two names differ only in their Unicode form, or not at
// all.
func sameName(x, y string) bool {
	return x == y || norm.NFC.String(x) == norm.NFC.String(y)
}

// checkFolders checks each removal of a host folder, deepest first. Each
// entry of the host folder must have a removal that Apply can do. When the
// diff does not show an entry, the change is in conflict. When Apply does
// not remove an entry, it refuses the change.
func (a *applier) checkFolders() error {
	var dirs []*item
	for _, it := range a.items {
		if it.c != nil && removesDir(it.c) && !it.out() {
			dirs = append(dirs, it)
		}
	}
	slices.SortFunc(dirs, func(x, y *item) int { return deeperFirst(x.path, y.path) })
	for _, it := range dirs {
		ok, err := a.h.isDir(it.path)
		if err != nil {
			return err
		}
		if !ok {
			// The host changed. Phase 2 finds it.
			continue
		}
		names, truncated, err := a.h.readDir(it.path)
		if err != nil {
			return err
		}
		if truncated {
			it.keeps = true
			it.conflict(conflictNotEmpty, false)
			continue
		}
		for _, n := range names {
			q := joinPath(it.path, n)
			ci, ok := a.byPath[q]
			if ok && ci.deletes() {
				if a.doable(ci) {
					// A folder that stays also keeps its parent folder.
					it.keeps = it.keeps || ci.keeps
					continue
				}
				it.blockedBy(ci, reasonSkippedKeeps, refusedKeeps)
				break
			}
			if _, known := a.changeAt[q]; known || ok {
				it.refuse(fmt.Sprintf(refusedKeeps, quote(q)))
				break
			}
			it.keeps = true
			it.conflict(conflictNotEmpty, false)
		}
	}
	return nil
}

// checkMkdirs refuses an item that writes when Apply cannot make one of its
// parent folders.
func (a *applier) checkMkdirs() {
	order := slices.Clone(a.items)
	slices.SortFunc(order, func(x, y *item) int { return -deeperFirst(x.path, y.path) })
	for _, it := range order {
		if !it.writes() || it.out() {
			continue
		}
		for q := parentPath(it.path); q != ""; q = parentPath(q) {
			if p, ok := a.madeByApply(q); ok && !a.doable(p) {
				it.blockedBy(p, reasonSkippedParent, refusedParent)
				break
			}
		}
	}
}

// dropAuto removes each added parent folder that no selected change needs
// now: no selected change under it can be done.
func (a *applier) dropAuto() {
	need := map[string]bool{}
	for _, it := range a.items {
		if it.auto || !a.doable(it) {
			continue
		}
		for q := parentPath(it.path); q != "" && !need[q]; q = parentPath(q) {
			need[q] = true
		}
	}
	a.items = slices.DeleteFunc(a.items, func(it *item) bool {
		if it.auto && !need[it.path] {
			delete(a.byPath, it.path)
			return true
		}
		return false
	})
}

// deeperFirst sorts paths with deeper paths first, then by path.
func deeperFirst(x, y string) int {
	dx, dy := strings.Count(x, "/"), strings.Count(y, "/")
	if dx != dy {
		return dy - dx
	}
	return strings.Compare(x, y)
}

// finish applies Overwrite. When a change is in conflict, and Overwrite and
// SkipConflicts are false, it skips all items.
func (a *applier) finish() {
	blocked := false
	for _, it := range a.items {
		if it.status == StatusConflict {
			blocked = true
		}
	}
	for _, it := range a.items {
		switch {
		case it.status == StatusConflict && a.req.Overwrite && !it.hard:
			it.status, it.reason = StatusPlanned, reasonOverwrite+it.reason
		case it.status == StatusPlanned && blocked && !a.req.Overwrite && !a.req.SkipConflicts:
			it.status, it.reason = StatusSkipped, reasonSkipped
		case it.status == StatusPlanned && !a.req.Discard && it.c != nil && it.merged == nil && slices.Contains(it.c.Notes, NoteHostEdited):
			it.reason = reasonHostEdited
		}
	}
}

// result gives the ApplyResult.
func (a *applier) result() *ApplyResult {
	res := &ApplyResult{DryRun: a.req.DryRun, Items: make([]ApplyItem, 0, len(a.items)), Git: a.d.Git, Ignored: a.d.Ignored}
	for _, it := range a.items {
		ai := ApplyItem{Path: it.path, Action: it.action, Status: it.status, Reason: it.reason}
		if it.merged != nil && (it.status == StatusApplied || it.status == StatusPlanned) {
			ai.MergeConflicts = it.merged.conflicts
		}
		res.Items = append(res.Items, ai)
		switch it.status {
		case StatusApplied, StatusPlanned:
			res.Applied++
		case StatusRefused:
			res.Refused++
		case StatusConflict:
			res.Conflicts++
		}
	}
	return res
}

// run does phase 2.
func (a *applier) run() error {
	if a.req.Discard {
		for _, it := range a.items {
			if it.status == StatusPlanned {
				a.recordDiscard(it)
				it.status = StatusApplied
			}
		}
		return nil
	}
	a.owner = hostOwner(a.root)
	planned := func(match func(*item) bool) []*item {
		var out []*item
		for _, it := range a.items {
			if it.status == StatusPlanned && it.c != nil && match(it) {
				out = append(out, it)
			}
		}
		return out
	}
	// 1. Remove the host entries that are not folders.
	for _, it := range planned(func(it *item) bool { return removesFirst(it.c) }) {
		if err := a.step(it, a.removeEntry); err != nil {
			return err
		}
	}
	// 2. Remove the host folders, deepest first.
	dirs := planned(func(it *item) bool { return removesDir(it.c) })
	slices.SortFunc(dirs, func(x, y *item) int { return deeperFirst(x.path, y.path) })
	for _, it := range dirs {
		if err := a.step(it, a.removeDir); err != nil {
			return err
		}
	}
	// 3. Make the folders, shallowest first.
	mk := planned(func(it *item) bool { return makesDir(it.c) })
	slices.SortFunc(mk, func(x, y *item) int { return -deeperFirst(x.path, y.path) })
	for _, it := range mk {
		if err := a.step(it, a.mkdir); err != nil {
			return err
		}
	}
	// Set the mode of each host folder whose new mode lets its owner
	// write in it, shallowest first. Then step 4 can write in a folder
	// that the sandbox made writable. A new folder that has its mode is no
	// conflict for the next apply when this one stops in step 4, for
	// example because the disk is full or the daemon ends. The other
	// folders get their mode in step 5.
	var early []*item
	for _, it := range a.items {
		if it.c == nil || it.c.New == nil || it.c.New.Type != TypeDir {
			continue
		}
		mode := it.c.New.Mode
		if it.status == StatusPlanned && it.action == ActionChmod && mode&0o300 == 0o300 ||
			it.status == StatusApplied && it.action == ActionMkdir && mode&0o700 == 0o700 {
			early = append(early, it)
		}
	}
	slices.SortFunc(early, func(x, y *item) int { return -deeperFirst(x.path, y.path) })
	for _, it := range early {
		// The files of step 4 get the group of a folder with the setgid
		// bit.
		if err := a.step(it, func(it *item) error { return a.dirMode(it, fs.ModeSetgid) }); err != nil {
			return err
		}
	}
	// 4. Write the files and the symbolic links, and change the modes of
	// files.
	var files []*item
	for _, it := range planned(func(it *item) bool { return it.c.New != nil && it.c.New.Type == TypeFile }) {
		if it.merged != nil {
			if err := a.step(it, a.writeMerged); err != nil {
				return err
			}
			continue
		}
		if it.action == ActionChmod {
			rewrite := false
			if err := a.step(it, func(it *item) error {
				var err error
				rewrite, err = a.chmodFile(it)
				return err
			}); err != nil {
				return err
			}
			if !rewrite {
				continue
			}
		}
		files = append(files, it)
	}
	if err := a.writeFiles(files); err != nil {
		return err
	}
	for _, it := range planned(func(it *item) bool { return it.c.New != nil && it.c.New.Type == TypeSymlink }) {
		if err := a.step(it, a.symlink); err != nil {
			return err
		}
	}
	// 5. Set the modes of the folders, deepest first.
	dirModes := planned(func(it *item) bool { return it.c.New != nil && it.c.New.Type == TypeDir })
	for _, it := range a.items {
		if it.status == StatusApplied && it.c != nil && it.action == ActionMkdir {
			dirModes = append(dirModes, it)
		}
	}
	slices.SortFunc(dirModes, func(x, y *item) int { return deeperFirst(x.path, y.path) })
	for _, it := range dirModes {
		var keep fs.FileMode
		if it.action == ActionChmod {
			// The host gave this folder its setgid bit.
			keep = fs.ModeSetgid
		}
		if err := a.step(it, func(it *item) error { return a.dirMode(it, keep) }); err != nil {
			return err
		}
	}
	return nil
}

// step runs the operation op of a planned item. An error of op stops the
// apply: the item and all planned items are then skipped.
func (a *applier) step(it *item, op func(*item) error) error {
	err := a.ctx.Err()
	if err == nil {
		err = op(it)
	}
	if err != nil {
		a.stop(it)
		return err
	}
	return nil
}

// stop marks the planned items after an error. The item at is the item
// of the error.
func (a *applier) stop(at *item) {
	for _, it := range a.items {
		if it.status != StatusPlanned {
			continue
		}
		it.status, it.reason = StatusSkipped, reasonStopped
		if it == at {
			it.reason = reasonFailed
		}
		if it.removed {
			it.reason += noteRemoved
		}
	}
}

// done marks an item as applied and records it.
func (a *applier) done(it *item) {
	it.status = StatusApplied
	a.recordApply(it)
}

// changed marks an item as in conflict during phase 2.
func (a *applier) changed(it *item, reason string) {
	if it.removed {
		reason += noteRemoved
	}
	it.status, it.reason, it.hard = StatusConflict, reason, true
}

// removedHost records that phase 2 removed the host entry of the item.
func (a *applier) removedHost(it *item) {
	if it.c.New != nil {
		it.removed = true
	}
	if caseFold {
		if a.removedFold == nil {
			a.removedFold = map[string]bool{}
		}
		a.removedFold[foldKey(it.path)] = true
	}
}

// parent opens the parent folder of p, and gives it with the name of p in
// it. It gives errParentChanged when a parent is not a real folder now.
func (a *applier) parent(p string) (*os.Root, string, error) {
	r, err := a.dirs.open(parentPath(p))
	if err != nil {
		return nil, "", err
	}
	return r, osPath(baseName(p)), nil
}

// lstatParent opens the parent folder of the item and reads the host entry.
// It gives a nil FileInfo when the host has no entry. It marks the item as
// in conflict and gives false when a parent is not a real folder now.
func (a *applier) lstatParent(it *item) (*os.Root, string, fs.FileInfo, bool, error) {
	r, name, err := a.parent(it.path)
	if errors.Is(err, errParentChanged) {
		a.changed(it, conflictDuring)
		return nil, "", nil, false, nil
	}
	if err != nil {
		return nil, "", nil, false, err
	}
	fi, err := r.Lstat(name)
	if notExist(err) {
		return r, name, nil, true, nil
	}
	if err != nil {
		return nil, "", nil, false, hostError("stat", it.path, err)
	}
	return r, name, fi, true, nil
}

// matchesSide tells if the host entry fi is still the side s of the diff.
// With overwrite, the size of a file can be another size.
func matchesSide(fi fs.FileInfo, s *Side, overwrite bool) bool {
	m := fi.Mode()
	switch s.Type {
	case TypeFile:
		return m.IsRegular() && (overwrite || fi.Size() == s.Size)
	case TypeSymlink:
		return m&fs.ModeSymlink != 0
	case TypeDir:
		return m.IsDir()
	}
	return !m.IsRegular() && !m.IsDir() && m&fs.ModeSymlink == 0
}

// sameHost tells if the host entry fi is still the host side of the item.
// Without overwrite, it must also be the entry of the end of phase 1, with
// the same size and modification time.
func sameHost(it *item, fi fs.FileInfo, overwrite bool) bool {
	if !matchesSide(fi, it.c.Old, overwrite) {
		return false
	}
	if overwrite || it.host == nil {
		return true
	}
	return os.SameFile(it.host, fi) && fi.Size() == it.host.Size() && fi.ModTime().Equal(it.host.ModTime())
}

// removeEntry removes the host entry of the item, which is not a folder
// (step 1).
func (a *applier) removeEntry(it *item) error {
	r, name, fi, ok, err := a.lstatParent(it)
	if err != nil || !ok {
		return err
	}
	if fi != nil {
		if !sameHost(it, fi, a.req.Overwrite) || fi.IsDir() {
			a.changed(it, conflictDuring)
			return nil
		}
		if err := r.Remove(name); err != nil && !notExist(err) {
			return hostError("remove", it.path, err)
		}
		a.removedHost(it)
	}
	if it.c.New == nil {
		a.done(it)
	}
	return nil
}

// removeDir removes the host folder of the item (step 2). It never removes
// a folder with entries.
func (a *applier) removeDir(it *item) error {
	r, name, fi, ok, err := a.lstatParent(it)
	if err != nil || !ok {
		return err
	}
	if fi != nil {
		if !fi.IsDir() {
			a.changed(it, conflictDuring)
			return nil
		}
		a.dirs.drop(it.path)
		if err := r.Remove(name); err != nil && !notExist(err) {
			if hasEntries(r, name) {
				a.changed(it, conflictNotEmpty)
				return nil
			}
			return hostError("remove the folder", it.path, err)
		}
		a.removedHost(it)
	}
	if it.c.New == nil {
		a.done(it)
	}
	return nil
}

// hasEntries tells if the folder name of r has an entry.
func hasEntries(r *os.Root, name string) bool {
	f, err := r.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}

// hasName tells if the folder r has an entry with the exact name. When it
// cannot read the folder, it gives false.
func hasName(r *os.Root, name string) bool {
	f, err := r.Open(".")
	if err != nil {
		return false
	}
	defer f.Close()
	for {
		names, err := f.Readdirnames(readDirBatch)
		if slices.ContainsFunc(names, func(n string) bool { return sameName(n, name) }) {
			return true
		}
		if err != nil || len(names) == 0 {
			return false
		}
	}
}

// mkdir makes the folder of the item (step 3). The folder gets its mode
// before step 4 or in step 5. On a host that ignores case, a folder with
// another name is not the folder of the item: the item is then in conflict.
// That folder is new, or step 2 could not remove it because it got a new
// entry. The files of the item go into it, so that the host does not lose the
// files that step 1 removed.
func (a *applier) mkdir(it *item) error {
	r, name, fi, ok, err := a.lstatParent(it)
	if err != nil || !ok {
		return err
	}
	if fi != nil {
		if !fi.IsDir() || caseFold && !hasName(r, name) {
			a.changed(it, conflictDuring)
			return nil
		}
		// Another program made the folder.
		a.done(it)
		return nil
	}
	if err := r.Mkdir(name, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			a.changed(it, conflictDuring)
			return nil
		}
		return hostError("make the folder", it.path, err)
	}
	if a.owner.ok {
		if err := r.Lchown(name, a.owner.uid, a.owner.gid); err != nil {
			return hostError("change the owner of", it.path, err)
		}
	}
	a.done(it)
	return nil
}

// dirMode sets the mode of a folder of the item (before step 4 or in step 5).
// The folder keeps its bits of keep. A change of only the mode of a folder is
// applied here. A folder that step 3 made is already applied, so a host change
// does not change its status.
func (a *applier) dirMode(it *item, keep fs.FileMode) error {
	planned := it.status == StatusPlanned
	if !hostModes {
		if planned {
			a.done(it)
		}
		return nil
	}
	r, name, err := a.parent(it.path)
	if errors.Is(err, errParentChanged) {
		if planned {
			a.changed(it, conflictDuring)
		}
		return nil
	}
	if err != nil {
		return err
	}
	fi, err := r.Lstat(name)
	if err != nil && !notExist(err) {
		return hostError("stat", it.path, err)
	}
	if fi == nil || !fi.IsDir() {
		if planned {
			a.changed(it, conflictDuring)
		}
		return nil
	}
	f, err := r.OpenFile(name, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return hostError("open the folder", it.path, err)
	}
	defer f.Close()
	cur, err := f.Stat()
	if err != nil {
		return hostError("stat", it.path, err)
	}
	if !os.SameFile(fi, cur) || !cur.IsDir() {
		if planned {
			a.changed(it, conflictDuring)
		}
		return nil
	}
	perm, kept := it.c.New.Mode.Perm(), cur.Mode()&keep
	err = f.Chmod(perm | kept)
	if kept != 0 && errors.Is(err, fs.ErrPermission) {
		// macOS refuses the setgid bit to a user who is not in the group of
		// the folder. Linux removes the bit and gives no error.
		err = f.Chmod(perm)
	}
	if err != nil {
		return hostError("change the mode of", it.path, err)
	}
	if planned {
		a.done(it)
	}
	return nil
}

// chmodFile changes the mode of a host file whose content is the content
// of the sandbox file. It gives true when the file has more than one hard
// link: Apply then writes the file again, so that the mode of the other
// links does not change.
func (a *applier) chmodFile(it *item) (bool, error) {
	r, name, fi, ok, err := a.lstatParent(it)
	if err != nil || !ok {
		return false, err
	}
	if fi == nil || !sameHost(it, fi, false) {
		a.changed(it, conflictDuring)
		return false, nil
	}
	if linkCount(fi) > 1 {
		return true, nil
	}
	f, err := r.OpenFile(name, os.O_RDONLY|openNoBlock, 0)
	if err != nil {
		return false, hostError("open", it.path, err)
	}
	defer f.Close()
	cur, err := f.Stat()
	if err != nil {
		return false, hostError("stat", it.path, err)
	}
	if !os.SameFile(fi, cur) || !cur.Mode().IsRegular() {
		a.changed(it, conflictDuring)
		return false, nil
	}
	if err := f.Chmod(a.fileMode(it.c)); err != nil {
		return false, hostError("change the mode of", it.path, err)
	}
	it.sum = it.c.New.SHA256
	a.done(it)
	return false, nil
}

// fileMode gives the mode of a written file: the permission bits of the
// sandbox file, without the setuid, setgid and sticky bits. A host that
// keeps no Unix modes keeps the mode of the host file, or gives a new file
// the mode 0666.
func (a *applier) fileMode(c *Change) fs.FileMode {
	if !hostModes {
		if c.Old != nil && c.Old.Type == TypeFile {
			return c.Old.Mode.Perm()
		}
		return 0o666
	}
	return c.New.Mode.Perm()
}

// checkTarget checks the host entry at the path of an item that writes a
// file or a symbolic link, before the rename. It gives false when the item
// is in conflict now. r is the parent folder, and name is the name in it.
func (a *applier) checkTarget(it *item, r *os.Root, name string, fi fs.FileInfo) bool {
	old := it.c.Old
	switch {
	case fi == nil:
		// The host has no entry: right for a new entry, and after the
		// removal of a folder. Without Overwrite, a removed host file is
		// a host change, unless step 1 removed it: on a host that ignores
		// case, the host entry of a case twin is the same entry.
		return old == nil || old.Type == TypeDir || a.req.Overwrite || caseFold && a.removedFold[foldKey(it.path)]
	case fi.IsDir():
		// A rename cannot replace a folder.
		return false
	case old == nil || old.Type == TypeDir:
		// The host entry is new. On a host that ignores case, it can be an
		// entry with another name, which Apply never replaces.
		return a.req.Overwrite && (!caseFold || hasName(r, name))
	}
	return sameHost(it, fi, a.req.Overwrite)
}

// writeFiles writes the files of the items (step 4).
func (a *applier) writeFiles(files []*item) error {
	at, err := a.eachFile(files, a.maxBytes, a.writeFile)
	if err != nil {
		a.stop(at)
	}
	return err
}

// writeFile writes one file from the tar stream to a temporary name, checks
// it and renames it over the target. It reads all of data. It gives
// errItemChanged when the sandbox changed the file.
func (a *applier) writeFile(it *item, data io.Reader) error {
	if err := a.ctx.Err(); err != nil {
		return err
	}
	r, name, fi, ok, err := a.lstatParent(it)
	if err != nil {
		return err
	}
	if !ok || !a.checkTarget(it, r, name, fi) {
		if ok {
			a.changed(it, conflictDuring)
		}
		if _, err := io.Copy(io.Discard, data); err != nil {
			if errors.Is(err, ErrChanged) {
				return errItemChanged
			}
			return err
		}
		return nil
	}
	f, tmp, err := createTemp(r)
	if err != nil {
		return hostError("make a file in", parentPath(it.path), err)
	}
	h := sha256.New()
	var text bytes.Buffer
	keep, mode := a.keep != nil && it.c.New.Size <= MaxBaseFileBytes, a.fileMode(it.c)
	if it.merged != nil {
		keep, mode = false, it.merged.mode
	}
	if keep {
		data = io.TeeReader(data, &text)
	}
	readErr, err := copyTo(a.ctx, f, h, data)
	if err != nil {
		err = hostError("write", it.path, err)
	}
	if readErr == nil && err == nil {
		if e := f.Chmod(mode); e != nil {
			err = hostError("change the mode of", it.path, e)
		}
	}
	if readErr == nil && err == nil && a.owner.ok {
		if e := f.Chown(a.owner.uid, a.owner.gid); e != nil {
			err = hostError("change the owner of", it.path, e)
		}
	}
	if e := f.Close(); readErr == nil && err == nil && e != nil {
		err = hostError("write", it.path, e)
	}
	if readErr == nil && err == nil {
		if e := r.Rename(tmp, name); e != nil {
			err = hostError("rename a new file to", it.path, linkError(e))
		}
	}
	if readErr != nil || err != nil {
		_ = r.Remove(tmp)
		if errors.Is(readErr, ErrChanged) {
			a.changed(it, conflictGuestDuring)
			return errItemChanged
		}
		if readErr != nil {
			return fmt.Errorf("%s: %w", quote(it.path), readErr)
		}
		return err
	}
	it.sum = hex.EncodeToString(h.Sum(nil))
	if keep {
		it.saved = a.keep.content(it.sum, text.Bytes())
	}
	a.done(it)
	return nil
}

// linkError gives the cause of an os.LinkError, so that the error text
// does not hold the names.
func linkError(err error) error {
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

// copyTo copies data to the file f and to the hash h. It gives the error
// of data in readErr, and the error of f in writeErr.
func copyTo(ctx context.Context, f *os.File, h hash.Hash, data io.Reader) (readErr, writeErr error) {
	buf := make([]byte, copyChunk)
	for {
		if err := ctx.Err(); err != nil {
			return err, nil
		}
		c, err := data.Read(buf)
		if c > 0 {
			h.Write(buf[:c])
			if _, werr := f.Write(buf[:c]); werr != nil {
				return nil, werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		if err != nil {
			return err, nil
		}
	}
}

// createTemp makes a new temporary file in the folder r with O_EXCL.
func createTemp(r *os.Root) (*os.File, string, error) {
	for i := 0; ; i++ {
		name := tempName()
		f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) && i < 10 {
			continue
		}
		return f, name, err
	}
}

// tempName gives a new temporary name.
func tempName() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return tempPrefix + hex.EncodeToString(b[:])
}

// symlink makes the symbolic link of the item at a temporary name, and
// renames it over the target (step 4).
func (a *applier) symlink(it *item) error {
	r, name, fi, ok, err := a.lstatParent(it)
	if err != nil || !ok {
		return err
	}
	if !a.checkTarget(it, r, name, fi) {
		a.changed(it, conflictDuring)
		return nil
	}
	target := filepath.FromSlash(it.c.New.Link)
	var tmp string
	for i := 0; ; i++ {
		tmp = tempName()
		err = r.Symlink(target, tmp)
		if errors.Is(err, fs.ErrExist) && i < 10 {
			continue
		}
		break
	}
	if err != nil {
		// The os.LinkError of Symlink holds the link target, which comes
		// from the guest: linkError removes it.
		return hostError("make a symbolic link in", parentPath(it.path), linkError(err))
	}
	if a.owner.ok {
		err = r.Lchown(tmp, a.owner.uid, a.owner.gid)
	}
	if err == nil {
		err = r.Rename(tmp, name)
	}
	if err != nil {
		_ = r.Remove(tmp)
		return hostError("make the symbolic link", it.path, linkError(err))
	}
	a.done(it)
	return nil
}

// recordApply records an applied item in State.Applied. It records only an
// item with an upper entry at its path.
func (a *applier) recordApply(it *item) {
	if a.st == nil || it.c == nil || it.c.entry == nil {
		return
	}
	e := it.c.entry
	r := Record{Type: e.Type, Guest: entryDigest(e), RawName: e.RawName, At: a.now}
	if e.Type == guestproto.ReviewSymlink {
		r.Link = e.Link
	}
	switch {
	case e.Type == guestproto.ReviewWhiteout:
		r.Host = DigestAbsent
	case e.Type == guestproto.ReviewDirectory:
		r.Host = "dir"
	case e.Type == guestproto.ReviewSymlink:
		r.Host = sideDigest(it.c.New)
	case e.Type == guestproto.ReviewFile:
		if it.sum != "" {
			r.Host = "sha256:" + it.sum
			if r.Guest == "" {
				r.Guest = r.Host
			}
		}
	}
	if a.st.Applied == nil {
		a.st.Applied = map[string]Record{}
	}
	a.st.Applied[it.c.Path] = r
	a.st.rev++
	delete(a.st.Discarded, it.c.Path)
	a.recordBase(it)
}

// recordBase makes the version that apply wrote the base of the path of the
// item. The host and the sandbox have the same version now, but not after a
// merge (recordMerge).
func (a *applier) recordBase(it *item) {
	c := it.c
	old, own, _ := a.st.base(c.Path)
	b := Base{Digest: DigestAbsent, After: nanos(a.now)}
	if n := c.New; n != nil {
		b.Type, b.Mode, b.Size = n.Type, UnixMode(n.Mode.Perm()), n.Size
		switch {
		case c.Old == nil:
		case !hostModes:
			b.Mode = UnixMode(c.Old.Mode)
		case n.Type == TypeDir && c.Old.Type == TypeDir:
			// dirMode keeps the setgid bit of the host folder.
			b.Mode = UnixMode(n.Mode.Perm() | c.Old.Mode&fs.ModeSetgid)
		}
		switch n.Type {
		case TypeFile:
			b.Digest = a.st.Applied[c.Path].Host
			b.Saved = it.saved || own && old.Saved && old.Digest == b.Digest
		default:
			b.Digest = sideDigest(n)
		}
		b.Made = n.Type == TypeDir && (makesDir(c) || old.made())
		b.Hides = n.Type == TypeDir && c.entry.Opaque
		if it.merged != nil {
			a.recordMerge(it, &b)
		}
	}
	if a.st.Base == nil {
		a.st.Base = map[string]Base{}
	}
	a.st.Base[c.Path] = b
}

// recordDiscard records the upper entry of a discarded item in
// State.Discarded.
func (a *applier) recordDiscard(it *item) {
	src := it.c.src
	e := a.d.entries[src]
	r := Record{Type: e.Type, Guest: entryDigest(e), RawName: e.RawName, At: a.now}
	if e.Type == guestproto.ReviewSymlink {
		r.Link = e.Link
	}
	if a.st.Discarded == nil {
		a.st.Discarded = map[string]Record{}
	}
	a.st.Discarded[src] = r
	a.st.rev++
}

// updateState updates Pending, Folders and AppliedAt of the state after
// phase 2.
func (a *applier) updateState() {
	if a.st == nil {
		return
	}
	// The Git data and the ignored paths do not count.
	var applied []Change
	done := make(map[string]bool)
	for _, it := range a.items {
		if it.status == StatusApplied && it.c != nil && !it.synth {
			done[it.path] = true
			if !it.c.extra {
				applied = append(applied, *it.c)
			}
		}
	}
	if len(done) == 0 {
		return
	}
	a.st.AppliedAt = a.now
	if a.d.filtered {
		// The other changes are not known here. The next check gives the
		// right numbers.
		a.st.Pending = max(0, a.st.Pending-len(applied))
		a.st.Folders = max(0, a.st.Folders-countFolders(applied))
		return
	}
	left := make([]Change, 0, len(a.d.Changes))
	for _, c := range a.d.Changes {
		if !done[c.Path] {
			left = append(left, c)
		}
	}
	a.st.Pending, a.st.Folders = max(0, a.d.pending-len(applied)), countFolders(left)
}

// dirCache opens host folders of the workspace for phase 2. It keeps the
// last folder open, because the items of one folder come one after the
// other.
type dirCache struct {
	root *os.Root
	path string
	r    *os.Root
}

// open opens the host folder dir, one name at a time. Each name must be a
// real folder, not a symbolic link: else open gives errParentChanged.
func (dc *dirCache) open(dir string) (*os.Root, error) {
	if dir == "" {
		return dc.root, nil
	}
	if dc.r != nil && dc.path == dir {
		return dc.r, nil
	}
	dc.close()
	cur := dc.root
	for _, el := range strings.Split(dir, "/") {
		next, err := openSubdir(cur, el)
		if cur != dc.root {
			cur.Close()
		}
		if err != nil {
			if errors.Is(err, errParentChanged) {
				return nil, err
			}
			return nil, hostError("open the folder", dir, err)
		}
		cur = next
	}
	dc.path, dc.r = dir, cur
	return cur, nil
}

// openSubdir opens the folder name of r. It gives errParentChanged when
// name is not a real folder, or changes while openSubdir opens it.
func openSubdir(r *os.Root, name string) (*os.Root, error) {
	name = osPath(name)
	fi, err := r.Lstat(name)
	if notExist(err) {
		return nil, errParentChanged
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
		return nil, errParentChanged
	}
	sub, err := r.OpenRoot(name)
	if notExist(err) {
		return nil, errParentChanged
	}
	if err != nil {
		return nil, err
	}
	cur, err := sub.Stat(".")
	if err != nil {
		sub.Close()
		return nil, err
	}
	if !os.SameFile(fi, cur) {
		sub.Close()
		return nil, errParentChanged
	}
	return sub, nil
}

// drop closes the open folder when it is dir or a folder under dir.
func (dc *dirCache) drop(dir string) {
	if dc.r != nil && under(dc.path, dir) {
		dc.close()
	}
}

// close closes the open folder.
func (dc *dirCache) close() {
	if dc.r != nil {
		dc.r.Close()
		dc.r, dc.path = nil, ""
	}
}
