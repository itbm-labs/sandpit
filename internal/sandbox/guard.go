package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guardstore"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The guards of the workspace send alerts for the files that a sandbox can use
// to run code on the host: the Git guard (runtime.go, gitbaseline.go) for the
// hooks and the config of Git, and the check of the host files (hostfiles.go).
//
// An event alone is easy to miss, so the manager also keeps each alert, with a
// copy of what a guard removed, in the guard store (internal/guardstore). The
// sandbox shows its open alerts. The user puts a copy back (guardRestore) or
// accepts the files as they are (guardAccept).

const (
	// maxSandboxAlerts limits the open alerts that a Sandbox shows, the newest
	// first. GuardInfo.Open has the number of all of them.
	maxSandboxAlerts = 20
	// maxAlertText limits the text of an alert.
	maxAlertText = 4 << 10
	// maxGuardDiff limits GuardChange.Diff.
	maxGuardDiff = 256 << 10
	// guardPruneInterval is the time between two calls of Store.Prune.
	guardPruneInterval = 24 * time.Hour
	// maxGuardNotes limits the warnings of a sandbox for the alerts that the
	// store has no room for (noteUnkept), and maxGuardFound the ones of these
	// for a file that is still there.
	maxGuardNotes = 10
	maxGuardFound = 30
)

// Prefixes of the warnings of a sandbox for the alerts that the store has no
// room for.
const (
	guardFullPrefix = "Sandpit cannot keep more guard alerts of this sandbox"
	guardNotePrefix = "Not in the list of the guard alerts: "
)

// Actions of a guard alert.
const (
	// GuardRemoved: Sandpit removed a file or a value that was new.
	GuardRemoved = "removed"
	// GuardRestored: Sandpit wrote the earlier file or value again.
	GuardRestored = "restored"
	// GuardLost: Sandpit removed a changed file, and has no copy of the earlier
	// file.
	GuardLost = "lost"
	// GuardMoved: Sandpit moved the file away, and Git does not use it.
	GuardMoved = "moved"
	// GuardFound: the file or the value is new, and it is still there.
	GuardFound = "found"
	// GuardFailed: Sandpit could not verify the file.
	GuardFailed = "failed"
	// GuardReplaced: the user put a copy back, and this is the file that was
	// there.
	GuardReplaced = "replaced"
)

// GuardInfo is the state of the guards of a sandbox.
type GuardInfo struct {
	// Open is the number of the open alerts.
	Open int
	// Alerts are the newest open alerts, at most 20, the newest first.
	Alerts []GuardAlert
}

// GuardAlert is an alert of a guard. The texts are safe to show.
type GuardAlert struct {
	guardstore.Alert
	// Restorable tells that Sandpit has a copy that RestoreGuardAlert can
	// write. Copy is the path of the copy, or empty for a symbolic link.
	Restorable bool
	Copy       string
	// Command is the command that undoes what Sandpit did, or that removes
	// what it found. It is empty when there is none.
	Command string
}

func (m *manager) guardAlertInfo(a guardstore.Alert) GuardAlert {
	out := GuardAlert{Alert: a, Restorable: restorable(&a), Command: guardCommand(&a)}
	if a.Old != nil && a.State != guardstore.StateRestored {
		out.Copy = m.guards.CopyPath(a)
	}
	for _, p := range []*string{&out.Path, &out.GitDir, &out.Root, &out.File, &out.Key, &out.Moved, &out.Message} {
		*p = cleanText(*p, maxAlertText)
	}
	out.Details = make([]string, 0, len(a.Details))
	for _, d := range a.Details {
		out.Details = append(out.Details, cleanText(d, maxErrText))
	}
	return out
}

func restorable(a *guardstore.Alert) bool {
	return a.Old != nil && !a.Old.Partial && a.State != guardstore.StateRestored
}

// guardCommand returns the command for the user.
func guardCommand(a *guardstore.Alert) string {
	switch {
	case restorable(a):
		return "sandpit guard restore " + a.ID
	case a.Action == GuardFound && a.Kind == events.AlertGitConfig && a.Key != "" && a.State == guardstore.StateOpen &&
		cleanText(a.Path+a.Key, 2*maxAlertText) == a.Path+a.Key:
		return shellquote.Command("git", "config", "--file", a.Path, "--unset-all", a.Key)
	}
	return ""
}

// guardHint is the sentence of an alert that has the command of the user.
func guardHint(a *guardstore.Alert) string {
	c := guardCommand(a)
	switch {
	case c == "":
		return ""
	case a.Kind == events.AlertHostFile:
		return "To see the change, run: sandpit guard show " + a.ID
	case a.Action == GuardFound:
		return "To remove the value, run: " + c
	case a.Action == GuardRestored:
		return "To put the change back, run: " + c
	}
	return "To put it back, run: " + c
}

// openGuards opens the guard store. A store that cannot be read does not stop
// the daemon.
func (m *manager) openGuards() {
	s, err := guardstore.Open(m.paths.GuardDir())
	if err != nil {
		m.log.Warn("cannot read the alerts of the workspace guards; the copies stay in the folder", "folder", m.paths.GuardDir(), "err", err)
	}
	s.Prune()
	m.guards = s
}

// guardPruneLoop removes the old closed alerts of a daemon that runs for a
// long time.
func (m *manager) guardPruneLoop() {
	t := time.NewTicker(guardPruneInterval)
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
			m.guards.Prune()
		}
	}
}

func storeRef(sb *Sandbox) guardstore.Sandbox { return guardstore.Sandbox{ID: sb.ID, Name: sb.Name} }

// guardInfo returns the open alerts of a sandbox, or nil.
func (m *manager) guardInfo(id string) *GuardInfo {
	list := m.guards.List(id, false)
	if len(list) == 0 {
		return nil
	}
	slices.Reverse(list)
	out := &GuardInfo{Open: len(list)}
	for _, a := range list[:min(len(list), maxSandboxAlerts)] {
		out.Alerts = append(out.Alerts, m.guardAlertInfo(a))
	}
	return out
}

// takenAlert makes the alert of the guard store for something that the Git
// guard took away.
func takenAlert(t *workspace.TakenFile) guardstore.Alert {
	a := guardstore.Alert{Kind: events.AlertGitHookRestored, Action: t.Action, GitDir: t.GitDir, File: t.File, Key: t.Key,
		Path: filepath.Join(t.GitDir, filepath.FromSlash(t.File)),
		Old:  &guardstore.Copy{Mode: uint32(t.Mode), Size: t.Size, SHA256: t.SHA256, Target: t.Target}}
	if t.Key != "" {
		a.Kind = events.AlertGitConfig
	}
	return a
}

// guardKeep returns the GuardConfig.Keep of a sandbox: it puts the copy into
// the guard store before the guard removes the file. The alert is complete,
// because the guard does not send an alert for each file (workspace.MoreHooksAlert).
func (m *manager) guardKeep(sb *Sandbox) func(*workspace.TakenFile) error {
	ref, backendName := storeRef(sb), sb.Backend
	return func(t *workspace.TakenFile) error {
		a := takenAlert(t)
		a.Writer = m.fileWriter(backendName, t.UID)
		a.Message = cleanText(t.Message(), maxAlertText) + writerText(a.Writer)
		got, err := m.guards.Keep(ref, a, guardstore.Contents{Old: t.Content})
		if err != nil {
			m.log.Warn("cannot keep a copy of a file that the Git guard takes away; the file stays in the Git directory under another name",
				"sandbox", ref.Name, "git_dir", t.GitDir, "file", t.File, "err", err)
			return err
		}
		t.ID, t.Copy = got.ID, m.guards.CopyPath(got)
		return nil
	}
}

// fileWriter tells who wrote a file in the workspace with the owner uid, when
// the owner gives it away. With no root on the gVisor backend, the processes
// of the sandbox with another user than the agent use the subordinate IDs of
// the user, and no program of the host does. The files of the agent have the
// UID of the user, as the files of the host programs do.
func (m *manager) fileWriter(backendName string, uid int) string {
	if backendName != backendGVisor || uid <= 0 {
		return ""
	}
	p, err := m.subIDs()
	if err != nil || !p.Rootless {
		return ""
	}
	switch {
	case uid == p.HostUID:
		return ""
	case uid >= p.SubUID.Start && uid-p.SubUID.Start < p.SubUID.Count:
		return guardstore.WriterSandbox
	}
	return guardstore.WriterHost
}

func writerText(w string) string {
	switch w {
	case guardstore.WriterSandbox:
		return " Root in the sandbox wrote it."
	case guardstore.WriterHost:
		return " A program on the host wrote it, not the sandbox."
	}
	return ""
}

// guardAlert returns the alert function of the Git guard of a sandbox.
func (m *manager) guardAlert(sb *Sandbox) func(workspace.Alert) {
	ref := storeRef(sb)
	return func(a workspace.Alert) {
		kind := a.Kind
		if kind == "" {
			kind = events.AlertGitConfig
		}
		rec := m.recordGitAlert(ref, kind, a)
		m.sendGuardAlert(ref, kind, rec, a.Details)
		if a.Details["action"] == GuardFailed || a.Details["revert"] == "failed" {
			m.markGuardFailed(ref.Name, a.Details["git_dir"])
		}
	}
}

// recordGitAlert puts an alert of the Git guard into the guard store. When the
// store has no room, the alert that it returns has no ID.
func (m *manager) recordGitAlert(ref guardstore.Sandbox, kind string, a workspace.Alert) guardstore.Alert {
	msg := cleanText(a.Message, maxAlertText)
	action := a.Details["action"]
	if t := a.Taken; t != nil && t.ID != "" {
		rec, err := m.guards.Update(t.ID, func(r *guardstore.Alert) {
			r.Kind, r.Action, r.Message = kind, action, msg+writerText(r.Writer)
		})
		if err == nil {
			return rec
		}
	}
	gitDir, name := a.Details["git_dir"], a.Details["file"]
	rec := guardstore.Alert{Kind: kind, Action: action, State: guardstore.StateOpen, GitDir: gitDir, File: name, Key: a.Details["key"], Message: msg, Path: gitDir}
	switch {
	case kind == events.AlertGitHookRestored:
		rec.Path = filepath.Join(gitDir, hooksDirName, filepath.FromSlash(name))
	case name != "":
		rec.Path = filepath.Join(gitDir, name)
	}
	if a.Taken != nil && a.Taken.InGitDir {
		rec.Moved = a.Taken.Copy
	} else {
		rec.Moved = a.Details["moved_to"]
	}
	got, err := m.guards.Keep(ref, rec, guardstore.Contents{})
	if err != nil {
		m.log.Warn("cannot keep an alert of the Git guard", "sandbox", ref.Name, "err", err)
		m.noteUnkept(ref.Name, &rec, err)
		return rec
	}
	return got
}

// noteUnkept puts an alert that the guard store has no room for into the
// warnings of the sandbox name. Else the agent could fill the store with alerts
// that do no harm, and only an event would tell of the next one. err tells why
// the store did not keep the alert.
func (m *manager) noteUnkept(name string, rec *guardstore.Alert, err error) {
	m.mu.Lock()
	e := m.byName[name]
	if e == nil {
		m.mu.Unlock()
		return
	}
	limit := maxGuardNotes
	if rec.Action == GuardFound || rec.Action == GuardFailed {
		limit = maxGuardFound
	}
	msg := rec.Message
	if h := guardHint(rec); h != "" {
		msg += " " + h
	}
	add := []string{fmt.Sprintf("%s (%s). It still guards the workspace. A file or a value that it removes now stays in the Git directory, "+
		"in a file with a name that starts with sandpit-quarantine-. To see the alerts, run: sandpit guard ls %s. To make room, run: sandpit guard accept %s",
		guardFullPrefix, cleanText(err.Error(), maxErrText), name, name), guardNotePrefix + msg}
	n := 0
	for _, w := range e.sb.Warnings {
		if strings.HasPrefix(w, guardNotePrefix) {
			n++
		}
		add = slices.DeleteFunc(add, func(a string) bool {
			return a == w || strings.HasPrefix(a, guardFullPrefix) && strings.HasPrefix(w, guardFullPrefix)
		})
	}
	if n >= limit {
		add = slices.DeleteFunc(add, func(a string) bool { return strings.HasPrefix(a, guardNotePrefix) })
	}
	e.guardNotes = append(e.guardNotes, add...)
	m.mu.Unlock()
	if len(add) > 0 {
		m.update(e, func(s *Sandbox) { addWarnings(s, add) })
	}
}

func isGuardNote(w string) bool {
	return strings.HasPrefix(w, guardFullPrefix) || strings.HasPrefix(w, guardNotePrefix)
}

// guardHasRoom removes the warning about a store with no room, after the user
// closed an alert of the sandbox id. The warnings of the alerts stay until the
// next start.
func (m *manager) guardHasRoom(id string) {
	full := func(w string) bool { return strings.HasPrefix(w, guardFullPrefix) }
	m.mu.Lock()
	e := m.byID[id]
	has := e != nil && slices.ContainsFunc(e.sb.Warnings, full)
	m.mu.Unlock()
	if has {
		m.update(e, func(s *Sandbox) { s.Warnings = slices.DeleteFunc(slices.Clone(s.Warnings), full) })
	}
}

// takeGuardNotes returns the warnings of noteUnkept that no client showed yet.
func (m *manager) takeGuardNotes(name string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.byName[name]
	if e == nil {
		return nil
	}
	notes := e.guardNotes
	e.guardNotes = nil
	return notes
}

// sendGuardAlert sends the event of an alert.
func (m *manager) sendGuardAlert(ref guardstore.Sandbox, kind string, rec guardstore.Alert, details map[string]string) {
	details = maps.Clone(details)
	if details == nil {
		details = map[string]string{}
	}
	details["sandbox"] = ref.Name
	if rec.ID != "" {
		details["alert_id"] = rec.ID
	}
	if rec.Writer != "" {
		details["writer"] = rec.Writer
	}
	msg := rec.Message
	if h := guardHint(&rec); h != "" {
		msg += " " + h
	}
	m.log.Warn("workspace guard alert", "sandbox", ref.Name, "kind", kind, "message", msg)
	m.alert(ref.Name, kind, msg, details)
}

func guardError(err error, id string) error {
	if errors.Is(err, guardstore.ErrNotFound) {
		return newError(CodeNotFound, "List the alerts: sandpit guard ls", "there is no guard alert %s", quoteKey(id))
	}
	return err
}

// listGuardAlerts returns the alerts, the newest first. key selects a sandbox;
// the alerts of a removed sandbox have its old name or ID.
func (m *manager) listGuardAlerts(key string, closed bool) ([]GuardAlert, error) {
	id, name := "", ""
	if key != "" {
		if e, xerr := m.lookup(key); xerr == nil {
			sb, _ := m.snapshot(e)
			id = sb.ID
		} else {
			name = key
		}
	}
	list := m.guards.List(id, closed)
	if name != "" {
		list = slices.DeleteFunc(list, func(a guardstore.Alert) bool { return a.Sandbox != name && a.SandboxID != name })
		if len(list) == 0 {
			_, xerr := m.lookup(key)
			return nil, xerr
		}
	}
	slices.Reverse(list)
	out := make([]GuardAlert, 0, len(list))
	for _, a := range list {
		out = append(out, m.guardAlertInfo(a))
	}
	return out, nil
}

// GuardChange is an alert with its change.
type GuardChange struct {
	GuardAlert
	// Diff is a unified diff: of a file that is still there, from the start of
	// the session to the alert; else the text that Sandpit took away, as new
	// lines. It is empty when Sandpit has no text. The text is untrusted.
	Diff string
}

func (m *manager) guardChange(id string) (*GuardChange, error) {
	a, c, err := m.guards.Contents(id)
	if err != nil && a.ID == "" {
		return nil, guardError(err, id)
	}
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot read the copy of the guard alert %s: %s", a.ID, cleanText(err.Error(), maxErrText))
	}
	out := &GuardChange{GuardAlert: m.guardAlertInfo(a)}
	old, now := copyText(a.Old, c.Old), copyText(a.New, c.New)
	if a.New == nil {
		old, now = nil, old
	}
	out.Diff = strings.ToValidUTF8(string(review.TextDiff(a.Path, a.Path, old, now, maxGuardDiff)), "\ufffd")
	return out, nil
}

// copyText returns the text of a copy for a diff. Nil means that there was no
// file.
func copyText(c *guardstore.Copy, content []byte) []byte {
	switch {
	case c == nil || c.Missing:
		return nil
	case c.Symlink():
		return []byte("a symbolic link to " + c.Target + "\n")
	case c.Partial:
		return fmt.Appendf(nil, "a file of %d bytes, which is too large for a copy (SHA-256 %s)\n", c.Size, c.SHA256)
	case content == nil:
		return []byte{}
	}
	return content
}

// acceptGuardAlert closes an alert: the user accepts the files as they are
// now.
func (m *manager) acceptGuardAlert(id string) (*GuardAlert, error) {
	a, err := m.guards.Update(id, func(a *guardstore.Alert) {
		if a.State == guardstore.StateOpen {
			a.State, a.Seen = guardstore.StateAccepted, true
		}
	})
	if err != nil {
		return nil, guardError(err, id)
	}
	m.guardHasRoom(a.SandboxID)
	out := m.guardAlertInfo(a)
	return &out, nil
}

func (m *manager) removeGuardAlert(id string) error {
	a, err := m.guards.Get(id)
	if err == nil {
		err = m.guards.Remove(id)
	}
	if err != nil {
		return guardError(err, id)
	}
	m.guardHasRoom(a.SandboxID)
	return nil
}

// restoreGuardAlert puts the copy of an alert back, and makes the guards of
// all sandboxes trust it.
func (m *manager) restoreGuardAlert(ctx context.Context, id string) (*GuardAlert, error) {
	// One restore at a time: restoreGit holds the guards of all sandboxes.
	m.guardMu.Lock()
	defer m.guardMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a, c, err := m.guards.Contents(id)
	if err != nil {
		return nil, guardError(err, id)
	}
	if !restorable(&a) {
		if a.State == guardstore.StateRestored {
			return nil, newError(CodeConflict, "", "the copy of the guard alert %s is already back", a.ID)
		}
		hint := "Close the alert: sandpit guard accept " + a.ID
		if a.Moved != "" {
			hint = "Examine " + cleanText(a.Moved, maxAlertText) + ", and move it back by hand."
			if a.Key != "" {
				hint = "Examine the value in " + cleanText(a.Moved, maxAlertText) + ", and set it again with git config."
			}
		}
		return nil, newError(CodeConflict, hint, "Sandpit has no copy for the guard alert %s", a.ID)
	}
	if a.Kind == events.AlertHostFile {
		err = m.restoreHostFile(&a, c)
	} else {
		err = m.restoreGit(&a, c)
	}
	if err != nil {
		return nil, newError(CodeConflict, "Examine the file, and try again: sandpit guard restore "+a.ID,
			"cannot put %s back: %s", quoteKey(a.Path), cleanText(err.Error(), maxErrText))
	}
	m.log.Info("put a file back that a workspace guard removed", "alert", a.ID, "sandbox", a.Sandbox, "path", a.Path, "key", a.Key)
	a, err = m.guards.Update(id, func(a *guardstore.Alert) { a.State, a.Seen = guardstore.StateRestored, true })
	if err != nil {
		return nil, guardError(err, id)
	}
	m.guardHasRoom(a.SandboxID)
	out := m.guardAlertInfo(a)
	return &out, nil
}

// keepReplaced returns the function that keeps a copy of the file that a
// restore replaces. The alert is closed: the user knows it.
func (m *manager) keepReplaced(a *guardstore.Alert) func(*workspace.TakenFile) error {
	ref := guardstore.Sandbox{ID: a.SandboxID, Name: a.Sandbox}
	return func(t *workspace.TakenFile) error {
		r := takenAlert(t)
		r.State, r.Action = guardstore.StateAccepted, GuardReplaced
		what := "the Git hook " + r.Path
		if t.Key != "" {
			what = fmt.Sprintf("the value of %s in %s", t.Key, r.Path)
		}
		r.Message = cleanText(fmt.Sprintf("The restore of the alert %s replaced %s.", a.ID, what), maxAlertText)
		got, err := m.guards.Keep(ref, r, guardstore.Contents{Old: t.Content})
		if err == nil {
			t.ID, t.Copy = got.ID, m.guards.CopyPath(got)
		}
		return err
	}
}

// restoreGit writes a hook or config values back. It stops the checks of all
// Git guards while it writes: a repository can be the workspace of more than
// one sandbox, and each guard must trust the file before its next check.
func (m *manager) restoreGit(a *guardstore.Alert, c guardstore.Contents) error {
	t := workspace.TakenFile{GitDir: a.GitDir, File: a.File, Key: a.Key, Mode: fs.FileMode(a.Old.Mode), Target: a.Old.Target, Content: c.Old, Size: a.Old.Size, UID: -1}
	type target struct {
		sb    *Sandbox
		guard *workspace.GitGuard
	}
	var ts []target
	m.mu.Lock()
	for _, e := range m.byID {
		if e.gone {
			continue
		}
		x := target{sb: cloneSandbox(e.sb)}
		if e.rt != nil && e.rt.guard != nil {
			x.guard = e.rt.guard.g
		}
		ts = append(ts, x)
	}
	m.mu.Unlock()
	var roots []string
	for _, x := range ts {
		for _, mt := range x.sb.Mounts {
			if !mt.ReadOnly && !slices.Contains(roots, mt.Source) {
				if fi, err := os.Stat(mt.Source); err == nil && fi.IsDir() {
					roots = append(roots, mt.Source)
				}
			}
		}
	}
	var err error
	write := func() {
		if _, err = workspace.PutBack(t, roots, m.keepReplaced(a)); err != nil {
			return
		}
		for _, x := range ts {
			trusted := x.guard != nil && x.guard.Trust(t)
			m.trustBaseline(x.sb, t, trusted)
		}
	}
	for _, x := range ts {
		if x.guard != nil {
			next := write
			write = func() { x.guard.Hold(next) }
		}
	}
	write()
	return err
}

// checkSandboxGuards checks the hooks, the Git config and the host files of a
// sandbox now, and returns the open alerts that no client showed yet. The next
// call does not return them again. After it, the user can run Git on the host:
// for example, "sandpit run --prompt TASK && git commit" must not run a hook
// that the agent added at its end.
func (m *manager) checkSandboxGuards(ctx context.Context, key string) ([]GuardAlert, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	m.mu.Lock()
	var git *workspace.GitGuard
	if e.rt != nil && e.rt.guard != nil {
		git = e.rt.guard.g
	}
	m.mu.Unlock()
	if git != nil {
		git.CheckNow(ctx)
	}
	m.checkHostFiles(ctx, e)
	sb, _ := m.snapshot(e)
	out := []GuardAlert{}
	for _, a := range m.guards.TakeUnseen(sb.ID) {
		out = append(out, m.guardAlertInfo(a))
	}
	for _, w := range m.takeGuardNotes(sb.Name) {
		// These have no ID, because they are not in the store.
		out = append(out, GuardAlert{Alert: guardstore.Alert{SandboxID: sb.ID, Sandbox: sb.Name, Kind: events.AlertGitConfig,
			Action: GuardFound, State: guardstore.StateOpen, Message: w, Count: 1, FirstAt: time.Now().UTC(), LastAt: time.Now().UTC()}})
	}
	return out, nil
}

// guardWarnings returns the texts of the alerts that no client showed yet, for
// the remove of a sandbox: after it, no client can ask for the new ones.
func (m *manager) guardWarnings(sb *Sandbox) []string {
	const limit = 5
	var out []string
	list := m.guards.TakeUnseen(sb.ID)
	for i, a := range list {
		if i == limit {
			out = append(out, fmt.Sprintf("%d more alerts of the workspace guards. To see them, run: sandpit guard ls %s", len(list)-limit, sb.Name))
			break
		}
		out = append(out, strings.TrimSpace(a.Message+" "+guardHint(&a)))
	}
	return append(out, m.takeGuardNotes(sb.Name)...)
}

// subIDs reads the subordinate IDs of the user one time.
func (m *manager) subIDs() (userns.Plan, error) {
	m.subIDOnce.Do(func() { m.subIDPlan, m.subIDErr = userns.NewPlan() })
	return m.subIDPlan, m.subIDErr
}
