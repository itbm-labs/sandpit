package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the kit text that the CLI shows. The display names, the
// descriptions, the widenings and the selection records come from the
// kits, so they are untrusted. Each such text goes through termtext with
// one of these limits, in runes.
const (
	// maxKitCell is the longest text in a table cell.
	maxKitCell = 120
	// maxKitLine is the longest text on one line of a summary.
	maxKitLine = 1000
	// maxAcceptTypes is the longest accept list of a kit grant, as in
	// the daemon.
	maxAcceptTypes = 128
	// maxOpenURLBudget is the largest value of --kit-open-url-budget, as
	// in the daemon.
	maxOpenURLBudget = 10000
)

// kitLayoutPrefix starts the reference of an OCI layout on the daemon
// host.
const kitLayoutPrefix = "oci-layout:"

// kitCell makes kit text safe for one table cell.
func kitCell(s string) string { return termtext.OneLine(s, maxKitCell) }

// kitLine makes kit text safe for one line of a summary.
func kitLine(s string) string { return termtext.OneLine(s, maxKitLine) }

// shortType returns a capability type without the namespace of the Kit
// Specification.
func shortType(t string) string { return strings.TrimPrefix(t, kitTypePrefix) }

// kitFlags are the kit flags of run, create and recreate.
type kitFlags struct {
	kits   []string
	reject []string
	// The kit options (api.KitOptions).
	sshAgentSocket    string
	sshKnownHosts     string
	gitIdentityConfig string
	dockerAuthConfig  string
	skillsHostMode    string
	skillsHostStore   string
	openURLIsolated   bool
	openURLBudget     int
	clipboardIsolated bool
}

// kitOptionFlags are the names of the flags that set the kit options.
var kitOptionFlags = []string{
	"kit-ssh-agent-socket", "kit-ssh-known-hosts", "kit-git-identity-config", "kit-docker-auth-config",
	"kit-skills-host-mode", "kit-skills-host-store", "kit-open-url-isolated", "kit-open-url-budget",
	"kit-clipboard-isolated",
}

// register adds the kit flags to fs. With recreate, the help tells what
// a recreate keeps when a flag is not given.
func (f *kitFlags) register(fs *pflag.FlagSet, recreate bool) {
	kitHelp := "kit REF[,NAME=VALUE...] with its arguments (repeatable). Mixin kits add to the agent. A workload kit comes first and replaces the agent. A kit folder ./DIR or a Git URL builds first"
	rejectHelp := "optional capability type of the kits to turn off, for example volume@1 (repeatable)"
	if recreate {
		kitHelp = "new kit REF[,NAME=VALUE...] with its arguments: the workload kit first, then the mixin kits (repeatable; the default keeps the kits of the sandbox). A kit folder ./DIR or a Git URL builds first"
		rejectHelp = "optional capability type of the kits to turn off, for example volume@1 (repeatable; the default keeps the types that the sandbox turned off; --reject-capability '' turns them all on again)"
	}
	fs.StringArrayVar(&f.kits, "kit", nil, kitHelp)
	fs.StringArrayVar(&f.reject, "reject-capability", nil, rejectHelp)
	fs.StringVar(&f.sshAgentSocket, "kit-ssh-agent-socket", "", "host SSH agent socket for ssh-agent@1 (default from the settings)")
	fs.StringVar(&f.sshKnownHosts, "kit-ssh-known-hosts", "", "host known_hosts file for ssh-agent@1")
	fs.StringVar(&f.gitIdentityConfig, "kit-git-identity-config", "", "host Git configuration file for git-identity@1, or off")
	fs.StringVar(&f.dockerAuthConfig, "kit-docker-auth-config", "", "host Docker configuration file with registry credentials for docker-auth@1")
	fs.StringVar(&f.skillsHostMode, "kit-skills-host-mode", "", "how agent-skills@1 sees the host skill store: readonly or off")
	fs.StringVar(&f.skillsHostStore, "kit-skills-host-store", "", "host folder of the skill store for agent-skills@1")
	fs.BoolVar(&f.openURLIsolated, "kit-open-url-isolated", false, "keep the URLs of open-url@1 in the sandbox, and do not open them on the host")
	fs.IntVar(&f.openURLBudget, "kit-open-url-budget", 0, "largest number of URLs that open-url@1 can open on the host (0: the default)")
	fs.BoolVar(&f.clipboardIsolated, "kit-clipboard-isolated", true, "give clipboard@1 a clipboard of the sandbox only; --kit-clipboard-isolated=false gives it the host clipboard")
}

// optionsSet tells if the user set a kit option flag.
func (f *kitFlags) optionsSet(fs *pflag.FlagSet) bool {
	return slices.ContainsFunc(kitOptionFlags, func(n string) bool { return flagChanged(fs, n) })
}

// kitOptions returns the kit options of the flags, or nil when the user
// set no kit option flag. It makes each host path absolute.
func (a *app) kitOptions(cmd *cobra.Command, f *kitFlags) (*api.KitOptions, error) {
	fs := cmd.Flags()
	if !f.optionsSet(fs) {
		return nil, nil
	}
	var o api.KitOptions
	for _, p := range []struct {
		name, val string
		dst       **string
		off       bool
	}{
		{"kit-ssh-agent-socket", f.sshAgentSocket, &o.SshAgentSocket, false},
		{"kit-ssh-known-hosts", f.sshKnownHosts, &o.SshKnownHosts, false},
		{"kit-git-identity-config", f.gitIdentityConfig, &o.GitIdentityConfig, true},
		{"kit-docker-auth-config", f.dockerAuthConfig, &o.DockerAuthConfig, false},
		{"kit-skills-host-store", f.skillsHostStore, &o.SkillsHostStore, false},
	} {
		if !flagChanged(fs, p.name) {
			continue
		}
		v := p.val
		if strings.TrimSpace(v) == "" {
			return nil, usagef(cmd, "--%s needs a host path", p.name)
		}
		if !p.off || v != "off" {
			abs, err := a.absPath(v)
			if err != nil {
				return nil, err
			}
			v = abs
		}
		*p.dst = &v
	}
	if flagChanged(fs, "kit-skills-host-mode") {
		m := api.KitOptionsSkillsHostMode(f.skillsHostMode)
		if m != api.KitOptionsSkillsHostModeReadonly && m != api.KitOptionsSkillsHostModeOff {
			return nil, usagef(cmd, "unknown --kit-skills-host-mode %q: use readonly or off", f.skillsHostMode)
		}
		o.SkillsHostMode = &m
	}
	if flagChanged(fs, "kit-open-url-isolated") {
		o.OpenUrlIsolated = ptr(f.openURLIsolated)
	}
	if flagChanged(fs, "kit-open-url-budget") {
		if f.openURLBudget < 0 || f.openURLBudget > maxOpenURLBudget {
			return nil, usagef(cmd, "--kit-open-url-budget must be from 0 to %d", maxOpenURLBudget)
		}
		o.OpenUrlBudget = ptr(f.openURLBudget)
	}
	if flagChanged(fs, "kit-clipboard-isolated") {
		o.ClipboardIsolated = ptr(f.clipboardIsolated)
	}
	return &o, nil
}

// parseKits adds the kit flags of run and create to req: the kits with
// their arguments, the types to turn off and the kit options. The types
// to turn off and the kit options need at least one --kit. The template
// works only with mixin kits: the daemon refuses it for a workload kit.
// buildKitFolders then builds the kit folders of req.
func (a *app) parseKits(cmd *cobra.Command, f *createFlags, req *api.SandboxCreate) error {
	reject := rejectList(f.kit.reject)
	opts, err := a.kitOptions(cmd, &f.kit)
	if err != nil {
		return err
	}
	if len(f.kit.kits) == 0 {
		if len(reject) > 0 || opts != nil {
			return usagef(cmd, "--reject-capability and the --kit-* option flags need --kit")
		}
		return nil
	}
	refs, err := a.parseKitRefs(cmd, f.kit.kits, "--kit")
	if err != nil {
		return err
	}
	req.Kits = &refs
	if len(reject) > 0 {
		req.RejectCapabilities = &reject
	}
	req.KitOptions = opts
	return nil
}

// rejectList returns the capability types of --reject-capability without
// the empty values.
func rejectList(values []string) []string {
	out := []string{}
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// splitKitArg splits a kit value REF[,NAME=VALUE...] into the reference,
// the argument names and the argument values, in order. Each comma that
// comes before NAME= starts a new argument. Another comma is part of the
// value before it. The reference has "=" only in a Git URL, for example
// https://HOST/PATH#ref=REF&path=FOLDER. The error never has a part of s,
// because an argument value can be a secret. It tells only the place of the
// problem.
func splitKitArg(s string) (ref string, names, values []string, err error) {
	parts := strings.Split(s, ",")
	ref = parts[0]
	switch {
	case strings.TrimSpace(ref) == "":
		return "", nil, nil, errors.New("the kit reference is missing")
	case strings.Contains(ref, "=") && !gitsource.Is(ref):
		return "", nil, nil, errors.New("the value must start with the kit reference, before the arguments")
	}
	seen := map[string]bool{}
	for _, p := range parts[1:] {
		name, value, ok := strings.Cut(p, "=")
		if !ok {
			if len(names) == 0 {
				return "", nil, nil, errors.New("the text after the reference must be NAME=VALUE")
			}
			values[len(values)-1] += "," + p
			continue
		}
		if name == "" {
			return "", nil, nil, fmt.Errorf("argument %d has no name", len(names)+1)
		}
		if seen[name] {
			return "", nil, nil, fmt.Errorf("argument %d has the name of an argument before it", len(names)+1)
		}
		seen[name] = true
		names = append(names, name)
		values = append(values, value)
	}
	return ref, names, values, nil
}

// parseKitArg parses a kit value REF[,NAME=VALUE...] (see splitKitArg).
func parseKitArg(s string) (api.KitRefArgs, error) {
	ref, names, values, err := splitKitArg(s)
	if err != nil {
		return api.KitRefArgs{}, err
	}
	out := api.KitRefArgs{Ref: ref}
	if len(names) > 0 {
		args := make(map[string]string, len(names))
		for i, n := range names {
			args[n] = values[i]
		}
		out.Args = &args
	}
	return out, nil
}

// kitRefs parses the kit values of --kit, or of the arguments of a
// command. what names them in an error, for example "--kit". A relative
// path of an OCI layout becomes absolute. A kit folder builds first
// (kitbuild.go): the value then gets the reference of the kit, and the
// build arguments of the folder go to the build. kitRefs checks all the
// values before it builds a folder, so that a bad value does not come
// after a long build.
func (a *app) kitRefs(cmd *cobra.Command, list []string, what string) ([]api.KitRefArgs, error) {
	out, err := a.parseKitRefs(cmd, list, what)
	if err != nil {
		return nil, err
	}
	return out, a.buildKitFolders(cmd, out)
}

// parseKitRefs is kitRefs without the build: a kit folder and a Git source
// stay as they are.
func (a *app) parseKitRefs(cmd *cobra.Command, list []string, what string) ([]api.KitRefArgs, error) {
	out := make([]api.KitRefArgs, 0, len(list))
	for i, s := range list {
		k, err := parseKitArg(s)
		if err != nil {
			return nil, usagef(cmd, "bad %s value %d: %v. Use REF[,NAME=VALUE...]", what, i+1, err)
		}
		if !needsKitBuild(k.Ref) {
			if k.Ref, err = a.layoutRef(k.Ref); err != nil {
				return nil, err
			}
		}
		out = append(out, k)
	}
	return out, nil
}

// buildKitFolders builds the kit folders and the Git sources of refs, and
// puts the references of the kits in their places.
func (a *app) buildKitFolders(cmd *cobra.Command, refs []api.KitRefArgs) error {
	for i, k := range refs {
		if !needsKitBuild(k.Ref) {
			continue
		}
		built, err := a.folderKit(cmd, k)
		if err != nil {
			return err
		}
		refs[i] = built
	}
	return nil
}

// layoutRef makes the path of an OCI layout reference absolute, and keeps
// its tag. The daemon reads the layout on its host, and needs an absolute
// path. It returns another reference as it is.
func (a *app) layoutRef(ref string) (string, error) {
	rest, ok := strings.CutPrefix(ref, kitLayoutPrefix)
	if !ok || rest == "" || strings.HasPrefix(rest, "/") || filepath.IsAbs(rest) {
		return ref, nil
	}
	p, tag := rest, ""
	base := rest[strings.LastIndexAny(rest, `/\`)+1:]
	if i := strings.LastIndex(base, ":"); i >= 0 {
		cut := len(rest) - len(base) + i
		p, tag = rest[:cut], rest[cut:]
	}
	abs, err := a.absPath(p)
	if err != nil {
		return "", err
	}
	return kitLayoutPrefix + abs + tag, nil
}

// normalKitRef returns the normal form of a kit reference, so that
// "acme/kit:1" and "docker.io/acme/kit:1" are the same kit. It returns an
// OCI layout reference, or a reference that is not valid, as it is.
func normalKitRef(ref string) string {
	if strings.HasPrefix(ref, kitLayoutPrefix) {
		return ref
	}
	if n, err := imageref.Normalise(ref); err == nil {
		return n
	}
	return ref
}

// sameKits tells if the sandbox sb has the kits refs, in the same order.
func sameKits(sb *api.Sandbox, refs []api.KitRefArgs) bool {
	if sb.Kit == nil || len(sb.Kit.Refs) != len(refs) {
		return false
	}
	for i, r := range refs {
		if normalKitRef(sb.Kit.Refs[i]) != normalKitRef(r.Ref) {
			return false
		}
	}
	return true
}

// kitArgsGiven tells if a kit of refs has arguments.
func kitArgsGiven(refs []api.KitRefArgs) bool {
	return slices.ContainsFunc(refs, func(r api.KitRefArgs) bool { return r.Args != nil && len(*r.Args) > 0 })
}

// Poll intervals of waitKitOp: the first delay, and the longest delay.
// After an answer to a kit approval, the delay starts again at
// kitPollMin.
var (
	kitPollMin = 50 * time.Millisecond
	kitPollMax = time.Second
)

// waitKitOp waits for a create or a recreate of a sandbox with kits, and
// prints its progress to stderr. When the kits need a kit approval for
// the sandbox, it shows the new permissions and asks in the terminal (see
// answerKitApproval). names are the names of the sandbox that the caller
// knows. waitKitOp also finds the name from the target of the operation.
// asked tells that the operation asked an approval.
func (a *app) waitKitOp(ctx context.Context, c *client.Client, opID, what string, names ...string) (op *api.Operation, asked bool, err error) {
	known := map[string]bool{}
	for _, n := range names {
		if n != "" {
			known[n] = true
		}
	}
	resolved := false
	handled := map[string]bool{}
	listApprovals := true
	last := ""
	delay := kitPollMin
	for {
		if op, err = c.GetOperation(ctx, opID); err != nil {
			return nil, asked, err
		}
		if p := str(op.Progress); p != "" && p != last {
			last = p
			a.infof("%s: %s", what, clean(p))
		}
		if op.State == api.OperationStateSucceeded || op.State == api.OperationStateFailed {
			// Wait gives the error of a failed operation.
			op, err = c.Wait(ctx, opID)
			return op, asked, err
		}
		if listApprovals {
			list, err := c.ListApprovals(ctx)
			if client.IsForbidden(err) || client.IsUnauthenticated(err) {
				// The token cannot read the approvals. The operation
				// still ends: another client answers the approval, or
				// it expires.
				listApprovals = false
			}
			tried := false
			for _, ap := range list {
				if !isKit(ap) || handled[ap.Id] || (ap.State != "" && ap.State != api.ApprovalStatePending) {
					continue
				}
				if !known[ap.Sandbox] && !resolved && !tried && op.Target != nil && *op.Target != "" {
					// Find the name of the sandbox one time. When the
					// read fails, try again at the next poll, so that
					// the approval of this sandbox does not stay open.
					tried = true
					known[*op.Target] = true
					if sb, err := c.GetSandbox(ctx, *op.Target); err == nil {
						known[sb.Name] = true
						resolved = true
					}
				}
				if !known[ap.Sandbox] {
					continue
				}
				handled[ap.Id], asked = true, true
				if err := a.answerKitApproval(ctx, c, ap); err != nil {
					return nil, asked, err
				}
				delay = kitPollMin
			}
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return op, asked, ctx.Err()
		case <-t.C:
		}
		delay = min(delay*3/2, kitPollMax)
	}
}

// answerKitApproval answers a kit approval of a create or a recreate that
// this command started:
//
//   - With --no-input, it denies the approval. The operation then fails
//     with a hint that tells how to store a grant for the kits.
//   - When stdin is not a terminal, it tells how to answer the approval
//     with another command, and does not answer.
//   - Else it shows the new permissions on stderr and asks.
func (a *app) answerKitApproval(ctx context.Context, c *client.Client, ap api.Approval) error {
	if a.noInput {
		a.infof("The kits of sandbox %s ask for new permissions, and --no-input is set. Sandpit denies the approval %s.", kitCell(ap.Sandbox), clean(ap.Id))
		return a.sendKitAnswer(ctx, c, ap.Id, api.ApprovalAnswer{Decision: api.ApprovalAnswerDecisionDeny, Scope: ptr(api.ApprovalAnswerScopeOnce)})
	}
	if !a.term.StdinIsTerminal() {
		a.infof("The kits of sandbox %s ask for new permissions. Show them with: sandpit approvals", kitCell(ap.Sandbox))
		a.infof("Then answer with: sandpit approve %s, or: sandpit deny %s", clean(ap.Id), clean(ap.Id))
		return nil
	}
	a.printKitPrompt(ap)
	fmt.Fprint(a.errOut, "Allow the new permissions? y: yes, this time; a: always, and store a grant; N: no [y/a/N] ")
	ans, err := a.readAnswer(ctx)
	if ctx.Err() != nil {
		// Ctrl-C: the caller cancels the operation, so it needs no answer.
		fmt.Fprintln(a.errOut)
		return ctx.Err()
	}
	if err != nil {
		ans = ""
	}
	answer := api.ApprovalAnswer{Decision: api.ApprovalAnswerDecisionDeny, Scope: ptr(api.ApprovalAnswerScopeOnce)}
	switch strings.ToLower(ans) {
	case "y", "yes":
		answer.Decision = api.ApprovalAnswerDecisionAllow
	case "a", "always":
		answer.Decision = api.ApprovalAnswerDecisionAllow
		answer.Scope = ptr(api.ApprovalAnswerScopeAlways)
	}
	if answer.Decision == api.ApprovalAnswerDecisionAllow && ap.Kit != nil {
		reject, err := a.askOptionalTypes(ctx, deref(ap.Kit.Optional))
		if err != nil {
			return err
		}
		if len(reject) > 0 {
			answer.Reject = &reject
		}
	}
	if err := a.sendKitAnswer(ctx, c, ap.Id, answer); err != nil {
		return err
	}
	switch {
	case answer.Decision == api.ApprovalAnswerDecisionDeny:
		a.infof("Denied the new permissions of the kits.")
	case *answer.Scope == api.ApprovalAnswerScopeAlways:
		a.infof("Allowed the new permissions of the kits, and stored a grant.")
	default:
		a.infof("Allowed the new permissions of the kits for this time.")
	}
	return nil
}

// sendKitAnswer answers the approval id. An approval that is not open any
// more, for example because another client answered it, gives a warning
// and no error. A token that cannot answer approvals also gives a
// warning: the operation goes on, and another client can answer.
func (a *app) sendKitAnswer(ctx context.Context, c *client.Client, id string, answer api.ApprovalAnswer) error {
	_, err := c.AnswerApproval(ctx, id, answer)
	switch {
	case client.IsNotFound(err):
		a.warnf("the approval %s is not open any more. Another client answered it, or it expired.", clean(id))
		return nil
	case client.IsForbidden(err) || client.IsUnauthenticated(err):
		a.warnf("this token cannot answer approvals. Answer the approval %s with a token that has the admin scope: sandpit approve %s, or: sandpit deny %s", clean(id), clean(id), clean(id))
		return nil
	}
	return err
}

// deref returns the slice of p, or nil.
func deref[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

// optionalType is one optional capability type of a kit approval.
type optionalType struct {
	// typ is the type without the namespace, for the reject list.
	typ string
	// text is the type with the names of its capabilities.
	text string
}

// optionalTypes returns the types of the optional capabilities of a kit
// approval in order, each type one time. The text of a type has the names
// of its capabilities, for example "volume@1 (cache, data)". An answer
// turns off a type with all its capabilities.
func optionalTypes(list []api.KitCapability) []optionalType {
	var out []optionalType
	names := map[string][]string{}
	for _, cp := range list {
		t := shortType(cp.Type)
		if t == "" {
			continue
		}
		if _, ok := names[t]; !ok {
			out = append(out, optionalType{typ: t})
			names[t] = []string{}
		}
		if n := str(cp.Name); n != "" && !slices.Contains(names[t], n) {
			names[t] = append(names[t], n)
		}
	}
	for i := range out {
		out[i].text = out[i].typ
		if n := names[out[i].typ]; len(n) > 0 {
			out[i].text += " (" + strings.Join(n, ", ") + ")"
		}
	}
	return out
}

// printKitPrompt writes the new permissions of a kit approval to stderr.
func (a *app) printKitPrompt(ap api.Approval) {
	w := a.errOut
	fmt.Fprintf(w, "The kits of sandbox %s ask for new permissions.\n", kitCell(ap.Sandbox))
	k := ap.Kit
	if k == nil {
		return
	}
	if n := str(k.DisplayName); n != "" {
		fmt.Fprintf(w, "Kits: %s\n", kitLine(n))
	}
	fmt.Fprintf(w, "Identity: %s\n", kitLine(k.Identity))
	for _, r := range deref(k.Refs) {
		fmt.Fprintf(w, "Reference: %s\n", kitLine(r))
	}
	for _, l := range wideningLines(k.Widenings) {
		fmt.Fprintf(w, "  %s\n", l)
	}
	if warn := str(ap.Warning); warn != "" {
		fmt.Fprintf(w, "Warning: %s\n", kitLine(warn))
	}
	if opt := optionalTypes(deref(k.Optional)); len(opt) > 0 {
		var types []string
		for _, o := range opt {
			types = append(types, o.text)
		}
		fmt.Fprintf(w, "Optional: %s\n", kitLine(strings.Join(types, ", ")))
	}
	for _, l := range retainedLines(deref(k.RetainedVolumes)) {
		fmt.Fprintf(w, "%s\n", l)
	}
}

// retainedLines returns one line for each kept volume that a kit sandbox
// gets again with its data: the guest path, the volume name and the disk
// space. The path can come partly from the kits, so the lines are escaped
// for a terminal.
func retainedLines(vols []api.KitRetainedVolume) []string {
	out := make([]string, 0, len(vols))
	for _, v := range vols {
		line := v.Path + " (volume " + v.Name
		if v.UsedBytes != nil && *v.UsedBytes >= 0 {
			line += ", " + humanSize(*v.UsedBytes)
		}
		out = append(out, "Kept volume: "+kitLine(line+")"))
	}
	return out
}

// wideningLines returns the lines that show widenings: one line for each
// widening, and one more line for each warning. The lines are safe for a
// terminal.
func wideningLines(ws []api.KitWidening) []string {
	var out []string
	for _, w := range ws {
		line := w.Kind
		if w.Type != "" {
			line += " (" + shortType(w.Type) + ")"
		}
		if d := str(w.Detail); d != "" {
			line += ": " + d
		}
		out = append(out, "New: "+kitLine(line))
		if warn := str(w.Warning); warn != "" {
			out = append(out, "  Warning: "+kitLine(warn))
		}
	}
	return out
}

// surfaceLines returns the entries of a permission surface that are not
// empty, as sorted lines "name: value, value". The lines are safe for a
// terminal.
func surfaceLines(s map[string]any) []string {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		v := surfaceValue(s[k])
		if v == "" {
			continue
		}
		out = append(out, kitLine(k+": "+v))
	}
	return out
}

// surfaceValue returns one value of a permission surface as text, or ""
// for an empty value. A list of strings becomes "a, b". Other values
// become compact JSON.
func surfaceValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if !x {
			return ""
		}
		return "true"
	case []any:
		parts := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				parts = append(parts, s)
				continue
			}
			parts = append(parts, compactJSON(e))
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
	}
	return compactJSON(v)
}

// compactJSON returns v as compact JSON text.
func compactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// printSurface writes the lines of a permission surface under a heading.
func printSurface(w io.Writer, s map[string]any) {
	fmt.Fprintln(w, "Permissions:")
	lines := surfaceLines(s)
	if len(lines) == 0 {
		fmt.Fprintln(w, "  none")
	}
	for _, l := range lines {
		fmt.Fprintf(w, "  %s\n", l)
	}
}

// shortDigest returns the first 12 hex digits of a digest, with its
// algorithm.
func shortDigest(d string) string {
	alg, hex, ok := strings.Cut(d, ":")
	if !ok || len(hex) <= 12 {
		return d
	}
	return alg + ":" + hex[:12]
}

// yesNo returns "yes" or "no".
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// printKitInspection writes a summary of a kit inspection: the kits, the
// capabilities, the permission surface, the widenings, the types that the
// daemon does not support, and the warnings. All kit text is escaped.
func printKitInspection(w io.Writer, ins *api.KitInspection) {
	fmt.Fprintln(w, "Kits:")
	t := newTable(w, "REFERENCE", "KIND", "NAME", "VERSION", "DIGEST")
	for _, k := range ins.Kits {
		t.row(kitCell(k.Ref), kitCell(string(k.Kind)), kitCell(str(k.DisplayName)), kitCell(str(k.Version)), kitCell(shortDigest(k.Digest)))
	}
	_ = t.flush()
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Capabilities:")
	if len(ins.Capabilities) == 0 {
		fmt.Fprintln(w, "  none")
	} else {
		t = newTable(w, "TYPE", "NAME", "KIT", "OPTIONAL", "STATE")
		for _, cp := range ins.Capabilities {
			optional := cp.Optional != nil && *cp.Optional
			t.row(kitCell(shortType(cp.Type)), kitCell(str(cp.Name)), kitCell(str(cp.Kit)), yesNo(optional), kitCell(capabilityState(cp)))
		}
		_ = t.flush()
	}
	fmt.Fprintln(w)
	printSurface(w, ins.Surface)
	fmt.Fprintln(w)
	if len(ins.Widenings) == 0 {
		// No widening: the stored grant covers the permissions, or the
		// kits ask for no permission.
		fmt.Fprintln(w, "New permissions: none. A create with these kits needs no kit approval.")
	} else {
		fmt.Fprintln(w, "New permissions (no grant covers them):")
		for _, l := range wideningLines(ins.Widenings) {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}
	if u := deref(ins.Unsupported); len(u) > 0 {
		fmt.Fprintf(w, "Not supported: %s\n", kitLine(strings.Join(u, ", ")))
	}
	for _, warn := range deref(ins.Warnings) {
		fmt.Fprintf(w, "Warning: %s\n", kitLine(warn))
	}
}

// capabilityState returns the decision of the daemon for a capability:
// "selected", "skipped: REASON", "supported" or "not supported".
func capabilityState(cp api.KitCapability) string {
	if d := cp.Decision; d != nil {
		if d.Accepted {
			return "selected"
		}
		if m := str(d.Message); m != "" {
			return "skipped: " + m
		}
		return "skipped"
	}
	if cp.Claimed {
		return "supported"
	}
	return "not supported"
}

// printSandboxKit writes a summary of the kit state of a sandbox: the
// kits with the names of their arguments, the phase, the selected and the
// skipped capabilities, and the permission surface. The argument values
// never show. All kit text is escaped.
func printSandboxKit(w io.Writer, name string, sk *api.SandboxKit) {
	fmt.Fprintf(w, "Kits of sandbox %s:\n", kitCell(name))
	for _, r := range sk.Refs {
		line := r.Ref
		if r.Args != nil && len(*r.Args) > 0 {
			names := make([]string, 0, len(*r.Args))
			for n := range *r.Args {
				names = append(names, n)
			}
			sort.Strings(names)
			line += " (arguments: " + strings.Join(names, ", ") + ")"
		}
		fmt.Fprintf(w, "  %s\n", kitLine(line))
	}
	phase := "-"
	if sk.Phase != nil && *sk.Phase != "" {
		phase = kitCell(string(*sk.Phase))
	}
	fmt.Fprintf(w, "Phase: %s\n", phase)
	if vols := deref(sk.RetainedVolumes); len(vols) > 0 {
		fmt.Fprintln(w, "The sandbox got these kept volumes of an earlier sandbox again, with their data:")
		for _, l := range retainedLines(vols) {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}
	var selected, skipped []map[string]any
	if s := sk.Selection; s != nil {
		selected, skipped = deref(s.Selected), deref(s.Skipped)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Selected capabilities:")
	if len(selected) == 0 {
		fmt.Fprintln(w, "  none")
	} else {
		t := newTable(w, "KIT", "PATH", "NAME", "TYPES")
		for _, rec := range selected {
			t.row(kitCell(recString(rec, "kit")), kitCell(recString(rec, "path")), kitCell(recString(rec, "name")), kitCell(strings.Join(memberTypes(rec), ", ")))
		}
		_ = t.flush()
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Skipped capabilities:")
	if len(skipped) == 0 {
		fmt.Fprintln(w, "  none")
	} else {
		t := newTable(w, "KIT", "PATH", "NAME", "TYPES", "REASON")
		for _, rec := range skipped {
			t.row(kitCell(recString(rec, "kit")), kitCell(recString(rec, "path")), kitCell(recString(rec, "name")), kitCell(strings.Join(memberTypes(rec), ", ")), kitCell(skipReason(rec)))
		}
		_ = t.flush()
	}
	fmt.Fprintln(w)
	var surface map[string]any
	if sk.Surface != nil {
		surface = *sk.Surface
	}
	printSurface(w, surface)
}

// recString returns the string field key of a selection record, or "".
func recString(rec map[string]any, key string) string {
	s, _ := rec[key].(string)
	return s
}

// recTypes returns the strings of the list field key of a selection
// record, without the namespace of the Kit Specification.
func recTypes(rec map[string]any, key string) []string {
	list, _ := rec[key].([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		if s, ok := e.(string); ok {
			out = append(out, shortType(s))
		}
	}
	return out
}

// memberTypes returns the capability types of the members of a selection
// record. An older daemon does not send the types: the function then
// returns the paths of the members in the kit descriptor.
func memberTypes(rec map[string]any) []string {
	if t := recTypes(rec, "types"); len(t) > 0 {
		return t
	}
	return recTypes(rec, "members")
}

// skipReason returns why a capability request was skipped: the types that
// the user turned off, and the messages of the decisions that did not
// accept a member.
func skipReason(rec map[string]any) string {
	var parts []string
	if r := recTypes(rec, "rejected"); len(r) > 0 {
		parts = append(parts, "turned off: "+strings.Join(r, ", "))
	}
	list, _ := rec["decisions"].([]any)
	for _, e := range list {
		d, _ := e.(map[string]any)
		if ok, _ := d["accepted"].(bool); ok {
			continue
		}
		if m, _ := d["message"].(string); m != "" && !slices.Contains(parts, m) {
			parts = append(parts, m)
		}
	}
	return strings.Join(parts, "; ")
}

func (a *app) kitCmd() *cobra.Command {
	cmd := groupCmd("kit", "Manage kits, kit grants and kit storage")
	cmd.Aliases = []string{"kits"}
	cmd.Long = `A kit is an OCI image with a kit descriptor. A workload kit gives the image
of a sandbox. A mixin kit adds to the workload kit. Make a sandbox from kits
with sandpit run AGENT --kit REF or sandpit create AGENT --kit REF.

A kit asks for capabilities, for example network access, credentials or
host folders. These give the permissions of the sandbox. A grant records
the permissions that you accept for a set of kits. Without a grant, a
create asks for a kit approval.

A kit folder on this computer (a reference that starts with ".", "/" or
"~/") or a Git URL builds first: see sandpit kit build.

The display names, the descriptions and the permissions come from the
kits. The commands show them as escaped text.`
	cmd.AddCommand(a.kitPullCmd(), a.kitBuildCmd(), a.kitPushCmd(), a.kitLsCmd(), a.kitInspectCmd(), a.kitRmCmd(), a.kitSelectionCmd(),
		a.kitGrantsCmd(), a.kitGrantCmd(), a.kitRevokeCmd(), a.kitVolumesCmd(), a.kitHostMountsCmd())
	return cmd
}

func (a *app) kitPullCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pull REF",
		Short: "Pull a kit image",
		Long: `Pull pulls a kit image into the kit store of the host. REF is a registry
reference, or oci-layout:PATH[:TAG] for an OCI layout on the daemon host. A
relative PATH starts at the current folder.`,
		Example: `  sandpit kit pull ghcr.io/acme/agent-kit:1
  sandpit kit pull oci-layout:./build/kit:1`,
		Args: exactArgs(1, "one kit reference"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := a.layoutRef(args[0])
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			a.infof("Pulling %s...", clean(ref))
			op, err := c.PullKit(ctx, ref)
			if err != nil {
				return err
			}
			if op, err = a.waitOp(ctx, c, op.Id, "pull"); err != nil {
				return err
			}
			if op.Target != nil && *op.Target != "" {
				ref = *op.Target
			}
			k := a.findKit(ctx, c, ref)
			switch {
			case a.jsonOut():
				if k != nil {
					return a.printJSON(k)
				}
				return a.printJSON(op)
			case a.quiet:
				_, err := fmt.Fprintln(a.out, kitCell(ref))
				return err
			case k != nil:
				_, err := fmt.Fprintf(a.out, "Pulled %s (%s, %s).\n", kitCell(k.Ref), kitCell(k.Digest), humanSize(k.SizeBytes))
				return err
			}
			_, err = fmt.Fprintf(a.out, "Pulled %s.\n", kitCell(ref))
			return err
		},
	}
}

// findKit returns the kit with the reference ref from the kit store, or
// nil.
func (a *app) findKit(ctx context.Context, c *client.Client, ref string) *api.Kit {
	list, err := c.ListKits(ctx)
	if err != nil {
		return nil
	}
	norm := normalKitRef(ref)
	for i, k := range list {
		if k.Ref == ref || normalKitRef(k.Ref) == norm || slices.Contains(deref(k.Refs), ref) {
			return &list[i]
		}
	}
	return nil
}

func (a *app) kitLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the kits on the host",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListKits(cmd.Context())
			if err != nil {
				return err
			}
			sort.Slice(list, func(i, j int) bool { return list[i].Ref < list[j].Ref })
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.Kit{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, k := range list {
					fmt.Fprintln(a.out, kitCell(k.Ref))
				}
				return nil
			}
			head := []string{"ID", "REFERENCE", "KIND", "NAME", "VERSION", "CAPABILITIES", "SIZE", "PULLED", "IN USE"}
			signed := slices.ContainsFunc(list, func(k api.Kit) bool { return k.SignedBy != nil })
			if signed {
				head = append(head, signedHead)
			}
			t := newTable(a.out, head...)
			for _, k := range list {
				row := []string{kitCell(k.Id), kitCell(k.Ref), kitCell(string(k.Kind)), kitCell(str(k.DisplayName)), kitCell(str(k.Version)),
					fmt.Sprint(len(k.Capabilities)), humanSize(k.SizeBytes), ago(k.PulledAt), yesNo(k.InUse != nil && *k.InUse)}
				if signed {
					row = append(row, signedCell(k.SignedBy))
				}
				t.row(row...)
			}
			return t.flush()
		},
	}
}

func (a *app) kitRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm REF|ID...",
		Aliases: []string{"remove"},
		Short:   "Remove kits that no sandbox uses",
		Args:    minArgs(1, "one or more kit references or IDs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(ref string) error {
				if err := c.RemoveKit(cmd.Context(), ref); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, kitCell(ref))
				return err
			})
		},
	}
}

func (a *app) kitInspectCmd() *cobra.Command {
	var reject []string
	var agent string
	cmd := &cobra.Command{
		Use:   "inspect REF[,NAME=VALUE...]... [--agent AGENT] [--reject-capability TYPE]...",
		Short: "Show the capabilities and the permissions of kits",
		Long: `Inspect composes kits as a create does, and shows the result. It makes
no sandbox and no grant. Give the workload kit first, then the mixin kits.
With mixin kits only, --agent names the agent that they add to. Give the
arguments of a kit after its reference, for example
ghcr.io/acme/kit:1,region=eu. The kits must be in the kit store, or be OCI
layouts on the daemon host. A kit folder on this computer (./DIR) builds
first and goes into the kit store, as with sandpit kit build.

The summary shows each capability and the decision of the daemon, the
permissions of the kits, and the new permissions: the permissions that no
grant covers. A create with new permissions asks for a kit approval.`,
		Example: `  sandpit kit inspect ghcr.io/acme/agent-kit:1 ghcr.io/acme/tools-kit:2
  sandpit kit inspect --agent claude ghcr.io/acme/tools-kit:2
  sandpit kit inspect ghcr.io/acme/agent-kit:1 --reject-capability clipboard@1`,
		Args: minArgs(1, "one or more kit references"),
		RunE: func(cmd *cobra.Command, args []string) error {
			kits, err := a.kitRefs(cmd, args, "kit")
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			req := api.KitInspectRequest{Kits: kits, Agent: textPtr(agent)}
			if r := rejectList(reject); len(r) > 0 {
				req.RejectCapabilities = &r
			}
			ins, err := c.InspectKit(cmd.Context(), req)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(ins)
			}
			printKitInspection(a.out, ins)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&reject, "reject-capability", nil, "optional capability type of the kits to turn off, for example volume@1 (repeatable)")
	cmd.Flags().StringVar(&agent, "agent", "", "built-in agent that mixin kits add to, for example claude (default shell)")
	return cmd
}

func (a *app) kitSelectionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "selection NAME",
		Short: "Show the kits, the capabilities and the permissions of a sandbox",
		Long: `Selection shows the kit state of a sandbox: its kits with the names of
their arguments, the kit phase, the capability requests that the daemon
selected and skipped, and the permissions of the sandbox. A skipped request
shows the reason. The argument values never show.`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			sk, err := c.SandboxKit(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(sk)
			}
			printSandboxKit(a.out, args[0], sk)
			return nil
		},
	}
}

func (a *app) kitGrantsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "grants",
		Short: "List the kit grants",
		Long: `Grants lists the stored kit grants. A grant records the permissions that you
accepted for a set of kits. Its identity names the repository and the
digest of each kit. Remove a grant with sandpit kit revoke ID.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListKitGrants(cmd.Context())
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.KitGrant{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, g := range list {
					fmt.Fprintln(a.out, kitCell(g.Id))
				}
				return nil
			}
			t := newTable(a.out, "ID", "IDENTITY", "TURNED OFF", "APPROVED")
			for _, g := range list {
				var off []string
				for _, r := range deref(g.Rejected) {
					off = append(off, shortType(r))
				}
				t.row(kitCell(g.Id), kitCell(g.Identity), kitCell(strings.Join(off, ", ")), ago(g.ApprovedAt))
			}
			return t.flush()
		},
	}
}

func (a *app) kitGrantCmd() *cobra.Command {
	var reject []string
	var agent string
	var yes bool
	cmd := &cobra.Command{
		Use:   "grant REF[,NAME=VALUE...]... [--agent AGENT] [--reject-capability TYPE]... [--yes]",
		Short: "Store a grant for the permissions of kits",
		Long: `Grant composes kits as a create does, shows their permissions, and asks
before it stores a grant for them. Then a create with these kits needs no
kit approval. Give the workload kit first, then the mixin kits, as at the
create. With mixin kits only, --agent names the agent of the create. A
grant replaces the grant of the same kits.

With --yes, grant does not ask. With --no-input, or when stdin is not a
terminal, grant needs --yes when the kits have new permissions. A grant
needs the admin scope.`,
		Example: `  sandpit kit grant ghcr.io/acme/agent-kit:1
  sandpit kit grant --agent claude ghcr.io/acme/tools-kit:2
  sandpit kit grant ghcr.io/acme/agent-kit:1 ghcr.io/acme/tools-kit:2 --reject-capability clipboard@1`,
		Args: minArgs(1, "one or more kit references"),
		RunE: func(cmd *cobra.Command, args []string) error {
			kits, err := a.kitRefs(cmd, args, "kit")
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			ireq := api.KitInspectRequest{Kits: kits, Agent: textPtr(agent)}
			r := rejectList(reject)
			if len(r) > 0 {
				ireq.RejectCapabilities = &r
			}
			ins, err := c.InspectKit(ctx, ireq)
			if err != nil {
				return err
			}
			w := a.out
			if a.jsonOut() || a.quiet {
				w = a.errOut
			}
			printKitInspection(w, ins)
			if u := deref(ins.Unsupported); len(u) > 0 {
				return &cmdError{msg: "this daemon does not support capability types that the kits need: " + kitLine(strings.Join(u, ", ")),
					hint: "A create with these kits fails. Use other kits."}
			}
			if len(ins.Widenings) > 0 && !yes {
				if !a.canAsk() {
					return &cmdError{msg: "the kits have new permissions, and the grant needs a confirmation",
						hint: "Check the permissions above, then run the command again with --yes."}
				}
				fmt.Fprint(a.errOut, "Store a grant for these permissions? [y/N] ")
				ans, err := a.readLine()
				if err != nil || !slices.Contains([]string{"y", "yes"}, strings.ToLower(ans)) {
					return errDeclined
				}
			}
			greq := api.KitGrantRequest{Kits: kits, Agent: textPtr(agent), Accept: ptr(acceptTypes(ins))}
			if len(r) > 0 {
				greq.RejectCapabilities = &r
			}
			g, err := c.PutKitGrant(ctx, greq)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(g)
			case a.quiet:
				_, err := fmt.Fprintln(a.out, kitCell(g.Id))
				return err
			}
			_, err = fmt.Fprintf(a.out, "Stored grant %s for %s.\n", kitCell(g.Id), kitLine(g.Identity))
			return err
		},
	}
	cmd.Flags().StringArrayVar(&reject, "reject-capability", nil, "optional capability type of the kits to turn off, for example volume@1 (repeatable)")
	cmd.Flags().StringVar(&agent, "agent", "", "built-in agent that mixin kits add to, for example claude (default shell)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "store the grant and do not ask")
	return cmd
}

// acceptTypes returns the capability types that the summary of a kit
// inspection showed: the types of the widenings first, then the types of
// the capabilities that the daemon did not skip. The daemon stores no
// grant when the kits need a type that is not in this list, for example
// because a kit changed after the inspection. The list has at most
// maxAcceptTypes types.
func acceptTypes(ins *api.KitInspection) []string {
	out := []string{}
	add := func(t string) {
		t = shortType(t)
		if t != "" && len(out) < maxAcceptTypes && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	for _, w := range ins.Widenings {
		add(w.Type)
	}
	for _, cp := range ins.Capabilities {
		if cp.Decision == nil || cp.Decision.Accepted {
			add(cp.Type)
		}
	}
	return out
}

func (a *app) kitRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke ID...",
		Short: "Remove kit grants",
		Long: `Revoke removes kit grants. The next create with these kits asks for a kit
approval again. The sandboxes that exist keep their permissions. List the
grants with sandpit kit grants. A revoke needs the admin scope.`,
		Args: minArgs(1, "one or more grant IDs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(id string) error {
				if err := c.DeleteKitGrant(cmd.Context(), id); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(id))
				return err
			})
		},
	}
}

func (a *app) kitVolumesCmd() *cobra.Command {
	cmd := groupCmd("volumes", "Manage the volumes of kits")
	cmd.Aliases = []string{"volume"}
	cmd.Long = `A kit can ask for a volume (volume@1): a folder in the sandbox with data
that stays. A block volume keeps its data on the host disk, also after the
sandbox is removed. A tmpfs volume keeps its data in memory, and is empty
after each stop.`
	var sandbox, name string
	ls := &cobra.Command{
		Use:     "ls [--sandbox NAME] [--name VOLUME]",
		Aliases: []string{"list"},
		Short:   "List the volumes of kits",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var params api.ListVolumesParams
			if sandbox != "" {
				params.Sandbox = &sandbox
			}
			if name != "" {
				params.Name = &name
			}
			list, err := c.ListVolumes(cmd.Context(), &params)
			if err != nil {
				return err
			}
			sort.Slice(list, func(i, j int) bool {
				if list[i].Sandbox != list[j].Sandbox {
					return list[i].Sandbox < list[j].Sandbox
				}
				return list[i].Name < list[j].Name
			})
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.Volume{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, v := range list {
					fmt.Fprintln(a.out, kitCell(v.Name))
				}
				return nil
			}
			t := newTable(a.out, "NAME", "SANDBOX", "PATH", "STORAGE", "SIZE", "USED", "IN USE", "OWNER", "CREATED")
			for _, v := range list {
				size, used, created := "", "", ""
				if v.SizeBytes != nil {
					size = humanSize(*v.SizeBytes)
				}
				if v.UsedBytes != nil {
					used = humanSize(*v.UsedBytes)
				}
				if v.CreatedAt != nil {
					created = ago(*v.CreatedAt)
				}
				t.row(kitCell(v.Name), kitCell(v.Sandbox), kitCell(v.Path), kitCell(string(v.Storage)), size, used, yesNo(v.InUse), kitCell(str(v.Owner)), created)
			}
			return t.flush()
		},
	}
	ls.Flags().StringVar(&sandbox, "sandbox", "", "show only the volumes of this sandbox")
	ls.Flags().StringVar(&name, "name", "", "show only the volumes with this name")
	_ = ls.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	var rmSandbox string
	rm := &cobra.Command{
		Use:     "rm VOLUME... [--sandbox NAME]",
		Aliases: []string{"remove"},
		Short:   "Remove volumes of kits and their data",
		Long: `Rm removes volumes of kits and their data. A running sandbox cannot lose a
volume. Give --sandbox when more than one sandbox has a volume with the
same name.`,
		Args: minArgs(1, "one or more volume names"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var params api.RemoveVolumeParams
			if rmSandbox != "" {
				params.Sandbox = &rmSandbox
			}
			return a.each(args, func(v string) error {
				if err := c.RemoveVolume(cmd.Context(), v, &params); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(v))
				return err
			})
		},
	}
	rm.Flags().StringVar(&rmSandbox, "sandbox", "", "the sandbox of the volumes")
	_ = rm.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	cmd.AddCommand(ls, rm, a.kitVolumesPruneCmd())
	return cmd
}

func (a *app) kitHostMountsCmd() *cobra.Command {
	cmd := groupCmd("host-mounts", "Manage the host folders of kits")
	cmd.Aliases = []string{"host-mount"}
	cmd.Long = `A kit can ask for a host folder (host-mount@1). The daemon makes the folder
on the host and keeps it for the kit identity. A kit never names a host
path.`
	var ref string
	ls := &cobra.Command{
		Use:     "ls [--ref REF]",
		Aliases: []string{"list"},
		Short:   "List the host folders of kits",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var params api.ListHostMountsParams
			if ref != "" {
				r, err := a.layoutRef(ref)
				if err != nil {
					return err
				}
				params.Ref = &r
			}
			list, err := c.ListHostMounts(cmd.Context(), &params)
			if err != nil {
				return err
			}
			sort.Slice(list, func(i, j int) bool {
				if list[i].Identity != list[j].Identity {
					return list[i].Identity < list[j].Identity
				}
				return list[i].Path < list[j].Path
			})
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.HostMount{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, h := range list {
					fmt.Fprintln(a.out, kitCell(h.Id))
				}
				return nil
			}
			t := newTable(a.out, "ID", "IDENTITY", "PATH", "HOST PATH", "SIZE", "IN USE")
			for _, h := range list {
				size := ""
				if h.SizeBytes != nil {
					size = humanSize(*h.SizeBytes)
				}
				t.row(kitCell(h.Id), kitCell(h.Identity), kitCell(h.Path), kitCell(h.HostPath), size, yesNo(h.InUse != nil && *h.InUse))
			}
			return t.flush()
		},
	}
	ls.Flags().StringVar(&ref, "ref", "", "show only the folders of this kit reference")
	rm := &cobra.Command{
		Use:     "rm ID...",
		Aliases: []string{"remove"},
		Short:   "Remove host folders of kits and their data",
		Long:    "Rm removes host folders of kits and their data. A running sandbox cannot lose a folder.",
		Args:    minArgs(1, "one or more host folder IDs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(id string) error {
				if err := c.RemoveHostMount(cmd.Context(), id); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(id))
				return err
			})
		},
	}
	cmd.AddCommand(ls, rm)
	return cmd
}

func (a *app) recreateCmd() *cobra.Command {
	var f kitFlags
	cmd := &cobra.Command{
		Use:   "recreate NAME [--kit REF[,NAME=VALUE...]]... [--reject-capability TYPE]...",
		Short: "Make a kit sandbox again from its kits",
		Long: `Recreate makes the root disk of a kit sandbox again from its kits. It pulls
the kits again, so that a tag that moved gives the new kit. Then it stops
the sandbox if it runs, removes the changes to its root file system, and
starts it again if it ran before. The install phase of the kits runs again.

The sandbox keeps its ID, its name, its workspace and its kit volumes. Give
--kit to change the kits or their arguments. Give --reject-capability to
change the optional types that are turned off. A kit option flag replaces
all the kit options of the sandbox.

When the new kits ask for more permissions than the sandbox had, the
recreate needs a grant or a kit approval, as at the create. In a terminal,
recreate shows the new permissions and asks.`,
		Example: `  sandpit recreate my-kit-box
  sandpit recreate my-kit-box --kit ghcr.io/acme/agent-kit:2
  sandpit recreate my-kit-box --reject-capability clipboard@1
  sandpit recreate my-kit-box --reject-capability ''`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			var req api.SandboxRecreate
			var err error
			// The kit options first: a kit folder in --kit builds, and
			// that takes long.
			if req.KitOptions, err = a.kitOptions(cmd, &f); err != nil {
				return err
			}
			kits, err := a.parseKitRefs(cmd, f.kits, "--kit")
			if err != nil {
				return err
			}
			if flagChanged(cmd.Flags(), "reject-capability") {
				// An empty list turns on all the optional types again.
				r := rejectList(f.reject)
				req.RejectCapabilities = &r
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			agent := ""
			if len(kits) > 0 {
				req.Kits = &kits
				// Before the build of a kit folder, so that a wrong name
				// does not come after it.
				sb, err := c.GetSandbox(ctx, name)
				switch {
				case err == nil:
					agent = sb.Agent
				case client.IsNotFound(err):
					return err
				}
				if err := a.buildKitFolders(cmd, kits); err != nil {
					return err
				}
			}
			a.infof("Making sandbox %s again...", clean(name))
			op, err := a.runKitOp(ctx, c, kitOp{
				name: name, agent: agent, kits: kits, reject: &req.RejectCapabilities,
				run: func() (*api.Operation, bool, error) {
					op, err := c.RecreateSandbox(ctx, name, req)
					if err != nil {
						return nil, false, err
					}
					return a.waitKitOp(ctx, c, op.Id, "recreate", name)
				},
			})
			if err != nil {
				return err
			}
			sb := op.Sandbox
			if sb == nil {
				if sb, err = c.GetSandbox(ctx, name); err != nil {
					return err
				}
			}
			a.showWarnings(sb)
			return a.printSandbox(sb, "is made again")
		},
	}
	f.register(cmd.Flags(), true)
	return cmd
}
