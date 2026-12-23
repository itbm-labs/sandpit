package sandbox

import (
	"context"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// The sbx@1 capability (Kit Specification v3): the workload targets the
// sandbox agent platform. The kit image states the user of the workload in
// its image config, and Sandpit runs the workload as that user.
//
// The handler:
//
//   - refuses a create or a recreate when the composed image config has no
//     user, or a user that is not valid text of at most 512 bytes (reason
//     kit_invalid), because sbx@1 needs one,
//   - gives the user of the composed image config to the guest at each
//     start (guestproto.KitConfig.User), before the guest boots.
//
// The guest agent does the rest (internal/guest/agent/kitusers.go): it
// finds the user in /etc/passwd of the image, runs the workload, the hooks
// of the image user and the kit file writes as that user, starts the
// workload under bash, and sets the sbx@1 variables (IS_SANDBOX,
// SANDBOX_NAME, SANDBOX_ID and WORKSPACE_DIR) after all other layers of
// the environment. sandpit-init stays PID 1, so the entrypoint of the image
// is never PID 1.
//
// Known limit: the workspace of a direct, review or clone sandbox stays at
// the host path, not at the working folder of the image config. A
// mountless sandbox uses the working folder of the image config.

func init() { registerKitHandler(sbxKit{}) }

// sbxKit is the handler of sbx@1.
type sbxKit struct{}

func (sbxKit) Types() []string { return []string{spec.CapabilitySbx} }

func (sbxKit) Prepare(_ context.Context, kc *kitCreate) error { return checkSbxImage(kc) }

// Recreate runs for the types of the new and of the old composition, so it
// checks the image only when the new composition selects sbx@1.
func (sbxKit) Recreate(_ context.Context, kc *kitCreate, _ *kits.KitState) error {
	return checkSbxImage(kc)
}

func (sbxKit) Started(context.Context, *entry) error   { return nil }
func (sbxKit) Stopped(*entry)                          {}
func (sbxKit) Removed(*entry)                          {}
func (sbxKit) Recovered(context.Context, *entry) error { return nil }

// Phase gives the user of the composed image config to the guest. It runs
// before the guest boots (startKitRun), so the guest config has the user.
func (sbxKit) Phase(_ context.Context, kr *kitRun, _ string) error {
	if !kr.tr.Sbx {
		return nil
	}
	tpl, err := kitTemplate(kr)
	if err != nil {
		return err
	}
	if xerr := checkSbxUser(kr.sb.Name, tpl.Config.User); xerr != nil {
		return xerr
	}
	kr.tr.Config.User = tpl.Config.User
	return nil
}

// checkSbxImage refuses a composition that selects sbx@1 when its image
// config has no user.
func checkSbxImage(kc *kitCreate) error {
	if !selectedTypes(kc.comp)[spec.CapabilitySbx] || kc.comp.Image == nil {
		return nil
	}
	if xerr := checkSbxUser(kc.sb.Name, kc.comp.Image.Config.Config.User); xerr != nil {
		return xerr
	}
	return nil
}

// checkSbxUser checks the user of the image config of an sbx@1 kit: it
// must not be empty, and it must be text that the guest config takes
// (guestproto.KitConfig.User). The error never quotes the user.
func checkSbxUser(name, user string) *Error {
	const hint = "Use a workload kit whose image sets USER, or turn the capability off: --reject-capability sbx@1"
	if user == "" {
		return &Error{
			Code:    CodeInvalid,
			Reason:  ReasonKitInvalid,
			Message: "the kits of sandbox " + name + " select sbx@1, but the image config of the workload kit has no user",
			Hint:    hint,
		}
	}
	if err := (&guestproto.KitConfig{User: user}).Validate(); err != nil {
		return &Error{
			Code:    CodeInvalid,
			Reason:  ReasonKitInvalid,
			Message: "the kits of sandbox " + name + " select sbx@1, but the user of the image config of the workload kit is not valid",
			Hint:    hint,
		}
	}
	return nil
}
