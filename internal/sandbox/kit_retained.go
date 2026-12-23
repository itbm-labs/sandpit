package sandbox

import (
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// Kept volumes of a kit sandbox.
//
// A block volume (volume@1) stays on the host when its sandbox goes. A new
// sandbox with the same name and a volume at the same guest path gets it
// again, with its data (volumes.go). The user must know this before such
// data goes into a sandbox. Thus:
//
//   - the kit approval of a create, a recreate or an import lists the kept
//     volumes that the sandbox gets again (approvals.KitRequest.Retained);
//   - a new kit sandbox gets a warning that names the kept volumes of an
//     earlier sandbox that it gets again;
//   - Manager.RetainedVolumes lists the kept volumes of an earlier sandbox
//     that a kit sandbox uses (GET /sandboxes/{id}/kit).
//
// A guest path can hold an argument value of a kit. These texts have each
// argument value replaced (redactText).

// RetainedVolume is a kept block volume (volume@1) that a kit sandbox gets
// again, with its data.
type RetainedVolume struct {
	// Name is the volume name.
	Name string
	// Path is the guest path, with each argument value of the kits
	// replaced by RedactedValue.
	Path string
	// UsedBytes is the disk space that the data uses on the host, or -1
	// when it is not known.
	UsedBytes int64
}

// RetainedVolumes returns the kept block volumes of an earlier sandbox
// with the same name that the kit sandbox key (an ID or a name) uses: the
// volumes at the storage paths of its kits that are older than the
// sandbox. The list has at most approvals.MaxKitVolumes volumes, sorted by
// guest path. A sandbox with no kits gives CodeNotFound.
func (m *Manager) RetainedVolumes(key string) ([]RetainedVolume, error) {
	return m.impl.retainedOf(key)
}

func (m *manager) retainedOf(key string) ([]RetainedVolume, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	m.mu.Lock()
	st, sum, name, created := e.kit, e.sb.Kit, e.sb.Name, e.sb.CreatedAt
	m.mu.Unlock()
	switch {
	case st != nil:
		return m.retainedBefore(name, st.Surface.StoragePaths, kitPrivateValues(st), created), nil
	case sum != nil:
		return nil, newError(CodeConflict, kitRecreateHint(name), "the kit state of sandbox %s is missing or not valid", name)
	}
	return nil, newError(CodeNotFound, "", "sandbox %s has no kits", name)
}

// retainedVolumes returns the kept block volumes of the sandbox name name
// at the guest paths paths, which a sandbox with that name gets again.
// private are the argument values of the kits.
func (m *manager) retainedVolumes(name string, paths, private []string) []RetainedVolume {
	return m.retainedBefore(name, paths, private, time.Time{})
}

// retainedBefore is retainedVolumes for the volumes made before the time
// before. A zero time selects all volumes.
func (m *manager) retainedBefore(name string, paths, private []string, before time.Time) []RetainedVolume {
	if len(paths) == 0 || validateName(name) != nil {
		return nil
	}
	seen := map[string]bool{}
	var found []volumeEntry
	volumeMu.Lock()
	for _, p := range paths {
		if seen[p] || !validGuestPath(p) {
			continue
		}
		seen[p] = true
		v, err := m.readVolumeEntry(name, volumeName(p))
		// A record that is not valid stops the start of the sandbox
		// (ensureVolume), so no data goes into it.
		if err != nil || v.rec.Path != p {
			continue
		}
		if !before.IsZero() && !v.rec.CreatedAt.Before(before) {
			continue
		}
		found = append(found, v)
		if len(found) == approvals.MaxKitVolumes {
			break
		}
	}
	volumeMu.Unlock()
	out := make([]RetainedVolume, 0, len(found))
	for _, v := range found {
		used := int64(-1)
		if n, ok := storageUsage(v.data()); ok {
			used = n
		}
		out = append(out, RetainedVolume{
			Name:      v.name,
			Path:      cleanText(redactText(v.rec.Path, private), maxGuestPath),
			UsedBytes: used,
		})
	}
	slices.SortFunc(out, func(a, b RetainedVolume) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// kitRetained returns the kept volumes that a sandbox with the name name
// and the kits of c gets again, for a kit approval.
func (m *manager) kitRetained(name string, c *kits.Composition) []approvals.KitVolume {
	if c == nil {
		return nil
	}
	var private []string
	for _, r := range c.Refs {
		for _, v := range r.Args {
			private = append(private, v)
		}
	}
	vols := m.retainedVolumes(name, c.Surface.StoragePaths, private)
	if len(vols) == 0 {
		return nil
	}
	out := make([]approvals.KitVolume, 0, len(vols))
	for _, v := range vols {
		out = append(out, approvals.KitVolume{Name: v.Name, Path: v.Path, UsedBytes: v.UsedBytes})
	}
	return out
}

// warnRetained adds a warning to the new kit sandbox e when it gets kept
// volumes of an earlier sandbox again. st is the kit state of e.
func (m *manager) warnRetained(e *entry, st *kits.KitState) {
	m.mu.Lock()
	name, created := e.sb.Name, e.sb.CreatedAt
	m.mu.Unlock()
	vols := m.retainedBefore(name, st.Surface.StoragePaths, kitPrivateValues(st), created)
	if len(vols) == 0 {
		return
	}
	m.addWarning(e, "The sandbox gets the kept volumes of an earlier sandbox named "+name+" again, with their data: "+
		retainedText(vols)+". To start with empty volumes, remove the sandbox, remove the volumes with: sandpit kit volumes rm NAME --sandbox "+
		name+", then make the sandbox again.")
}
