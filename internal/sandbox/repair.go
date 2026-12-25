package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// The repair marker of a sandbox.
//
// An operation can stop half way: it fails, or the daemon or the computer
// stops. Some operations leave a sandbox that must not start: its create
// did not end, its root disk is gone, or a part of its data is gone. Such
// an operation writes the marker Sandbox.Repair to the state file before
// its first step that the manager cannot take back, and removes it at its
// end. So the marker is there after each kind of stop, and a start refuses
// the sandbox (checkRepair).
//
// In the state StateCreating, or while an operation runs, the marker only
// tells what a stop at this time would leave. The manager gives a sandbox
// with a marker the state StateError when it loads it.

// Repair tells what a sandbox needs before it can start.
type Repair string

// Repairs. The empty value means that the sandbox needs none.
const (
	// RepairCreate: the create did not end. The next create for the same
	// agent and workspace, or with the same name, makes the sandbox
	// complete with the settings of that request (runRepair).
	RepairCreate Repair = "create"
	// RepairRecreate: the root disk of a sandbox with kits is not
	// complete. A recreate makes it again.
	RepairRecreate Repair = "recreate"
	// RepairRemove: a remove deleted a part of the sandbox. Only another
	// remove is possible.
	RepairRemove Repair = "remove"
	// RepairStateFile: the manager cannot read the state file. A forced
	// remove is possible (unreadable.go).
	RepairStateFile Repair = "state-file"
)

var knownRepairs = map[Repair]bool{
	"": true, RepairCreate: true, RepairRecreate: true, RepairRemove: true,
}

// stoppedText is the error text of a sandbox that a stop of the daemon left
// with the marker r. Clients that do not know the markers show only this
// text, so it tells what to do.
func stoppedText(r Repair) string {
	switch r {
	case RepairCreate:
		return "the daemon stopped before the create finished; create the sandbox again, or remove it"
	case RepairRecreate:
		return "the daemon stopped before the recreate finished; recreate the sandbox again"
	}
	return "the daemon stopped before the remove finished; remove the sandbox again"
}

// checkRepair refuses to start, restart, save, move or change a sandbox that
// needs a repair. The error tells the user how to repair it.
func checkRepair(sb *Sandbox) *Error {
	switch sb.Repair {
	case "":
		return nil
	case RepairCreate:
		return newError(CodeConflict, "Run the command that made the sandbox again, or remove the sandbox: sandpit rm "+sb.Name,
			"sandbox %s is not complete, because its create did not end", sb.Name)
	case RepairRecreate:
		return newError(CodeConflict, "Run the recreate again: sandpit recreate "+sb.Name,
			"sandbox %s has no complete root disk, because its recreate did not end", sb.Name)
	case RepairStateFile:
		return newError(CodeConflict, "Correct the state file and restart the daemon, or remove the sandbox: sandpit rm -f "+sb.ID,
			"sandbox %s cannot start: %s", sb.Name, sb.Error)
	}
	return newError(CodeConflict, "Remove it: sandpit rm -f "+sb.Name,
		"a part of the data of sandbox %s is gone, because its remove did not end", sb.Name)
}

// setBroken gives the sandbox the state StateError with the message msg
// and the marker r.
func (m *manager) setBroken(e *entry, r Repair, msg string) {
	m.update(e, func(sb *Sandbox) {
		sb.State, sb.Error, sb.Repair = StateError, msg, r
	})
}

// markRecreate writes the marker RepairRecreate to the state file. When the
// write fails, the sandbox keeps no marker.
func (m *manager) markRecreate(e *entry) error {
	m.mu.Lock()
	old := e.sb.Repair
	e.sb.Repair = RepairRecreate
	m.mu.Unlock()
	err := m.save(e)
	if err != nil {
		m.mu.Lock()
		e.sb.Repair = old
		m.mu.Unlock()
	}
	return err
}

// dropMarker ends an operation that wrote a marker: the sandbox is complete
// and stopped. When the state file cannot be written, the sandbox keeps its
// state and its marker, and dropMarker returns an error. The operation must
// then fail: the next daemon finds the marker in the file, and does not know
// that the sandbox is complete. After an import, it removes the sandbox.
func (m *manager) dropMarker(e *entry) error {
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return nil
	}
	old := *e.sb
	e.sb.State, e.sb.Error, e.sb.StopReason, e.sb.Repair = StateStopped, "", "", ""
	e.sb.settle()
	id, name := e.sb.ID, e.sb.Name
	m.mu.Unlock()
	if err := m.save(e); err != nil {
		m.mu.Lock()
		e.sb.State, e.sb.Error, e.sb.StopReason, e.sb.Repair, e.sb.Pending = old.State, old.Error, old.StopReason, old.Repair, old.Pending
		e.sb.setSettings(old.currentSettings())
		m.mu.Unlock()
		return errStateWrite(name, err)
	}
	if old.State != StateStopped || old.Error != "" {
		m.publishState(id, name, string(StateStopped), "")
	}
	return nil
}

// errStateWrite is the error of an operation that failed because the state
// file of the sandbox name cannot be written.
func errStateWrite(name string, err error) *Error {
	return newError(CodeInternal, "Free some disk space, then try again.",
		"cannot write the state of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
}

// createDone ends the create of a sandbox whose disk is ready. The create
// fails when createDone returns an error (dropMarker).
func (m *manager) createDone(e *entry) error {
	if err := m.dropMarker(e); err != nil {
		return err
	}
	m.runHooks(hookCreate, e)
	return nil
}

// resumeStop finishes the stop of a sandbox that still runs after a restart
// of the manager and has the state stopping: the last manager stopped
// during the stop. The guest can have the shutdown request already, so the
// sandbox cannot go on to run. It keeps the reason of the stop. It runs in the
// background, as an operation.
func (m *manager) resumeStop(e *entry) {
	sb, _ := m.snapshot(e)
	if sb.State != StateStopping {
		return
	}
	m.log.Info("the stop of a sandbox did not finish; the manager finishes it", "sandbox", sb.Name)
	_, err := m.runOp(OpStop, sb.ID, sb.Name, func(ctx context.Context, _ string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		stopped := false
		if sb, _ := m.snapshot(e); sb.State == StateStopping {
			if err := m.doStopFor(ctx, e, defaultStopTimeout, sb.StopReason, sb.Error); err != nil {
				return nil, nil, err
			}
			stopped = true
		}
		sb, _ := m.snapshot(e)
		switch {
		case sb.StartAgain:
			// It gets the operation lock after this operation.
			m.startAgain(e)
		case stopped && sb.StopReason != StopReasonDiskLimit:
			// The end of a run removes a sandbox with AutoRemove. A stop
			// because of the disk limit never does (stopForDisk).
			m.autoRemoveLater(e)
			if xerr := m.checkGone(e); xerr != nil {
				return nil, nil, nil
			}
			sb, _ = m.snapshot(e)
		}
		return sb, nil, nil
	})
	if err != nil {
		m.log.Warn("cannot finish the stop of a sandbox", "sandbox", sb.Name, "err", err)
	}
}

// startAgain starts a sandbox that the last daemon stopped for an operation
// and did not start again (Sandbox.StartAgain). The manager tries one time:
// a start that ends the daemon must not run again at each start of the
// daemon. The restart policy (restart.go) asks for more tries, so the
// sandbox gets the mark KeepRunning.
func (m *manager) startAgain(e *entry) {
	sb, _ := m.snapshot(e)
	_, err := m.runOp(OpStart, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		if sb, _ := m.snapshot(e); !sb.StartAgain {
			// A start or a stop came first.
			return sb, nil, nil
		}
		m.update(e, func(s *Sandbox) { s.StartAgain, s.KeepRunning = false, true })
		m.log.Info("starting a sandbox that the last daemon stopped for an operation", "sandbox", sb.Name)
		err := m.doStart(ctx, e, opID)
		m.endStartAgain(e, err)
		if err != nil && m.ctx.Err() == nil {
			xerr := asError(err, CodeInternal)
			m.log.Warn("the sandbox did not start again", "sandbox", sb.Name, "err", xerr.Message)
			// No user waits for this operation, so the sandbox shows the
			// error also when the start failed before it changed the state.
			m.update(e, func(s *Sandbox) {
				if s.State == StateStopped {
					s.State, s.Error = StateError, xerr.Message
				}
			})
		}
		sb, _ := m.snapshot(e)
		return sb, nil, err
	})
	if err != nil {
		m.log.Debug("cannot start a sandbox again", "sandbox", sb.Name, "err", err)
	}
}

// endStartAgain ends an operation that stopped a sandbox and started it again.
// err is the error of the start, or nil. When the daemon stops, that can be
// the reason of the error. So the sandbox is then stopped and keeps the mark
// Sandbox.StartAgain, and the next daemon starts it. The caller holds the
// operation lock.
func (m *manager) endStartAgain(e *entry, err error) {
	if err == nil || m.ctx.Err() == nil {
		m.dropStartAgain(e)
		return
	}
	m.update(e, func(sb *Sandbox) {
		if sb.Repair == "" && (sb.State == StateStopped || sb.State == StateError) {
			sb.State, sb.Error, sb.StartAgain = StateStopped, "", true
		}
	})
}

// dropStartAgain clears the mark Sandbox.StartAgain.
func (m *manager) dropStartAgain(e *entry) {
	m.mu.Lock()
	set := e.sb.StartAgain
	m.mu.Unlock()
	if set {
		m.update(e, func(sb *Sandbox) { sb.StartAgain = false })
	}
}

// incompleteLocked tells if the create of e did not end, and no operation
// completes it now. The caller holds m.mu.
func (e *entry) incompleteLocked() bool {
	return e.sb.Repair == RepairCreate && e.sb.State == StateError
}

// runRepair completes the sandbox of e, whose create did not end: it
// removes what the first create made, and runs the create p again with the
// ID and the name of the sandbox. sb is the sandbox of the new request.
// add are the parts of the request that runReuse also uses: runRepair adds the
// ports and the network rules that the sandbox does not have. When the create fails, the
// sandbox goes, as for a new sandbox.
func (m *manager) runRepair(ctx context.Context, e *entry, sb *Sandbox, p *createPlan, add reuseAdds, opID string) (*Sandbox, *templates.Template, error) {
	if err := lockEntry(ctx, e); err != nil {
		return nil, nil, err
	}
	locked := true
	defer func() {
		if locked {
			unlockEntry(e)
		}
	}()
	if xerr := m.checkGone(e); xerr != nil {
		return nil, nil, xerr
	}
	m.mu.Lock()
	ok := e.incompleteLocked()
	old := cloneSandbox(e.sb)
	m.mu.Unlock()
	if !ok {
		// Another create completed the sandbox before this one got the
		// operation lock.
		locked = false
		unlockEntry(e)
		reused := true
		m.setOp(opID, old.Name, func(o *Operation) { o.Reused = &reused })
		return m.runReuse(ctx, e, add, opID)
	}
	m.log.Info("making a sandbox complete whose create did not end", "sandbox", old.Name, "id", old.ID)
	undoRules, xerr := m.addCreateRules(old.Name, add.rules)
	if xerr != nil {
		return nil, nil, xerr
	}
	if err := m.publishMissing(ctx, e, add.ports, add.start); err != nil {
		undoRules()
		return nil, nil, err
	}
	if err := m.dropFirstCreate(ctx, e, old, p.drv); err != nil {
		undoRules()
		return nil, nil, newError(CodeInternal, "Remove the sandbox, then make it again: sandpit rm -f "+old.Name,
			"cannot remove what the first create of sandbox %s made: %s", old.Name, cleanText(err.Error(), maxErrText))
	}
	m.mu.Lock()
	sb.CreatedAt = e.sb.CreatedAt
	// The ports of the request, and of a client that published a port of the
	// sandbox that was not complete.
	sb.Ports = e.sb.Ports
	e.sb, e.ag = sb, agentState{}
	// The new request can give other accounts than the first one.
	m.accounts.Set(sb.Name, sb.Accounts)
	e.kit = nil
	e.review = nil
	if sb.Mode == ModeReview {
		e.review = &review.State{}
	}
	m.mu.Unlock()
	// runCreate releases the operation lock.
	locked = false
	return m.runCreate(ctx, e, p, opID)
}

// dropFirstCreate removes what a create that did not end left of the
// sandbox old: the data of its kits, and the parts of its root disk. The
// state file, the rules, the secrets and the ports of the sandbox stay.
func (m *manager) dropFirstCreate(ctx context.Context, e *entry, old *Sandbox, drv backend.Driver) error {
	m.kitRemoved(e)
	dir := m.paths.SandboxDataDir(old.ID)
	var errs []error
	for _, name := range []string{kitStateFile, reviewStateFile} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	// The new create can use another template, and Prepare keeps a disk
	// that it finds.
	drvs := []backend.Driver{drv}
	if d := m.drivers[old.Backend]; d != nil && old.Backend != drv.Name() {
		drvs = append(drvs, d)
	}
	for _, d := range drvs {
		if err := m.dropUnusedDisk(ctx, d, old.ID); err != nil {
			errs = append(errs, fmt.Errorf("the root disk: %w", err))
		}
	}
	return errors.Join(errs...)
}

// dropUnusedDisk removes the root disk of a sandbox that never started. A
// disk image goes at once: a reset of the root disk (resetRootDisk) can
// wait for the next start, and it keeps the image.
func (m *manager) dropUnusedDisk(ctx context.Context, drv backend.Driver, id string) error {
	dm, ok := drv.(backend.DiskMover)
	if !ok {
		return m.resetRootDisk(ctx, drv, id)
	}
	p, err := dm.DiskFile(id)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
