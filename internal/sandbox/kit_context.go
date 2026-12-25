package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The agent context and the skills of the kits: agent-context@1,
// agent-context@2, agent-skills@1 and agent-skill@1.
//
// The daemon composes the context, and the guest agent writes it at
// kit.start (guest/agent/kitcontext.go):
//
//   - Profiles. Each effective agent-context entry of the composed
//     descriptor names a profile file: directory/filename, or filename
//     beside the workspace folder (in the parent folder of Sandbox.Workdir)
//     when the entry has no directory. An entry with no filename names
//     no profile: a composition with only bodies gets no profile. Each
//     profile gets the same section, which Sandpit manages: a short text
//     of Sandpit, the facts about the sandbox (agentcontext.go) when the
//     setting agent_context is on, the root guidance of agent-context@2
//     (the content of the entry: the bodies of the workload and the inline
//     bodies of the mixins), and the index of the kits ("Kits"). The guest
//     agent keeps the other text of the file.
//   - The index. It has one Markdown link for each body that a kit gives
//     on demand, in the order of the kits, with the kit reference as the
//     text of the link. A body of agent-context@1 in the image
//     (contentFile) is a link to its path in the image. An inline body of
//     agent-context@1, and a progressive body of an agent-context@2
//     mixin, goes into a file of its own in the folder .sandpit-kits
//     beside the first profile (a kit file), and the index links to it.
//   - The text of a kit is prose for the agent. Sandpit puts it in the
//     files as it is, but removes the marker of the managed section
//     (guestproto.KitContextMarker), so that the text cannot end the
//     section or start another one.
//
// Selected agent-context@1 and agent-context@2 requests do not compose:
// the library refuses the composition, and so the create.
//
// The skills:
//
//   - agent-skills@1 names skill folders. Two requests for the same folder
//     get the widest mode. The skill store of the host is the folder of
//     the kit option skills_host_store (KitOptions.SkillsHostStore, admin
//     only). Sandpit mounts it read-only in each skill folder whose mode is
//     not off, when the host mode (KitOptions.SkillsHostMode) is not off
//     and the store exists and is not empty. Sandpit never gives write
//     access to the store. A missing, empty or turned-off store never
//     stops a create or a start: the folders stay as the image has them.
//     A store path with a symbolic link in it, or a store in a Sandpit
//     folder, stops the create and the start, because a guest with a
//     writable mount could otherwise point the store at another host
//     folder. The backend mounts the store before the guest boots, so the
//     install hooks see it.
//   - agent-skill@1 names a skill folder in a kit image. The guest agent
//     shows it in each skill folder under its name, before the workload
//     starts, and never runs its files. A required skill with no skill
//     folder, and a required skill whose name is also an entry of the
//     mounted store or of the image, stop the create (and a start). The
//     guest agent finds an entry of the image in a microVM, and the daemon
//     then gives the same error (kitSkillFailure). An optional skill is
//     skipped in these cases. Two skills with one name and different
//     folders always stop the create.
//
// Before the install hooks and the startup hooks run, GuestReady stops the
// start when the guest agent cannot apply the context and the skills
// (guestproto.FeatureKitContext).

func init() { registerKitHandler(kitAgentHandler{}) }

// kitContextDir is the folder beside the first profile that holds the
// bodies of the kits.
const kitContextDir = ".sandpit-kits"

// maxStoreNames is the largest number of entries of the skill store that
// the daemon reads to find a skill name in it.
const maxStoreNames = 4096

// kitContextGuidance is the text of Sandpit at the start of each managed
// section.
const kitContextGuidance = "## Sandpit\n\n" +
	"You work in a Sandpit sandbox. The kits of the sandbox give its tools and their instructions. " +
	"Sandpit writes this section again at each start of the sandbox, so put your own instructions outside it.\n"

// kitIndexIntro starts the index of the kits.
const kitIndexIntro = "## Kits\n\n" +
	"The kits of this sandbox give these instructions. Read the file of a kit before you use its tools.\n\n"

// kitSkillFailure returns the error of a guest answer to op whose error
// text tells that the name of a required skill is in use
// (guestproto.KitSkillTaken), or nil. In a microVM, the daemon has no root
// file system of the template on the host (readImageSkills), so only the
// guest agent finds an entry of the image with the name of the skill. The
// error is the same conflict as that of composeKitSkills. It compares the
// untrusted text of the guest with a fixed text, and never shows it.
func kitSkillFailure(sb *Sandbox, op, guestText string) *Error {
	if op != guestproto.OpKitStart || !strings.HasSuffix(guestText, guestproto.KitSkillTaken) {
		return nil
	}
	return &Error{
		Code:    CodeConflict,
		Reason:  ReasonKitInvalid,
		Message: "sandbox " + sb.Name + ": a required agent-skill@1 request of the kits cannot show its skill: its skills folder has an entry with the same name",
		Hint:    "Use kits whose skills do not have the names of the entries in the skills folders of the image.",
	}
}

// kitAgentHandler is the kit handler of the agent context and the skills.
type kitAgentHandler struct{}

func (kitAgentHandler) Types() []string {
	return []string{spec.CapabilityAgentContext, spec.CapabilityAgentContextV2, spec.CapabilityAgentSkills, spec.CapabilityAgentSkill}
}

// Prepare checks the context and the skills before a create changes
// anything.
func (kitAgentHandler) Prepare(_ context.Context, kc *kitCreate) error {
	_, err := kc.m.kitAgentPlan(kc.sb, kc.comp, kc.tr, kc.opts, "")
	return err
}

// Recreate checks the context and the skills of the new kits.
func (kitAgentHandler) Recreate(_ context.Context, kc *kitCreate, _ *kits.KitState) error {
	_, err := kc.m.kitAgentPlan(kc.sb, kc.comp, kc.tr, kc.opts, "")
	return err
}

// Phase puts the profiles, the body files, the skills and the skill store
// folders in the guest config. The first policy step of a start runs
// before buildSpec copies the guest config and kitSkillMounts reads it.
// The guest agent and the backend use the config of that step, so the
// second policy step of a first start (the runtime phase after the
// install) keeps the plan, and does not read the skill store again.
func (kitAgentHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	if phase != kitStartPhase(kr) {
		return nil
	}
	p, err := kr.m.kitAgentPlan(kr.sb, kr.comp, kr.tr, kr.opts, kr.rootfs)
	if err != nil {
		return err
	}
	p.apply(&kr.tr.Config)
	if p.skipped > 0 {
		kr.m.log.Warn("optional kit skills are skipped: they have no skills folder, or their name is in use", "sandbox", kr.sb.Name, "skills", p.skipped)
	}
	return nil
}

// GuestReady stops the start when the guest agent cannot apply the context
// and the skills. It runs before the install hooks and the startup hooks
// (kitGuestReady), so no hook runs in a guest that leaves out the context.
// The guest agent gets the config at boot, so this check uses the config
// of the first policy step of the start.
func (kitAgentHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	cfg := &kr.tr.Config
	if len(cfg.Profiles) == 0 && len(cfg.Skills) == 0 && len(cfg.SkillStores) == 0 {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, guestDialTimeout*3)
	defer cancel()
	for {
		features, err := rt.guestFeatures(cctx)
		if err == nil {
			if slices.Contains(features, guestproto.FeatureKitContext) {
				return nil
			}
			return &Error{
				Code:    CodeUnavailable,
				Reason:  ReasonKitCapabilityUnsupported,
				Message: "the guest agent of sandbox " + kr.sb.Name + " cannot write the agent context and the skills of the kits",
				Hint:    "Update Sandpit and its guest artefacts, then make the sandbox again: sandpit recreate " + kr.sb.Name,
			}
		}
		if !errors.Is(err, errGuestChanged) || cctx.Err() != nil {
			return newError(CodeUnavailable, "", "cannot reach the guest agent of sandbox %s: %s", kr.sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
}

// Started changes nothing: GuestReady checked the guest agent.
func (kitAgentHandler) Started(context.Context, *entry) error { return nil }

func (kitAgentHandler) Stopped(*entry) {}

func (kitAgentHandler) Removed(*entry) {}

// Recovered changes nothing: the guest wrote the context, and the store
// is mounted.
func (kitAgentHandler) Recovered(context.Context, *entry) error { return nil }

// kitSkillMounts returns the mounts of the skill store for the start kr:
// the store, read-only, in each folder of the guest config that Phase
// planned (guestproto.KitConfig.SkillStores).
func kitSkillMounts(kr *kitRun) []backend.Mount {
	if kr == nil || kr.opts.SkillsHostStore == "" {
		return nil
	}
	out := make([]backend.Mount, 0, len(kr.tr.Config.SkillStores))
	for _, d := range kr.tr.Config.SkillStores {
		out = append(out, backend.Mount{Source: kr.opts.SkillsHostStore, Destination: d, ReadOnly: true})
	}
	return out
}

// kitAgentPlan is the plan of the context and the skills of one start.
type kitAgentPlan struct {
	profiles []guestproto.KitProfile
	files    []guestproto.KitFile
	stores   []string
	skills   []guestproto.KitSkillMount
	// skipped is the number of optional skills that the plan skips.
	skipped int
}

// apply puts the plan in cfg. It replaces a plan of an earlier call.
func (p *kitAgentPlan) apply(cfg *guestproto.KitConfig) {
	for _, f := range p.files {
		cfg.Files = kitPutFile(cfg.Files, f)
	}
	cfg.Profiles = p.profiles
	cfg.SkillStores = p.stores
	cfg.Skills = p.skills
}

// kitAgentPlan makes the plan of the context and the skills of the
// sandbox sb, and checks it with the guest config of tr. It reads the
// skill store of the host. rootfs is the root file system of the template
// on the host, or "": with it, the plan also reads the entries of the
// image in the skills folders (readImageSkills).
func (m *manager) kitAgentPlan(sb *Sandbox, comp *kits.Composition, tr *kits.Translation, opts KitOptions, rootfs string) (*kitAgentPlan, error) {
	if tr == nil {
		return &kitAgentPlan{}, nil
	}
	in, err := kitContextInputOf(comp, tr, kitContextWorkdir(sb, comp))
	if err != nil {
		return nil, err
	}
	if m.settings().AgentContextEnabled() {
		in.facts = agentContextFacts(sb)
	}
	profiles, files, err := composeKitContext(in)
	if err != nil {
		return nil, err
	}
	p := &kitAgentPlan{profiles: profiles, files: files}
	sin := kitSkillsInput{dests: tr.AgentSkills, bundles: tr.SkillBundles}
	if opts.SkillsHostMode != SkillsHostOff && opts.SkillsHostStore != "" && len(tr.AgentSkills) > 0 {
		if sin.store, err = m.readSkillStore(sb.Name, opts.SkillsHostStore); err != nil {
			return nil, err
		}
	}
	if len(sin.store) > 0 && rootfs != "" {
		sin.image = m.readImageSkills(sb.Name, rootfs, tr.AgentSkills)
	}
	sp, err := composeKitSkills(sin)
	if err != nil {
		return nil, err
	}
	p.stores, p.skills, p.skipped = sp.stores, sp.skills, sp.skipped
	if err := m.checkSkillStorePaths(sb, tr, comp, p.stores); err != nil {
		return nil, err
	}
	// Check the plan with the rest of the guest config.
	cfg := tr.Config
	cfg.Files = slices.Clone(tr.Config.Files)
	p.apply(&cfg)
	if err := cfg.Validate(); err != nil {
		msg := kitPathText(err.Error(), comp)
		if strings.Contains(msg, "the limit is") {
			return nil, &Error{Code: CodeInvalid, Reason: ReasonKitTooLarge, Message: "the agent context and the skills of the kits are too large: " + cleanText(msg, maxErrText),
				Hint: "Use kits with less agent context, or turn the capability off: --reject-capability agent-context@1"}
		}
		return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "the agent context and the skills of the kits are not valid: " + cleanText(msg, maxErrText)}
	}
	return p, nil
}

// kitContextWorkdir returns the guest path of the workspace folder of sb.
// A mountless sandbox gets its working folder from the image only after
// the kit handlers prepared the create (templateWorkdir). For that create,
// it returns the same folder from the composed image, so that the check
// of the create sees the profile paths of the start.
func kitContextWorkdir(sb *Sandbox, comp *kits.Composition) string {
	if sb.Workdir != "" || comp == nil {
		return sb.Workdir
	}
	if w := comp.WorkingDir; isAbsClean(w) && w != "/" {
		return w
	}
	return defaultAgentWorkdir
}

// kitContextInput is the input of composeKitContext.
type kitContextInput struct {
	// workdir is the guest path of the workspace folder.
	workdir string
	// facts is the text about the sandbox after the text of Sandpit
	// (agentContextFacts), or "".
	facts string
	// v1 and v2 are the effective entries of the composed descriptor.
	v1 []spec.AgentContext
	v2 []spec.AgentContextV2
	// kits are the contributions of the kits, in the order of the
	// composition.
	kits []kitContextKit
}

// kitContextKit is the agent context that one kit gives.
type kitContextKit struct {
	// label names the kit in the index.
	label string
	// display is the display name of the kit, or "".
	display  string
	workload bool
	v1       []spec.AgentContext
	v2       []spec.AgentContextV2
}

// kitContextInputOf returns the input of composeKitContext for the
// composition comp and its translation tr.
func kitContextInputOf(comp *kits.Composition, tr *kits.Translation, workdir string) (kitContextInput, error) {
	in := kitContextInput{workdir: workdir, v1: tr.AgentContexts, v2: tr.AgentContextsV2}
	if len(in.v1) == 0 && len(in.v2) == 0 || comp == nil {
		return in, nil
	}
	for _, u := range comp.Kits {
		if u == nil || u.Descriptor == nil {
			continue
		}
		k := kitContextKit{
			label:    kitContextLabel(u.Reference),
			display:  cleanText(u.Descriptor.DisplayName, maxPlanTextLen),
			workload: u.Descriptor.Kind == spec.KindWorkload,
		}
		var err error
		if k.v1, err = spec.AgentContextsOf(u.Descriptor.Capabilities); err != nil {
			return in, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "the agent context of kit " + k.label + " is not valid"}
		}
		if k.v2, err = spec.AgentContextsV2Of(u.Descriptor.Capabilities); err != nil {
			return in, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "the agent context of kit " + k.label + " is not valid"}
		}
		if len(k.v1) > 0 || len(k.v2) > 0 {
			in.kits = append(in.kits, k)
		}
	}
	return in, nil
}

// maxPlanTextLen is the longest display name of a kit in the index.
const maxPlanTextLen = 200

// kitContextNoLabel names a kit whose reference is not valid.
const kitContextNoLabel = "unknown-kit"

// kitContextLabel returns the text that names the kit ref in the index:
// the reference of a registry kit, or the folder name and the tag of an
// OCI layout or a kit folder, so that no host path goes into the guest.
// A reference that is not valid can also be a host path, so it gets the
// name kitContextNoLabel.
func kitContextLabel(ref string) string {
	r, err := kits.ParseRef(ref)
	if err != nil {
		return kitContextNoLabel
	}
	if r.Kind != kits.RefRegistry {
		label := path.Base(strings.ReplaceAll(r.Dir, `\`, "/"))
		if r.Tag != "" {
			label += ":" + r.Tag
		}
		return cleanText(label, kits.MaxRefBytes)
	}
	return cleanText(r.Image, kits.MaxRefBytes)
}

// kitIndexEntry is one link of the index.
type kitIndexEntry struct {
	label, display, target string
}

// composeKitContext returns the profiles and the body files of the
// context in.
func composeKitContext(in kitContextInput) ([]guestproto.KitProfile, []guestproto.KitFile, error) {
	var paths, roots []string
	at := map[string]int{}
	add := func(dir, file, root string) error {
		if file == "" {
			return nil
		}
		if strings.ContainsAny(file, `/\`) || file == "." || file == ".." {
			return &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "an agent-context filename of the kits is not a single file name"}
		}
		if dir == "" {
			dir = path.Dir(path.Clean("/" + in.workdir))
		}
		p := path.Join(dir, file)
		if !path.IsAbs(dir) || path.Clean(dir) != dir {
			return &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "an agent-context directory of the kits is not an absolute, clean guest path"}
		}
		if i, ok := at[p]; ok {
			if roots[i] == "" {
				roots[i] = root
			}
			return nil
		}
		at[p] = len(paths)
		paths = append(paths, p)
		roots = append(roots, root)
		return nil
	}
	for _, c := range in.v1 {
		if err := add(c.Directory, c.Filename, ""); err != nil {
			return nil, nil, err
		}
	}
	for _, c := range in.v2 {
		if err := add(c.Directory, c.Filename, c.Content); err != nil {
			return nil, nil, err
		}
	}
	if len(paths) == 0 {
		return nil, nil, nil
	}
	bodyDir := path.Join(path.Dir(paths[0]), kitContextDir)
	var entries []kitIndexEntry
	var files []guestproto.KitFile
	addBody := func(k kitContextKit, content string) {
		name := fmt.Sprintf("%02d-%s.md", len(files)+1, kitContextSlug(k.label))
		f := guestproto.KitFile{Path: path.Join(bodyDir, name), Content: []byte(content), Mode: 0o644, Overwrite: true}
		files = append(files, f)
		entries = append(entries, kitIndexEntry{label: k.label, display: k.display, target: f.Path})
	}
	for _, k := range in.kits {
		for _, c := range k.v1 {
			switch {
			case c.ContentFile != "":
				if !path.IsAbs(c.ContentFile) || path.Clean(c.ContentFile) != c.ContentFile {
					return nil, nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
						Message: "the agent-context contentFile of kit " + k.label + " is not an absolute, clean path in the image"}
				}
				entries = append(entries, kitIndexEntry{label: k.label, display: k.display, target: c.ContentFile})
			case c.Content != "":
				addBody(k, c.Content)
			}
		}
		if k.workload {
			// The bodies of the workload are in the root guidance.
			continue
		}
		for _, c := range k.v2 {
			if c.Content != "" && c.EffectiveDelivery() == spec.AgentContextDeliveryProgressive {
				addBody(k, c.Content)
			}
		}
	}
	profiles := make([]guestproto.KitProfile, len(paths))
	for i, p := range paths {
		profiles[i] = guestproto.KitProfile{Path: p, Section: kitContextSection(in.facts, roots[i], entries)}
	}
	return profiles, files, nil
}

// kitContextSection returns the managed section of a profile with the
// facts about the sandbox, the root guidance root and the index entries.
func kitContextSection(facts, root string, entries []kitIndexEntry) string {
	var b strings.Builder
	b.WriteString(kitContextGuidance)
	if facts != "" {
		b.WriteString("\n")
		b.WriteString(facts)
	}
	if root != "" {
		b.WriteString("\n")
		b.WriteString(neutraliseKitText(root))
		if !strings.HasSuffix(root, "\n") {
			b.WriteString("\n")
		}
	}
	if len(entries) > 0 {
		b.WriteString("\n")
		b.WriteString(kitIndexIntro)
		for _, e := range entries {
			fmt.Fprintf(&b, "- [%s](%s)", neutraliseKitText(markdownLabel(e.label)), markdownTarget(e.target))
			if e.display != "" {
				b.WriteString(": ")
				b.WriteString(neutraliseKitText(markdownLabel(e.display)))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// neutraliseKitText removes the marker of the managed section from the
// text s of a kit, in any case of its ASCII letters, and replaces each NUL
// byte. The marker is ASCII, so the search compares bytes: a case change
// of other characters (strings.ToLower) can change the byte length of the
// text, and the offsets of the copy then do not fit s.
func neutraliseKitText(s string) string {
	s = strings.ReplaceAll(s, "\x00", "\uFFFD")
	marker := guestproto.KitContextMarker
	var b strings.Builder
	last := 0
	for i := 0; i+len(marker) <= len(s); {
		if !asciiEqualFold(s[i:i+len(marker)], marker) {
			i++
			continue
		}
		b.WriteString(s[last:i])
		b.WriteString("sandpit kit-context")
		i += len(marker)
		last = i
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// asciiEqualFold tells if a and b are equal when the case of ASCII letters
// does not count. Other bytes must be equal.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// markdownLabel escapes the characters of s that change the text of a
// Markdown link.
func markdownLabel(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, "<", `\<`)
	return r.Replace(s)
}

// markdownTarget returns the guest path p as the target of a Markdown
// link: the characters other than those of a plain path are
// percent-encoded.
func markdownTarget(p string) string {
	return (&url.URL{Path: p}).EscapedPath()
}

// kitContextSlug returns a short file name part for the kit label: the
// last element of the reference, with letters and digits only.
func kitContextSlug(label string) string {
	if i := strings.LastIndexByte(label, '/'); i >= 0 {
		label = label[i+1:]
	}
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(label) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	s := strings.TrimRight(b.String(), "-")
	if s == "" {
		return "kit"
	}
	return s
}

// kitSkillsInput is the input of composeKitSkills.
type kitSkillsInput struct {
	dests   []spec.AgentSkillsCapability
	bundles []spec.AgentSkillCapability
	// store has the names of the entries of the skill store of the host.
	// It is empty when Sandpit does not mount the store.
	store map[string]bool
	// image has the names of the entries of the image in each skills
	// folder, by the guest path of the folder. The mount of the store
	// hides them, so a skill must not take one of their names either.
	image map[string]map[string]bool
}

// kitSkillsPlan is the result of composeKitSkills.
type kitSkillsPlan struct {
	stores  []string
	skills  []guestproto.KitSkillMount
	skipped int
}

// skillsModeRank orders the modes of agent-skills@1 from the narrowest.
var skillsModeRank = map[string]int{spec.SkillsOff: 0, spec.SkillsReadOnly: 1, spec.SkillsReadWrite: 2}

// composeKitSkills returns the skill store folders and the skills of in.
func composeKitSkills(in kitSkillsInput) (kitSkillsPlan, error) {
	var out kitSkillsPlan
	var dests []string
	mode := map[string]string{}
	for _, d := range in.dests {
		m := spec.SkillsMode(d.AgentSkills)
		if _, ok := skillsModeRank[m]; !ok {
			return out, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "an agent-skills@1 mode of the kits is not off, readonly or readwrite"}
		}
		old, seen := mode[d.Path]
		if !seen {
			dests = append(dests, d.Path)
		}
		if !seen || skillsModeRank[m] > skillsModeRank[old] {
			mode[d.Path] = m
		}
	}
	if len(in.store) > 0 {
		for _, d := range dests {
			if mode[d] != spec.SkillsOff {
				out.stores = append(out.stores, d)
			}
		}
		// A parent folder before its children.
		slices.Sort(out.stores)
	}
	sources := map[string]string{}
	for i, b := range in.bundles {
		name := spec.AgentSkillName(b.AgentSkill)
		if !validKitSkillName(name) {
			return out, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: fmt.Sprintf("the name of agent-skill@1 request %d of the kits is not a valid skill name", i)}
		}
		var problem string
		switch src, dup := sources[name]; {
		case dup && src == b.Path:
			continue
		case dup:
			// Also for an optional request (Kit Specification,
			// agent-skill@1, Composition).
			return out, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Hint: "Use kits whose skills have different names.",
				Message: fmt.Sprintf("agent-skill@1 request %d of the kits has the name of another skill with another folder", i)}
		case len(dests) == 0:
			problem = "no kit gives a skills folder (agent-skills@1)"
		case len(out.stores) > 0 && in.store[name]:
			problem = "the skill store of the host has an entry with the same name"
		case imageHasSkill(in.image, out.stores, name):
			problem = "the image has an entry with the same name in a skills folder"
		}
		if problem != "" {
			if b.Optional {
				out.skipped++
				continue
			}
			reason, hint := ReasonKitInvalid, "Rename the entry of the host skill store, or turn the host skill store off: --kit-skills-host-mode off"
			switch {
			case len(dests) == 0:
				reason, hint = ReasonKitCapabilityUnsupported, "Add a kit that gives the skills folder of the agent (agent-skills@1), or turn the capability off: --reject-capability agent-skill@1"
			case !in.store[name]:
				hint = "Use kits whose skills do not have the names of the entries in the skills folders of the image."
			}
			return out, &Error{Code: CodeConflict, Reason: reason, Hint: hint,
				Message: fmt.Sprintf("agent-skill@1 request %d of the kits cannot show its skill: %s", i, problem)}
		}
		sources[name] = b.Path
		for _, d := range dests {
			out.skills = append(out.skills, guestproto.KitSkillMount{
				Name: name, Source: b.Path, Target: path.Join(d, name), ReadOnly: true, Optional: b.Optional,
			})
		}
	}
	return out, nil
}

// imageHasSkill tells if the image has an entry with the name name in one
// of the skills folders stores.
func imageHasSkill(image map[string]map[string]bool, stores []string, name string) bool {
	for _, d := range stores {
		if image[d][name] {
			return true
		}
	}
	return false
}

// readImageSkills returns the names of the entries of the image in each
// skills folder of dests that is not off, at most maxStoreNames for each
// folder. rootfs is the root file system of the template on the host. The
// mount of the host skill store hides these entries. A guest agent in a
// real kernel reads them below the mount, but gVisor mounts the store in
// the host side of the sandbox, so the guest agent cannot see them there.
// os.Root keeps each read in rootfs: a symbolic link out of it gives no
// names. A folder that is missing or not readable gives no names. The log
// never gives a path.
func (m *manager) readImageSkills(sandbox, rootfs string, dests []spec.AgentSkillsCapability) map[string]map[string]bool {
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		m.log.Warn("cannot open the root file system of the template; the start does not check the skills folders of the image", "sandbox", sandbox, "err", pathErrText(err))
		return nil
	}
	defer root.Close()
	out := map[string]map[string]bool{}
	for _, d := range dests {
		if spec.SkillsMode(d.AgentSkills) == spec.SkillsOff || !path.IsAbs(d.Path) {
			continue
		}
		if _, seen := out[d.Path]; seen {
			continue
		}
		rel := strings.TrimPrefix(path.Clean(d.Path), "/")
		if rel == "" {
			rel = "."
		}
		names, err := readRootNames(root, rel)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		case err != nil:
			m.log.Warn("cannot read a skills folder of the image; the start does not check its entries", "sandbox", sandbox, "err", pathErrText(err))
		}
		set := make(map[string]bool, len(names))
		for _, n := range names {
			set[n] = true
		}
		out[d.Path] = set
	}
	return out
}

// readRootNames returns the names of at most maxStoreNames entries of the
// folder rel of root. The kits give the files of the root file system, and
// the unpack of a template makes FIFOs and device nodes. An open of a FIFO
// waits for a writer, and an open of a device node can have an effect on
// the host. Thus it opens rel only when rel is a folder. The root file
// system of a template does not change after the unpack.
func readRootNames(root *os.Root, rel string) ([]string, error) {
	if fi, err := root.Stat(rel); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, syscall.ENOTDIR
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, syscall.ENOTDIR
	}
	names, err := f.Readdirnames(maxStoreNames)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return names, nil
}

// validKitSkillName tells if s is a valid skill name of agent-skill@1.
func validKitSkillName(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// readSkillStore returns the names of the entries of the skill store dir
// on the host, at most maxStoreNames. A store that is missing, empty or
// not readable gives no names: the sandbox then has no store, and the
// log tells why. A store path with a symbolic link in it, and a store in
// a Sandpit folder or that holds one, give an error: the backend must not
// mount another folder than the one that the user gave, and a guest with
// a writable mount of a parent folder could change the store into a link.
// A short name of Windows (RUNNER~1) is not a link: longHostPath expands
// it before the check.
// The log and the error never give the path.
func (m *manager) readSkillStore(sandbox, dir string) (map[string]bool, error) {
	const hint = "Give the real path of the host skill store, with no symbolic link in it and outside the Sandpit folders, or turn the host skill store off: --kit-skills-host-mode off"
	real, err := realpath.Eval(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		m.log.Info("the host skill store does not exist; the kit skills folders get no host skills", "sandbox", sandbox)
		return nil, nil
	case err != nil:
		m.log.Warn("cannot examine the host skill store; the kit skills folders get no host skills", "sandbox", sandbox, "err", pathErrText(err))
		return nil, nil
	case !sameHostPath(real, longHostPath(dir)):
		m.log.Warn("the path of the host skill store has a symbolic link; the start or the create is refused", "sandbox", sandbox)
		return nil, &Error{Code: CodeForbidden, Reason: ReasonKitInvalid, Hint: hint,
			Message: "kit_options.skills_host_store of sandbox " + sandbox + " has a symbolic link in its path"}
	case m.checkProtected(real) != nil:
		return nil, &Error{Code: CodeForbidden, Reason: ReasonKitInvalid, Hint: hint,
			Message: "kit_options.skills_host_store of sandbox " + sandbox + " is in a Sandpit folder or holds one, which a sandbox must not see"}
	}
	fi, err := os.Stat(real)
	switch {
	case err != nil:
		m.log.Warn("cannot examine the host skill store; the kit skills folders get no host skills", "sandbox", sandbox, "err", pathErrText(err))
		return nil, nil
	case !fi.IsDir():
		m.log.Warn("the host skill store is not a folder; the kit skills folders get no host skills", "sandbox", sandbox)
		return nil, nil
	}
	f, err := os.Open(real)
	if err != nil {
		m.log.Warn("cannot open the host skill store; the kit skills folders get no host skills", "sandbox", sandbox, "err", pathErrText(err))
		return nil, nil
	}
	defer f.Close()
	names, err := f.Readdirnames(maxStoreNames)
	if err != nil && !errors.Is(err, io.EOF) {
		m.log.Warn("cannot read the host skill store; the kit skills folders get no host skills", "sandbox", sandbox, "err", pathErrText(err))
		return nil, nil
	}
	if len(names) == 0 {
		m.log.Info("the host skill store is empty; the kit skills folders get no host skills", "sandbox", sandbox)
		return nil, nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, nil
}

// sameHostPath tells if the host paths a and b are the same. On Windows,
// the case of the letters does not count.
func sameHostPath(a, b string) bool {
	if hostOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// pathErrText returns the text of err without the path of an
// fs.PathError, cleaned for a log line.
func pathErrText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return cleanText(err.Error(), maxErrText)
}

// checkSkillStorePaths checks the skill folders where Sandpit mounts the
// skill store against each other, the mounts, the shadow folders, the
// workspace, the Docker folder and the kit storage of the sandbox sb. A
// skill folder in another skill folder is refused. A folder in a
// read-write mount of a sandbox in direct mode, or in kit storage, is
// allowed: the store mount comes after them.
func (m *manager) checkSkillStorePaths(sb *Sandbox, tr *kits.Translation, comp *kits.Composition, stores []string) error {
	if len(stores) == 0 {
		return nil
	}
	refuse := func(p, format string, args ...any) error {
		return &Error{
			Code:    CodeInvalid,
			Reason:  ReasonKitInvalid,
			Message: "the skills folder " + kitPathText(p, comp) + " of sandbox " + sb.Name + " " + fmt.Sprintf(format, args...),
			Hint:    "Turn the host skill store off (--kit-skills-host-mode off), or use kits with other skills folders.",
		}
	}
	if usesBaseDisk(m.drivers[sb.Backend]) {
		if n := len(sb.Mounts) + len(tr.Volumes) + len(tr.HostMounts) + len(stores); n > guestproto.MaxBootShares {
			return &Error{
				Code:   CodeInvalid,
				Reason: ReasonKitInvalid,
				Message: fmt.Sprintf("sandbox %s would have %d mounts with the host skill store; the %s backend shares at most %d folders",
					sb.Name, n, sb.Backend, guestproto.MaxBootShares),
				Hint: "Turn the host skill store off (--kit-skills-host-mode off), or use fewer mounts.",
			}
		}
	}
	docker := sb.Docker == nil || *sb.Docker
	for i, p := range stores {
		// The store is read-only, so the backend cannot make the mount
		// point of a second store mount in it.
		for _, q := range stores[:i] {
			switch {
			case guestWithin(p, q):
				return refuse(p, "is in the skills folder %s, which also gets the host skill store", kitPathText(q, comp))
			case guestWithin(q, p):
				return refuse(p, "holds the skills folder %s, which also gets the host skill store", kitPathText(q, comp))
			}
		}
		for _, mt := range sb.Mounts {
			switch {
			case guestWithin(mt.Destination, p):
				return refuse(p, "would hide the mount at %s", mt.Destination)
			case mt.Review && guestWithin(p, mt.Destination):
				return refuse(p, "is in the review workspace %s", mt.Destination)
			case mt.ReadOnly && guestWithin(p, mt.Destination):
				return refuse(p, "is in the read-only mount %s", mt.Destination)
			}
		}
		if sb.Mode == ModeClone && sb.Workdir != "" && (guestWithin(p, sb.Workdir) || guestWithin(sb.Workdir, p)) {
			return refuse(p, "overlaps the clone at %s", sb.Workdir)
		}
		for _, s := range sb.Shadows {
			if guestWithin(p, s) || guestWithin(s, p) {
				return refuse(p, "overlaps the shadow folder %s", s)
			}
		}
		if docker && (guestWithin(guestDockerDir, p) || guestWithin(p, guestDockerDir)) {
			return refuse(p, "overlaps the Docker folder %s", guestDockerDir)
		}
		for _, v := range tr.Volumes {
			if guestWithin(v.Path, p) {
				return refuse(p, "would hide the kit volume at %s", v.Path)
			}
		}
		for _, h := range tr.HostMounts {
			if guestWithin(h.Path, p) {
				return refuse(p, "would hide the kit host mount at %s", h.Path)
			}
		}
	}
	return nil
}
