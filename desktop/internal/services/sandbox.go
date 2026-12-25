package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// MaxPatch is the largest patch in bytes that SandboxService.Patch reads.
const MaxPatch = 8 << 20

// maxDiffPaths is the most paths of a Diff or Patch call.
const maxDiffPaths = 4096

// maxSeenItems is the largest number of expect items of PatchSeen: the
// limit of the daemon (review.MaxApplyPaths).
const maxSeenItems = 100000

// SandboxRow is one row of the Sandboxes screen.
type SandboxRow struct {
	// Sandbox is the sandbox as the daemon reports it.
	Sandbox api.Sandbox `json:"sandbox"`
	// CPUPercent is the CPU use of a running sandbox since the last List,
	// in percent of its CPU limit (of all host CPUs when it has no limit).
	// It is not set at the first List, and when the daemon cannot measure
	// the CPU time.
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
}

// PatchText is a unified diff of the changes of a review sandbox. The
// text comes from the guest: show it only as text.
type PatchText struct {
	Text string `json:"text"`
	// Truncated tells that the patch has more than 8 MiB, and that Text
	// has only the start.
	Truncated bool `json:"truncated"`
}

// SandboxService manages the sandboxes.
type SandboxService struct {
	d     *Deps
	cpu   *cpuSamples
	usage *usageLog
	pulls pullRequests
}

// List returns all sandboxes with their CPU and memory use.
func (s *SandboxService) List(ctx context.Context) ([]SandboxRow, error) {
	list, err := s.d.Client.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: ptr(true)})
	if err != nil {
		return nil, err
	}
	s.usage.list(list)
	return s.cpu.rows(list), nil
}

// Get returns one sandbox.
func (s *SandboxService) Get(ctx context.Context, id string) (*api.Sandbox, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return nil, err
	}
	s.usage.add(sb)
	return sb, nil
}

// Texts of the question about a folder with private data.
const (
	sensitiveTitle = "Folder with private data"
	sensitiveAfter = "The agent can read all the files in the folder. Use the folder all the same?"
	sensitiveOK    = "Use the folder"
	sensitiveHint  = "Select a project folder, or the mode with no host folder."
)

// Create creates a sandbox. It returns the operation; give its ID to Wait.
//
// The daemon refuses a workspace or a mount that is the home folder of the
// user, that holds it, or that has keys or logins. Create then asks the user
// in a native dialog. The front end cannot accept such a folder: Create
// ignores its allow_sensitive_folders.
func (s *SandboxService) Create(ctx context.Context, req api.SandboxCreate) (*api.Operation, error) {
	return s.d.createSandbox(ctx, req, func(req api.SandboxCreate) (*api.Operation, error) {
		return s.d.Client.CreateSandbox(ctx, req)
	})
}

// createSandbox sends a create request with send, and asks the user about a
// folder with private data (SandboxService.Create). It can call send two
// times.
func (d *Deps) createSandbox(ctx context.Context, req api.SandboxCreate, send func(api.SandboxCreate) (*api.Operation, error)) (*api.Operation, error) {
	req.AllowSensitiveFolders = nil
	op, err := send(req)
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Reason != client.ReasonSensitiveFolder {
		return op, err
	}
	refused := &Error{Code: CodeForbidden, Message: ce.Message, Hint: sensitiveHint}
	if d.Dialogs == nil {
		return nil, refused
	}
	ok, err := d.Dialogs.Confirm(ctx, sensitiveTitle, sentence(cleanText(ce.Message, maxErrorText))+"\n\n"+sensitiveAfter, sensitiveOK)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, refused
	}
	req.AllowSensitiveFolders = ptr(true)
	return send(req)
}

// sentence makes a sentence of the message of an error.
func sentence(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + strings.TrimRight(s[n:], ".") + "."
}

// Start starts a sandbox and its agent.
func (s *SandboxService) Start(ctx context.Context, id string) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.StartSandbox(ctx, id)
}

// StartToContinue starts a sandbox with no agent session. The front end then
// calls TerminalService.Continue, which starts the agent with its last
// conversation.
func (s *SandboxService) StartToContinue(ctx context.Context, id string) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	if err := checkAgentRun(ctx, s.d.Client); err != nil {
		return nil, err
	}
	return s.d.Client.StartSandboxNoAgent(ctx, id)
}

// checkAgentRun returns an error when the daemon is of an earlier version
// that cannot continue a conversation.
func checkAgentRun(ctx context.Context, c *client.Client) error {
	info, err := c.SystemInfo(ctx)
	if err != nil {
		return err
	}
	if info.Features == nil || !slices.Contains(*info.Features, api.FeatureAgentRun) {
		return &Error{
			Code:    CodeNotImplemented,
			Message: "the daemon is of an earlier version and cannot continue a conversation of the agent",
			Hint:    "Restart the daemon in Settings. The sandboxes keep running.",
		}
	}
	return nil
}

// Stop stops a sandbox.
func (s *SandboxService) Stop(ctx context.Context, id string) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.StopSandbox(ctx, id, nil)
}

// Remove removes a sandbox. With force, it also removes a running
// sandbox.
func (s *SandboxService) Remove(ctx context.Context, id string, force bool) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.RemoveSandbox(ctx, id, force)
}

// RemoveWithWorktree removes a sandbox and the Git worktree that is its
// workspace. The daemon refuses it when the removal of the worktree loses
// work, also with force.
func (s *SandboxService) RemoveWithWorktree(ctx context.Context, id string, force bool) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.RemoveSandboxAndWorktree(ctx, id, force)
}

// Wait waits for the end of an operation and returns it. A failed
// operation also gives its error.
func (s *SandboxService) Wait(ctx context.Context, opID string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	return s.d.Client.Wait(ctx, opID)
}

// OpenFolder opens the host folder of a sandbox in the file manager. The
// folder is the one that the daemon reports for the sandbox: its workspace,
// or the source repository of a clone. The front end gives only the
// sandbox ID, never a path.
func (s *SandboxService) OpenFolder(ctx context.Context, id string) error {
	dir, err := s.hostFolder(ctx, id)
	if err != nil {
		return err
	}
	return s.d.Opener.Folder(ctx, dir)
}

// OpenInEditor opens a sandbox in the editor of the preferences, as
// OpenEditor does, and drops the notes of the result.
func (s *SandboxService) OpenInEditor(ctx context.Context, id string) error {
	_, err := s.OpenEditor(ctx, id)
	return err
}

// hostFolder returns the host folder that the daemon reports for a
// sandbox: the workspace, or the source of a clone. The folder must be an
// absolute, clean path of a folder that exists.
func (s *SandboxService) hostFolder(ctx context.Context, id string) (string, error) {
	if err := checkID("sandbox", id); err != nil {
		return "", err
	}
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return "", err
	}
	return s.hostFolderOf(sb)
}

// hostFolderOf returns the host folder of a sandbox. See hostFolder.
func (s *SandboxService) hostFolderOf(sb *api.Sandbox) (string, error) {
	var cands []string
	if sb.Workspace != nil && *sb.Workspace != "" {
		cands = append(cands, *sb.Workspace)
	}
	if sb.Clone != nil && sb.Clone.Source != "" {
		cands = append(cands, sb.Clone.Source)
	}
	if len(cands) == 0 {
		return "", invalidf("the sandbox %s has no host folder", quoteText(sb.Name))
	}
	var lastErr error
	for _, c := range cands {
		if err := s.d.Opener.CheckFolder(c); err != nil {
			lastErr = err
			continue
		}
		return c, nil
	}
	return "", invalidf("%v", lastErr)
}

// EditorResult tells how OpenEditor opened a sandbox.
type EditorResult struct {
	// SSH tells that the editor opens the working folder in the sandbox
	// over SSH. It is false when the app opens the host folder.
	SSH bool `json:"ssh"`
	// Editor is the name of the editor for SSH, for example VS Code. It is
	// empty for the host folder.
	Editor string `json:"editor,omitempty"`
	// Alias is the SSH host alias of the sandbox for SSH, for example
	// claude-my-app.sandpit.
	Alias string `json:"alias,omitempty"`
	// Notes are short texts for the user: what the app changed, and what
	// the user must do so that the editor can connect.
	Notes []string `json:"notes,omitempty"`
}

// Texts of the dialog that asks for the Include line.
const (
	includeTitle = "Change the SSH configuration"
	includeOK    = "Add the line"
	includeAfter = "If you select Cancel, the file does not change, and the editor finds the sandbox only after you add the line yourself."
)

// OpenEditor opens a sandbox in the editor of the preferences:
//
//   - When the preference editor_remote is on (the default) and the editor
//     is one of opener.SSHEditors, or the automatic choice finds
//     one of them, the editor opens the working folder in the sandbox over
//     SSH. The app writes the SSH files of package editor, asks in a
//     native dialog before it adds the Include line to ~/.ssh/config,
//     starts a stopped sandbox, and runs the editor with the folder URI as
//     one argument.
//   - Else the editor opens the host folder of the sandbox (see
//     OpenFolder).
//
// The front end gives only the sandbox ID.
func (s *SandboxService) OpenEditor(ctx context.Context, id string) (EditorResult, error) {
	if err := checkID("sandbox", id); err != nil {
		return EditorResult{}, err
	}
	p, err := s.d.Prefs.Load()
	if err != nil {
		return EditorResult{}, invalidf("%v", err)
	}
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return EditorResult{}, err
	}
	if p.EditorRemote {
		name, _, ok, err := s.d.Opener.SSHEditor(p.Editor)
		if err != nil {
			return EditorResult{}, &Error{Code: CodeInvalid, Message: err.Error(),
				Hint: "Install the editor, or select another editor in Settings > App."}
		}
		if ok {
			return s.openSSH(ctx, sb, p.Editor, name)
		}
	}
	dir, err := s.hostFolderOf(sb)
	if err != nil {
		if e := AsError(err); e.Code == CodeInvalid && !hasHostFolder(sb) {
			if p.EditorRemote {
				e.Hint = "Only " + editor.TitleList() + " can open a sandbox with no host folder. Install one of them, or select it in Settings > App."
			} else {
				e.Hint = "To open the sandbox over SSH in VS Code, Cursor or a similar editor, turn on \"Open the editor in the sandbox\" in Settings > App."
			}
			return EditorResult{}, e
		}
		return EditorResult{}, err
	}
	if err := s.d.Opener.Editor(ctx, p.Editor, dir); err != nil {
		return EditorResult{}, err
	}
	return EditorResult{}, nil
}

// hasHostFolder tells if the daemon reports a host folder for a sandbox.
func hasHostFolder(sb *api.Sandbox) bool {
	return sb.Workspace != nil && *sb.Workspace != "" || sb.Clone != nil && sb.Clone.Source != ""
}

// openSSH opens the working folder of a sandbox over SSH in the editor
// name (one of opener.SSHEditors) of the editor setting. It does what "sandpit
// editor open" does.
func (s *SandboxService) openSSH(ctx context.Context, sb *api.Sandbox, setting, name string) (EditorResult, error) {
	ed, ok := editor.Lookup(name)
	if !ok {
		return EditorResult{}, errorf(CodeInternal, "the editor %s cannot open a sandbox over SSH", quoteText(name))
	}
	if sb.Helper != nil {
		return EditorResult{}, invalidf("the sandbox %s is a helper sandbox of the MCP gateway: it cannot open in an editor", quoteText(sb.Name))
	}
	switch sb.State {
	case api.SandboxStateRunning, api.SandboxStateStopped, api.SandboxStateError:
	default:
		return EditorResult{}, &Error{Code: CodeConflict,
			Message: fmt.Sprintf("the sandbox %s is %s", quoteText(sb.Name), cleanText(string(sb.State), 32)),
			Hint:    "Wait until the sandbox runs or stops, then try again."}
	}
	cli, err := s.d.Locate("sandpit")
	if err != nil {
		return EditorResult{}, &Error{Code: CodeUnavailable,
			Message: "cannot find the sandpit command-line program: the editor runs it to connect to the sandbox",
			Hint:    "Install the sandpit command-line program, or put it in PATH, then try again."}
	}
	ep, err := s.d.Client.SandboxSSH(ctx, sb.Id)
	if err != nil {
		return EditorResult{}, err
	}
	// The entry holds the host key of the sandbox. No error, log or note
	// quotes it.
	e, err := editor.NewEntry(s.d.Host, sb.Name, ep.User, ep.HostKey, cli)
	if err != nil {
		return EditorResult{}, invalidf("the sandbox %s: %s", quoteText(sb.Name), cleanText(err.Error(), maxErrorText))
	}
	folder := ""
	if ep.Workdir != nil {
		folder = *ep.Workdir
	}
	if folder == "" && sb.Workdir != nil {
		folder = *sb.Workdir
	}
	if folder == "" {
		return EditorResult{}, &Error{Code: CodeInvalid,
			Message: fmt.Sprintf("the sandbox %s has no working folder", quoteText(sb.Name)),
			Hint:    "Open a folder of the sandbox with: sandpit editor open NAME --path FOLDER"}
	}
	uri, err := editor.FolderURI(e.Alias, folder)
	if err != nil {
		return EditorResult{}, invalidf("the sandbox %s: %s", quoteText(sb.Name), cleanText(err.Error(), maxErrorText))
	}
	files := editor.DefaultFiles(s.d.Paths)
	if err := editor.WriteEntries(files, []editor.Entry{e}); err != nil {
		var ae *editor.AliasInUseError
		if errors.As(err, &ae) {
			return EditorResult{}, &Error{Code: CodeConflict, Message: cleanText(err.Error(), maxErrorText),
				Hint: "Run sandpit editor setup to remove the entries of the sandboxes that do not exist, or give one of the two sandboxes another name."}
		}
		return EditorResult{}, errorf(CodeInternal, "cannot write the SSH files of sandpit editor: %s", cleanText(err.Error(), maxErrorText))
	}
	notes, err := s.ensureInclude(ctx, files)
	if err != nil {
		return EditorResult{}, err
	}
	if err := s.ensureRunning(ctx, sb); err != nil {
		return EditorResult{}, err
	}
	if blocked, err := editor.BlockedServerHosts(ctx, s.d.Client, sb.Name, ed); err == nil && len(blocked) > 0 {
		notes = append(notes, serverHostsNote(ed, sb.Name, blocked))
	}
	if err := s.d.Opener.EditorURI(ctx, setting, uri); err != nil {
		return EditorResult{}, err
	}
	return EditorResult{SSH: true, Editor: ed.Title, Alias: e.Alias, Notes: notes}, nil
}

// ensureInclude adds the Include line of the SSH files to ~/.ssh/config,
// after the user agrees in a native dialog. It returns the notes for the
// user. A "no" is not an error: the editor still opens.
func (s *SandboxService) ensureInclude(ctx context.Context, files editor.Files) ([]string, error) {
	userCfg, err := s.d.Opener.UserSSHConfig()
	if err != nil {
		return nil, errorf(CodeInternal, "%s", cleanText(err.Error(), maxErrorText))
	}
	path, err := files.IncludePath()
	if err != nil {
		return nil, errorf(CodeInternal, "%s", cleanText(err.Error(), maxErrorText))
	}
	line := editor.IncludeLine(path)
	state, err := editor.EnsureInclude(userCfg, files, dialogPrompter{ctx: ctx, d: s.d.Dialogs})
	if err != nil {
		var de *Error
		if errors.As(err, &de) {
			return nil, de
		}
		return nil, errorf(CodeInternal, "cannot change %s: %s", userCfg, cleanText(err.Error(), maxErrorText))
	}
	switch state {
	case editor.IncludeAdded:
		return []string{fmt.Sprintf("The app added the Include line of Sandpit to %s.", userCfg)}, nil
	case editor.IncludeDeclined:
		return []string{fmt.Sprintf("%s did not change. The editor finds the sandbox only after you add this line at the top of the file: %s", userCfg, line)}, nil
	case editor.IncludeLinked:
		return []string{fmt.Sprintf("%s is a symbolic link, so the app did not change it. The editor finds the sandbox only after you add this line at the top of the file: %s", userCfg, line)}, nil
	}
	return nil, nil
}

// dialogPrompter asks the question of editor.EnsureInclude in a native
// dialog. Cancel is the default button.
type dialogPrompter struct {
	ctx context.Context
	d   Dialogs
}

func (p dialogPrompter) Confirm(question string) (bool, error) {
	if p.d == nil {
		return false, errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	ok, err := p.d.Confirm(p.ctx, includeTitle, strings.TrimSpace(question)+"\n\n"+includeAfter, includeOK)
	if errors.Is(err, context.Canceled) {
		return false, nil
	}
	return ok, err
}

// ensureRunning starts a stopped sandbox, or a sandbox with an error, and
// waits until it runs. The editor connects only to a running sandbox.
func (s *SandboxService) ensureRunning(ctx context.Context, sb *api.Sandbox) error {
	if sb.State != api.SandboxStateStopped && sb.State != api.SandboxStateError {
		return nil
	}
	op, err := s.d.Client.StartSandbox(ctx, sb.Id)
	if err != nil {
		return err
	}
	_, err = s.d.Client.Wait(ctx, op.Id)
	return err
}

// serverHostsNote tells that the network policy of a sandbox blocks the
// hosts from which the editor downloads its server.
func serverHostsNote(ed editor.Editor, sandbox string, blocked []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The network policy of the sandbox %s does not allow %s on port 443 with no question. %s downloads its server from these hosts into the sandbox. Allow the hosts in the Network tab of the sandbox, or run: %s.",
		quoteText(sandbox), strings.Join(blocked, " and "), ed.Title, strings.Join(editor.AllowCommands(cleanText(sandbox, 128), blocked), "; "))
	if ed.LocalDownloadSetting != "" {
		fmt.Fprintf(&b, " Or set %s to always in %s: then %s downloads the server on this computer and copies it into the sandbox.",
			ed.LocalDownloadSetting, ed.Title, ed.Title)
	}
	return b.String()
}

// Ports returns the published ports of a sandbox.
func (s *SandboxService) Ports(ctx context.Context, id string) ([]api.Port, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.ListPorts(ctx, id)
}

// PublishPort publishes a port of a sandbox on the host.
func (s *SandboxService) PublishPort(ctx context.Context, id string, p api.Port) (*api.Port, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.PublishPort(ctx, id, p)
}

// UnpublishPort removes a published port. hostIP selects the address when
// the port is published on more than one address; it can be empty.
func (s *SandboxService) UnpublishPort(ctx context.Context, id, hostIP string, hostPort int) error {
	if err := checkID("sandbox", id); err != nil {
		return err
	}
	if hostPort < 1 || hostPort > 65535 {
		return invalidf("the host port must be from 1 to 65535")
	}
	if hostIP == "" {
		return s.d.Client.UnpublishPort(ctx, id, hostPort)
	}
	return s.d.Client.UnpublishPortAddr(ctx, id, hostIP, hostPort)
}

// Diff returns the changes of a sandbox in review mode. paths selects
// changes; empty selects all. With stat, the daemon counts the added and
// deleted lines.
func (s *SandboxService) Diff(ctx context.Context, id string, paths []string, stat bool) (*api.ReviewDiff, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	if len(paths) > maxDiffPaths {
		return nil, invalidf("at most %d paths", maxDiffPaths)
	}
	return s.d.Client.SandboxDiff(ctx, id, &client.DiffOptions{Paths: paths, Stat: stat})
}

// Patch returns the unified diff of the changes of a sandbox in review
// mode. contextLines is the number of context lines, from 0 to 100; a
// negative number gives the default of the daemon. The patch is at most
// 8 MiB.
func (s *SandboxService) Patch(ctx context.Context, id string, paths []string, contextLines int) (*PatchText, error) {
	return s.patch(ctx, id, paths, nil, contextLines)
}

// PatchSeen is Patch for the changes that the app showed. expect holds
// their digests, from Diff: the daemon refuses the patch when the changes
// are not these changes any more (CodeConflict). Send the same digests in
// the expect list of Apply, so that the apply writes only the content
// that the patch showed.
func (s *SandboxService) PatchSeen(ctx context.Context, id string, paths []string, expect []api.ReviewExpect, contextLines int) (*PatchText, error) {
	if len(expect) > maxSeenItems {
		return nil, invalidf("at most %d expect items", maxSeenItems)
	}
	return s.patch(ctx, id, paths, expect, contextLines)
}

// patch is Patch with the expect items.
func (s *SandboxService) patch(ctx context.Context, id string, paths []string, expect []api.ReviewExpect, contextLines int) (*PatchText, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	if len(paths) > maxDiffPaths {
		return nil, invalidf("at most %d paths", maxDiffPaths)
	}
	opts := &client.PatchOptions{Paths: paths, Expect: expect}
	if contextLines > 100 {
		return nil, invalidf("the number of context lines must be from 0 to 100")
	}
	if contextLines >= 0 {
		opts.Context = &contextLines
	}
	rc, err := s.d.Client.SandboxPatch(ctx, id, opts)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return readPatch(rc)
}

// readPatch reads a patch of at most MaxPatch bytes.
func readPatch(r io.Reader) (*PatchText, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxPatch+1))
	if err != nil {
		return nil, errorf(CodeUnavailable, "read the patch: %v", err)
	}
	p := &PatchText{}
	if len(data) > MaxPatch {
		data = data[:MaxPatch]
		p.Truncated = true
	}
	p.Text = toValidUTF8(data)
	return p, nil
}

// Apply applies or discards changes of a sandbox in review mode.
func (s *SandboxService) Apply(ctx context.Context, id string, req api.ReviewApply) (*api.ReviewApplyResult, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.ApplySandboxChanges(ctx, id, req)
}

// toValidUTF8 returns the text with each bad byte replaced by U+FFFD.
// JSON would make the same change.
func toValidUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return string([]rune(string(b)))
}

// quoteText quotes a text from the daemon for a message.
func quoteText(s string) string { return "\"" + cleanText(s, 128) + "\"" }

// cpuSamples computes the CPU use of the sandboxes from two samples of
// their CPU time.
type cpuSamples struct {
	mu     sync.Mutex
	now    func() time.Time
	numCPU int
	last   map[string]cpuRow
}

// minCPUTime is the shortest time between two samples. More than one part of
// the app lists the sandboxes. In a shorter time, a list gives the value of
// the list before, because the value of a very short time jumps.
const minCPUTime = time.Second

type cpuSample struct {
	ns int64
	at time.Time
}

// cpuRow is the last sample of a sandbox and the value of its row.
type cpuRow struct {
	cpuSample
	percent *float64
}

func newCPUSamples(now func() time.Time, numCPU int) *cpuSamples {
	return &cpuSamples{now: now, numCPU: hostCPUs(numCPU), last: map[string]cpuRow{}}
}

// hostCPUs returns n, or the number of CPUs of the host when n is not set.
func hostCPUs(n int) int {
	if n <= 0 {
		return runtime.NumCPU()
	}
	return n
}

// rows makes the rows of a list and keeps the samples for the next call.
func (c *cpuSamples) rows(list []api.Sandbox) []SandboxRow {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	seen := make(map[string]bool, len(list))
	out := make([]SandboxRow, 0, len(list))
	for _, sb := range list {
		row := SandboxRow{Sandbox: sb}
		seen[sb.Id] = true
		if sb.CpuUsageNs == nil || sb.State != api.SandboxStateRunning {
			delete(c.last, sb.Id)
			out = append(out, row)
			continue
		}
		prev, ok := c.last[sb.Id]
		if ok && *sb.CpuUsageNs >= prev.ns && now.Sub(prev.at) < minCPUTime {
			row.CPUPercent = prev.percent
			out = append(out, row)
			continue
		}
		cur := cpuRow{cpuSample: cpuSample{ns: *sb.CpuUsageNs, at: now}}
		if ok {
			cur.percent = cpuPercent(prev.cpuSample, cur.cpuSample, sandboxCPUs(&sb, c.numCPU))
		}
		row.CPUPercent = cur.percent
		c.last[sb.Id] = cur
		out = append(out, row)
	}
	for id := range c.last {
		if !seen[id] {
			delete(c.last, id)
		}
	}
	return out
}
