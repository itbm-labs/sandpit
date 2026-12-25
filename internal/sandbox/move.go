package sandbox

import (
	"context"
	"io"
	"strings"

	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Sandbox move.
//
// A move copies a stopped sandbox from one daemon to another daemon as a
// move bundle (package move). The client (client.Move) calls the four
// methods below on the two daemons in this order: ExportManifest on the
// source, CheckImport on the target, Export on the source, and Import on
// the target with the stream of Export.
//
// The export. ExportManifest describes the sandbox: its settings, the
// names of its credential services and secrets, its rules, and the forms
// of its disk that the source can write. Export writes the bundle. It
// holds the operation lock of the sandbox for the whole stream, so the
// sandbox cannot start, and it refuses a sandbox that runs (CodeConflict).
// The disk goes in one of two forms:
//
//   - move.DiskFormatLayer: the changes of the sandbox as one OCI layer
//     (backend.ChangeExporter). The Sandpit guest files, the mounts and the
//     shadow folders are left out. The workspace on the sandbox disk and
//     the history stay in. savelayer.Filter checks the layer and removes
//     the Sandpit CA from the CA bundles.
//   - move.DiskFormatImage: the read-write disk image of a microVM backend
//     (backend.DiskMover), as sparse extents.
//
// The template goes with the bundle when the target does not have it
// (templates.Store.ExportBlobs).
//
// The import. CheckImport makes a plan: the name, the backend, the
// workspace mode, the form of the disk, and the problems and warnings. A
// problem stops the import. Import reads the stream in the request phase:
// it writes the template layout through layoutstage, the layer to
// layer.tar and the disk image to a sparse disk.img, in a new staging
// folder in paths.ImportDir ("sandbox-" and random characters). The
// stream is untrusted data: package move checks its form and its limits,
// and the manager checks the free disk space before and during the read.
// Then Import starts an operation of the kind OpSandboxImport, which:
//
//  1. for a kit sandbox, pulls the kits that the store does not have,
//     composes them, and asks for the approval of the permissions that
//     no grant of the target covers (move_kit.go);
//  2. imports the template from the staging folder, when the stream had
//     it, with a private reference;
//  3. in layer mode, filters the layer again and commits it on the
//     template, as the template "sandpit.invalid/moved-<name>:<ID>" with
//     the labels LabelMovedSandbox and LabelMovedFrom;
//  4. makes the sandbox with a new ID. In disk-image mode, the disk image
//     goes to backend.DiskMover.DiskFile of the new ID before the disk is
//     prepared;
//  5. adds the rules and publishes the ports again, gives the kit state
//     to a kit sandbox, and starts the sandbox when ImportOptions.Start
//     is set.
//
// When a step fails, the import removes the new sandbox, the templates
// that it made and the staging folder. CancelOperation cancels it. When
// the daemon starts, it removes each entry that a stopped import left in
// paths.ImportDir.
//
// The rules of the move:
//
//   - The mode clone becomes the mode mountless: the clone stays on the
//     disk with its history. A sandbox in the mode direct or review gets
//     the workspace of ImportOptions.Workspace, else the same path. It
//     must exist on the target, and no sandbox of the same agent may use
//     it: the import never uses a sandbox that exists.
//   - The extra mounts keep their host paths. Each must exist, unless
//     ImportOptions.DropMounts is set.
//   - In layer mode, the shadow folders and the Docker data start empty.
//   - The labels move, except the labels of an environment file
//     (io.sandpit.env.*).
//   - The rules of the sandbox scope move. A rule ID is a hash of the rule
//     and of the sandbox name, so a rule keeps its ID when the sandbox keeps
//     its name, and gets a new ID under a new name. A rule of an
//     environment file becomes a user rule, with a new ID. A locked rule
//     does not move.
//   - Secret values, OAuth records, MCP servers of the sandbox scope and
//     the MCP gateway token never move. The sandbox gets new placeholders
//     for its credential services and custom secrets.
//   - A kit sandbox moves with its kits, their arguments and their lock
//     (move_kit.go). The target needs its own grant or approval. Kit
//     volumes, kit host-mount folders and kit options do not move.
//   - An MCP helper sandbox cannot move.

// The problems of an import plan (ImportProblem.Code).
const (
	// ProblemNameTaken: a sandbox on the target has the name.
	ProblemNameTaken = "name_taken"
	// ProblemWorkspaceMissing: the workspace folder is not on the target.
	ProblemWorkspaceMissing = "workspace_missing"
	// ProblemWorkspaceInUse: a sandbox of the same agent on the target
	// uses the workspace.
	ProblemWorkspaceInUse = "workspace_in_use"
	// ProblemMountMissing: the source of an extra mount is not on the
	// target.
	ProblemMountMissing = "mount_missing"
	// ProblemAgentUnknown: the target does not know the agent.
	ProblemAgentUnknown = "agent_unknown"
	// ProblemBackendUnavailable: the backend does not work on the target.
	ProblemBackendUnavailable = "backend_unavailable"
	// ProblemReviewChanges: a sandbox in review mode has changes that are
	// not applied or discarded.
	ProblemReviewChanges = "review_changes"
	// ProblemFormatUnknown: the target cannot read the bundle.
	ProblemFormatUnknown = "format_unknown"
	// ProblemNoSpace: the target has not enough free disk space.
	ProblemNoSpace = "no_space"
	// ProblemSensitiveFolder: the workspace or a mount is the home folder
	// of the user, holds it, or has keys or logins (sensitive.go).
	ProblemSensitiveFolder = ReasonSensitiveFolder
)

// Labels of the template that a move import makes in layer mode.
const (
	// LabelMovedSandbox holds the ID of the sandbox that the template was
	// made for. Remove deletes the template with the sandbox.
	LabelMovedSandbox = "io.sandpit.moved.sandbox"
	// LabelMovedFrom holds the daemon ID of the source and the name of the
	// sandbox on the source: "<daemon ID>/<name>".
	LabelMovedFrom = "io.sandpit.moved.from"
)

// movedRefPrefix starts the references of the templates that a move
// import makes. The domain .invalid never resolves, so nobody can pull or
// push these references.
const movedRefPrefix = "sandpit.invalid/moved-"

// ExportOptions are the options of Export.
type ExportOptions struct {
	// NoTemplate leaves the template out of the bundle, for a target
	// that has it.
	NoTemplate bool
	// Disk is the form of the disk: move.DiskFormatLayer or
	// move.DiskFormatImage. Empty means the layer when the backend can
	// export it, else the disk image.
	Disk string
}

// ImportOptions are the options of CheckImport and Import.
type ImportOptions struct {
	// Name is the name of the new sandbox. Empty means the name on the
	// source.
	Name string
	// Workspace is the workspace of a sandbox in the mode direct or
	// review, on the target. Empty means the path on the source.
	Workspace string
	// DropMounts leaves out the extra mounts.
	DropMounts bool
	// AllowSensitive accepts a workspace or a mount that is the home folder
	// of the user, that holds it, or that has keys or logins
	// (sensitive.go).
	AllowSensitive bool
	// Backend is the backend of the new sandbox. Empty means the backend
	// on the source when the target has it, else the default backend.
	Backend string
	// Start starts the sandbox after the import.
	Start bool
}

// ImportPlan is the result of CheckImport.
type ImportPlan struct {
	// OK is true when the plan has no problems.
	OK bool
	// Name is the name of the new sandbox.
	Name string
	// Backend is the backend of the new sandbox.
	Backend string
	// Mode is the workspace mode of the new sandbox.
	Mode Mode
	// DiskFormat is the form of the disk that the export must write:
	// move.DiskFormatLayer or move.DiskFormatImage. It is empty when the
	// target cannot read a form of the bundle.
	DiskFormat string
	// NeedsTemplate is true when the target does not have the template,
	// so that the export must send it.
	NeedsTemplate bool
	// Problems stop the import.
	Problems []ImportProblem
	// Warnings tell what the move changes.
	Warnings []string
}

// ImportProblem is a reason why an import cannot run.
type ImportProblem struct {
	// Code is one of the Problem constants.
	Code    string
	Message string
	Hint    string
}

// ExportManifest returns the manifest of the sandbox key (an ID or a
// name). The sandbox can run: the client stops it before Export. The
// manifest has the names of the secrets, never their values.
//
// The error codes: CodeNotFound for an unknown sandbox; CodeConflict for
// a sandbox that is not created yet or is being removed, an MCP helper
// sandbox, a template that is not in the store, or a kit sandbox with no
// valid kit state; CodeNotImplemented for a backend that cannot export a
// disk; CodeUnavailable when the daemon has no ID.
func (m *Manager) ExportManifest(ctx context.Context, key string) (*move.Manifest, error) {
	return m.impl.exportManifest(ctx, key)
}

// Export writes the move bundle of the stopped sandbox key to w. See the
// section "Sandbox move" in move.go. Export holds the operation lock of
// the sandbox until it returns. ctx stops the export; a forced remove of
// the sandbox stops it too. After an error, w holds a bundle that is not
// complete, and the reader sees ErrTruncated or ErrFormat.
//
// The error codes are the codes of ExportManifest, and CodeConflict for a
// sandbox that runs and for a sandbox in review mode with changes that
// are not applied, and CodeInvalid for a form of the disk that the
// sandbox does not have.
func (m *Manager) Export(ctx context.Context, key string, o ExportOptions, w io.Writer) error {
	return m.impl.exportSandbox(ctx, key, o, w)
}

// CheckImport makes the plan of the import of the sandbox in man with o.
// It changes nothing. A problem of the plan stops Import with the same
// reason. The error is for a request that the target refuses whatever
// the state of the host: a manifest that is not valid, a value that a
// create refuses, kits that the organisation policy does not allow, or a
// closed manager.
func (m *Manager) CheckImport(ctx context.Context, man *move.Manifest, o ImportOptions) (*ImportPlan, error) {
	p, _, err := m.impl.checkImport(ctx, man, o)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Import reads a move bundle from r and starts an operation of the kind
// OpSandboxImport, which makes the sandbox. See the section "Sandbox
// move" in move.go. Import reads r to the end of the bundle before it
// returns. ctx limits only this read. The text of an error of r does not
// go into the error of Import. The sandbox of the operation is the new
// sandbox.
//
// The error codes: the codes of CheckImport; CodeConflict, CodeInvalid,
// CodeUnavailable or CodeForbidden (with ReasonKitApprovalRequired) for a
// problem of the plan (ImportProblem); CodeInvalid
// for a stream that is not a valid bundle or is larger than a limit;
// CodeUnavailable when the template store is not available, when the
// disk has not enough free space, when too many imports run, and when the
// read of r stopped; CodeInternal for an error of the staging folder.
func (m *Manager) Import(ctx context.Context, r io.Reader, o ImportOptions) (*Operation, error) {
	return m.impl.importSandbox(ctx, r, o)
}

// movedRef returns the reference of a template that the import of the
// sandbox name with the ID id makes: "sandpit.invalid/moved-<name>:<8 hex
// digits of the ID>". suffix is added to the name, for example "-base".
// The name is in lower case, with "-" for each character that a
// repository name cannot have.
func movedRef(name, suffix, id string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(name) {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		switch {
		case ok:
			b.WriteRune(c)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	repo := b.String()
	// A sandbox name has at most maxNameLen characters. The cap keeps the
	// reference short for any input.
	if len(repo) > maxNameLen {
		repo = repo[:maxNameLen]
	}
	repo = strings.TrimSuffix(repo, "-")
	if repo == "" {
		repo = "sandbox"
	}
	tag := id
	if len(tag) > 8 {
		tag = tag[:8]
	}
	return movedRefPrefix + repo + suffix + ":" + tag
}

// movedTemplate tells if the template t is a template that the import of
// the sandbox with the ID id made: each reference is a moved reference
// with the tag of id, and the label LabelMovedSandbox names id or is not
// there. A template that has another reference, for example one that the
// user added, is not.
func movedTemplate(t *templates.Template, id string) bool {
	if t == nil || len(id) < 8 {
		return false
	}
	refs := t.Refs
	if len(refs) == 0 && t.Ref != "" {
		refs = []string{t.Ref}
	}
	if v, ok := t.Config.Labels[LabelMovedSandbox]; ok && v != id {
		return false
	}
	if len(refs) == 0 {
		return t.Config.Labels[LabelMovedSandbox] == id
	}
	for _, r := range refs {
		r = strings.TrimPrefix(r, "docker.io/")
		if !strings.HasPrefix(r, movedRefPrefix) || !strings.HasSuffix(r, ":"+id[:8]) {
			return false
		}
	}
	return true
}
