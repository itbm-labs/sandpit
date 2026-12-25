package sandbox

import (
	"context"
	"errors"
	"io"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/history"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The conversations of the agents on the host (package history).
//
// The manager copies the conversations of a sandbox to the store before a
// stop and before a forced remove, while the guest agent still answers. It
// reads one fixed folder with guestproto.OpFilesGet, so an earlier guest
// agent works too. The store checks each name and each size, because the
// stream is untrusted.
//
// A conversation goes to a sandbox only when a client asks for it
// (RestoreHistory). A text in it can hold instructions of an attacker, so a
// new sandbox never gets it by itself.
//
// Helper sandboxes have no agent. The kits of a kit sandbox select the
// agent, its user and its folders, so kit sandboxes have no history.

const (
	// historyTimeout limits the copy of the conversations. A guest that
	// hangs must not stop a stop.
	historyTimeout = 10 * time.Second
	// historyInterval is the time between two checks of history.max_age.
	historyInterval = time.Hour
)

// openHistory opens the store. An entry that cannot be read is only a
// warning.
func (m *manager) openHistory() {
	s, errs := history.Open(m.paths.HistoryDir())
	for _, err := range errs {
		m.log.Warn("cannot read a conversation of the history", "err", err)
	}
	m.hist = s
}

func (m *manager) historyLimits() history.Limits {
	h := m.settings().History
	return history.Limits{MaxSize: int64(h.MaxSize), MaxAge: h.MaxAge.D()}
}

// historyLoop applies the limits of the history at the start and then each
// hour.
func (m *manager) historyLoop() {
	t := time.NewTicker(historyInterval)
	defer t.Stop()
	for {
		if err := m.hist.Prune(m.historyLimits()); err != nil {
			m.log.Warn("cannot remove old conversations of the history", "err", err)
		}
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// saveHistory copies the conversations of a running sandbox to the store. It
// returns a warning when some conversations are not there, or "". The caller
// holds the operation lock.
func (m *manager) saveHistory(ctx context.Context, e *entry) string {
	sb, _ := m.snapshot(e)
	if sb.Helper != nil || sb.Kit != nil || !history.Supported(sb.Agent) || !m.settings().HistoryKept() {
		return ""
	}
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	fail := func(err error) string {
		text := cleanText(err.Error(), maxErrText)
		m.log.Warn("cannot keep all conversations of a sandbox", "sandbox", sb.Name, "err", text)
		return "the history does not have all conversations of the agent: " + text
	}
	_, home, _, _ := m.agentIdentity(sb)
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpFilesGet, Path: path.Join(home, history.Root(sb.Agent))})
	if err != nil {
		xerr := guestCallError(sb.Name, resp, err)
		if xerr.Code == CodeNotFound {
			return "" // The agent has no conversation yet.
		}
		return fail(xerr)
	}
	r := newCtxStream(ctx, st)
	defer r.Close()
	res, err := m.hist.Save(ctx, history.Source{
		Agent: sb.Agent, Workspace: sb.Workspace, Workdir: sb.Workdir, SandboxID: sb.ID, Sandbox: sb.Name,
	}, r, m.historyLimits())
	switch {
	case err != nil:
		return fail(err)
	case ctx.Err() != nil:
		return fail(errors.New("the copy took too long"))
	case res.Cut != nil:
		return fail(res.Cut)
	case res.TooLarge > 0:
		return fail(errors.New("a conversation is too large"))
	}
	if res.Entries > 0 {
		m.log.Info("kept the conversations of a sandbox", "sandbox", sb.Name, "changed", res.Entries)
	}
	return ""
}

func (m *manager) history(f history.Filter) []history.Entry {
	ws := f.Workspace
	f.Workspace = ""
	list := m.hist.List(f)
	if ws == "" {
		return list
	}
	clean := filepath.Clean(ws)
	real, _ := realpath.Eval(clean)
	same := map[string]bool{clean: true}
	return slices.DeleteFunc(list, func(e history.Entry) bool {
		ok, known := same[e.Workspace]
		if !known && e.Workspace != "" && real != "" {
			r, err := realpath.Eval(e.Workspace)
			ok = err == nil && r == real
			same[e.Workspace] = ok
		}
		return !ok
	})
}

func (m *manager) historyEntry(id string) (history.Entry, *Error) {
	h, err := m.hist.Get(id)
	if err != nil {
		return h, historyError(id, err)
	}
	return h, nil
}

func historyError(id string, err error) *Error {
	id = cleanText(id, 64)
	switch {
	case errors.Is(err, history.ErrNotFound):
		return newError(CodeNotFound, "sandpit history ls", "no conversation has the ID %q", id)
	case errors.Is(err, history.ErrAmbiguous):
		return errInvalid("Give more characters of the ID.", "more than one conversation has an ID that starts with %q", id)
	case errors.Is(err, history.ErrNoTranscript):
		return newError(CodeNotImplemented, "To get its files, run: sandpit history export "+id, "%s", err)
	}
	return newError(CodeInternal, "", "cannot use the conversation %s: %s", id, cleanText(err.Error(), maxErrText))
}

func (m *manager) removeHistory(id string) error {
	if err := m.hist.Remove(id); err != nil {
		return historyError(id, err)
	}
	return nil
}

func (m *manager) historyTranscript(id string) (func(io.Writer) error, error) {
	h, xerr := m.historyEntry(id)
	if xerr != nil {
		return nil, xerr
	}
	if !h.HasTranscript() {
		return nil, historyError(id, history.ErrNoTranscript)
	}
	return func(w io.Writer) error {
		r, err := m.hist.OpenMain(h)
		if err != nil {
			return err
		}
		defer r.Close()
		return history.Markdown(w, h, r)
	}, nil
}

func (m *manager) historyFiles(id string) (func(io.Writer) error, error) {
	h, xerr := m.historyEntry(id)
	if xerr != nil {
		return nil, xerr
	}
	return func(w io.Writer) error { return m.hist.Export(h, w) }, nil
}

// restoreHistory puts a conversation in the home folder of the agent of a
// running sandbox. It never replaces a conversation of the sandbox.
func (m *manager) restoreHistory(ctx context.Context, id, key string) error {
	h, xerr := m.historyEntry(id)
	if xerr != nil {
		return xerr
	}
	e, xerr := m.lookup(key)
	if xerr != nil {
		return xerr
	}
	sb, _ := m.snapshot(e)
	switch {
	case sb.Helper != nil || sb.Kit != nil:
		return errInvalid("Use a sandbox with no kits.", "sandbox %s has kits, and Sandpit does not know the folders of its agent", sb.Name)
	case sb.Agent != h.Agent:
		return newError(CodeConflict, "Use a sandbox with the agent "+h.Agent+".",
			"the conversation is from the agent %s, and sandbox %s has the agent %s", h.Agent, sb.Name, sb.Agent)
	}
	paths, err := h.RestorePaths(sb.Workdir)
	if err != nil {
		return newError(CodeConflict, "Use a folder with a shorter path.", "%s", err)
	}
	_, home, _, _ := m.agentIdentity(sb)
	there, err := m.guestHas(ctx, key, path.Join(home, paths[0]))
	if err != nil {
		return err
	}
	if there {
		return newError(CodeConflict, "Open it with the agent.", "sandbox %s has this conversation already", sb.Name)
	}
	marker := h.Marker()
	if marker != "" {
		if there, err = m.guestHas(ctx, key, path.Join(home, marker)); err != nil {
			return err
		}
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(m.hist.Restore(h, sb.Workdir, marker != "" && !there, pw)) }()
	defer pr.Close()
	return m.copyTo(ctx, key, home, pr)
}

// guestHas tells if the path exists in the sandbox.
func (m *manager) guestHas(ctx context.Context, key, p string) (bool, error) {
	r, err := m.copyFrom(ctx, key, p, false)
	if err == nil {
		r.Close()
		return true, nil
	}
	var xerr *Error
	if errors.As(err, &xerr) && xerr.Code == CodeNotFound {
		return false, nil
	}
	return false, err
}

// History returns the conversations that the daemon keeps, the last one
// first. A link to the workspace of a conversation selects it too.
func (m *Manager) History(f history.Filter) []history.Entry { return m.impl.history(f) }

// RemoveHistory removes a conversation from the host. id is the ID, or its
// start.
func (m *Manager) RemoveHistory(id string) error { return m.impl.removeHistory(id) }

// HistoryTranscript returns a function that writes a conversation as
// Markdown. The text is untrusted data from a sandbox, but it has no control
// characters.
func (m *Manager) HistoryTranscript(id string) (func(io.Writer) error, error) {
	return m.impl.historyTranscript(id)
}

// HistoryFiles returns a function that writes the files of a conversation as
// a tar stream. The content of the files is untrusted.
func (m *Manager) HistoryFiles(id string) (func(io.Writer) error, error) {
	return m.impl.historyFiles(id)
}

// RestoreHistory puts a conversation in a running sandbox with the same
// agent, so that the agent can continue it.
func (m *Manager) RestoreHistory(ctx context.Context, id, sandbox string) error {
	return m.impl.restoreHistory(ctx, id, sandbox)
}
