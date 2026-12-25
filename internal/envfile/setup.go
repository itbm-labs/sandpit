package envfile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The state of the setup.
//
// Apply runs the setup lines of an entry one time, when it creates the
// sandbox. The label LabelSetup keeps how many lines ran with success. When a
// line fails, or when the user stops env up, the sandbox stays, and the next
// Apply continues with the first line that did not complete. A daemon with no
// api.FeatureUpdateLabels cannot change a label, so there the sandbox gets no
// label, and the setup does not run again.

// LabelSetup holds the state of the setup of a sandbox: "pending" or "done",
// the number of lines that ran and of all lines, and a digest of the lines
// that ran. For example "pending 1/3 0f3a9b1c5d7e2f40".
const LabelSetup = "io.sandpit.env.setup"

const (
	setupPending = "pending"
	setupDone    = "done"
	// maxSetupTotal is the largest number of lines in a label.
	maxSetupTotal = 64
)

// setupState is the value of LabelSetup.
type setupState struct {
	state       string
	done, total int
	digest      string
}

// newSetupState returns the state after the first done lines ran.
func newSetupState(lines []string, done int) setupState {
	s := setupState{state: setupPending, done: done, total: len(lines), digest: linesDigest(lines[:done])}
	if done == len(lines) {
		s.state = setupDone
	}
	return s
}

func (s setupState) String() string {
	return fmt.Sprintf("%s %d/%d %s", s.state, s.done, s.total, s.digest)
}

// parseSetup reads the value of LabelSetup.
func parseSetup(v string) (setupState, bool) {
	f := strings.Split(v, " ")
	if len(f) != 3 || f[0] != setupPending && f[0] != setupDone {
		return setupState{}, false
	}
	a, b, ok := strings.Cut(f[1], "/")
	done, err1 := strconv.Atoi(a)
	total, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil || done < 0 || done > total || total > maxSetupTotal {
		return setupState{}, false
	}
	return setupState{state: f[0], done: done, total: total, digest: f[2]}, true
}

// linesDigest returns a short digest of setup lines.
func linesDigest(lines []string) string {
	b, err := json.Marshal(slices.Concat([]string{}, lines))
	if err != nil {
		// Strings do not fail.
		panic("envfile: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// planSetup sets the setup lines that Apply runs in the sandbox that exists.
func (it *Item) planSetup() {
	lines := it.Spec.Setup
	if it.Sandbox.Labels == nil {
		return
	}
	st, ok := parseSetup((*it.Sandbox.Labels)[LabelSetup])
	if !ok {
		return
	}
	same := st.done <= len(lines) && linesDigest(lines[:st.done]) == st.digest
	switch {
	case st.state == setupDone && same && st.done == len(lines):
	case st.state == setupDone:
		if len(lines) > 0 {
			it.Warnings = append(it.Warnings, "the setup lines changed after they ran, and env up does not run them again. To run them now, use sandpit env up --setup "+it.Key)
		}
	case same:
		it.RunSetup, it.SetupFrom = true, st.done
	default:
		it.RunSetup = true
		it.Warnings = append(it.Warnings, "the setup did not complete, and the lines that ran changed, so env up runs all setup lines again")
	}
}

// RerunSetup makes Apply run all the setup lines of each item again, also in
// a sandbox whose setup is complete.
func (p *Plan) RerunSetup() {
	for _, it := range p.Items {
		if it.Sandbox != nil && len(it.Spec.Setup) > 0 {
			it.RunSetup, it.SetupFrom = true, 0
		}
	}
}

// labelWait limits the time to record the state of the setup, also after
// Ctrl-C.
const labelWait = 10 * time.Second

// saveSetup records in the labels of the sandbox that the first done lines
// ran. A problem is a warning: the lines did their work.
func (a *applier) saveSetup(ctx context.Context, sandbox string, s *Spec, done int, ri *ResultItem) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), labelWait)
	defer cancel()
	labels := map[string]string{LabelSetup: newSetupState(s.Setup, done).String()}
	if _, err := a.c.UpdateSandbox(ctx, sandbox, api.SandboxUpdate{Labels: &labels}); err != nil {
		what := "that the setup starts again"
		if done > 0 {
			what = "that the " + s.setupAt(done-1).String() + " ran, so the next env up can run it again"
		}
		a.warn(ri, "cannot record "+what+": "+cleanText(err.Error(), 512))
	}
}

// setupPlace is the place of a line of Spec.Setup in the file that has it.
type setupPlace struct {
	// n is the number of the line in the setup list of the entry, or of the
	// command in devcontainer.json, from 1, and total is the number of all.
	n, total int
	// dev is the key of the command in devcontainer.json, or "".
	dev string
}

// setupAt returns the place of the line s.Setup[i]. The commands of a dev
// container come before the setup lines of the entry (mergeDevcontainer).
func (s *Spec) setupAt(i int) setupPlace {
	n := 0
	if s.Dev != nil {
		cmds := slices.Concat(s.Dev.Create, s.Dev.Start)
		if n = len(cmds); i < n {
			return setupPlace{n: i + 1, total: n, dev: cmds[i].Key}
		}
	}
	return setupPlace{n: i + 1 - n, total: len(s.Setup) - n}
}

func (p setupPlace) String() string {
	if p.dev != "" {
		return fmt.Sprintf("devcontainer.json command %d (%s)", p.n, p.dev)
	}
	return fmt.Sprintf("setup line %d", p.n)
}

// progress is String with the number of all lines.
func (p setupPlace) progress() string {
	if p.dev != "" {
		return fmt.Sprintf("devcontainer.json command %d of %d (%s)", p.n, p.total, p.dev)
	}
	return fmt.Sprintf("setup line %d of %d", p.n, p.total)
}

// maxSetupText is the length of the text of a setup line in a message, in
// characters.
const maxSetupText = 80

// setupText returns the start of the line s.Setup[i] for a message, or "" for
// a command of a dev container. It has the references to the arguments of the
// file, and not their values: a user can give a secret as a value.
func (s *Spec) setupText(i int) string {
	p := s.setupAt(i)
	if p.dev != "" {
		return ""
	}
	line := s.Setup[i]
	if raw, ok := s.setupRaw[p.n-1]; ok {
		line = raw
	}
	r := []rune(cleanText(line, utf8.UTFMax*maxSetupText))
	if len(r) > maxSetupText {
		return strings.TrimSpace(string(r[:maxSetupText-3])) + "..."
	}
	return string(r)
}

// SetupError is a setup line that ran in the sandbox and failed. It is a
// failure of the command of the user, not of Sandpit.
type SetupError struct {
	// Line is the number of the line in the setup list, or of the command in
	// devcontainer.json, from 1.
	Line int
	// Dev is the key of the command in devcontainer.json, or "" for a line of
	// the setup list.
	Dev string
	// Text is the start of the line of the setup list. Error does not have
	// it, and Message has it.
	Text string
	// Code is the exit code of the line.
	Code int
	// Resume tells that the next Apply continues with the line. It is false
	// for a daemon that cannot keep the state of the setup.
	Resume bool
}

func (e *SetupError) Error() string { return e.message("") }

// Message is Error with the text of the line, for the terminal of the user.
func (e *SetupError) Message() string {
	if e.Text == "" {
		return e.Error()
	}
	return e.message(" (" + e.Text + ")")
}

func (e *SetupError) message(text string) string {
	what, line := setupPlace{n: e.Line, dev: e.Dev}.String(), "line"
	if e.Dev != "" {
		what, line = "the "+what, "command"
	}
	if e.Resume {
		return fmt.Sprintf("%s exited with code %d%s. The sandbox stays. "+
			"Correct the %s, and run sandpit env up again: it continues with this %s", what, e.Code, text, line, line)
	}
	return fmt.Sprintf("%s exited with code %d%s. The sandbox stays, and the setup does not run again: "+
		"correct the %s, remove the sandbox and apply the file again", what, e.Code, text, line)
}

// setup runs the setup lines of s from the index from in the guest with "sh -c",
// as the agent user in the work folder of the sandbox. It stops at the first
// line that fails, and returns the number of lines that ran with success. When
// the sandbox has the label LabelSetup, setup records each line that ran.
func (a *applier) setup(ctx context.Context, key string, sb *api.Sandbox, s *Spec, from int, ri *ResultItem) (int, error) {
	lines := s.Setup
	stdout, stderr := a.out.SetupOutput(key)
	record := sb.Labels != nil && (*sb.Labels)[LabelSetup] != ""
	if record && from == 0 {
		// The state of an earlier setup is not valid from now on.
		a.saveSetup(ctx, sb.Name, s, 0, ri)
	}
	for i := from; i < len(lines); i++ {
		at := s.setupAt(i)
		a.out.Progress(key, "Running "+at.progress())
		code, err := a.setupLine(ctx, sb, lines[i], client.AttachOptions{Stdout: stdout, Stderr: stderr})
		if err != nil {
			return i - from, fmt.Errorf("%s: %w", at, err)
		}
		if code != 0 {
			return i - from, &SetupError{Line: at.n, Dev: at.dev, Text: s.setupText(i), Code: code, Resume: record}
		}
		if record {
			a.saveSetup(ctx, sb.Name, s, i+1, ri)
		}
	}
	return len(lines) - from, nil
}

// Times of setupLine.
const (
	// setupAttach limits the connection to a new setup line.
	setupAttach = 30 * time.Second
	// setupStop is how long a setup line can take to end after Ctrl-C.
	setupStop = 5 * time.Second
)

// setupLine runs one setup line and returns its exit code. When ctx ends, it
// stops the line: an attach that ends leaves the line running in the sandbox,
// and the next Apply runs the same line again.
func (a *applier) setupLine(ctx context.Context, sb *api.Sandbox, line string, o client.AttachOptions) (int, error) {
	req := api.ExecCreate{Cmd: &[]string{"sh", "-c", line}}
	if wd := str(sb.Workdir); wd != "" {
		req.Workdir = &wd
	}
	x, err := a.c.CreateExec(ctx, sb.Name, req)
	if err != nil {
		return 0, err
	}
	actx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	late := time.AfterFunc(setupAttach, cancel)
	sess, err := a.c.Attach(actx, x.Id, o)
	late.Stop()
	if err != nil {
		return 0, err
	}
	select {
	case <-sess.Done():
		return sess.Wait()
	case <-ctx.Done():
	}
	// The end of the attach also ends a write to a daemon that does not answer.
	end := time.AfterFunc(2*setupStop, cancel)
	defer end.Stop()
	_ = sess.Signal("SIGTERM")
	select {
	case <-sess.Done():
	case <-time.After(setupStop):
		_ = sess.Signal("SIGKILL")
		<-sess.Done()
	}
	return 0, ctx.Err()
}
