package envfile

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Kit is a kit of an entry. In the file, an item of kits is a reference, or
// a mapping with ref and args.
type Kit struct {
	// Ref is a registry reference, oci-layout:PATH[:TAG], or a kit folder
	// that starts with "./", "../", "~/" or "/". A path is relative to the
	// folder of the file. It can also be a Git source (package gitsource) with
	// a full commit. The CLI builds a kit folder and a Git source before the
	// create.
	Ref  string            `json:"ref"`
	Args map[string]string `json:"args,omitempty"`
}

// kit decodes an item of the kits key.
func (d *decoder) kit(n *yaml.Node, field string, k *Kit) error {
	if isNull(n) {
		return d.errAt(n, field, "must be a kit reference, or a mapping with ref and args")
	}
	if n.Kind == yaml.ScalarNode {
		var err error
		k.Ref, err = d.str(n, field)
		return err
	}
	return d.mapping(n, field, []string{"ref", "args"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "ref":
			k.Ref, err = d.str(v, sub)
		case "args":
			k.Args, err = d.strMap(v, sub)
		}
		return err
	})
}

// kits checks the kits of an entry. A message has no argument value.
func (v *validator) kits(s *Spec, field string) {
	at := field + ".kits"
	if len(s.Kits) > kits.MaxKits {
		v.add(at, "the entry has %d kits; the limit is %d", len(s.Kits), kits.MaxKits)
		return
	}
	for i, k := range s.Kits {
		sub := index(at, i)
		if !v.text(sub+".ref", k.Ref, maxText, false) {
			continue
		}
		ref := k.Ref
		if rest, ok := strings.CutPrefix(ref, kits.PrefixLayout); ok && rest != "" && !filepath.IsAbs(rest) {
			// The plan makes the path absolute.
			ref = kits.PrefixLayout + filepath.VolumeName(os.TempDir()) + "/" + rest
		}
		if gitsource.Is(ref) {
			// The trust question covers the text of the file, so the text must
			// name the content.
			if src, err := gitsource.Parse(ref); err != nil {
				v.add(sub+".ref", "%s", cleanText(err.Error(), 512))
			} else if !gitsource.IsCommit(src.Ref) {
				v.add(sub+".ref", "a kit of a Git repository needs a full commit: URL#ref=COMMIT&path=FOLDER")
			}
		} else if !strings.HasPrefix(ref, "~/") {
			if _, err := kits.ParseRef(ref); err != nil {
				v.add(sub+".ref", "%s", cleanText(err.Error(), 512))
			}
		}
		if len(k.Args) > maxAgentArgs {
			v.add(sub+".args", "the kit has %d arguments; the limit is %d", len(k.Args), maxAgentArgs)
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(k.Args)) {
			v.text(join(sub+".args", name), k.Args[name], maxText, true)
		}
	}
	if len(s.RejectCapabilities) > 0 {
		if len(s.Kits) == 0 {
			v.add(field+".reject_capabilities", "reject_capabilities needs kits")
		} else if _, err := kits.NewSelector(s.RejectCapabilities); err != nil {
			v.add(field+".reject_capabilities", "%s", cleanText(err.Error(), 512))
		}
	}
}

// IsKitFolder tells if a kit reference is a kit folder, which the CLI builds
// before the create.
func IsKitFolder(ref string) bool {
	if strings.HasPrefix(ref, "~/") {
		return true
	}
	r, err := kits.ParseRef(ref)
	return err == nil && r.Kind == kits.RefDir
}

// kitRequest puts the kits of an entry in the create request. A path is
// absolute in the request.
func (f *File) kitRequest(s *Spec, req *api.SandboxCreate) {
	if len(s.Kits) == 0 {
		return
	}
	out := make([]api.KitRefArgs, 0, len(s.Kits))
	for _, k := range s.Kits {
		ref := k.Ref
		if rest, ok := strings.CutPrefix(ref, kits.PrefixLayout); ok {
			ref = kits.PrefixLayout + resolvePath(f.Dir, rest)
		} else if IsKitFolder(ref) {
			ref = resolvePath(f.Dir, ref)
		}
		a := api.KitRefArgs{Ref: ref}
		if len(k.Args) > 0 {
			a.Args = ptr(maps.Clone(k.Args))
		}
		out = append(out, a)
	}
	req.Kits = &out
	if len(s.RejectCapabilities) > 0 {
		req.RejectCapabilities = ptr(slices.Clone(s.RejectCapabilities))
	}
}

// kitDrift returns the kits of the file and of the sandbox when they are not
// the same. The daemon does not show the arguments. A kit folder has no
// reference before its build, so only its place counts.
func kitDrift(req api.SandboxCreate, sb *api.Sandbox) (file, have string, drift bool) {
	var want, got []string
	if req.Kits != nil {
		for _, k := range *req.Kits {
			want = append(want, k.Ref)
		}
	}
	if sb.Kit != nil {
		got = sb.Kit.Refs
	}
	same := slices.EqualFunc(want, got, func(w, g string) bool {
		if src, err := gitsource.Parse(w); gitsource.Is(w) && err == nil {
			return kits.IsGitBuild(g, src.Ref)
		}
		if IsKitFolder(w) {
			return strings.HasPrefix(g, kits.BuildRepository+"/")
		}
		if n, err := imageref.Normalise(w); err == nil && !strings.HasPrefix(w, kits.PrefixLayout) {
			w = n
		}
		return w == g
	})
	return defaultString(strings.Join(want, ", "), "none"), defaultString(strings.Join(got, ", "), "none"), !same
}
