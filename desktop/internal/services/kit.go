package services

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// EventKitBuild carries the output of kit builds (BuildEvent).
const EventKitBuild = "sandpit:kit-build"

// Limits of the kit data that the app sends to the front end. Kit display
// names, descriptions, widenings and paths come partly from the kits, so
// they are untrusted. The app cleans each text and cuts it, and the
// lists have these limits. They are the limits of the daemon.
const (
	// MaxKitWidenings is the most widenings of a kit approval or a kit
	// inspection that the app shows.
	MaxKitWidenings = 256
	// MaxKitOptional is the most optional capabilities of a kit approval
	// that the app shows.
	MaxKitOptional = 128
	// MaxKitRefs is the most kit references of one composition.
	MaxKitRefs = 32
	// MaxKitVolumes is the most kept volumes of a kit approval that the
	// app shows.
	MaxKitVolumes = 64
	// MaxKitText is the most bytes of text of one kit approval or one kit
	// inspection that the app shows. The app leaves out the entries over
	// this budget and counts them.
	MaxKitText = 128 << 10
	// MaxSurfaceLines is the most lines of a permission surface that the
	// app shows.
	MaxSurfaceLines = 1024
	// MaxKitRejects is the most optional capability types that one answer
	// or one request can turn off. It is also the most accepted types of
	// a grant request. The API has the same limits.
	MaxKitRejects = 128
	// MaxKitSummary is the longest summary of a kit approval
	// (KitApprovalText) in bytes, before the "..." of a cut.
	MaxKitSummary = 600

	// maxKitArgs is the most arguments of one kit or one kit build.
	maxKitArgs = 128
	// maxKitArgValue is the longest argument value in bytes.
	maxKitArgValue = 4096
	// maxKitRef is the longest kit reference in bytes.
	maxKitRef = 4096
	// maxKitCapabilities is the most capabilities of a kit inspection
	// that the app shows.
	maxKitCapabilities = 1024
	// maxKitShown is the most kits of a kit inspection that the app shows.
	maxKitShown = 64
	// Longest texts in bytes, before the "..." of a cut.
	maxKitIdentity = 4096
	maxKitShownRef = 1024
	maxKitDetail   = 1024
	maxKitName     = 256
	maxKitType     = 256
	maxKitKind     = 64
	maxKitPath     = 1024
	maxSurfaceLine = 2048
	// kitSummaryName is the longest kit name in a summary.
	kitSummaryName = 64
)

// KitBuildRequest asks for a kit build with the CLI ("sandpit kit
// build").
type KitBuildRequest struct {
	// Folder is the absolute path of the kit folder, or of the kit
	// descriptor file.
	Folder string `json:"folder"`
	// Tag is the reference of the new kit, for example my-kit:1. Empty:
	// the CLI makes a reference from the content of the folder.
	Tag string `json:"tag"`
	// BuildArgs are the build arguments of the kit as NAME=VALUE.
	BuildArgs []string `json:"build_args"`
	// NoCache builds again, also when the kit store has the kit of an
	// earlier build.
	NoCache bool `json:"no_cache"`
}

// KitInspection is the result of a kit inspection, with cleaned text. All
// text comes partly from the kits: show it only as escaped text.
type KitInspection struct {
	// Kits are the kits of the composition, the workload kit first.
	Kits []api.Kit `json:"kits"`
	// Capabilities are the capabilities that the kits ask for.
	Capabilities []api.KitCapability `json:"capabilities"`
	// Widenings are the ways in which the permission surface is wider
	// than the stored grant. Empty when the grant covers the surface.
	Widenings []api.KitWidening `json:"widenings"`
	// Unsupported are the capability types that this daemon does not
	// support. A create with these kits fails.
	Unsupported []string `json:"unsupported"`
	// Warnings are the warnings of the daemon.
	Warnings []string `json:"warnings"`
	// Surface is the composed permission surface as sorted lines
	// "name: value, value".
	Surface []string `json:"surface"`
	// More is the number of entries that the app did not show, because
	// of the limits.
	More int `json:"more"`
}

// KitGrant is a stored kit grant, with cleaned text.
type KitGrant struct {
	ID         string    `json:"id"`
	Identity   string    `json:"identity"`
	ApprovedAt time.Time `json:"approved_at"`
	// Rejected are the optional capability types that the user turned
	// off.
	Rejected []string `json:"rejected"`
	// Surface is the accepted permission surface as sorted lines.
	Surface []string `json:"surface"`
}

// SandboxKit is the kit state of a sandbox, with cleaned text.
type SandboxKit struct {
	// Refs are the kit references, the workload kit first. The arguments
	// of the kits are not here, because a value can be private.
	Refs []string `json:"refs"`
	// Phase is install while the install hooks of the kits run, and
	// runtime after them. Empty when the daemon does not tell.
	Phase string `json:"phase"`
	// RetainedVolumes are the kept volumes of an earlier sandbox with the
	// same name that the sandbox got again, with their data.
	RetainedVolumes []api.KitRetainedVolume `json:"retained_volumes"`
	// Surface is the permission surface of the kits as sorted lines.
	Surface []string `json:"surface"`
}

// KitService manages the kits, the kit grants and the storage of kits:
// volumes and host-mount folders.
type KitService struct {
	d      *Deps
	builds *builds
}

// List returns the kits in the kit store.
func (s *KitService) List(ctx context.Context) ([]api.Kit, error) {
	list, err := s.d.Client.ListKits(ctx)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []api.Kit{}
	}
	return list, nil
}

// Pull pulls a kit. It returns the operation; give its ID to
// SandboxService.Wait.
func (s *KitService) Pull(ctx context.Context, ref string) (*api.Operation, error) {
	if err := checkKitRef(ref); err != nil {
		return nil, err
	}
	return s.d.Client.PullKit(ctx, ref)
}

// Inspect composes kits and returns their capabilities, their permission
// surface and the widenings over the stored grant. The daemon gets a kit
// that is not in the kit store from its registry, and does not store it.
func (s *KitService) Inspect(ctx context.Context, req api.KitInspectRequest) (*KitInspection, error) {
	if err := checkKitRefArgs(req.Kits); err != nil {
		return nil, err
	}
	if err := checkKitTypes("capability type to turn off", req.RejectCapabilities); err != nil {
		return nil, err
	}
	ins, err := s.d.Client.InspectKit(ctx, req)
	if err != nil {
		return nil, err
	}
	return cleanInspection(ins), nil
}

// Remove removes a kit that no sandbox uses. id is a kit ID, a digest or
// a reference.
func (s *KitService) Remove(ctx context.Context, id string) error {
	if err := checkKitRef(id); err != nil {
		return err
	}
	return s.d.Client.RemoveKit(ctx, id)
}

// Build starts a kit build with the CLI ("sandpit kit build"). It returns
// the ID of the build. The output comes as "sandpit:kit-build" events.
// The build info keeps only the names of the build arguments, because a
// value can be private.
func (s *KitService) Build(_ context.Context, req KitBuildRequest) (string, error) {
	args, err := s.kitBuildArgs(req)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(req.BuildArgs))
	for _, a := range req.BuildArgs {
		k, _, _ := strings.Cut(a, "=")
		names = append(names, k)
	}
	return s.builds.run(BuildRequest{Context: req.Folder, Tag: req.Tag, BuildArgs: names}, args)
}

// CancelBuild stops a kit build. The CLI then removes its builder
// sandbox.
func (s *KitService) CancelBuild(_ context.Context, id string) error {
	return s.builds.cancel(id)
}

// Builds returns the running kit builds and the last finished kit builds.
func (s *KitService) Builds(context.Context) []BuildInfo {
	return s.builds.list()
}

// BuildLog returns the kept output of a kit build: at most the last
// 10 000 lines.
func (s *KitService) BuildLog(_ context.Context, id string) (*BuildLog, error) {
	return s.builds.log(id)
}

// Grants returns the stored kit grants.
func (s *KitService) Grants(ctx context.Context) ([]KitGrant, error) {
	list, err := s.d.Client.ListKitGrants(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]KitGrant, 0, len(list))
	for _, g := range list {
		out = append(out, cleanGrant(g))
	}
	return out, nil
}

// Grant stores a grant for the permission surface of kits, as the answer
// "Always for these kits" of a kit approval does. req.Accept must list the
// capability types that the user saw: when the surface needs another
// type, the daemon stores no grant and the error has the code conflict.
func (s *KitService) Grant(ctx context.Context, req api.KitGrantRequest) (*KitGrant, error) {
	if err := checkKitRefArgs(req.Kits); err != nil {
		return nil, err
	}
	if req.Accept == nil {
		return nil, invalidf("the grant must list the capability types that you accept")
	}
	if err := checkKitTypes("accepted capability type", req.Accept); err != nil {
		return nil, err
	}
	if err := checkKitTypes("capability type to turn off", req.RejectCapabilities); err != nil {
		return nil, err
	}
	g, err := s.d.Client.PutKitGrant(ctx, req)
	if err != nil {
		return nil, err
	}
	out := cleanGrant(*g)
	return &out, nil
}

// Revoke removes a kit grant. The next create with these kits asks for an
// approval again.
func (s *KitService) Revoke(ctx context.Context, id string) error {
	if err := checkID("grant", id); err != nil {
		return err
	}
	return s.d.Client.DeleteKitGrant(ctx, id)
}

// Volumes returns the volumes of kits. sandbox is a sandbox name, or empty
// for all sandboxes.
func (s *KitService) Volumes(ctx context.Context, sandbox string) ([]api.Volume, error) {
	var p api.ListVolumesParams
	if sandbox != "" {
		if err := checkID("sandbox", sandbox); err != nil {
			return nil, err
		}
		p.Sandbox = &sandbox
	}
	list, err := s.d.Client.ListVolumes(ctx, &p)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []api.Volume{}
	}
	return list, nil
}

// RemoveVolume removes a volume and its data. sandbox is the sandbox name
// of the volume; it is needed when more than one sandbox has a volume with
// this name.
func (s *KitService) RemoveVolume(ctx context.Context, name, sandbox string) error {
	if err := checkID("volume", name); err != nil {
		return err
	}
	var p api.RemoveVolumeParams
	if sandbox != "" {
		if err := checkID("sandbox", sandbox); err != nil {
			return err
		}
		p.Sandbox = &sandbox
	}
	return s.d.Client.RemoveVolume(ctx, name, &p)
}

// HostMounts returns the host-mount folders of kits. ref is a kit
// reference, or empty for all kits.
func (s *KitService) HostMounts(ctx context.Context, ref string) ([]api.HostMount, error) {
	var p api.ListHostMountsParams
	if ref != "" {
		if err := checkKitRef(ref); err != nil {
			return nil, err
		}
		p.Ref = &ref
	}
	list, err := s.d.Client.ListHostMounts(ctx, &p)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []api.HostMount{}
	}
	return list, nil
}

// RemoveHostMount removes a host-mount folder and its content.
func (s *KitService) RemoveHostMount(ctx context.Context, id string) error {
	if err := checkID("host folder", id); err != nil {
		return err
	}
	return s.d.Client.RemoveHostMount(ctx, id)
}

// SandboxKit returns the kit state of a sandbox: the kit references, the
// phase, the kept volumes and the permission surface.
func (s *KitService) SandboxKit(ctx context.Context, id string) (*SandboxKit, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	k, err := s.d.Client.SandboxKit(ctx, id)
	if err != nil {
		return nil, err
	}
	b := &textBudget{left: MaxKitText}
	out := &SandboxKit{Refs: []string{}, RetainedVolumes: []api.KitRetainedVolume{}}
	for i, r := range k.Refs {
		if i >= MaxKitRefs {
			break
		}
		if c, ok := b.take(r.Ref, maxKitShownRef); ok {
			out.Refs = append(out.Refs, c)
		}
	}
	if k.Phase != nil {
		out.Phase = cleanText(string(*k.Phase), maxKitKind)
	}
	if k.RetainedVolumes != nil {
		out.RetainedVolumes, _ = cleanVolumes(*k.RetainedVolumes, b)
	}
	if k.Surface != nil {
		out.Surface = surfaceLines(*k.Surface, b)
	} else {
		out.Surface = []string{}
	}
	return out, nil
}

// ServiceShutdown stops the running kit builds when the app stops. Wails
// calls it; it is not a bound method.
func (s *KitService) ServiceShutdown() error {
	s.builds.stopAll()
	return nil
}

// kitBuildArgs checks a kit build request and returns the arguments of the
// CLI. Each option has the form --name=value, so that no value can be read
// as another option, and the folder comes after "--". An error never
// quotes the value of a build argument, because it can be private.
func (s *KitService) kitBuildArgs(req KitBuildRequest) ([]string, error) {
	args := []string{"--no-input", "kit", "build"}
	if req.Tag != "" {
		if len(req.Tag) > maxKitShownRef || hasControl(req.Tag) || strings.HasPrefix(req.Tag, "-") {
			return nil, invalidf("the tag is not a valid kit reference")
		}
		if _, err := imageref.Normalise(req.Tag); err != nil {
			return nil, invalidf("the tag is not a valid kit reference: %v", err)
		}
		args = append(args, "--tag="+req.Tag)
	}
	if req.NoCache {
		args = append(args, "--no-cache")
	}
	if len(req.BuildArgs) > maxKitArgs {
		return nil, invalidf("at most %d build arguments", maxKitArgs)
	}
	seen := map[string]bool{}
	for i, a := range req.BuildArgs {
		k, v, ok := strings.Cut(a, "=")
		if !ok || !buildArgKey.MatchString(k) {
			return nil, invalidf("build argument %d must have the form NAME=VALUE, with a name of letters, digits and _", i+1)
		}
		if strings.HasPrefix(strings.ToUpper(k), "BUILDKIT_") {
			return nil, invalidf("the build argument %s is not allowed: the names that start with BUILDKIT_ change the build", k)
		}
		if seen[k] {
			return nil, invalidf("the build argument %s is given twice", k)
		}
		seen[k] = true
		if len(v) > maxKitArgValue {
			return nil, invalidf("the value of the build argument %s is longer than %d bytes", k, maxKitArgValue)
		}
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
			return nil, invalidf("the value of the build argument %s has a NUL character or bad UTF-8", k)
		}
		args = append(args, "--arg="+a)
	}
	if req.Folder == "" {
		return nil, invalidf("select a kit folder")
	}
	if hasControl(req.Folder) || !isAbsClean(req.Folder) {
		return nil, invalidf("the kit folder must be an absolute, clean path")
	}
	fi, err := s.builds.stat(req.Folder)
	switch {
	case err != nil:
		return nil, invalidf("the kit folder %s does not exist", quoteText(req.Folder))
	case !fi.IsDir() && !fi.Mode().IsRegular():
		return nil, invalidf("%s is not a folder or a descriptor file", quoteText(req.Folder))
	}
	return append(args, "--", req.Folder), nil
}

// checkKitRef checks a kit reference or a kit ID from the front end. The
// daemon checks the form of the reference.
func checkKitRef(ref string) error {
	if ref == "" {
		return invalidf("the kit reference is not set")
	}
	if len(ref) > maxKitRef || hasControl(ref) || strings.HasPrefix(ref, "-") {
		return invalidf("the kit reference is not valid")
	}
	return nil
}

// checkKitRefArgs checks the kits of a composition: at least one, at most
// MaxKitRefs, each with a good reference and good arguments. An error
// never quotes the value of an argument.
func checkKitRefArgs(kits []api.KitRefArgs) error {
	switch {
	case len(kits) == 0:
		return invalidf("select at least one kit")
	case len(kits) > MaxKitRefs:
		return invalidf("at most %d kits", MaxKitRefs)
	}
	for i, k := range kits {
		if err := checkKitRef(k.Ref); err != nil {
			return invalidf("kit %d: %s", i+1, err.(*Error).Message)
		}
		if k.Args == nil {
			continue
		}
		if len(*k.Args) > maxKitArgs {
			return invalidf("kit %d: at most %d arguments", i+1, maxKitArgs)
		}
		for name, value := range *k.Args {
			if !buildArgKey.MatchString(name) {
				return invalidf("kit %d: an argument name is not valid", i+1)
			}
			if len(value) > maxKitArgValue || strings.ContainsRune(value, 0) || !utf8.ValidString(value) {
				return invalidf("kit %d: the value of the argument %s is not valid", i+1, name)
			}
		}
	}
	return nil
}

// checkKitTypes checks a list of capability types from the front end: at
// most MaxKitRejects types, as the API allows.
func checkKitTypes(what string, types *[]string) error {
	if types == nil {
		return nil
	}
	if len(*types) > MaxKitRejects {
		return invalidf("at most %d values of %s", MaxKitRejects, what)
	}
	for _, t := range *types {
		if t == "" || len(t) > maxKitType || hasControl(t) || strings.ContainsAny(t, " \t") {
			return invalidf("a %s is not valid", what)
		}
	}
	return nil
}

// textBudget limits the total text of a kit approval, a kit inspection or
// a kit state.
type textBudget struct{ left int }

// take returns s cleaned and cut to max bytes (kitText). It returns false
// when the budget has no room for the text.
func (b *textBudget) take(s string, max int) (string, bool) {
	c := kitText(s, max)
	if len(c) > b.left {
		return "", false
	}
	b.left -= len(c)
	return c, true
}

// kitText cleans s as cleanText does and cuts it to max bytes, with
// "..." after a cut. A text that kitText returned stays the same when it
// goes through kitText again, so that a cleaned kit approval cleans to the
// same data.
func kitText(s string, max int) string {
	c := cleanText(s, len(s)+1)
	if len(c) <= max || len(c) <= max+3 && strings.HasSuffix(c, "...") {
		return c
	}
	return cleanText(c, max)
}

// takePtr is take for an optional text. An empty text becomes nil.
func (b *textBudget) takePtr(p *string, max int) (*string, bool) {
	if p == nil {
		return nil, true
	}
	c, ok := b.take(*p, max)
	if !ok {
		return nil, false
	}
	if c == "" {
		return nil, true
	}
	return &c, true
}

// CleanKitApproval returns a copy of the kit data of an approval that is
// safe to show: each text is cleaned and cut, the lists have the limits
// MaxKitRefs, MaxKitWidenings, MaxKitOptional and MaxKitVolumes, and all
// text together has at most MaxKitText bytes. A size that is not known
// (below 0) becomes nil. The decisions of the daemon are left out. more
// is the number of entries that the copy does not have. The input does not
// change.
func CleanKitApproval(k *api.KitApproval) (out *api.KitApproval, more int) {
	if k == nil {
		return nil, 0
	}
	b := &textBudget{left: MaxKitText}
	out = &api.KitApproval{Widenings: []api.KitWidening{}}
	out.Identity, _ = b.take(k.Identity, maxKitIdentity)
	if name, ok := b.takePtr(k.DisplayName, maxKitName); ok {
		out.DisplayName = name
	}
	if k.Refs != nil {
		refs := []string{}
		for i, r := range *k.Refs {
			if i >= MaxKitRefs {
				more += len(*k.Refs) - i
				break
			}
			c, ok := b.take(r, maxKitShownRef)
			if !ok {
				more++
				continue
			}
			refs = append(refs, c)
		}
		out.Refs = &refs
	}
	var n int
	out.Widenings, n = cleanWidenings(k.Widenings, MaxKitWidenings, b)
	more += n
	if k.Optional != nil {
		opt := []api.KitCapability{}
		for i, c := range *k.Optional {
			if i >= MaxKitOptional {
				more += len(*k.Optional) - i
				break
			}
			cc, ok := cleanCapability(c, b)
			if !ok {
				more++
				continue
			}
			opt = append(opt, cc)
		}
		out.Optional = &opt
	}
	if k.RetainedVolumes != nil {
		vols, n := cleanVolumes(*k.RetainedVolumes, b)
		more += n
		out.RetainedVolumes = &vols
	}
	return out, more
}

// cleanWidenings returns the cleaned widenings, at most max, and the
// number of widenings that it left out.
func cleanWidenings(ws []api.KitWidening, max int, b *textBudget) ([]api.KitWidening, int) {
	out := make([]api.KitWidening, 0, min(len(ws), max))
	more := 0
	for i, w := range ws {
		if i >= max {
			more += len(ws) - i
			break
		}
		cw, ok := cleanWidening(w, b)
		if !ok {
			more++
			continue
		}
		out = append(out, cw)
	}
	return out, more
}

// cleanWidening returns a cleaned copy of a widening. It returns false
// when the budget has no room for it.
func cleanWidening(w api.KitWidening, b *textBudget) (api.KitWidening, bool) {
	var out api.KitWidening
	var ok [4]bool
	out.Kind, ok[0] = b.take(w.Kind, maxKitKind)
	out.Type, ok[1] = b.take(w.Type, maxKitType)
	out.Detail, ok[2] = b.takePtr(w.Detail, maxKitDetail)
	out.Warning, ok[3] = b.takePtr(w.Warning, maxKitDetail)
	return out, ok[0] && ok[1] && ok[2] && ok[3]
}

// cleanCapability returns a cleaned copy of a capability with no decision.
// It returns false when the budget has no room for it.
func cleanCapability(c api.KitCapability, b *textBudget) (api.KitCapability, bool) {
	out := api.KitCapability{Claimed: c.Claimed}
	if c.Optional != nil {
		out.Optional = ptr(*c.Optional)
	}
	var ok [5]bool
	out.Type, ok[0] = b.take(c.Type, maxKitType)
	out.Name, ok[1] = b.takePtr(c.Name, maxKitName)
	out.Description, ok[2] = b.takePtr(c.Description, maxKitDetail)
	out.Group, ok[3] = b.takePtr(c.Group, maxKitName)
	out.Kit, ok[4] = b.takePtr(c.Kit, maxKitShownRef)
	return out, ok[0] && ok[1] && ok[2] && ok[3] && ok[4]
}

// cleanVolumes returns the cleaned kept volumes, at most MaxKitVolumes,
// and the number of volumes that it left out.
func cleanVolumes(vs []api.KitRetainedVolume, b *textBudget) ([]api.KitRetainedVolume, int) {
	out := make([]api.KitRetainedVolume, 0, min(len(vs), MaxKitVolumes))
	more := 0
	for i, v := range vs {
		if i >= MaxKitVolumes {
			more += len(vs) - i
			break
		}
		var cv api.KitRetainedVolume
		var ok1, ok2 bool
		cv.Name, ok1 = b.take(v.Name, maxKitName)
		cv.Path, ok2 = b.take(v.Path, maxKitPath)
		if !ok1 || !ok2 {
			more++
			continue
		}
		if v.UsedBytes != nil && *v.UsedBytes >= 0 {
			cv.UsedBytes = ptr(*v.UsedBytes)
		}
		out = append(out, cv)
	}
	return out, more
}

// cleanInspection returns the cleaned result of a kit inspection.
func cleanInspection(in *api.KitInspection) *KitInspection {
	b := &textBudget{left: MaxKitText}
	out := &KitInspection{
		Kits:         []api.Kit{},
		Capabilities: []api.KitCapability{},
		Unsupported:  []string{},
		Warnings:     []string{},
	}
	for i, k := range in.Kits {
		if i >= maxKitShown {
			out.More += len(in.Kits) - i
			break
		}
		out.Kits = append(out.Kits, k)
	}
	for i, c := range in.Capabilities {
		if i >= maxKitCapabilities {
			out.More += len(in.Capabilities) - i
			break
		}
		cc, ok := cleanCapability(c, b)
		if !ok {
			out.More++
			continue
		}
		if c.Decision != nil {
			cc.Decision = &api.KitCapabilityDecision{Accepted: c.Decision.Accepted}
			if m, ok := b.takePtr(c.Decision.Message, maxKitDetail); ok {
				cc.Decision.Message = m
			}
		}
		out.Capabilities = append(out.Capabilities, cc)
	}
	var n int
	out.Widenings, n = cleanWidenings(in.Widenings, MaxKitWidenings, b)
	out.More += n
	out.Unsupported, n = cleanList(in.Unsupported, maxKitCapabilities, maxKitType, b)
	out.More += n
	out.Warnings, n = cleanList(in.Warnings, MaxKitWidenings, maxKitDetail, b)
	out.More += n
	out.Surface = surfaceLines(in.Surface, b)
	return out
}

// cleanList returns the cleaned texts of a list, at most max, and the
// number of texts that it left out.
func cleanList(p *[]string, max, maxText int, b *textBudget) ([]string, int) {
	out := []string{}
	if p == nil {
		return out, 0
	}
	more := 0
	for i, s := range *p {
		if i >= max {
			more += len(*p) - i
			break
		}
		c, ok := b.take(s, maxText)
		if !ok {
			more++
			continue
		}
		out = append(out, c)
	}
	return out, more
}

// cleanGrant returns a kit grant with cleaned text.
func cleanGrant(g api.KitGrant) KitGrant {
	b := &textBudget{left: MaxKitText}
	out := KitGrant{
		ID:         cleanText(g.Id, 256),
		Identity:   cleanText(g.Identity, maxKitIdentity),
		ApprovedAt: g.ApprovedAt,
	}
	out.Rejected, _ = cleanList(g.Rejected, MaxKitRejects, maxKitType, b)
	out.Surface = surfaceLines(g.Surface, b)
	return out
}

// surfaceLines returns the entries of a permission surface that are not
// empty, as sorted, cleaned lines "name: value, value", as the CLI shows
// them. A list of texts becomes "a, b"; other values become compact JSON.
// It returns at most MaxSurfaceLines lines.
func surfaceLines(s map[string]any, b *textBudget) []string {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []string{}
	for _, k := range keys {
		if len(out) >= MaxSurfaceLines {
			break
		}
		v := surfaceValue(s[k])
		if v == "" {
			continue
		}
		line, ok := b.take(k+": "+v, maxSurfaceLine)
		if !ok {
			break
		}
		out = append(out, line)
	}
	return out
}

// surfaceValue returns one value of a permission surface as text, or ""
// for an empty value.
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
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(data)
}

// KitApprovalText returns a short summary of a kit approval for a
// notification: the sandbox, the kits, the number of new permissions and
// the number of kept volumes. The summary is one line of cleaned text with
// at most MaxKitSummary bytes (and "..." after a cut). It never has the
// details of the widenings: the user must open the approval window to see
// them before an allow.
func KitApprovalText(sandbox string, k *api.KitApproval) string {
	sb := cleanText(sandbox, kitSummaryName)
	if sb == "" {
		sb = "?"
	}
	name := ""
	if k != nil {
		switch {
		case k.DisplayName != nil && cleanText(*k.DisplayName, kitSummaryName) != "":
			name = cleanText(*k.DisplayName, kitSummaryName)
		case k.Refs != nil && len(*k.Refs) > 0:
			name = cleanText((*k.Refs)[0], kitSummaryName)
			if len(*k.Refs) > 1 {
				name += fmt.Sprintf(" and %d more", len(*k.Refs)-1)
			}
		default:
			name = cleanText(k.Identity, kitSummaryName)
		}
	}
	if name == "" {
		name = "?"
	}
	widenings, kept := 0, 0
	if k != nil {
		widenings = len(k.Widenings)
		if k.RetainedVolumes != nil {
			kept = len(*k.RetainedVolumes)
		}
	}
	text := fmt.Sprintf("Sandbox %s wants to use the kits %s with %s.", sb, name, countText(widenings, "new permission", "new permissions"))
	if kept > 0 {
		text += fmt.Sprintf(" It gets %s with data of an earlier sandbox.", countText(kept, "kept volume", "kept volumes"))
	}
	text += " Open Sandpit to see them."
	return cleanText(text, MaxKitSummary)
}

// countText returns "1 thing" or "N things".
func countText(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
