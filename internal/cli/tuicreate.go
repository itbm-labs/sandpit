package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/tui"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// tuiCreate returns the options of the create form of the dashboard. The
// form starts with the current folder, except for a remote daemon, which
// cannot see it.
func (a *app) tuiCreate(cmd *cobra.Command, c *client.Client) *tui.CreateOptions {
	o := &tui.CreateOptions{Defaults: tui.CreateSpec{Mode: string(api.Direct)}}
	// The daemon also knows the agents of the user.
	if o.Agents = a.agentWords(cmd, func(api.AgentInfo) bool { return true }); len(o.Agents) == 0 {
		o.Agents = agentNames()
	}
	if len(o.Agents) > 0 {
		o.Defaults.Agent = o.Agents[0]
	}
	if !c.Remote() {
		if wd, err := a.absPath("."); err == nil {
			o.Defaults.Folder = wd
		}
	}
	o.Prepare = func(ctx context.Context, s tui.CreateSpec, progress func(string)) (*tui.CreatePlan, error) {
		return a.tuiPrepare(ctx, c, s, progress)
	}
	return o
}

// tuiPrepare makes the create request for the answers of the form, with the
// checks of sandpit run. The dashboard has the terminal, so the messages go
// to progress and nothing can ask a question.
func (a *app) tuiPrepare(ctx context.Context, c *client.Client, s tui.CreateSpec, progress func(string)) (*tui.CreatePlan, error) {
	b := *a
	b.errOut = &lineWriter{line: progress}
	b.out = io.Discard
	b.quiet = false
	b.stdin = strings.NewReader("")
	b.lines = nil
	b.noInput = true
	f := createFlags{name: s.Name, mode: s.Mode, template: s.Template}
	var paths []string
	switch {
	case s.Mode == string(api.Mountless):
		// The form keeps the default folder when the user selects a mode.
	case s.Folder != "":
		paths = []string{s.Folder}
	case c.Remote():
		f.mode = string(api.Mountless)
	}
	req, err := b.buildCreate(b.createCmd(), &f, s.Agent, paths, nil)
	if err != nil {
		return nil, formError(err)
	}
	sb, err := b.findSandbox(ctx, c, req)
	if err != nil {
		return nil, formError(err)
	}
	if sb != nil {
		if req.Name != nil && req.Workspace != nil && !sameFolder(str(sb.Workspace), *req.Workspace, c.Remote()) {
			return nil, errors.New("a sandbox with the name " + sb.Name + " exists for another folder. Use another name")
		}
		return &tui.CreatePlan{Existing: sb.Name}, nil
	}
	// As in createSandbox. The daemon tells about a missing credential in the
	// warnings of the sandbox.
	if err := b.checkBaseTemplate(ctx, c, str(req.Template)); err != nil {
		return nil, formError(err)
	}
	if err := b.allowSensitive(ctx, c, &req); err != nil {
		return nil, formError(err)
	}
	if _, err := b.checkModel(ctx, c, req); err != nil {
		return nil, formError(err)
	}
	return &tui.CreatePlan{Request: req}, nil
}

// formError returns an error of the CLI with its hint in the text, for a
// place that shows only the text.
func formError(err error) error {
	hint := ""
	var ce *cmdError
	var se *sandpitError
	switch {
	case errors.As(err, &ce):
		hint = ce.hint
	case errors.As(err, &se):
		hint = se.hint
	}
	if hint == "" {
		return err
	}
	return errors.New(err.Error() + ". " + hint)
}

// maxProgressLine is the longest line that lineWriter keeps.
const maxProgressLine = 4096

// lineWriter gives each line that is not empty to line. A carriage return
// also ends a line, because a progress bar uses it.
type lineWriter struct {
	line func(string)
	buf  []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexAny(p, "\r\n")
		if i < 0 {
			if len(w.buf)+len(p) <= maxProgressLine {
				w.buf = append(w.buf, p...)
			}
			break
		}
		if len(w.buf)+i <= maxProgressLine {
			w.buf = append(w.buf, p[:i]...)
		}
		if s := strings.TrimSpace(string(w.buf)); s != "" {
			w.line(s)
		}
		w.buf, p = w.buf[:0], p[i+1:]
	}
	return n, nil
}
