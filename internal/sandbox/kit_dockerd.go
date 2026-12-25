package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// The dockerd@1 capability of the Kit Specification: a Docker Engine in a
// kit sandbox.
//
// A kit sandbox gets the Docker Engine only from dockerd@1. The docker
// setting of settings.yaml does not apply to it (runCreate). Without
// dockerd@1, the guest agent starts no engine, also when the image has
// dockerd. With dockerd@1, the handler does these steps:
//
//   - At a create and at a recreate, it turns on the Docker support of the
//     backend (Sandbox.Docker), as for a sandbox without kits. The backend
//     then keeps the Docker storage /var/lib/docker apart from the root
//     file system: in the docker folder of the data folder (gVisor), or
//     in docker/ on the read-write disk (microVM). The storage stays over
//     a stop, a start and a recreate. It goes with the sandbox (sandpit
//     rm). A new sandbox with the same name has a new ID, so it never gets
//     the storage of an old sandbox. A recreate whose kits do not ask for
//     dockerd@1 any more turns the Docker support off, and the storage
//     stays in the data folder.
//   - It refuses the request when the organisation policy turns off the
//     Docker Engine (reason org_locked), at a create and at each start.
//   - At each start, before the guest boots, it puts the engine setting
//     in the guest config (guestproto.KitConfig.Dockerd). With autoStart
//     (the default), the guest agent starts the dockerd that the PATH of
//     the image finds, with no argument, at kit.start and before the
//     startup hooks. It waits until the engine answers GET /_ping on
//     /var/run/docker.sock, for at most kitDockerdWait. Then it makes the
//     socket usable by the user of the workload. When the engine does not
//     answer in time, the start fails with an error that names the time
//     limit. Without autoStart, the guest agent never starts the engine:
//     the kit starts it.
//   - Before kit.start, it stops the start when the guest agent cannot
//     apply the setting (guestproto.FeatureKitDockerd).
//
// dockerd@1 also gives the workload the elevation of privileged@1
// (spec.PrivilegedOf): all capabilities and no seccomp filter (see
// kit_confine.go). Thus a backend that cannot apply privileged@1 cannot
// apply dockerd@1 either (backendKitClaims).

func init() { registerKitHandler(dockerdKit{}) }

// kitDockerdWait is the time limit for the Docker Engine of dockerd@1 to
// answer GET /_ping at a start. A variable, so that tests can change it.
var kitDockerdWait = 2 * time.Minute

// featureDocker is the limited feature of a backend whose Docker Engine
// works only in part (backend.Check.Limited), for example gVisor.
const featureDocker = "docker"

// dockerdKit is the handler of dockerd@1.
type dockerdKit struct{}

func (dockerdKit) Types() []string { return []string{spec.CapabilityDockerd} }

func (dockerdKit) Prepare(ctx context.Context, kc *kitCreate) error {
	return setKitDocker(ctx, kc, kc.tr.Dockerd != nil || kc.baseDocker)
}

// Recreate turns the Docker support on or off for the new composition.
// The Docker storage stays in both cases.
func (dockerdKit) Recreate(ctx context.Context, kc *kitCreate, _ *kits.KitState) error {
	return setKitDocker(ctx, kc, kc.tr.Dockerd != nil || kc.baseDocker)
}

// Phase puts the engine setting in the guest config. The first policy
// step of a start runs before buildSpec copies the guest config, so the
// guest gets the setting at boot.
func (dockerdKit) Phase(_ context.Context, kr *kitRun, _ string) error {
	req := kr.tr.Dockerd
	if req == nil {
		kr.tr.Config.Dockerd = nil
		return nil
	}
	if xerr := kitDockerAllowed(kr.m, kr.sb.Name); xerr != nil {
		return xerr
	}
	if kr.sb.Docker != nil && !*kr.sb.Docker {
		return newError(CodeConflict, kitRecreateHint(kr.sb.Name),
			"sandbox %s has no Docker support, but its kits ask for dockerd@1", kr.sb.Name)
	}
	d := &guestproto.KitDockerd{AutoStart: req.AutoStart}
	if d.AutoStart {
		d.WaitSec = kitDockerdWaitSec()
	}
	kr.tr.Config.Dockerd = d
	return nil
}

func (dockerdKit) Started(context.Context, *entry) error   { return nil }
func (dockerdKit) Stopped(*entry)                          {}
func (dockerdKit) Removed(*entry)                          {}
func (dockerdKit) Recovered(context.Context, *entry) error { return nil }

// kitDockerdWaitSec returns kitDockerdWait in whole seconds, from 1 to
// guestproto.MaxKitDockerdWait.
func kitDockerdWaitSec() int {
	s := int((kitDockerdWait + time.Second - 1) / time.Second)
	return min(max(s, 1), guestproto.MaxKitDockerdWait)
}

// kitDockerAllowed refuses dockerd@1 when the organisation policy turns
// off the Docker Engine.
func kitDockerAllowed(m *manager, name string) *Error {
	if m.orgConstraints().DockerAllowed() {
		return nil
	}
	return errOrgLocked("Turn the capability off (--reject-capability dockerd@1), or ask your administrator. Run: sandpit policy org show",
		"the organisation policy turns off the Docker Engine, so sandbox %s cannot have the Docker Engine of dockerd@1", name)
}

// setKitDocker turns the Docker support of the sandbox of kc on or off.
// With on, it refuses dockerd@1 when the organisation policy turns off the
// Docker Engine, or when a mount or a shadow folder would hide the Docker
// folder of a microVM guest. It also lists the limited feature "docker"
// of the backend for the sandbox, as a create without kits does.
func setKitDocker(ctx context.Context, kc *kitCreate, on bool) error {
	m := kc.m
	name := kc.sb.Name
	limited := false
	if on {
		if xerr := kitDockerAllowed(m, name); xerr != nil {
			return xerr
		}
		if drv := m.drivers[kc.sb.Backend]; drv != nil {
			if usesBaseDisk(drv) {
				if xerr := checkDockerDir(kc.sb.Mounts, kc.sb.Shadows); xerr != nil {
					xerr.Hint = "Use another guest path, or turn the capability off: --reject-capability dockerd@1"
					return xerr
				}
			}
			limited = slices.Contains(m.checkDriver(ctx, drv).Limited, featureDocker)
		}
	}
	apply := func(sb *Sandbox) {
		v := on
		sb.Docker = &v
		sb.Limited = slices.DeleteFunc(slices.Clone(sb.Limited), func(f string) bool { return f == featureDocker })
		if limited {
			sb.Limited = append(sb.Limited, featureDocker)
		}
	}
	m.mu.Lock()
	apply(kc.e.sb)
	m.mu.Unlock()
	apply(kc.sb)
	if on {
		m.log.Info("dockerd@1 turns on the Docker Engine of the sandbox", "sandbox", name)
	}
	return nil
}

// checkKitDockerd stops a start before kit.start when the kits ask for the
// Docker Engine and the guest agent cannot apply the setting
// (guestproto.FeatureKitDockerd).
func checkKitDockerd(ctx context.Context, rt *runtime, sb *Sandbox, cfg *guestproto.KitConfig) error {
	if cfg.Dockerd == nil {
		return nil
	}
	// As in guestHasKit, try again while the guest agent connection
	// changes.
	cctx, cancel := context.WithTimeout(ctx, guestDialTimeout*3)
	defer cancel()
	for {
		features, err := rt.guestFeatures(cctx)
		if err == nil {
			if slices.Contains(features, guestproto.FeatureKitDockerd) {
				return nil
			}
			return &Error{
				Code:    CodeUnavailable,
				Reason:  ReasonKitCapabilityUnsupported,
				Message: "the guest agent of sandbox " + sb.Name + " cannot start the Docker Engine of dockerd@1",
				Hint:    "Update Sandpit and its guest artefacts, then make the sandbox again: sandpit recreate " + sb.Name,
			}
		}
		if !errors.Is(err, errGuestChanged) || cctx.Err() != nil {
			return newError(CodeUnavailable, "", "cannot reach the guest agent of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
}

// kitDockerdFailure returns the error of a guest answer to op whose error
// text tells that the Docker Engine of dockerd@1 did not answer in its time
// limit (guestproto.KitDockerdNoAnswer) or that the image has no dockerd
// (guestproto.KitDockerdNoProgram), or nil. The first error names the time
// limit, which Phase put in the guest config. It compares the untrusted
// text of the guest with a fixed text, and never shows it.
func kitDockerdFailure(sb *Sandbox, op, guestText string) *Error {
	if op != guestproto.OpKitStart {
		return nil
	}
	if strings.HasSuffix(guestText, guestproto.KitDockerdNoProgram) {
		return &Error{
			Code:    CodeUnavailable,
			Message: "sandbox " + sb.Name + ": the PATH of the image has no dockerd, so the Docker Engine of dockerd@1 cannot start",
			Hint: "Use a kit whose image has the Docker Engine, or turn the capability off (--reject-capability dockerd@1), " +
				"then make the sandbox again: sandpit recreate " + sb.Name,
		}
	}
	if !strings.HasSuffix(guestText, guestproto.KitDockerdNoAnswer) {
		return nil
	}
	limit := time.Duration(kitDockerdWaitSec()) * time.Second
	return &Error{
		Code: CodeUnavailable,
		Message: fmt.Sprintf("sandbox %s: the Docker Engine of dockerd@1 did not answer GET /_ping on /var/run/docker.sock in the time limit of %s",
			sb.Name, limit),
		Hint: "Make sure that the dockerd of the image starts with no argument and with the settings of its /etc/docker/daemon.json. " +
			"The guest keeps the log of dockerd in /var/log/sandpit-dockerd.log.",
	}
}
