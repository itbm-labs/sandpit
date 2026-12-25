package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The first create with a kit while the approvals are off.
//
// With approvals on, the daemon asks a kit approval, and waitKitOp shows
// it. With approvals off (the default), the daemon refuses kits that need
// more than their grant, with the reason kit_approval_required. The user
// of a terminal can still decide: the CLI then shows the new permissions,
// asks, stores a grant as sandpit kit grant does, and starts the operation
// again. The setting approvals.enabled does not change.

// reasonKitApproval is the reason of an error for kits that ask for more
// than their grant.
const reasonKitApproval = "kit_approval_required"

// isKitApprovalError tells if err says that kits need an approval.
func isKitApprovalError(err error) bool {
	var ae *client.Error
	return errors.As(err, &ae) && ae.Reason == reasonKitApproval
}

// kitOp is a create or a recreate of a sandbox with kits.
type kitOp struct {
	// name is the name of the sandbox, or "" when the caller does not know
	// it.
	name string
	// agent is the agent of the sandbox. The grant of mixin kits counts for
	// one agent only.
	agent string
	// kits are the kits of the operation, with their arguments. Without
	// them, runKitOp cannot store a grant.
	kits []api.KitRefArgs
	// reject returns the field of the request with the capability types to
	// turn off. runKitOp adds the types that the user turned off.
	reject **[]string
	// run starts the operation and waits for it. asked tells that a kit
	// approval of the daemon came: the user, or --no-input, answered it.
	run func() (op *api.Operation, asked bool, err error)
}

// runKitOp runs the operation o. When the kits need an
// approval, and the daemon could not ask, runKitOp asks in the terminal,
// stores a grant for the kits and runs the operation one more time.
func (a *app) runKitOp(ctx context.Context, c *client.Client, o kitOp) (*api.Operation, error) {
	op, asked, err := o.run()
	if err == nil || asked || !isKitApprovalError(err) || !a.canAsk() || len(o.kits) == 0 {
		return op, err
	}
	ok, aerr := a.askKitGrant(ctx, c, o)
	switch {
	case aerr != nil:
		return op, aerr
	case !ok:
		return op, err
	}
	op, _, err = o.run()
	return op, err
}

// askKitGrant shows the new permissions of the kits of o and asks. With the
// answer yes, it stores a grant for the kits and returns true. It returns
// false when it cannot ask or store: the caller then shows the error of the
// daemon, which tells the command that stores a grant.
func (a *app) askKitGrant(ctx context.Context, c *client.Client, o kitOp) (bool, error) {
	ireq := api.KitInspectRequest{Kits: o.kits, Agent: textPtr(o.agent), RejectCapabilities: *o.reject}
	ins, err := c.InspectKit(ctx, ireq)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		a.warnf("cannot show the permissions of the kits: %v", err)
		return false, nil
	}
	if len(deref(ins.Unsupported)) > 0 {
		return false, nil
	}
	if len(ins.Widenings) == 0 {
		// Another client stored a grant in the meantime.
		return true, nil
	}
	name := o.name
	if name == "" {
		name = "(new)"
	}
	a.printKitPrompt(api.Approval{Sandbox: name, Kit: inspectionApproval(o.kits, ins)})
	fmt.Fprint(a.errOut, "Allow the new permissions, and store a grant for these kits? [y/N] ")
	if yes, err := a.saidYes(ctx); err != nil {
		return false, err
	} else if !yes {
		return false, &stopError{code: exitFailed, msg: "cancelled: you did not approve the permissions of the kits"}
	}
	reject, err := a.askOptionalTypes(ctx, optionalCapabilities(ins))
	if err != nil {
		return false, err
	}
	all := slices.Concat(deref(*o.reject), reject)
	req := api.KitGrantRequest{Kits: o.kits, Agent: textPtr(o.agent)}
	accept := slices.DeleteFunc(acceptTypes(ins), func(t string) bool { return slices.Contains(reject, t) })
	req.Accept = &accept
	if len(all) > 0 {
		req.RejectCapabilities = &all
	}
	g, err := c.PutKitGrant(ctx, req)
	switch {
	case client.IsForbidden(err) || client.IsUnauthenticated(err):
		a.warnf("this token cannot store a kit grant. Use a token with the admin scope.")
		return false, nil
	case err != nil:
		return false, err
	}
	if len(reject) > 0 {
		*o.reject = &all
	}
	a.infof("Stored grant %s for these kits. To remove it, run: sandpit kit revoke %s", kitCell(g.Id), kitCell(g.Id))
	return true, nil
}

// saidYes reads an answer. It returns true only for y and yes. The error is
// the one of ctx, for example after Ctrl-C.
func (a *app) saidYes(ctx context.Context) (bool, error) {
	ans, err := a.readAnswer(ctx)
	if ctx.Err() != nil {
		fmt.Fprintln(a.errOut)
		return false, ctx.Err()
	}
	return err == nil && slices.Contains([]string{"y", "yes"}, strings.ToLower(ans)), nil
}

// askOptionalTypes asks one question for each type of the optional
// capabilities caps, because an answer turns off a type. It returns the
// types that stay off. The default is off: an optional capability gets no
// permission that the user did not turn on.
func (a *app) askOptionalTypes(ctx context.Context, caps []api.KitCapability) ([]string, error) {
	var off []string
	for _, o := range optionalTypes(caps) {
		fmt.Fprintf(a.errOut, "Turn on the optional capability %s? [y/N] ", kitLine(o.text))
		yes, err := a.saidYes(ctx)
		if err != nil {
			return nil, err
		}
		if !yes {
			off = append(off, o.typ)
		}
	}
	return off, nil
}

// inspectionApproval makes the kit part of an approval from an inspection
// of the kits, so that both questions show the same text.
func inspectionApproval(kits []api.KitRefArgs, ins *api.KitInspection) *api.KitApproval {
	refs := make([]string, 0, len(kits))
	for _, k := range kits {
		refs = append(refs, k.Ref)
	}
	out := &api.KitApproval{Refs: &refs, Widenings: ins.Widenings}
	ids := make([]string, 0, len(ins.Kits))
	names := make([]string, 0, len(ins.Kits))
	named := false
	for _, k := range ins.Kits {
		ids = append(ids, k.Ref+"@"+k.Digest)
		// Cut each name, so that a long one does not hide the next ones.
		n := kitCell(str(k.DisplayName))
		if named = named || n != ""; n == "" {
			n = kitCell(k.Ref)
		}
		names = append(names, n)
	}
	out.Identity = strings.Join(ids, " + ")
	if named {
		out.DisplayName = ptr(strings.Join(names, ", "))
	}
	if opt := optionalCapabilities(ins); len(opt) > 0 {
		out.Optional = &opt
	}
	return out
}

// optionalCapabilities returns the capabilities of an inspection that an
// answer can turn off. An answer turns off a type, so a type counts only
// when each selected capability of the type is optional, as in the
// approval of the daemon.
func optionalCapabilities(ins *api.KitInspection) []api.KitCapability {
	selected := func(cp api.KitCapability) bool { return cp.Decision == nil || cp.Decision.Accepted }
	required := map[string]bool{}
	for _, cp := range ins.Capabilities {
		if selected(cp) && (cp.Optional == nil || !*cp.Optional) {
			required[shortType(cp.Type)] = true
		}
	}
	var out []api.KitCapability
	for _, cp := range ins.Capabilities {
		if selected(cp) && !required[shortType(cp.Type)] {
			out = append(out, cp)
		}
	}
	return out
}
