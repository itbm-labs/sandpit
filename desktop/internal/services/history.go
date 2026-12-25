package services

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/history"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the transcripts that the app shows. The front end gets the last
// part of a longer conversation: an export has all of it.
const (
	maxTranscriptItems = 3000
	maxTranscriptBytes = 4 << 20
	// maxTranscriptText is the longest text of one item in bytes.
	maxTranscriptText = 64 << 10
	// maxTranscriptFile is the largest file that the app reads. It is a
	// little more than the largest file that the daemon keeps.
	maxTranscriptFile = 130 << 20
	// maxHistoryCopy is the longest conversation for the clipboard.
	maxHistoryCopy = 8 << 20
	// maxHistoryRemove is the most conversations of one Remove. The daemon
	// keeps at most 10,000.
	maxHistoryRemove = 10000
)

// HistoryService shows the conversations of the agents that the daemon keeps
// on this computer. Each title and each text comes from a sandbox: show them
// only as text.
type HistoryService struct {
	d    *Deps
	jobs *jobs
}

// TranscriptItem is one part of a conversation.
type TranscriptItem struct {
	// Kind is user, agent, tool, result or note.
	Kind string `json:"kind"`
	// Time is the time of the part (RFC 3339), or "".
	Time string `json:"time,omitempty"`
	// Tool is the name of the tool of a tool call.
	Tool string `json:"tool,omitempty"`
	Text string `json:"text"`
	// Failed tells that a tool gave an error.
	Failed bool `json:"failed,omitempty"`
	// Cut is the number of bytes that are not in Text.
	Cut int `json:"cut,omitempty"`
}

// Transcript is the text of a conversation.
type Transcript struct {
	Items []TranscriptItem `json:"items"`
	// Earlier is the number of the parts before Items that the app left out.
	Earlier int `json:"earlier"`
}

// itemKinds are the names of the kinds of the parser.
var itemKinds = map[history.Kind]string{
	history.UserText:   "user",
	history.AgentText:  "agent",
	history.ToolCall:   "tool",
	history.ToolResult: "result",
	history.Note:       "note",
}

// historyID is the form of the ID of a conversation. The daemon also takes
// the start of an ID, but the app always has the complete one.
var historyID = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

func checkHistoryID(id string) error {
	if !historyID.MatchString(id) {
		return invalidf("the ID of the conversation is not valid")
	}
	return nil
}

// List returns the conversations, the last one first.
func (s *HistoryService) List(ctx context.Context) ([]api.HistoryEntry, error) {
	list, err := s.d.Client.ListHistory(ctx, nil)
	if err != nil {
		return nil, historyError(err)
	}
	if list == nil {
		list = []api.HistoryEntry{}
	}
	return list, nil
}

// entry returns the conversation id, and the list with all conversations.
func (s *HistoryService) entry(ctx context.Context, id string) (*api.HistoryEntry, []api.HistoryEntry, error) {
	if err := checkHistoryID(id); err != nil {
		return nil, nil, err
	}
	list, err := s.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range list {
		if list[i].Id == id {
			return &list[i], list, nil
		}
	}
	return nil, nil, &Error{Code: CodeNotFound, Message: "the history does not have this conversation any more"}
}

// Transcript returns the messages and the tool calls of a conversation. It
// works for the agents whose format Sandpit knows (HistoryEntry.transcript).
func (s *HistoryService) Transcript(ctx context.Context, id string) (*Transcript, error) {
	e, _, err := s.entry(ctx, id)
	if err != nil {
		return nil, err
	}
	if !e.Transcript || !history.HasTranscript(e.Agent) {
		return nil, &Error{Code: CodeNotImplemented, Message: history.ErrNoTranscript.Error(),
			Hint: "Export the files of the conversation, or continue it in a sandbox."}
	}
	body, err := s.d.Client.HistoryFiles(ctx, id)
	if err != nil {
		return nil, historyError(err)
	}
	defer body.Close()
	return readTranscript(e.Agent, body)
}

// readTranscript reads the main file of the archive r of a conversation. The
// content of the archive is untrusted.
func readTranscript(agent string, r io.Reader) (*Transcript, error) {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, errorf(CodeInternal, "the conversation has no text")
		}
		if err != nil {
			return nil, errorf(CodeInternal, "cannot read the conversation: %v", err)
		}
		if h.Typeflag == tar.TypeReg && history.IsMain(agent, h.Name) {
			break
		}
	}
	out := &Transcript{Items: []TranscriptItem{}}
	size := 0
	_, err := history.Parse(agent, io.LimitReader(tr, maxTranscriptFile), func(it history.Item) error {
		x := TranscriptItem{Kind: itemKinds[it.Kind], Tool: cleanText(it.Tool, 256), Text: it.Text, Failed: it.Failed, Cut: it.Cut}
		if !it.Time.IsZero() {
			x.Time = it.Time.Format(time.RFC3339)
		}
		if n := len(x.Text); n > maxTranscriptText {
			x.Text = strings.ToValidUTF8(x.Text[:maxTranscriptText], "")
			x.Cut += n - len(x.Text)
		}
		out.Items = append(out.Items, x)
		size += len(x.Text)
		drop := 0
		for len(out.Items)-drop > maxTranscriptItems || size > maxTranscriptBytes {
			size -= len(out.Items[drop].Text)
			// The text must not stay in memory behind the slice.
			out.Items[drop] = TranscriptItem{}
			drop++
		}
		out.Items = out.Items[drop:]
		out.Earlier += drop
		return nil
	})
	if err != nil {
		return nil, errorf(CodeInternal, "cannot read the conversation: %v", err)
	}
	return out, nil
}

// Copy puts a conversation into the clipboard, as Markdown. The app writes
// the clipboard itself: a web view lets a page write it only during a click,
// and the text comes later.
func (s *HistoryService) Copy(ctx context.Context, id string) error {
	if err := checkHistoryID(id); err != nil {
		return err
	}
	if s.d.Clipboard == nil {
		return errorf(CodeUnavailable, "the app cannot write to the clipboard")
	}
	body, err := s.d.Client.HistoryTranscript(ctx, id)
	if err != nil {
		return historyError(err)
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, maxHistoryCopy+1))
	if err != nil {
		return errorf(CodeUnavailable, "the conversation is not complete: %v", err)
	}
	if len(b) > maxHistoryCopy {
		return &Error{Code: CodeInvalid, Message: "the conversation is too long for the clipboard", Hint: "Export it to a file."}
	}
	if !s.d.Clipboard.SetText(string(b)) {
		return &Error{Code: CodeUnavailable, Message: "the app cannot write to the clipboard", Hint: "Export the conversation to a file."}
	}
	return nil
}

// The formats of HistoryService.Export.
const (
	// ExportMarkdown writes the messages and the tool calls as Markdown.
	ExportMarkdown = "markdown"
	// ExportFiles writes the files of the agent as a tar archive.
	ExportFiles = "files"
)

// Export writes a conversation to a file that the user selects in a native
// dialog, and returns the path of the file. It returns "" when the user
// cancels. Only the user can read the file, because a conversation can have
// secrets.
func (s *HistoryService) Export(ctx context.Context, id, format string) (string, error) {
	if err := checkHistoryID(id); err != nil {
		return "", err
	}
	get, ext := s.d.Client.HistoryTranscript, ".md"
	switch format {
	case ExportMarkdown:
	case ExportFiles:
		get, ext = s.d.Client.HistoryFiles, ".tar"
	default:
		return "", invalidf("the format must be markdown or files")
	}
	return s.d.saveFile(ctx, "Export the conversation", "conversation-"+id+ext, func(w io.Writer) error {
		body, err := get(ctx, id)
		if err != nil {
			return historyError(err)
		}
		defer body.Close()
		if _, err := io.Copy(w, body); err != nil {
			return errorf(CodeUnavailable, "the conversation is not complete: %v", err)
		}
		return nil
	})
}

// saveFile asks the user for the path of a new file, and gives the file its
// content with write. The file appears only when it is complete. saveFile
// returns the path, or "" when the user cancels.
func (d *Deps) saveFile(ctx context.Context, title, name string, write func(io.Writer) error) (string, error) {
	if d.Dialogs == nil {
		return "", errorf(CodeUnavailable, "this app cannot show native dialogs")
	}
	path, err := d.Dialogs.SaveFile(ctx, title, name)
	if err != nil || path == "" {
		return "", err
	}
	if !filepath.IsAbs(path) {
		return "", invalidf("the path of the file is not valid")
	}
	fail := func(err error) (string, error) {
		return "", &Error{Code: CodeInvalid, Message: "cannot write the file: " + err.Error(), Hint: "Select another folder."}
	}
	// os.CreateTemp makes a file with the mode 0600.
	f, err := os.CreateTemp(filepath.Dir(path), ".sandpit-*.tmp")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(f.Name())
	if err := write(f); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fail(err)
	}
	return path, nil
}

// Remove removes conversations from the history. A conversation that is not
// there is not an error. A sandbox keeps its conversations: its next stop
// copies them again.
func (s *HistoryService) Remove(ctx context.Context, ids []string) error {
	if len(ids) == 0 || len(ids) > maxHistoryRemove {
		return invalidf("select from 1 to %d conversations", maxHistoryRemove)
	}
	for _, id := range ids {
		if err := checkHistoryID(id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if err := s.d.Client.RemoveHistory(ctx, id); err != nil && !client.IsNotFound(err) {
			return historyError(err)
		}
	}
	return nil
}

// ContinueResult tells how the user goes on with a conversation after
// ContinueIn.
type ContinueResult struct {
	// Sandbox is the ID of the sandbox.
	Sandbox string `json:"sandbox"`
	// Had tells that the conversation is from this sandbox and that it is
	// still there, so ContinueIn copied nothing.
	Had bool `json:"had"`
	// Opens tells that TerminalService.Continue opens this conversation. It
	// is false when the sandbox ran before, because its agent then has
	// another conversation open, and when the agent opens a later
	// conversation of the sandbox. The user must then use the command of the
	// agent that opens an earlier conversation.
	Opens bool `json:"opens"`
}

// ContinueIn copies a conversation to a sandbox with the same agent, as
// "sandpit history restore" does. The sandbox of the conversation itself
// needs no copy. ContinueIn starts a stopped sandbox with no agent session:
// the front end then calls TerminalService.Continue, which starts the agent
// with this conversation.
func (s *HistoryService) ContinueIn(ctx context.Context, id, sandbox string) (*ContinueResult, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	e, list, err := s.entry(ctx, id)
	if err != nil {
		return nil, err
	}
	sb, err := s.d.Client.GetSandbox(ctx, sandbox)
	if err != nil {
		return nil, err
	}
	// The daemon checks the same, but only when the sandbox runs.
	switch {
	case sb.Kit != nil || sb.Helper != nil:
		return nil, invalidf("the sandbox %s has kits, and Sandpit does not know the folders of its agent", quoteText(sb.Name))
	case sb.Agent != e.Agent:
		return nil, errorf(CodeConflict, "the conversation is from the agent %s, and the sandbox %s has another agent", quoteText(e.Agent), quoteText(sb.Name))
	}
	out := &ContinueResult{Sandbox: sb.Id, Opens: e.CanContinue}
	switch sb.State {
	case api.SandboxStateRunning:
		out.Opens = false
	case api.SandboxStateStopped, api.SandboxStateError:
		if err := checkAgentRun(ctx, s.d.Client); err != nil {
			return nil, err
		}
		op, err := s.d.Client.StartSandboxNoAgent(ctx, sb.Id)
		if err == nil {
			_, err = s.d.Client.Wait(ctx, op.Id)
		}
		if err != nil {
			return nil, err
		}
	default:
		return nil, &Error{Code: CodeConflict, Message: "the sandbox " + quoteText(sb.Name) + " is not ready", Hint: "Wait until it runs or stops, then try again."}
	}
	err = s.d.Client.RestoreHistory(ctx, e.Id, sb.Id)
	switch {
	case err == nil:
	case e.SandboxId == sb.Id && AsError(err).Code == CodeConflict:
		// The daemon does not replace the conversation of the sandbox. The
		// agent opens the last one.
		out.Had = true
		out.Opens = out.Opens && !slices.ContainsFunc(list, func(x api.HistoryEntry) bool {
			return x.SandboxId == sb.Id && x.CanContinue && x.UpdatedAt.After(e.UpdatedAt)
		})
	default:
		return nil, historyError(err)
	}
	return out, nil
}

// ContinueInNew starts a job that makes a new sandbox for the agent and the
// folder of a conversation, and copies the conversation to it, as "sandpit
// run --continue" does. name is the name of the sandbox, or "" for the
// default name. The field continue of the finished job tells that the
// sandbox has the conversation.
//
// When there is a sandbox for the agent and the folder already, the new one
// needs a name: with no name, ContinueInNew gives an error.
func (s *HistoryService) ContinueInNew(ctx context.Context, id, name string) (*Job, error) {
	e, _, err := s.entry(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case !e.CanContinue:
		return nil, &Error{Code: CodeConflict, Message: "the agent cannot open this conversation when it starts",
			Hint: "Copy the conversation to a sandbox, and open it with the command of the agent, for example /resume."}
	case deref(e.Workspace) == "":
		return nil, invalidf("the conversation has no folder on this computer, so select a sandbox for it")
	}
	if err := checkAgentRun(ctx, s.d.Client); err != nil {
		return nil, err
	}
	req := api.SandboxCreate{Agent: e.Agent, Workspace: e.Workspace, StartAgent: ptr(false)}
	if name != "" {
		req.Name = &name
	}
	return s.jobs.createSandbox(ctx, req, NetworkDefault, e.Id)
}

// historyError explains the error of a daemon that does not know the history
// endpoints.
func historyError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon keeps no history", Hint: "Update the daemon, and start it again."}
	}
	return err
}
