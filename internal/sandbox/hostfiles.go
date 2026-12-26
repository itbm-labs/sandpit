package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guardstore"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The check of the host files. Some files of a workspace run programs on the
// host when the user opens the folder or uses a tool in it, for example
// .vscode/tasks.json (workspace.ScanHostFiles has the list). The agent writes
// to the workspace directly, so the manager keeps the files of the cold start
// in the data folder of the sandbox, and compares them at the end of an agent
// session, at a stop, and when a client reads the sandbox. There is no watch
// and no loop: one check reads about 100 names.
//
// The manager does not change these files: the user can want the change. It
// sends one alert for each file, which stays open until the user accepts it or
// puts the file back.

const (
	// hostBaselineFile is the baseline file in the data folder.
	hostBaselineFile = "hostfiles.json"
	// maxHostBaseline limits the baseline file that the manager reads.
	maxHostBaseline = 256 << 20
	// hostCheckInterval is the time between two checks for clients that only
	// read the sandbox.
	hostCheckInterval = 10 * time.Second
	// maxHostAlerts limits the new alerts of one check.
	maxHostAlerts = 20
)

type hostBaseline struct {
	Version int `json:"version"`
	// At is the time of the cold start.
	At time.Time `json:"at"`
	// Roots are the folders that the sandbox can write.
	Roots []hostRootBaseline `json:"roots"`
}

type hostRootBaseline struct {
	Path string `json:"path"`
	// Skip are the shadow folders, and HookDirs the folders of core.hooksPath,
	// as paths in Path with "/".
	Skip     []string                       `json:"skip,omitempty"`
	HookDirs []string                       `json:"hook_dirs,omitempty"`
	Files    map[string]*workspace.HostFile `json:"files"`
}

func (m *manager) hostBaselinePath(id string) string {
	return filepath.Join(m.paths.SandboxDataDir(id), hostBaselineFile)
}

func readHostBaseline(file string) (*hostBaseline, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxHostBaseline+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxHostBaseline {
		return nil, errors.New("the baseline file is too large")
	}
	var b hostBaseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("bad baseline file: %w", err)
	}
	if b.Version != 1 {
		return nil, fmt.Errorf("baseline version %d is not supported", b.Version)
	}
	return &b, nil
}

// startHostFiles writes the baseline of a cold start. A baseline of an earlier
// session that did not end with a check is compared first. The caller holds the
// operation lock.
func (m *manager) startHostFiles(e *entry, gs guardSet) {
	sb, _ := m.snapshot(e)
	file := m.hostBaselinePath(sb.ID)
	m.endHostFiles(e)
	if len(gs.roots) == 0 || !m.settings().GuardHostFiles() {
		return
	}
	b := hostBaseline{Version: 1, At: time.Now().UTC()}
	for _, r := range gs.roots {
		rb := hostRootBaseline{Path: r, HookDirs: workspace.HookDirs(r, gs.all())}
		for _, s := range gs.skip {
			if rel, err := filepath.Rel(r, s); err == nil && filepath.IsLocal(rel) {
				rb.Skip = append(rb.Skip, filepath.ToSlash(rel))
			}
		}
		var err error
		if rb.Files, err = workspace.ScanHostFiles(r, rb.Skip, rb.HookDirs); err != nil {
			m.log.Warn("cannot read the files of a workspace that run on the host", "sandbox", sb.Name, "folder", r, "err", err)
			continue
		}
		b.Roots = append(b.Roots, rb)
	}
	data, err := json.Marshal(b)
	if err == nil {
		err = writeFileAtomic(file, data)
	}
	if err != nil {
		m.log.Warn("cannot write the list of the host files of a sandbox", "sandbox", sb.Name, "err", err)
	}
}

// endHostFiles makes the last check of a session, and removes the baseline: a
// change after the stop is not from the sandbox.
func (m *manager) endHostFiles(e *entry) {
	e.hostMu.Lock()
	defer e.hostMu.Unlock()
	sb, _ := m.snapshot(e)
	m.compareHostFiles(sb)
	if err := os.Remove(m.hostBaselinePath(sb.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Warn("cannot remove the list of the host files of a sandbox", "sandbox", sb.Name, "err", err)
	}
}

// checkHostFiles compares the host files of a sandbox now.
func (m *manager) checkHostFiles(ctx context.Context, e *entry) {
	if ctx.Err() != nil {
		return
	}
	e.hostMu.Lock()
	defer e.hostMu.Unlock()
	sb, _ := m.snapshot(e)
	m.compareHostFiles(sb)
	e.hostChecked = time.Now()
}

// refreshHostFiles is checkHostFiles for a client that reads the sandbox: it
// does nothing when the last check is not old, or while another one runs.
func (m *manager) refreshHostFiles(e *entry, sb *Sandbox) {
	if sb.State != StateRunning || !e.hostMu.TryLock() {
		return
	}
	defer e.hostMu.Unlock()
	if time.Since(e.hostChecked) < hostCheckInterval {
		return
	}
	m.compareHostFiles(sb)
	e.hostChecked = time.Now()
}

// compareHostFiles compares the host files with the baseline, and changes the
// alerts of the sandbox. The caller holds hostMu of the entry.
func (m *manager) compareHostFiles(sb *Sandbox) {
	if !m.settings().GuardHostFiles() {
		return
	}
	b, err := readHostBaseline(m.hostBaselinePath(sb.ID))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot read the list of the host files of a sandbox", "sandbox", sb.Name, "err", err)
		}
		return
	}
	// The last alert of each file. An open alert keeps the first content, so
	// that more changes of a file are one alert. After an accept, the accepted
	// content counts.
	last := map[string]guardstore.Alert{}
	for _, a := range m.guards.List(sb.ID, true) {
		if a.Kind == events.AlertHostFile && a.Action == GuardFound {
			last[a.Path] = a
		}
	}
	sent := 0
	for _, r := range b.Roots {
		now, err := workspace.ScanHostFiles(r.Path, r.Skip, r.HookDirs)
		if err != nil {
			// The folder is gone, or the user cannot read it.
			m.log.Warn("cannot read the files of a workspace that run on the host", "sandbox", sb.Name, "folder", r.Path, "err", err)
			continue
		}
		paths := slices.Collect(maps.Keys(now))
		for _, a := range last {
			// A file with an open alert that is gone.
			if a.State == guardstore.StateOpen && a.Root == r.Path && now[a.File] == nil {
				paths = append(paths, a.File)
			}
		}
		slices.Sort(paths)
		for _, p := range paths {
			full := filepath.Join(r.Path, filepath.FromSlash(p))
			old := r.Files[p]
			prev, seen := last[full]
			switch {
			case seen && prev.State == guardstore.StateOpen:
				old = m.alertFile(prev, true)
			case seen && prev.State == guardstore.StateAccepted && !prev.LastAt.Before(b.At):
				old = m.alertFile(prev, false)
			}
			open := seen && prev.State == guardstore.StateOpen
			c := workspace.CompareHostFile(p, old, now[p])
			if c == nil {
				if open {
					// The change is gone.
					_ = m.guards.Remove(prev.ID)
				}
				continue
			}
			if open && prev.New != nil && prev.New.SHA256 == now[p].SHA256 {
				continue
			}
			if open {
				_ = m.guards.Remove(prev.ID)
			}
			if sent++; sent > maxHostAlerts {
				continue
			}
			m.hostFileAlert(sb, r.Path, p, c, old, now[p])
		}
	}
	if sent > maxHostAlerts {
		m.log.Warn("too many files of a workspace that run on the host changed; the manager sends no alert for the others", "sandbox", sb.Name, "files", sent-maxHostAlerts)
	}
}

// alertFile returns a copy of an alert as a HostFile, or nil when there was no
// file.
func (m *manager) alertFile(a guardstore.Alert, old bool) *workspace.HostFile {
	_, c, err := m.guards.Contents(a.ID)
	if err != nil {
		return nil
	}
	if old {
		return hostFileOf(a.Old, c.Old)
	}
	return hostFileOf(a.New, c.New)
}

func hostFileOf(c *guardstore.Copy, content []byte) *workspace.HostFile {
	if c == nil || c.Missing {
		return nil
	}
	return &workspace.HostFile{Mode: fs.FileMode(c.Mode), Size: c.Size, SHA256: c.SHA256, Target: c.Target, Content: content, Partial: c.Partial, UID: -1}
}

func hostCopy(f *workspace.HostFile) (*guardstore.Copy, []byte) {
	if f == nil {
		return &guardstore.Copy{Missing: true}, nil
	}
	c := &guardstore.Copy{Mode: uint32(f.Mode), Size: f.Size, SHA256: f.SHA256, Target: f.Target, Partial: f.Partial}
	return c, f.Content
}

// hostFileAlert keeps and sends the alert for one file.
func (m *manager) hostFileAlert(sb *Sandbox, root, p string, c *workspace.HostChange, old, now *workspace.HostFile) {
	full := filepath.Join(root, filepath.FromSlash(p))
	what := "was added"
	if old != nil {
		what = "changed"
	}
	msg := fmt.Sprintf("%s %s while sandbox %s ran", full, what, sb.Name)
	if len(c.Parts) > 0 {
		msg += " (" + strings.Join(c.Parts, ", ") + ")"
	}
	msg += ". " + c.Use + " Examine it before you use it on the host."
	a := guardstore.Alert{Kind: events.AlertHostFile, Action: GuardFound, Path: full, Root: root, File: p, Details: c.Parts,
		Writer: m.fileWriter(sb.Backend, now.UID)}
	a.Message = cleanText(msg, maxAlertText) + writerText(a.Writer)
	var cs guardstore.Contents
	a.Old, cs.Old = hostCopy(old)
	a.New, cs.New = hostCopy(now)
	ref := storeRef(sb)
	rec, err := m.guards.Keep(ref, a, cs)
	if err != nil {
		// Too many alerts: the event and a warning of the sandbox tell it.
		m.log.Warn("cannot keep an alert for a file that runs on the host", "sandbox", sb.Name, "err", err)
		a.Old, a.New = nil, nil
		rec = a
		m.noteUnkept(sb.Name, &rec, err)
	}
	details := map[string]string{"path": cleanText(full, maxAlertText), "action": GuardFound}
	if len(c.Parts) > 0 {
		details["parts"] = cleanText(strings.Join(c.Parts, ", "), maxErrText)
	}
	m.sendGuardAlert(ref, events.AlertHostFile, rec, details)
}

// restoreHostFile writes the file of an alert as it was at the start of the
// session. The content that it replaces stays as a copy.
func (m *manager) restoreHostFile(a *guardstore.Alert, c guardstore.Contents) error {
	return workspace.PutBackHostFile(a.Root, a.File, hostFileOf(a.Old, c.Old), func(now *workspace.HostFile) error {
		r := guardstore.Alert{Kind: a.Kind, Action: GuardReplaced, Path: a.Path, Root: a.Root, File: a.File, State: guardstore.StateAccepted,
			Message: cleanText(fmt.Sprintf("The restore of the alert %s replaced %s.", a.ID, a.Path), maxAlertText)}
		var cs guardstore.Contents
		r.Old, cs.Old = hostCopy(now)
		_, err := m.guards.Keep(guardstore.Sandbox{ID: a.SandboxID, Name: a.Sandbox}, r, cs)
		return err
	})
}
