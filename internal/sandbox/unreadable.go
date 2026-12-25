package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/secrets"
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

// looseSandbox has the fields of a state file that help the user to know a
// sandbox.
type looseSandbox struct {
	Name      string      `json:"name"`
	Agent     string      `json:"agent"`
	Workspace string      `json:"workspace"`
	Mode      Mode        `json:"mode"`
	Backend   string      `json:"backend"`
	Template  TemplateRef `json:"template"`
	CreatedAt time.Time   `json:"created_at"`
}

// stateNameLine is the line with the name of the sandbox in a state file
// that encodeState made. No other name has this indentation.
var stateNameLine = regexp.MustCompile(`(?m)^    "name": "([^"\\\n]*)",?\r?$`)

// readLoose returns the fields of a state file that it can read. A field
// with another type stays empty. When the file is damaged or cut, readLoose
// uses the fields before the damage, and it finds the name also after the
// damage: the policy rules and the secrets of the sandbox have that name.
func readLoose(data []byte) looseSandbox {
	var f struct {
		Sandbox looseSandbox `json:"sandbox"`
	}
	var serr *json.SyntaxError
	if err := json.Unmarshal(data, &f); !errors.As(err, &serr) {
		return f.Sandbox
	}
	var out looseSandbox
	d := json.NewDecoder(bytes.NewReader(data))
	for key := range objectKeys(d) {
		var v json.RawMessage
		if key != "sandbox" {
			if d.Decode(&v) != nil {
				break
			}
			continue
		}
		fields := map[string]json.RawMessage{}
		for key := range objectKeys(d) {
			if d.Decode(&v) != nil {
				break
			}
			fields[key] = slices.Clone(v)
		}
		if b, err := json.Marshal(fields); err == nil {
			_ = json.Unmarshal(b, &out)
		}
		break
	}
	// The damage can be in the digest too. With no digest, the manager
	// keeps all templates.
	out.Template.Digest = ""
	if validateName(out.Name) != nil {
		if g := stateNameLine.FindSubmatch(data); g != nil {
			out.Name = string(g[1])
		}
	}
	return out
}

// objectKeys reads the start of a JSON object from d, then each key. The
// loop body reads the value of the key. The loop ends at the end of the
// object or at an error.
func objectKeys(d *json.Decoder) iter.Seq[string] {
	return func(yield func(string) bool) {
		if t, err := d.Token(); err != nil || t != json.Delim('{') {
			return
		}
		for d.More() {
			t, err := d.Token()
			key, ok := t.(string)
			if err != nil || !ok || !yield(key) {
				return
			}
		}
	}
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
	s := readLoose(data)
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
// cannot read. It returns the warnings of a remove that succeeds. The caller
// holds the operation lock of e.
func (m *manager) removeUnreadable(ctx context.Context, e *entry, sb *Sandbox) ([]string, error) {
	m.setState(e, StateRemoving, "")
	fail := func(format string, args ...any) ([]string, error) {
		xerr := newError(CodeInternal, "Try again: sandpit rm -f "+sb.ID, format, args...)
		m.setState(e, StateError, xerr.Message)
		return nil, xerr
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
			if xerr := lockedError(sb.Name, err); xerr != nil {
				m.setState(e, StateError, xerr.Message)
				return nil, xerr
			}
			if len(drvs) == 1 {
				return fail("cannot remove the disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
			}
			m.log.Warn("cannot remove a sandbox folder", "id", sb.ID, "backend", name, "err", err)
		}
	}
	if err := m.logBook(e).remove(); err != nil {
		m.log.Warn("cannot remove the logs of a sandbox", "sandbox", sb.Name, "err", err)
	}
	if err := m.removeSandboxCheckpoints(sb.ID, sb.Backend); err != nil {
		return fail("cannot remove the checkpoints of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	// The data folder goes last: it tells the next daemon what to remove.
	for _, d := range []string{m.paths.SandboxRuntimeDir(sb.ID), m.paths.SandboxDataDir(sb.ID)} {
		if err := os.RemoveAll(d); err != nil {
			return fail("cannot remove the folder %s: %s", d, cleanText(err.Error(), maxErrText))
		}
	}
	m.gw.Forget(sb.ID)
	m.guards.SandboxRemoved(sb.ID)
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
	if sb.Name != sb.ID {
		return nil, nil
	}
	return m.lostScopesWarning(sb.ID), nil
}

// maxLostScopes limits the names in the warning of lostScopesWarning.
const maxLostScopes = 10

// lostScopesWarning returns a warning after the remove of the sandbox id,
// whose name the manager does not know, or nil. Its rules and secrets are
// perhaps in one of the scopes that belong to no sandbox. A new sandbox with
// that name would get them, so the user must decide.
func (m *manager) lostScopesWarning(id string) []string {
	scopes := map[string]bool{}
	if m.pol != nil {
		for _, r := range m.pol.Rules("", false) {
			scopes[r.Sandbox] = true
		}
	}
	if m.custom != nil {
		for _, c := range m.custom.List() {
			scopes[secrets.ScopeSandbox(c.Scope)] = true
		}
	}
	if m.sec != nil {
		list, err := m.sec.List()
		if err != nil {
			m.log.Warn("cannot list the secrets after the remove of a sandbox with an unknown name", "id", id, "err", cleanText(err.Error(), maxErrText))
		}
		for _, en := range list {
			scopes[secrets.ScopeSandbox(en.Scope)] = true
		}
	}
	// The rules for all sandboxes, and the secrets of no sandbox: the global
	// secrets, the secrets of the daemon and the accounts.
	delete(scopes, "")
	m.mu.Lock()
	for name := range m.byName {
		delete(scopes, name)
	}
	m.mu.Unlock()
	if len(scopes) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(scopes))
	for i, n := range names {
		names[i] = cleanText(n, maxNameLen)
	}
	list := strings.Join(names[:min(len(names), maxLostScopes)], ", ")
	if n := len(names) - maxLostScopes; n > 0 {
		list += fmt.Sprintf(" and %d more", n)
	}
	return []string{"The daemon could not read the name of sandbox " + id + ", so it did not remove the policy rules and the secrets of that name. " +
		"These names have rules or secrets, but no sandbox: " + list + ". A new sandbox with such a name gets them. " +
		"To remove them, run: sandpit policy rm --sandbox NAME, and: sandpit secret rm SECRET --sandbox NAME"}
}
