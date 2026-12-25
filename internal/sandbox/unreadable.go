package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
)

// A sandbox whose state file the manager cannot read, for example because
// a newer Sandpit version wrote it, or because a disk error damaged it.
//
// The manager lists such a sandbox in the state StateError with the marker
// RepairStateFile and the reason, so that the user sees it and can act. It
// never writes the state file: a newer version, or a person, can still
// read it. The only operation is a forced remove (removeUnreadable). The
// helper of the sandbox can still run. It keeps running, with no network,
// until that remove.

// errNoStateFile is the reason for a folder with no state file whose
// helper runs.
var errNoStateFile = errors.New("the state file is missing, but the sandbox runs")

// errStateUnreadable refuses a change of the state of such a sandbox.
var errStateUnreadable = errors.New("the daemon cannot read the state file, so it does not change it")

// looseState has the fields of a state file that help the user to know a
// sandbox. The decoder fills the fields that it can read.
type looseState struct {
	Sandbox struct {
		Name      string      `json:"name"`
		Agent     string      `json:"agent"`
		Workspace string      `json:"workspace"`
		Mode      Mode        `json:"mode"`
		Backend   string      `json:"backend"`
		Template  TemplateRef `json:"template"`
		CreatedAt time.Time   `json:"created_at"`
	} `json:"sandbox"`
}

// unreadableSandbox returns the sandbox of the state file in dir that
// parseState refuses with cause. Its name is the ID when the file has no
// valid name.
func unreadableSandbox(dir, id string, cause error) *Sandbox {
	sb := &Sandbox{
		ID:     id,
		Name:   id,
		Mode:   ModeMountless,
		State:  StateError,
		Error:  "the daemon cannot read the state file of the sandbox: " + cleanText(cause.Error(), maxErrText),
		Repair: RepairStateFile,
		Mounts: []backend.Mount{},
	}
	file := filepath.Join(dir, stateFileName)
	if fi, err := os.Stat(file); err == nil {
		sb.CreatedAt = fi.ModTime().UTC()
	} else if fi, err := os.Stat(dir); err == nil {
		sb.CreatedAt = fi.ModTime().UTC()
	}
	f, err := os.Open(file)
	if err != nil {
		return sb
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStateFile))
	if err != nil {
		return sb
	}
	var l looseState
	// The error is cause, or a part of it.
	_ = json.Unmarshal(data, &l)
	s := &l.Sandbox
	if validateName(s.Name) == nil {
		sb.Name = s.Name
	}
	sb.Agent = cleanText(s.Agent, maxNameLen)
	sb.Backend = cleanText(s.Backend, maxNameLen)
	if isHostAbsClean(s.Workspace) {
		sb.Workspace = s.Workspace
	}
	if slices.Contains([]Mode{ModeDirect, ModeMountless, ModeClone, ModeReview}, s.Mode) {
		sb.Mode = s.Mode
	}
	sb.Template = TemplateRef{Ref: cleanText(s.Template.Ref, 256), Digest: cleanText(s.Template.Digest, 256)}
	if !s.CreatedAt.IsZero() {
		sb.CreatedAt = s.CreatedAt
	}
	return sb
}

// addUnreadable adds the sandbox of the folder id, whose state file the
// manager cannot read because of cause.
func (m *manager) addUnreadable(id string, cause error) {
	sb := unreadableSandbox(m.paths.SandboxDataDir(id), id, cause)
	m.log.Warn("cannot read a sandbox state file; the sandbox gets the state error", "id", id, "name", sb.Name, "err", cleanText(cause.Error(), maxErrText))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byID[id] != nil {
		return
	}
	if m.byName[sb.Name] != nil {
		// The policy rules and the secrets of the name belong to the
		// other sandbox.
		sb.Name = id
	}
	e := newEntry(sb, agentState{})
	m.byID[id] = e
	m.byName[sb.Name] = e
}

// removeUnreadable is doRemove for a sandbox whose state file the manager
// cannot read. The caller holds the operation lock of e.
func (m *manager) removeUnreadable(ctx context.Context, e *entry, sb *Sandbox) error {
	m.setState(e, StateRemoving, "")
	fail := func(format string, args ...any) error {
		xerr := newError(CodeInternal, "Try again: sandpit rm -f "+sb.ID, format, args...)
		m.setState(e, StateError, xerr.Message)
		return xerr
	}
	// The file does not always tell the backend.
	drvs := m.drivers
	if d := m.drivers[sb.Backend]; d != nil {
		drvs = map[string]backend.Driver{sb.Backend: d}
	}
	for name, d := range drvs {
		st, err := d.Status(ctx, sb.ID)
		if err != nil {
			m.log.Warn("cannot get the status of a sandbox", "sandbox", sb.Name, "backend", name, "err", err)
			continue
		}
		if st.State != backend.StateRunning {
			continue
		}
		if err := d.Stop(ctx, sb.ID, removeStopTimeout); err != nil {
			return fail("cannot stop sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
	// The scope of the name, or of the ID, which nobody else uses.
	if m.pol != nil {
		if err := errors.Join(m.pol.RemoveScope(sb.Name), m.pol.ForgetSandbox(sb.Name)); err != nil {
			return fail("cannot remove the policy rules of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
	m.forgetOAuth(sb.Name)
	if err := m.removeSecrets(sb.Name); err != nil {
		return fail("cannot remove the secrets of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	for name, d := range drvs {
		if err := d.Remove(ctx, sb.ID); err != nil {
			if len(drvs) == 1 {
				return fail("cannot remove the disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
			}
			m.log.Warn("cannot remove a sandbox folder", "id", sb.ID, "backend", name, "err", err)
		}
	}
	for _, d := range []string{m.paths.SandboxDataDir(sb.ID), m.paths.SandboxRuntimeDir(sb.ID)} {
		if err := os.RemoveAll(d); err != nil {
			return fail("cannot remove the folder %s: %s", d, cleanText(err.Error(), maxErrText))
		}
	}
	m.gw.Forget(sb.ID)
	m.mu.Lock()
	e.gone = true
	delete(m.byID, sb.ID)
	if m.byName[sb.Name] == e {
		delete(m.byName, sb.Name)
	}
	m.mu.Unlock()
	m.publishState(sb.ID, sb.Name, stateRemoved, "")
	// The template of the sandbox was perhaps not known.
	m.goBackground(m.pruneTemplates)
	return nil
}
