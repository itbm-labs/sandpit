package kits

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// Limits of the text of a plan. The text comes from the kits, so each
// field has a limit.
const (
	// maxPlanName is the longest display name, capability name or group
	// name of a plan, in bytes.
	maxPlanName = 256
	// maxPlanText is the longest description, widening detail or
	// decision message of a plan, in bytes.
	maxPlanText = 1024
	// maxPlanPath is the longest selection path of a plan, in bytes.
	maxPlanPath = 128
)

// MaxSurfaceEntries is the largest number of entries in one list of a
// permission surface, for example the runtime hosts or the runtime HTTP
// grants. NewPlan refuses a larger surface or grant with ReasonTooLarge,
// because the comparison of two surfaces takes time for each pair of
// entries.
const MaxSurfaceEntries = 4096

// PlanInput is the input of NewPlan.
type PlanInput struct {
	// Composition is the composed kits. It is required. A Composition
	// that KitState.Restore made is accepted.
	Composition *Composition
	// Grant is the surface that the user approved for these kits before.
	// Nil means that there is no grant: each entry of the surface is then
	// a widening.
	Grant *spec.Surface
	// Published maps the reference of a kit to its published descriptor
	// (the descriptor annotation). It is optional. With it, the plan names
	// the type of each request that Sandpit skips, and it tells which
	// selected groups are optional. NewPlan reads only the structure, the
	// types and the optional flags of a published descriptor.
	Published map[string][]byte
}

// Plan is the permission plan of a composition: the kits, each capability
// request and the decision about it, the permission surface, and the
// widenings against a grant. All text of the kits, the capability requests
// and the widenings is clean (cleanText) and cut to a limit. The names,
// the descriptions and the messages hold no argument value. The surface
// and the widenings show the grants as the kits ask for them, so that the
// user can approve them.
type Plan struct {
	// Kits are the selected kits, in the order of the dependency graph.
	Kits []PlanKit
	// Capabilities are the capability requests of the kits: the selected
	// requests first, in the order of the kits, then the skipped
	// requests.
	Capabilities []PlanCapability
	// Surface is the permission surface of the selected requests
	// (SurfaceOf), with the targets of the credentials. A grant stores it.
	// It holds the values as the kits give them, not cleaned: show them
	// only as escaped text.
	Surface spec.Surface
	// Widenings are the entries of Surface that the grant does not cover,
	// in the order of spec.DiffWidenings.
	Widenings []Widening
	// Unsupported are the types of the skipped optional requests that
	// Sandpit does not support, in short form, sorted and without
	// duplicates.
	Unsupported []string
	// Rejected are the capability types that the user turned off, in
	// short form.
	Rejected []string
	// Warnings are advisory findings of the composition, cleaned.
	Warnings []string
}

// PlanKit is one selected kit of a Plan.
type PlanKit struct {
	// Reference is the normalised reference of the kit.
	Reference string
	// Digest is the pinned digest of the kit.
	Digest string
	// Kind is spec.KindWorkload or spec.KindMixin.
	Kind string
	// DisplayName and Description come from the descriptor of the kit.
	DisplayName string
	Description string
}

// PlanCapability is one capability request of a kit.
type PlanCapability struct {
	// Type is the capability type in short form, for example volume@1.
	// It is empty for a skipped request whose type is not known: that is
	// an accepted member of a skipped group when PlanInput.Published does
	// not have the descriptor of the kit.
	Type string
	// Name and Description come from the request.
	Name        string
	Description string
	// Kit is the reference of the kit of the request.
	Kit string
	// Path is the place of the request in the descriptor of the kit, for
	// example "capabilities[2]" or "capabilities[3].group.capabilities[0]".
	Path string
	// Group is the name of the group of the request, or empty.
	Group string
	// Optional tells that the kit can run without the request. For a
	// member of a selected group, it is the optional flag of the group.
	// It is false when that flag is not known, that is when
	// PlanInput.Published does not have the descriptor of the kit.
	Optional bool
	// Claimed tells that Sandpit supports the type on this host.
	Claimed bool
	// Selected tells that Sandpit applies the request.
	Selected bool
	// Message tells why Sandpit skips the request. It is empty for a
	// selected request.
	Message string
}

// Widening is one entry of a surface that a grant does not cover.
type Widening struct {
	// Kind is the category of spec.Widening, for example
	// "network.runtime.allow" or "privileged".
	Kind string
	// Type is the capability type of the widening, in short form, for
	// example network-policy@2.
	Type string
	// Detail is the grant that the kits ask for, as display text: a
	// character that does not show as itself is a visible escape.
	Detail string
	// Warning tells a risk of the grant, or is empty.
	Warning string
}

// NeedsApproval tells that the plan has widenings, so that the kits need
// an approval before Sandpit applies them.
func (p *Plan) NeedsApproval() bool {
	return len(p.Widenings) > 0
}

// NewPlan makes the plan of in.Composition. It fails with
// ReasonCapabilityUnsupported, and names the types, when a selected
// request has a type that Sandpit does not claim now: this happens to a
// restored composition after a claim went away. Each error is an *Error,
// and no error repeats an argument value.
func NewPlan(in PlanInput) (*Plan, error) {
	c := in.Composition
	if c == nil || c.Descriptor == nil {
		return nil, errorf(ReasonInvalid, "no composition of kits")
	}
	private := argValues(c.Refs)
	p, err := newPlan(c, in, private)
	if err != nil {
		return nil, redactError(err, private)
	}
	return p, nil
}

func newPlan(c *Composition, in PlanInput, private []string) (*Plan, error) {
	if err := checkSelectedClaims(c); err != nil {
		return nil, err
	}
	if err := checkSurfaceSize("the permission surface of the kits", c.Surface); err != nil {
		return nil, err
	}
	if in.Grant != nil {
		if err := checkSurfaceSize("the grant", *in.Grant); err != nil {
			return nil, err
		}
	}
	published, err := decodePublished(in.Published)
	if err != nil {
		return nil, err
	}
	p := &Plan{Surface: c.Surface}
	if len(c.Rejected) > 0 {
		p.Rejected = slices.Clone(c.Rejected)
	}
	if len(c.Warnings) > 0 {
		p.Warnings = slices.Clone(c.Warnings)
	}
	selected := make([]PlanCapability, 0, len(c.Descriptor.Capabilities))
	var skipped []PlanCapability
	for _, u := range c.Kits {
		if u == nil || u.Descriptor == nil {
			return nil, errorf(ReasonInvalid, "the composition has a kit without a descriptor")
		}
		p.Kits = append(p.Kits, PlanKit{
			Reference:   u.Reference,
			Digest:      u.Digest,
			Kind:        u.Descriptor.Kind,
			DisplayName: planText(u.Descriptor.DisplayName, maxPlanName, private),
			Description: planText(u.Descriptor.Description, maxPlanText, private),
		})
		sel := selectionOf(c.Selections, u.Reference)
		pub := published[u.Reference]
		selected = append(selected, selectedRows(u.Reference, spec.DeclaredCapabilities(u.Descriptor.Capabilities), sel, pub, private)...)
		if sel != nil {
			skipped = append(skipped, skippedRows(u.Reference, sel.Skipped, pub, private)...)
		}
	}
	p.Capabilities = append(selected, skipped...)
	for _, r := range skipped {
		if r.Type != "" && !r.Claimed {
			p.Unsupported = append(p.Unsupported, r.Type)
		}
	}
	slices.Sort(p.Unsupported)
	p.Unsupported = slices.Compact(p.Unsupported)

	var grant spec.Surface
	if in.Grant != nil {
		grant = *in.Grant
	}
	types := selectedTypes(c)
	hosts := allowedNames{
		install: hostNames(c.Surface.NetworkInstallAllow),
		runtime: hostNames(c.Surface.NetworkRuntimeAllow),
	}
	for _, w := range spec.DiffWidenings(grant, c.Surface) {
		p.Widenings = append(p.Widenings, newWidening(w, types, hosts))
	}
	return p, nil
}

// checkSurfaceSize returns an error with ReasonTooLarge when a list of s
// has more than MaxSurfaceEntries entries. what names s in the error.
func checkSurfaceSize(what string, s spec.Surface) error {
	for _, l := range [][]string{
		s.NetworkInstallAllow, s.NetworkInstallDeny, s.NetworkRuntimeAllow, s.NetworkRuntimeDeny,
		s.NetworkInstallHTTPAllow, s.NetworkInstallHTTPDeny, s.NetworkRuntimeHTTPAllow, s.NetworkRuntimeHTTPDeny,
		s.CredentialsInstall, s.CredentialsRuntime, s.SSHAgent, s.StoragePaths, s.HostMountPaths,
		s.SkillsPaths, s.SkillsWritePaths, s.HostPorts, s.Ports, s.USB, s.Clipboard, s.Services,
	} {
		if len(l) > MaxSurfaceEntries {
			return errorf(ReasonTooLarge, "%s has a list of %d entries; the limit is %d", what, len(l), MaxSurfaceEntries)
		}
	}
	return nil
}

// planText makes kit text safe to show: it removes the private values
// and then cleans and cuts the text.
func planText(s string, max int, private []string) string {
	return cleanText(redact(s, private), max)
}

// redactError removes each of the private values from the message of an
// *Error. It keeps another error as it is.
func redactError(err error, private []string) error {
	e, ok := err.(*Error)
	if !ok {
		return err
	}
	out := *e
	out.Message = cleanText(redact(e.Message, private), maxErrText)
	return &out
}

// checkSelectedClaims returns an error with ReasonCapabilityUnsupported
// when a selected request of c has a type that is not claimed now, and an
// error with ReasonInvalid when it has a type that the user turned off.
func checkSelectedClaims(c *Composition) error {
	var unclaimed, rejected []string
	off := make(map[string]bool, len(c.Rejected))
	for _, t := range c.Rejected {
		if full, err := FullType(t); err == nil {
			off[full] = true
		}
	}
	check := func(caps []spec.Capability) {
		for _, n := range spec.DeclaredCapabilities(caps) {
			if !IsClaimed(n.Type) {
				unclaimed = append(unclaimed, n.Type)
			}
			if off[n.Type] {
				rejected = append(rejected, ShortType(n.Type))
			}
		}
	}
	check(c.Descriptor.Capabilities)
	for _, u := range c.Kits {
		if u != nil && u.Descriptor != nil {
			check(u.Descriptor.Capabilities)
		}
	}
	if types := Unsupported(unclaimed); len(types) > 0 {
		return &Error{
			Reason:  ReasonCapabilityUnsupported,
			Message: cleanText(fmt.Sprintf("Sandpit no longer supports these capability types of the kits: %s. Recreate the sandbox to select the kits again", strings.Join(types, ", ")), maxErrText),
			Types:   types,
		}
	}
	if len(rejected) > 0 {
		slices.Sort(rejected)
		rejected = slices.Compact(rejected)
		return errorf(ReasonInvalid, "the composition applies capability types that the user turned off: %s", strings.Join(rejected, ", "))
	}
	return nil
}

// decodePublished decodes the published descriptors of a PlanInput.
func decodePublished(in map[string][]byte) (map[string]*spec.Descriptor, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > MaxKits {
		return nil, errorf(ReasonTooLarge, "%d published descriptors; the limit is %d", len(in), MaxKits)
	}
	out := make(map[string]*spec.Descriptor, len(in))
	for ref, raw := range in {
		if len(raw) > MaxDescriptorBytes {
			return nil, errorf(ReasonTooLarge, "the published descriptor of kit %q is %d bytes; the limit is %d", ref, len(raw), MaxDescriptorBytes)
		}
		d, err := spec.Decode(raw)
		if err != nil {
			return nil, errorf(ReasonInvalid, "the published descriptor of kit %q is not valid", ref)
		}
		out[ref] = d
	}
	return out, nil
}

// selectionOf returns the selection record of the kit ref, or nil.
func selectionOf(sels []Selection, ref string) *Selection {
	for i := range sels {
		if sels[i].Reference == ref {
			return &sels[i]
		}
	}
	return nil
}

// selectedRows returns the rows of the selected requests caps of the kit
// ref. The library keeps the selected members of each selected record in
// the order of the records, so the rows take the paths and the groups
// from the records. When the records do not match caps (an old state),
// the rows have no group.
func selectedRows(ref string, caps []spec.Capability, sel *Selection, pub *spec.Descriptor, private []string) []PlanCapability {
	type member struct {
		path, group string
		inGroup     bool
	}
	var members []member
	if sel != nil {
		for _, r := range sel.Selected {
			for _, m := range r.Members {
				inGroup := m != r.Path
				g := ""
				if inGroup {
					g = r.Name
				}
				members = append(members, member{path: m, group: g, inGroup: inGroup})
			}
		}
	}
	if len(members) != len(caps) {
		members = nil
	}
	out := make([]PlanCapability, 0, len(caps))
	for i, n := range caps {
		row := PlanCapability{
			Type:        ShortType(n.Type),
			Name:        planText(n.Name, maxPlanName, private),
			Description: planText(n.Description, maxPlanText, private),
			Kit:         ref,
			Optional:    n.Optional,
			Claimed:     IsClaimed(n.Type),
			Selected:    true,
		}
		if n.Source != nil {
			row.Path = cleanText(n.Source.Path, maxPlanPath)
		}
		if members != nil {
			m := members[i]
			row.Path = cleanText(m.path, maxPlanPath)
			row.Group = planText(m.group, maxPlanName, private)
			if m.inGroup {
				// The library drops the optional flag of a member when
				// it flattens a group. The published descriptor has it.
				row.Optional = false
				if item, ok := publishedItem(pub, m.path, true); ok && item.Group != nil {
					row.Optional = item.Group.Optional
				}
			}
		}
		out = append(out, row)
	}
	return out
}

// skippedRows returns the rows of the skipped records of the kit ref. A
// skipped request is always optional.
func skippedRows(ref string, records []spec.SelectionRecord, pub *spec.Descriptor, private []string) []PlanCapability {
	var out []PlanCapability
	for _, r := range records {
		for j, m := range r.Members {
			row := PlanCapability{Kit: ref, Path: cleanText(m, maxPlanPath), Optional: true}
			if m != r.Path {
				row.Group = planText(r.Name, maxPlanName, private)
			} else {
				row.Name = planText(r.Name, maxPlanName, private)
			}
			var d spec.CapabilityDecision
			if j < len(r.Decisions) {
				d = r.Decisions[j]
			}
			if item, ok := publishedItem(pub, m, false); ok && item.Group == nil {
				row.Type = ShortType(item.Type)
				if row.Name == "" {
					row.Name = planText(item.Name, maxPlanName, private)
				}
				row.Description = planText(item.Description, maxPlanText, private)
			} else if t := decisionType(d.Message); t != "" {
				row.Type = t
			}
			if row.Type != "" {
				row.Claimed = IsClaimed(row.Type)
			}
			switch {
			case d.Message != "":
				row.Message = planText(d.Message, maxPlanText, private)
			case d.Accepted:
				row.Message = "Sandpit skips this request because it skips the group of the request"
			default:
				row.Message = "Sandpit skips this request"
			}
			out = append(out, row)
		}
	}
	return out
}

// decisionType returns the capability type in a decision message of a
// Selector, or "".
func decisionType(msg string) string {
	for _, prefix := range []string{msgUnsupported, msgRejected} {
		if t, ok := strings.CutPrefix(msg, prefix); ok {
			if full, err := FullType(t); err == nil {
				return ShortType(full)
			}
		}
	}
	return ""
}

// publishedItem returns the item of d at a selection path:
// "capabilities[i]" or "capabilities[i].group.capabilities[j]". With
// parent, it returns the group item of a member path.
func publishedItem(d *spec.Descriptor, p string, parent bool) (spec.Capability, bool) {
	if d == nil {
		return spec.Capability{}, false
	}
	i, rest, ok := cutIndex(p, "capabilities[")
	if !ok || i >= len(d.Capabilities) {
		return spec.Capability{}, false
	}
	item := d.Capabilities[i]
	if rest == "" {
		if parent {
			return spec.Capability{}, false
		}
		return item, true
	}
	j, rest, ok := cutIndex(rest, ".group.capabilities[")
	if !ok || rest != "" || item.Group == nil || j >= len(item.Group.Capabilities) {
		return spec.Capability{}, false
	}
	if parent {
		return item, true
	}
	return item.Group.Capabilities[j], true
}

// cutIndex reads prefix, a decimal index and "]" at the start of s. It
// returns the index and the rest of s.
func cutIndex(s, prefix string) (int, string, bool) {
	rest, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return 0, "", false
	}
	end := strings.IndexByte(rest, ']')
	if end <= 0 || end > 6 {
		return 0, "", false
	}
	n, err := strconv.Atoi(rest[:end])
	if err != nil || n < 0 || strconv.Itoa(n) != rest[:end] {
		return 0, "", false
	}
	return n, rest[end+1:], true
}

// selectedTypes returns the types of the selected requests of the
// composed descriptor, in full form.
func selectedTypes(c *Composition) map[string]bool {
	out := map[string]bool{}
	for _, n := range spec.DeclaredCapabilities(c.Descriptor.Capabilities) {
		out[n.Type] = true
	}
	return out
}

// newWidening converts a widening of the library. types are the selected
// types in full form, and hosts are the hosts of the unbounded allow
// entries of the composition.
func newWidening(w spec.Widening, types map[string]bool, hosts allowedNames) Widening {
	// String escapes the characters that do not show as themselves. The
	// categories are plain ASCII, so the detail follows the prefix.
	detail := strings.TrimPrefix(w.String(), w.Category+": ")
	out := Widening{
		Kind:   w.Category,
		Type:   wideningType(w, types),
		Detail: cleanText(detail, maxPlanText),
	}
	out.Warning = wideningWarning(w, out.Type, hosts)
	if w.Category == "services" {
		// A service entry is the type and the SHA-256 of its config.
		typ, sum, found := strings.Cut(w.Detail, "+")
		out.Detail = cleanText(ShortType(typ), maxPlanText)
		if found {
			out.Detail = cleanText(ShortType(typ)+" (config "+sum+")", maxPlanText)
		}
	}
	return out
}

// wideningType returns the capability type of a widening in short form.
func wideningType(w spec.Widening, types map[string]bool) string {
	switch {
	case strings.HasPrefix(w.Category, "network."):
		if types[spec.CapabilityNetworkPolicy] && !types[spec.CapabilityNetworkPolicyV2] {
			return ShortType(spec.CapabilityNetworkPolicy)
		}
		return ShortType(spec.CapabilityNetworkPolicyV2)
	case strings.HasPrefix(w.Category, "credentials."):
		return ShortType(spec.CapabilityCredential)
	case strings.HasPrefix(w.Category, "skills"):
		return ShortType(spec.CapabilityAgentSkills)
	}
	switch w.Category {
	case "ssh-agent":
		return ShortType(spec.CapabilitySSHAgent)
	case "storage":
		if w.Detail == spec.DockerStoragePath && types[spec.CapabilityDockerd] {
			return ShortType(spec.CapabilityDockerd)
		}
		return ShortType(spec.CapabilityVolume)
	case "host-mount":
		return ShortType(spec.CapabilityHostMount)
	case "ports":
		return ShortType(spec.CapabilityPort)
	case "hostPorts":
		return ShortType(spec.CapabilityHostPort)
	case "usb":
		return ShortType(spec.CapabilityUSBDevice)
	case "clipboard":
		return ShortType(spec.CapabilityClipboard)
	case "privileged":
		if !types[spec.CapabilityPrivileged] && types[spec.CapabilityDockerd] {
			return ShortType(spec.CapabilityDockerd)
		}
		return ShortType(spec.CapabilityPrivileged)
	case "services":
		typ, _, _ := strings.Cut(w.Detail, "+")
		if full, err := FullType(typ); err == nil {
			return ShortType(full)
		}
	}
	return ""
}

// Types that Sandpit claims beyond the types of the Kit Specification
// library. They have no config.
const (
	// typeGuestPID runs the workload in the PID namespace of the guest.
	typeGuestPID = Namespace + "/guest-pid@1"
	// typeFuse gives the workload FUSE: CAP_SYS_ADMIN and /dev/fuse.
	typeFuse = Namespace + "/fuse@1"
)

// wideningWarning returns the warning of a widening, or "". typ is the
// short type of the widening, and hosts are the hosts of the unbounded
// allow entries of the composition.
func wideningWarning(w spec.Widening, typ string, hosts allowedNames) string {
	switch w.Category {
	case "privileged":
		if typ == ShortType(spec.CapabilityDockerd) {
			return "The Docker engine needs privileged mode. Privileged mode removes most of the protection of the sandbox."
		}
		return "Privileged mode removes most of the protection of the sandbox."
	case "network.install.allow", "network.runtime.allow":
		return hostWarning(w.Detail)
	case "network.install.deny-removed", "network.runtime.deny-removed",
		"network.install.http.deny-removed", "network.runtime.http.deny-removed":
		return "The kits no longer refuse this traffic."
	case "network.install.http.allow", "network.runtime.http.allow":
		names := hosts.runtime
		if w.Category == "network.install.http.allow" {
			names = hosts.install
		}
		if host := httpEntryHost(w.Detail); host != "" && !hostAllowed(names, host) {
			return "Only these HTTP requests can go to this host. Traffic that is not HTTP, and a client that refuses the TLS certificate of Sandpit, fail."
		}
	case "credentials.install", "credentials.runtime":
		if _, host, ok := strings.Cut(w.Detail, CredentialTargetSeparator); ok {
			// A target of CredentialTargets.
			if strings.Contains(host, "*") {
				return "Sandpit sends the value of this credential to all hosts that match this pattern."
			}
			return "Sandpit sends the value of this credential to this host."
		}
		return "The kits can use this credential from your secret store. The sandbox gets a placeholder, not the value."
	case "ssh-agent":
		if !strings.Contains(w.Detail, " ") {
			return "The kits can use all keys of your SSH agent, with no limit."
		}
		return "The kits can use your SSH agent for this operation."
	case "storage":
		if typ == ShortType(spec.CapabilityDockerd) {
			return "The Docker engine keeps its data in this volume until you remove the sandbox."
		}
	case "host-mount":
		return "The kit shares this folder with its other sandboxes. The data stays on your computer after you remove the sandbox."
	case "skills":
		return "The kits can read the agent skills on your computer."
	case "skills.write":
		return "The kits can change the agent skills on your computer."
	case "hostPorts":
		return "Programs in the sandbox can connect to this port on your computer."
	case "clipboard":
		return "The kits can use your clipboard."
	case "services":
		typ, _, _ := strings.Cut(w.Detail, "+")
		switch typ {
		case typeFuse:
			return "FUSE gives the workload CAP_SYS_ADMIN and /dev/fuse."
		case typeGuestPID:
			return "The workload can see and signal all processes of the sandbox."
		case spec.CapabilityGitIdentity:
			return "The kits can read your Git name and email address."
		case spec.CapabilityOpenURL:
			return "The kits can open web pages in your browser."
		case spec.CapabilityDockerAuth:
			return "The kits can use your registry credentials. The sandbox gets a placeholder, not the value."
		}
	}
	return ""
}

// hostWarning returns the warning of a host pattern that allows many
// hosts, or "".
func hostWarning(host string) string {
	name, _, _ := strings.Cut(host, ":")
	switch {
	case name == "*" || name == "**":
		return "This rule allows connections to all hosts."
	case strings.Contains(name, "*"):
		return "This rule allows connections to many hosts."
	}
	return ""
}

// httpEntryHost returns the host of an HTTP surface entry
// ("METHOD host/path"), or "".
func httpEntryHost(entry string) string {
	_, rest, ok := strings.Cut(entry, " ")
	if !ok {
		return ""
	}
	host, _, _ := strings.Cut(rest, "/")
	return host
}

// allowedNames holds the host names (without a port) of the unbounded
// allow entries of each phase.
type allowedNames struct {
	install, runtime map[string]bool
}

// hostNames returns the names of the hosts, without a port.
func hostNames(hosts []string) map[string]bool {
	out := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		n, _, _ := strings.Cut(h, ":")
		out[n] = true
	}
	return out
}

// hostAllowed tells if the unbounded allow names hold host, or allow all
// hosts. A port is not part of the comparison.
func hostAllowed(names map[string]bool, host string) bool {
	name, _, _ := strings.Cut(host, ":")
	return names[name] || names["*"] || names["**"]
}
