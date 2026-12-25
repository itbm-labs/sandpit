package services

import (
	"context"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the tasks in the app. The daemon has its own limits for the
// prompt, the check and the number of attempts.
const (
	// maxTaskLog is the most text of one answer of TaskService.Log in bytes:
	// the end of the output.
	maxTaskLog = 512 << 10
	// maxTaskAttempt is the largest number of an attempt.
	maxTaskAttempt = 1000
	// maxTaskText is the longest text of a new task. The daemon has a smaller
	// limit for each text.
	maxTaskText = 1 << 20
)

// TaskService runs one prompt in more than one sandbox, and compares the
// results. The prompts are texts of the user. The logs, the patches, the
// errors and the texts of the commits come from a sandbox: show them only as
// text.
type TaskService struct {
	d *Deps
}

// TaskLog is a part of the output of an attempt.
type TaskLog struct {
	// Text has no control characters except line feeds and tabs.
	Text string `json:"text"`
	// Next is the offset for the next call.
	Next int64 `json:"next"`
	// Skipped is the number of the bytes before Text that the app left out.
	Skipped int64 `json:"skipped"`
}

// List returns the tasks, the newest first.
func (s *TaskService) List(ctx context.Context) ([]api.Task, error) {
	list, err := s.d.Client.ListTasks(ctx)
	if err != nil {
		return nil, taskError(err)
	}
	if list == nil {
		list = []api.Task{}
	}
	return list, nil
}

// Get returns a task. task is its ID or its name.
func (s *TaskService) Get(ctx context.Context, task string) (*api.Task, error) {
	if err := checkID("task", task); err != nil {
		return nil, err
	}
	t, err := s.d.Client.GetTask(ctx, task)
	return t, taskError(err)
}

// Create starts a task. The attempts run in the background. For a folder
// with private data, Create asks the user in a native dialog, as
// SandboxService.Create does.
func (s *TaskService) Create(ctx context.Context, req api.TaskCreate) (*api.Task, error) {
	switch {
	case strings.TrimSpace(req.Prompt) == "":
		return nil, invalidf("type a prompt")
	case len(req.Prompt) > maxTaskText || len(str(req.Check)) > maxTaskText:
		return nil, invalidf("the prompt or the check command is too long")
	}
	if req.Agents != nil && len(*req.Agents) > 0 {
		req.Sandbox.Agent = (*req.Agents)[0]
	}
	if err := checkCreate(req.Sandbox, NetworkDefault); err != nil {
		return nil, err
	}
	sb, err := s.d.expandCreate(req.Sandbox)
	if err != nil {
		return nil, err
	}
	var t *api.Task
	if _, err := s.d.createSandbox(ctx, sb, func(sb api.SandboxCreate) (*api.Operation, error) {
		req.Sandbox = sb
		var err error
		t, err = s.d.Client.CreateTask(ctx, req)
		return nil, err
	}); err != nil {
		return nil, taskError(err)
	}
	if p := str(sb.Workspace); p != "" {
		// The list is only a help for the next task or sandbox.
		_ = s.d.Recent.Add(p)
	}
	return t, nil
}

// Stop stops an attempt, or all attempts that did not end when attempt is 0.
// It waits for their end.
func (s *TaskService) Stop(ctx context.Context, task string, attempt int) (*api.Task, error) {
	// Another number that is not valid must not stop all attempts.
	if attempt == 0 {
		if err := checkID("task", task); err != nil {
			return nil, err
		}
	} else if err := checkAttempt(task, attempt); err != nil {
		return nil, err
	}
	t, err := s.d.Client.StopTask(ctx, task, attempt)
	return t, taskError(err)
}

// Remove removes a task, its results and its sandboxes. force first stops the
// attempts that did not end. The branches stay.
func (s *TaskService) Remove(ctx context.Context, task string, force bool) error {
	if err := checkID("task", task); err != nil {
		return err
	}
	return taskError(s.d.Client.RemoveTask(ctx, task, force))
}

// Pick makes a branch of the host repository from the result of an attempt.
// An empty branch gives the default name, sandpit/ and the name of the
// sandbox. Pick does not change the files of the user.
func (s *TaskService) Pick(ctx context.Context, task string, attempt int, branch string) (*api.SandboxBranch, error) {
	if err := checkAttempt(task, attempt); err != nil {
		return nil, err
	}
	if len(branch) > maxBranchName || hasControl(branch) {
		return nil, invalidf("the name of the branch is not valid")
	}
	b, err := s.d.Client.PickTaskAttempt(ctx, task, attempt, branch)
	return b, taskError(err)
}

// Diff returns the changes of an attempt as a patch, or, when to is not 0,
// the changes from the result of attempt to the result of the attempt to. The
// patch is at most 8 MiB.
func (s *TaskService) Diff(ctx context.Context, task string, attempt, to int) (*PatchText, error) {
	if err := checkAttempt(task, attempt); err != nil {
		return nil, err
	}
	if to < 0 || to > maxTaskAttempt {
		return nil, invalidf("the number of the other attempt is not valid")
	}
	rc, err := s.d.Client.TaskDiff(ctx, task, attempt, to)
	if err != nil {
		return nil, taskError(err)
	}
	defer rc.Close()
	return readPatch(rc)
}

// Log returns the output of an attempt from the byte offset to its end now,
// or with check the output of its check command. A long output gives only its
// end. Give Next as the offset of the next call to get the new output.
func (s *TaskService) Log(ctx context.Context, task string, attempt int, check bool, offset int64) (*TaskLog, error) {
	if err := checkAttempt(task, attempt); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, invalidf("the offset must not be negative")
	}
	rc, err := s.d.Client.TaskLog(ctx, task, attempt, check, offset)
	if err != nil {
		return nil, taskError(err)
	}
	defer rc.Close()
	tail := &tailBuffer{max: maxTaskLog}
	n, err := io.Copy(tail, rc)
	if err != nil {
		return nil, errorf(CodeUnavailable, "the output is not complete: %v", err)
	}
	out := &TaskLog{Next: offset + n}
	b := tail.b
	// The end can be there only in part. The next call then gets all of it.
	if k := cutEnd(b); k > 0 {
		b = b[:len(b)-k]
		out.Next -= int64(k)
	}
	if out.Skipped = out.Next - offset - int64(len(b)); out.Skipped > 0 {
		// Start with a complete line.
		if i := strings.IndexByte(string(b[:min(len(b), 4<<10)]), '\n'); i >= 0 {
			b = b[i+1:]
			out.Skipped += int64(i + 1)
		}
	}
	out.Text = plainLog(b)
	return out, nil
}

// openEnd matches the start of a line end CR LF, or of an escape sequence, at
// the end of a part of an output. An OSC string is not in it, because its text
// can be long.
var openEnd = regexp.MustCompile("(?:\r|\x1b(?:\\[[0-?]{0,64}[ -/]{0,4})?)$")

// cutEnd returns the number of bytes at the end of b that need the bytes after
// them: a part of a character, of a line end or of an escape sequence.
func cutEnd(b []byte) int {
	if k := cutRune(b); k > 0 {
		return k
	}
	last := b[max(0, len(b)-80):]
	if at := openEnd.FindIndex(last); at != nil {
		return len(last) - at[0]
	}
	return 0
}

// cutRune returns the number of bytes at the end of b that are the start of a
// character that is not complete.
func cutRune(b []byte) int {
	for k := 1; k < utf8.UTFMax && k <= len(b); k++ {
		if c := b[len(b)-k]; utf8.RuneStart(c) {
			if c >= utf8.RuneSelf && !utf8.FullRune(b[len(b)-k:]) {
				return k
			}
			return 0
		}
	}
	return 0
}

// terminalSequence matches the escape sequences that programs write for a
// terminal: the CSI sequences such as colours, the OSC strings, and the short
// ones. A string with no end is at most 512 bytes, so that one escape
// character cannot hide the rest of the output.
var terminalSequence = regexp.MustCompile("\x1b(?:\\[[0-?]{0,64}[ -/]{0,4}[@-~]|\\][^\x07\x1b]{0,512}(?:\x07|\x1b\\\\)|[ -/]{1,4}[0-~]|[0-Z\\\\^-~])")

// plainLog returns the output of a command as text: with no escape sequences,
// and with a space in the place of each other control character, bidi control
// and bad byte. A carriage return starts a new line.
func plainLog(b []byte) string {
	s := terminalSequence.ReplaceAllString(string(b), "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case r == utf8.RuneError || hasControl(string(r)):
			return ' '
		}
		return r
	}, s)
}

// checkAttempt checks a task and the number of an attempt from the front end.
func checkAttempt(task string, attempt int) error {
	if err := checkID("task", task); err != nil {
		return err
	}
	if attempt < 1 || attempt > maxTaskAttempt {
		return invalidf("the number of the attempt is not valid")
	}
	return nil
}

// taskError explains the error of a daemon that does not know the task
// endpoints.
func taskError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon cannot run tasks", Hint: "Update the daemon, and start it again."}
	}
	return err
}
