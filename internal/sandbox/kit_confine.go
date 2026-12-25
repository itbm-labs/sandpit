package sandbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The confinement types of the kits: resources@1 and privileged@1 of the
// Kit Specification, and the Sandpit types guest-pid@1 and fuse@1.
//
// The translation of the kits (kits.Translate) gives each kit sandbox a
// confinement of its workload (guestproto.KitConfine). By default, it is
// the capabilities that Docker gives a container, the default seccomp
// filter of the guest agent, and a new PID namespace. privileged@1 gives
// all capabilities and no seccomp filter. guest-pid@1 keeps the PID
// namespace of the guest. fuse@1 adds CAP_SYS_ADMIN and /dev/fuse. The
// guest agent applies the confinement at kit.start
// (internal/guest/agent/confine_linux.go).
//
// The handler:
//
//   - claims privileged@1 and fuse@1 for a sandbox only when the check
//     of its backend says that the backend is available, and does not
//     list LimitedKitPrivileged or LimitedKitFuse (backendKitClaims). The
//     built-in backends never list them; a driver plug-in can. Else the
//     composition refuses a required request by name (reason
//     kit_capability_unsupported), and skips an optional request.
//   - applies resources@1 at a create and at a recreate
//     (applyKitResources): the CPU count (rounded up to a whole CPU) and
//     the memory (at least 64 MiB) become the resources of the sandbox. A
//     request that the host cannot meet (more CPUs or more memory than
//     the host has, or a GPU) stops the create when it is required (reason
//     kit_capability_unsupported); when it is optional, the sandbox keeps
//     its resources and gets a warning. Sandpit never gives less than
//     the kits ask for. A value that the create request gave (not the
//     default of the settings) stays, with a warning. A recreate changes
//     the resources only when it records the new kits, so a recreate
//     that fails before keeps the old resources.
//   - stops a start before kit.start when the guest agent cannot confine
//     the workload (checkKitConfine), so that a kit workload never runs
//     with less confinement than its kits ask for.

func init() { registerKitHandler(confineKit{}) }

// Limited features that a backend check (backend.Check.Limited) can list
// to tell that the backend cannot apply privileged@1 or fuse@1.
const (
	LimitedKitPrivileged = "kit-privileged"
	LimitedKitFuse       = "kit-fuse"
)

// The short forms of the Sandpit confinement types (kits.Translate).
const (
	kitTypeGuestPID = "guest-pid@1"
	kitTypeFuse     = "fuse@1"
)

// confineKit is the handler of the confinement types.
type confineKit struct{}

func (confineKit) Types() []string {
	return []string{spec.CapabilityResources, spec.CapabilityPrivileged, kitTypeGuestPID, kitTypeFuse}
}

func (confineKit) Prepare(_ context.Context, kc *kitCreate) error {
	return applyKitResources(kc, nil)
}

// Recreate applies the resources of the new composition. A resource that
// the old kits set, and that the new kits do not ask for, goes back to the
// default of the settings.
func (confineKit) Recreate(_ context.Context, kc *kitCreate, old *kits.KitState) error {
	var prev *kits.ResourceRequest
	if old != nil && len(old.Descriptor) > 0 {
		if comp, err := old.Restore(); err == nil {
			if tr, err := kitTranslation(comp, kc.sb, nil); err == nil {
				prev = tr.Resources
			}
		}
	}
	return applyKitResources(kc, prev)
}

func (confineKit) Started(context.Context, *entry) error   { return nil }
func (confineKit) Stopped(*entry)                          {}
func (confineKit) Removed(*entry)                          {}
func (confineKit) Recovered(context.Context, *entry) error { return nil }

// backendKitClaims removes from sel the types that the backend of sb
// cannot apply: privileged@1 and dockerd@1, and fuse@1, when the backend
// is not available or lists their limited feature.
func (m *manager) backendKitClaims(ctx context.Context, sb *Sandbox, sel *kits.Selector) {
	drv := m.drivers[sb.Backend]
	var chk backend.Check
	if drv != nil {
		chk = m.checkDriver(ctx, drv)
	}
	for _, t := range []struct{ typ, limited string }{
		{spec.CapabilityPrivileged, LimitedKitPrivileged},
		// dockerd@1 gives the elevation of privileged@1.
		{spec.CapabilityDockerd, LimitedKitPrivileged},
		{kitTypeFuse, LimitedKitFuse},
	} {
		if drv != nil && chk.Available && !slices.Contains(chk.Limited, t.limited) {
			continue
		}
		if full, err := kits.FullType(t.typ); err == nil {
			delete(sel.Claimed, full)
		}
	}
}

// kitTypeOptional tells that each selected request of the type short in
// the plan is optional.
func kitTypeOptional(plan *kits.Plan, short string) bool {
	if plan == nil {
		return false
	}
	seen := false
	for _, pc := range plan.Capabilities {
		if !pc.Selected || pc.Type != short {
			continue
		}
		if !pc.Optional {
			return false
		}
		seen = true
	}
	return seen
}

// kitHostMemory returns the memory of the host in bytes, or 0 when it is
// not known. Then the memory of a resources@1 request is not checked.
// Tests replace it.
var kitHostMemory = config.HostMemory

// kitCPUs returns the CPU count of a resource request, rounded up, or 0.
func kitCPUs(r *kits.ResourceRequest) int {
	if r == nil || r.CPU <= 0 || math.IsNaN(r.CPU) || math.IsInf(r.CPU, 0) {
		return 0
	}
	if r.CPU > float64(math.MaxInt32) {
		return math.MaxInt32
	}
	return int(math.Ceil(r.CPU))
}

// kitMemory returns the memory of a resource request, at least
// minMemory, or 0.
func kitMemory(r *kits.ResourceRequest) int64 {
	if r == nil || r.MemoryBytes <= 0 {
		return 0
	}
	return max(r.MemoryBytes, minMemory)
}

// applyKitResources applies the resources@1 request of kc to the
// sandbox. prev is the request of the old kits of a recreate, or nil.
func applyKitResources(kc *kitCreate, prev *kits.ResourceRequest) error {
	req := kc.tr.Resources
	if req == nil && prev == nil {
		return nil
	}
	name := kc.sb.Name
	var warnings []string
	if req != nil {
		var miss []string
		if n, host := kitCPUs(req), goruntime.NumCPU(); n > host {
			miss = append(miss, fmt.Sprintf("%d CPUs (the host has %d)", n, host))
		}
		if n, host := kitMemory(req), kitHostMemory(); host > 0 && n > host {
			miss = append(miss, fmt.Sprintf("%s of memory (the host has %s)", termtext.Size(n), termtext.Size(host)))
		}
		if req.GPU != "" {
			miss = append(miss, "a GPU (Sandpit gives no GPU to a sandbox)")
		}
		if len(miss) > 0 {
			what := "the kits of sandbox " + name + " ask for resources that this host cannot give: " + strings.Join(miss, ", ")
			if !kitTypeOptional(kc.plan, kits.ShortType(spec.CapabilityResources)) {
				return &Error{
					Code:    CodeUnavailable,
					Reason:  ReasonKitCapabilityUnsupported,
					Message: what,
					Hint:    "Use a host that has the resources, or turn the capability off: --reject-capability resources@1",
				}
			}
			warnings = append(warnings, "The "+what+". The request is optional, so the sandbox keeps its resources.")
			req = nil
		}
	}
	def, xerr := resolveResources(backend.Resources{}, kc.m.settings())
	if xerr != nil {
		return xerr
	}
	cur := kc.sb.Resources
	want := cur

	newCPU, oldCPU := kitCPUs(req), kitCPUs(prev)
	kitSetCPU := cur.CPUs == def.CPUs || (oldCPU > 0 && cur.CPUs == oldCPU)
	switch {
	case newCPU > 0 && kitSetCPU:
		want.CPUs = newCPU
	case newCPU > 0 && cur.CPUs != newCPU:
		warnings = append(warnings, fmt.Sprintf("Sandbox %s keeps the %d CPUs of its create request; its kits ask for %d.", name, cur.CPUs, newCPU))
	case newCPU == 0 && oldCPU > 0 && cur.CPUs == oldCPU:
		want.CPUs = def.CPUs
	}
	newMem, oldMem := kitMemory(req), kitMemory(prev)
	kitSetMem := cur.MemoryBytes == def.MemoryBytes || (oldMem > 0 && cur.MemoryBytes == oldMem)
	switch {
	case newMem > 0 && kitSetMem:
		want.MemoryBytes = newMem
	case newMem > 0 && cur.MemoryBytes != newMem:
		warnings = append(warnings, fmt.Sprintf("Sandbox %s keeps the memory of its create request (%s); its kits ask for %s.", name, termtext.Size(cur.MemoryBytes), termtext.Size(newMem)))
	case newMem == 0 && oldMem > 0 && cur.MemoryBytes == oldMem:
		want.MemoryBytes = def.MemoryBytes
	}
	if want == cur && len(warnings) == 0 {
		return nil
	}
	kc.sb.Resources = want
	kc.resources, kc.warnings = &want, warnings
	if kc.recreate {
		// The recreate can still fail before it records the new kits.
		// runRecreate calls commitKitResources after that.
		return nil
	}
	kc.commitKitResources()
	return nil
}

// commitKitResources sets the resources and the warnings of
// applyKitResources on the sandbox. It does nothing when the kits change
// no resource.
func (kc *kitCreate) commitKitResources() {
	if kc.resources == nil {
		return
	}
	want := *kc.resources
	m := kc.m
	m.mu.Lock()
	changed := kc.e.sb.Resources != want
	kc.e.sb.Resources = want
	for _, w := range kc.warnings {
		if !slices.Contains(kc.e.sb.Warnings, w) {
			kc.e.sb.Warnings = append(kc.e.sb.Warnings, w)
		}
	}
	m.mu.Unlock()
	if changed {
		m.log.Info("the kits set the resources of the sandbox", "sandbox", kc.sb.Name, "cpus", want.CPUs, "memory_bytes", want.MemoryBytes)
	}
}

// kitConfineZero tells that a confinement changes nothing (the same rule
// as the guest agent).
func kitConfineZero(c guestproto.KitConfine) bool {
	return len(c.Caps) == 0 && len(c.Devices) == 0 &&
		(c.Seccomp == "" || c.Seccomp == guestproto.KitSeccompDefault) &&
		(c.PIDNS == "" || c.PIDNS == guestproto.KitPIDNSInitial)
}

// checkKitConfine refuses a start before kit.start when the kits ask for a
// confinement and the guest agent cannot apply it
// (guestproto.FeatureKitConfine).
func checkKitConfine(ctx context.Context, rt *runtime, sb *Sandbox, cfg *guestproto.KitConfig) error {
	if kitConfineZero(cfg.Confine) {
		return nil
	}
	// As in guestHasKit, try again while the guest agent connection
	// changes.
	cctx, cancel := context.WithTimeout(ctx, guestDialTimeout*3)
	defer cancel()
	var features []string
	for {
		var err error
		features, err = rt.guestFeatures(cctx)
		if err == nil {
			break
		}
		if !errors.Is(err, errGuestChanged) || cctx.Err() != nil {
			return newError(CodeUnavailable, "", "cannot reach the guest agent of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
	if slices.Contains(features, guestproto.FeatureKitConfine) {
		return nil
	}
	return &Error{
		Code:    CodeUnavailable,
		Reason:  ReasonKitCapabilityUnsupported,
		Message: "the guest agent of sandbox " + sb.Name + " cannot confine the workload of its kits",
		Hint:    "Update Sandpit and its guest artefacts, then make the sandbox again: sandpit recreate " + sb.Name,
	}
}
