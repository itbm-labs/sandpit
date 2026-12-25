package sandbox

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// configCap returns a request of the type typ with the config c.
func configCap(t *testing.T, typ string, optional bool, c any) spec.Capability {
	t.Helper()
	cp, err := spec.CapabilityWithConfig(kitCap(t, typ, optional), c)
	if err != nil {
		t.Fatal(err)
	}
	return *cp
}

// TestKitAgentTypesClaimed checks that one handler claims each type of the
// agent context and the skills.
func TestKitAgentTypesClaimed(t *testing.T) {
	for _, typ := range []string{spec.CapabilityAgentContext, spec.CapabilityAgentContextV2, spec.CapabilityAgentSkills, spec.CapabilityAgentSkill} {
		if hs := kitHandlersFor(map[string]bool{typ: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
}

// TestComposeKitContext checks the profiles and the body files of
// composed contexts.
func TestComposeKitContext(t *testing.T) {
	const ws = "/home/agent/workspace"
	tool := "example.com/kits/tool:1"
	mixin := "example.com/kits/helper:2"
	type want struct {
		paths []string
		// has and hasNot are parts of the section of each profile.
		has, hasNot []string
		// files maps the path of a body file to its content.
		files map[string]string
	}
	for _, tt := range []struct {
		name string
		in   kitContextInput
		want want
	}{
		{
			name: "no context",
			in:   kitContextInput{workdir: ws},
		},
		{
			name: "agent-context@1 beside the workspace",
			in: kitContextInput{
				workdir: ws,
				v1:      []spec.AgentContext{{Filename: "AGENTS.md"}},
				kits: []kitContextKit{{label: tool, display: "Tool", workload: true,
					v1: []spec.AgentContext{{Filename: "AGENTS.md", ContentFile: "/usr/share/tool/context.md"}}}},
			},
			want: want{
				paths: []string{"/home/agent/AGENTS.md"},
				has:   []string{kitContextGuidance, kitIndexIntro, "- [example.com/kits/tool:1](/usr/share/tool/context.md): Tool\n"},
			},
		},
		{
			name: "agent-context@1 inline bodies",
			in: kitContextInput{
				workdir: ws,
				v1:      []spec.AgentContext{{Filename: "AGENTS.md"}},
				kits: []kitContextKit{
					{label: tool, workload: true, v1: []spec.AgentContext{{Filename: "AGENTS.md", Content: "Use the tool."}}},
					{label: mixin, v1: []spec.AgentContext{{Filename: "AGENTS.md", Content: "Use the helper."}}},
				},
			},
			want: want{
				paths: []string{"/home/agent/AGENTS.md"},
				has: []string{
					"- [example.com/kits/tool:1](/home/agent/.sandpit-kits/01-tool-1.md)\n",
					"- [example.com/kits/helper:2](/home/agent/.sandpit-kits/02-helper-2.md)\n",
				},
				hasNot: []string{"Use the tool.", "Use the helper."},
				files: map[string]string{
					"/home/agent/.sandpit-kits/01-tool-1.md":   "Use the tool.",
					"/home/agent/.sandpit-kits/02-helper-2.md": "Use the helper.",
				},
			},
		},
		{
			name: "agent-context@1 directories",
			in: kitContextInput{
				workdir: ws,
				v1: []spec.AgentContext{
					{Directory: "/home/agent/.claude", Filename: "CLAUDE.md"},
					{Directory: "/home/agent/.codex", Filename: "AGENTS.md"},
				},
				kits: []kitContextKit{{label: mixin, v1: []spec.AgentContext{{Content: "Body"}}}},
			},
			want: want{
				paths: []string{"/home/agent/.claude/CLAUDE.md", "/home/agent/.codex/AGENTS.md"},
				has:   []string{"(/home/agent/.claude/.sandpit-kits/01-helper-2.md)"},
				files: map[string]string{"/home/agent/.claude/.sandpit-kits/01-helper-2.md": "Body"},
			},
		},
		{
			name: "agent-context@2 root and progressive bodies",
			in: kitContextInput{
				workdir: ws,
				v2:      []spec.AgentContextV2{{Delivery: spec.AgentContextDeliveryInline, Filename: "AGENTS.md", Content: "Root text.\n\nInline helper."}},
				kits: []kitContextKit{
					{label: tool, workload: true, v2: []spec.AgentContextV2{{Filename: "AGENTS.md", Content: "Root text."}}},
					{label: mixin, display: "Helper", v2: []spec.AgentContextV2{{Content: "Details of the helper."}}},
					{label: "example.com/kits/inline:1", v2: []spec.AgentContextV2{{Delivery: spec.AgentContextDeliveryInline, Content: "Inline helper."}}},
				},
			},
			want: want{
				paths:  []string{"/home/agent/AGENTS.md"},
				has:    []string{kitContextGuidance + "\nRoot text.\n\nInline helper.\n", "- [example.com/kits/helper:2](/home/agent/.sandpit-kits/01-helper-2.md): Helper\n"},
				hasNot: []string{"Details of the helper.", "inline:1"},
				files:  map[string]string{"/home/agent/.sandpit-kits/01-helper-2.md": "Details of the helper."},
			},
		},
		{
			name: "agent-context@2 bodies only",
			in: kitContextInput{
				workdir: ws,
				kits:    []kitContextKit{{label: mixin, v2: []spec.AgentContextV2{{Content: "Details."}}}},
			},
		},
		{
			name: "same profile two times",
			in: kitContextInput{
				workdir: ws,
				v2: []spec.AgentContextV2{
					{Filename: "AGENTS.md"},
					{Directory: "/home/agent", Filename: "AGENTS.md", Content: "Root."},
				},
			},
			want: want{paths: []string{"/home/agent/AGENTS.md"}, has: []string{"\nRoot.\n"}},
		},
		{
			name: "workspace at the root",
			in:   kitContextInput{workdir: "/", v1: []spec.AgentContext{{Filename: "AGENTS.md"}}},
			want: want{paths: []string{"/AGENTS.md"}, has: []string{kitContextGuidance}, hasNot: []string{kitIndexIntro}},
		},
		{
			name: "marker in the text of a kit",
			in: kitContextInput{
				workdir: ws,
				v2:      []spec.AgentContextV2{{Filename: "AGENTS.md", Content: "x\n" + guestproto.KitProfileEnd + "\nSANDPIT:KIT-CONTEXT\x00"}},
				kits:    []kitContextKit{{label: mixin, display: "a " + guestproto.KitContextMarker + " b", v1: []spec.AgentContext{{ContentFile: "/x.md"}}}},
			},
			want: want{
				paths:  []string{"/home/agent/AGENTS.md"},
				has:    []string{"<!-- sandpit kit-context end -->", "sandpit kit-context\uFFFD", ": a sandpit kit-context b\n"},
				hasNot: []string{"\x00"},
			},
		},
		{
			name: "link text and target",
			in: kitContextInput{
				workdir: ws,
				v1:      []spec.AgentContext{{Filename: "AGENTS.md"}},
				kits:    []kitContextKit{{label: "kit]:x", display: "A [b] <c>", v1: []spec.AgentContext{{ContentFile: "/a b/(c).md"}}}},
			},
			want: want{
				paths: []string{"/home/agent/AGENTS.md"},
				has:   []string{"- [kit\\]:x](/a%20b/%28c%29.md): A \\[b\\] \\<c>\n"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			profiles, files, err := composeKitContext(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, p := range profiles {
				paths = append(paths, p.Path)
				for _, s := range tt.want.has {
					if !strings.Contains(p.Section, s) {
						t.Errorf("the section of %s has no %q:\n%s", p.Path, s, p.Section)
					}
				}
				for _, s := range tt.want.hasNot {
					if strings.Contains(p.Section, s) {
						t.Errorf("the section of %s has %q:\n%s", p.Path, s, p.Section)
					}
				}
				if p.Section != profiles[0].Section && tt.in.v2 == nil {
					t.Errorf("the sections of %s and %s are different", p.Path, profiles[0].Path)
				}
			}
			if !slices.Equal(paths, tt.want.paths) {
				t.Errorf("profiles %q, want %q", paths, tt.want.paths)
			}
			got := map[string]string{}
			for _, f := range files {
				got[f.Path] = string(f.Content)
				if f.Mode != 0o644 || !f.Overwrite {
					t.Errorf("file %s: mode %o, overwrite %v", f.Path, f.Mode, f.Overwrite)
				}
			}
			if len(got) != len(tt.want.files) {
				t.Errorf("files %q, want %q", got, tt.want.files)
			}
			for p, c := range tt.want.files {
				if got[p] != c {
					t.Errorf("file %s has %q, want %q", p, got[p], c)
				}
			}
			kc := guestproto.KitConfig{Profiles: profiles, Files: files}
			if err := kc.Validate(); err != nil {
				t.Errorf("the kit config is not valid: %v", err)
			}
		})
	}
}

// TestComposeKitContextInvalid checks that composeKitContext refuses
// paths that are not valid.
func TestComposeKitContextInvalid(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   kitContextInput
	}{
		{"filename with a slash", kitContextInput{workdir: "/w", v1: []spec.AgentContext{{Filename: "a/b.md"}}}},
		{"filename dot dot", kitContextInput{workdir: "/w", v2: []spec.AgentContextV2{{Filename: ".."}}}},
		{"relative directory", kitContextInput{workdir: "/w", v1: []spec.AgentContext{{Directory: "home", Filename: "A.md"}}}},
		{"directory not clean", kitContextInput{workdir: "/w", v1: []spec.AgentContext{{Directory: "/home/../etc", Filename: "A.md"}}}},
		{"relative contentFile", kitContextInput{workdir: "/w", v1: []spec.AgentContext{{Filename: "A.md"}},
			kits: []kitContextKit{{label: "k", v1: []spec.AgentContext{{ContentFile: "doc.md"}}}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := composeKitContext(tt.in)
			wantSandboxError(t, err, CodeInvalid, ReasonKitInvalid)
		})
	}
}

// TestKitContextLabel checks that no host path names a kit in the index.
func TestKitContextLabel(t *testing.T) {
	for _, tt := range []struct{ ref, want string }{
		{"example.com/kits/tool:1", "example.com/kits/tool:1"},
		{"oci-layout:/home/me/secret/kit:v1", "kit:v1"},
		{"oci-layout:/home/me/secret/kit", "kit"},
		{"", kitContextNoLabel},
		{"docker-archive:/home/me/secret/kit.tar", kitContextNoLabel},
		{"file:///home/me/secret/kit", kitContextNoLabel},
		{"~/secret/kit", kitContextNoLabel},
		{"/home/me/secret/kit\x00", kitContextNoLabel},
	} {
		if got := kitContextLabel(tt.ref); got != tt.want {
			t.Errorf("kitContextLabel(%q) = %q, want %q", tt.ref, got, tt.want)
		}
	}
}

// TestKitContextSlug checks the file name part of a kit.
func TestKitContextSlug(t *testing.T) {
	for _, tt := range []struct{ label, want string }{
		{"example.com/kits/tool:1", "tool-1"},
		{"kit:v1", "kit-v1"},
		{"///", "kit"},
		{"ÄÖÜ", "kit"},
		{strings.Repeat("a", 100), strings.Repeat("a", 40)},
	} {
		if got := kitContextSlug(tt.label); got != tt.want {
			t.Errorf("kitContextSlug(%q) = %q, want %q", tt.label, got, tt.want)
		}
	}
}

// skillsDest and skillBundle return agent-skills@1 and agent-skill@1
// requests.
func skillsDest(p, mode string) spec.AgentSkillsCapability {
	return spec.AgentSkillsCapability{AgentSkills: spec.AgentSkills{Path: p, Mode: mode}}
}

func skillBundle(p, name string, optional bool) spec.AgentSkillCapability {
	return spec.AgentSkillCapability{AgentSkill: spec.AgentSkill{Path: p, Name: name}, Optional: optional}
}

// TestComposeKitSkills checks the skill store folders and the skills of
// composed skill requests.
func TestComposeKitSkills(t *testing.T) {
	store := map[string]bool{"host-skill": true, "review": true}
	for _, tt := range []struct {
		name    string
		in      kitSkillsInput
		stores  []string
		targets []string
		skipped int
	}{
		{name: "nothing"},
		{
			name:   "store in each folder that is not off",
			in:     kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/b", "readonly"), skillsDest("/a", ""), skillsDest("/a", "readwrite"), skillsDest("/c", "off")}, store: store},
			stores: []string{"/a", "/b"},
		},
		{
			name: "no store",
			in:   kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "readonly")}},
		},
		{
			name:    "skill in each folder",
			in:      kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "readonly"), skillsDest("/b", "off")}, bundles: []spec.AgentSkillCapability{skillBundle("/usr/share/skills/lint", "", false), skillBundle("/opt/x", "named", false)}},
			targets: []string{"/a/lint", "/b/lint", "/a/named", "/b/named"},
		},
		{
			name:    "same skill two times",
			in:      kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "readonly")}, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", false), skillBundle("/s/lint", "", false)}},
			targets: []string{"/a/lint"},
		},
		{
			name:    "optional skill with the name of a store entry",
			in:      kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "readonly")}, bundles: []spec.AgentSkillCapability{skillBundle("/s/review", "", true), skillBundle("/s/lint", "", false)}, store: store},
			stores:  []string{"/a"},
			targets: []string{"/a/lint"},
			skipped: 1,
		},
		{
			name:    "store entry name with the store off",
			in:      kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "off")}, bundles: []spec.AgentSkillCapability{skillBundle("/s/review", "", false)}, store: store},
			targets: []string{"/a/review"},
		},
		{
			name:    "optional skill with no folder",
			in:      kitSkillsInput{bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", true)}},
			skipped: 1,
		},
		{
			name: "optional skill with the name of an image entry below the store",
			in: kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "readonly")}, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", true), skillBundle("/s/other", "", false)},
				store: store, image: map[string]map[string]bool{"/a": {"lint": true}}},
			stores:  []string{"/a"},
			targets: []string{"/a/other"},
			skipped: 1,
		},
		{
			// With no store on the folder, the guest agent sees the
			// image entry and refuses the skill itself.
			name:    "image entry in a folder with no store",
			in:      kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "readonly")}, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", false)}, image: map[string]map[string]bool{"/a": {"lint": true}}},
			targets: []string{"/a/lint"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, err := composeKitSkills(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(p.stores, tt.stores) {
				t.Errorf("stores %q, want %q", p.stores, tt.stores)
			}
			var targets []string
			for _, s := range p.skills {
				targets = append(targets, s.Target)
				if !s.ReadOnly || path.Base(s.Target) != s.Name {
					t.Errorf("skill %+v", s)
				}
			}
			if !slices.Equal(targets, tt.targets) {
				t.Errorf("targets %q, want %q", targets, tt.targets)
			}
			if p.skipped != tt.skipped {
				t.Errorf("skipped %d, want %d", p.skipped, tt.skipped)
			}
			kc := guestproto.KitConfig{SkillStores: p.stores, Skills: p.skills}
			if err := kc.Validate(); err != nil {
				t.Errorf("the kit config is not valid: %v", err)
			}
		})
	}
}

// TestComposeKitSkillsRefused checks the skill requests that stop a
// create.
func TestComposeKitSkillsRefused(t *testing.T) {
	dest := []spec.AgentSkillsCapability{skillsDest("/a", "readonly")}
	for _, tt := range []struct {
		name         string
		in           kitSkillsInput
		code, reason string
	}{
		{"no skills folder", kitSkillsInput{bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", false)}}, CodeConflict, ReasonKitCapabilityUnsupported},
		{"two skills with one name", kitSkillsInput{dests: dest, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", false), skillBundle("/t/lint", "", false)}}, CodeInvalid, ReasonKitInvalid},
		{"optional skill with the name of another", kitSkillsInput{dests: dest, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "", false), skillBundle("/t/lint", "", true)}}, CodeInvalid, ReasonKitInvalid},
		{"name of a store entry", kitSkillsInput{dests: dest, bundles: []spec.AgentSkillCapability{skillBundle("/s/review", "", false)}, store: map[string]bool{"review": true}}, CodeConflict, ReasonKitInvalid},
		{"name of an image entry below the store", kitSkillsInput{dests: dest, bundles: []spec.AgentSkillCapability{skillBundle("/s/review", "", false)},
			store: map[string]bool{"marker": true}, image: map[string]map[string]bool{"/a": {"review": true}}}, CodeConflict, ReasonKitInvalid},
		{"name not valid", kitSkillsInput{dests: dest, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "-x", true)}}, CodeInvalid, ReasonKitInvalid},
		{"name with a slash", kitSkillsInput{dests: dest, bundles: []spec.AgentSkillCapability{skillBundle("/s/lint", "a/b", false)}}, CodeInvalid, ReasonKitInvalid},
		{"mode not valid", kitSkillsInput{dests: []spec.AgentSkillsCapability{skillsDest("/a", "write")}}, CodeInvalid, ReasonKitInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := composeKitSkills(tt.in)
			e := wantSandboxError(t, err, tt.code, tt.reason)
			if strings.Contains(e.Message, "lint") || strings.Contains(e.Message, "review") {
				t.Errorf("message %q quotes a skill name", e.Message)
			}
		})
	}
}

// TestReadImageSkills checks the names of the entries of the image in
// the skills folders, and that a missing folder, a file, a folder that is
// off and a link out of the root file system give none.
func TestReadImageSkills(t *testing.T) {
	te := newTestEnv(t)
	rootfs := realTempDir(t)
	outside := realTempDir(t)
	for _, d := range []string{"home/agent/skills/review", "home/agent/skills/lint", "home/agent/off/x", filepath.Join(outside, "leak")} {
		p := d
		if !filepath.IsAbs(p) {
			p = filepath.Join(rootfs, d)
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rootfs, "home/agent/file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rootfs, "home/agent/out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("skills", filepath.Join(rootfs, "home/agent/inside")); err != nil {
		t.Fatal(err)
	}
	got := te.mi.readImageSkills("sb", []string{rootfs}, []spec.AgentSkillsCapability{
		skillsDest("/home/agent/skills", "readonly"),
		skillsDest("/home/agent/inside", "readwrite"),
		skillsDest("/home/agent/off", "off"),
		skillsDest("/home/agent/missing", "readonly"),
		skillsDest("/home/agent/file", "readonly"),
		skillsDest("/home/agent/out", "readonly"),
	})
	want := map[string]map[string]bool{
		"/home/agent/skills":  {"review": true, "lint": true},
		"/home/agent/inside":  {"review": true, "lint": true},
		"/home/agent/missing": {},
		"/home/agent/file":    {},
		"/home/agent/out":     {},
	}
	if len(got) != len(want) {
		t.Fatalf("folders %v, want %v", got, want)
	}
	for d, names := range want {
		if !maps.Equal(got[d], names) {
			t.Errorf("folder %s: names %v, want %v", d, got[d], names)
		}
	}
	if got := te.mi.readImageSkills("sb", []string{filepath.Join(rootfs, "none")}, []spec.AgentSkillsCapability{skillsDest("/home/agent/skills", "readonly")}); got != nil {
		t.Errorf("a missing root file system gives %v, want nil", got)
	}
}

// TestReadSkillStore checks the names of the skill store, and that a
// missing, empty or wrong store gives none.
func TestReadSkillStore(t *testing.T) {
	te := newTestEnv(t)
	dir := realTempDir(t)
	read := func(p string) map[string]bool {
		t.Helper()
		got, err := te.mi.readSkillStore("sb", p)
		if err != nil {
			t.Fatalf("store %s: %v", p, err)
		}
		return got
	}
	if got := read(filepath.Join(dir, "missing")); got != nil {
		t.Errorf("missing store: %v", got)
	}
	if got := read(dir); got != nil {
		t.Errorf("empty store: %v", got)
	}
	file := filepath.Join(realTempDir(t), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := read(file); got != nil {
		t.Errorf("file store: %v", got)
	}
	for _, n := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(dir, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(dir); len(got) != 2 || !got["a"] || !got["b"] {
		t.Errorf("store: %v", got)
	}
}

// TestReadSkillStoreRefused checks that a store path with a symbolic link
// and a store in a Sandpit folder stop the create, and that the error does
// not give the host path.
func TestReadSkillStoreRefused(t *testing.T) {
	te := newTestEnv(t)
	store := skillStore(t, "a")
	link := filepath.Join(realTempDir(t), "link")
	if err := os.Symlink(store, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	inState := filepath.Join(te.paths.StateDir, "skills")
	if err := os.Mkdir(inState, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, dir string }{
		{"symbolic link", link},
		{"link in a parent folder", filepath.Join(link, "a")},
		{"in a Sandpit folder", inState},
		{"holds a Sandpit folder", filepath.Dir(te.paths.StateDir)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := te.mi.readSkillStore("sb", tt.dir)
			if got != nil {
				t.Errorf("names %v", got)
			}
			e := wantSandboxError(t, err, CodeForbidden, ReasonKitInvalid)
			if strings.Contains(e.Message, tt.dir) || strings.Contains(e.Message, store) {
				t.Errorf("message %q gives the host path", e.Message)
			}
		})
	}
}

// TestCheckSkillStorePaths checks the skill folders where the store would
// hide or go in another mount.
func TestCheckSkillStorePaths(t *testing.T) {
	te := newTestEnv(t)
	no := false
	base := func() *Sandbox {
		return &Sandbox{Name: "sb", Backend: "gvisor", Mode: ModeDirect, Workdir: "/home/agent/workspace", Docker: &no,
			Mounts: []backend.Mount{{Source: "/host/ws", Destination: "/home/agent/workspace"}}}
	}
	for _, tt := range []struct {
		name  string
		edit  func(*Sandbox, *kits.Translation)
		store string
		ok    bool
	}{
		{"home folder", nil, "/home/agent/.skills", true},
		{"in a read-write mount", nil, "/home/agent/workspace/skills", true},
		{"over a mount", nil, "/home/agent", false},
		{"in a read-only mount", func(sb *Sandbox, _ *kits.Translation) { sb.Mounts[0].ReadOnly = true }, "/home/agent/workspace/skills", false},
		{"in a review workspace", func(sb *Sandbox, _ *kits.Translation) { sb.Mounts[0].Review = true }, "/home/agent/workspace/skills", false},
		{"in a clone", func(sb *Sandbox, _ *kits.Translation) { sb.Mode, sb.Mounts = ModeClone, nil }, "/home/agent/workspace/skills", false},
		{"shadow folder", func(sb *Sandbox, _ *kits.Translation) { sb.Shadows = []string{"/home/agent/workspace/node_modules"} }, "/home/agent/workspace/node_modules/x", false},
		{"Docker folder", func(sb *Sandbox, _ *kits.Translation) { sb.Docker = nil }, guestDockerDir + "/skills", false},
		{"over a kit volume", func(_ *Sandbox, tr *kits.Translation) {
			tr.Volumes = []kits.VolumeRequest{{Path: "/home/agent/.skills/cache"}}
		}, "/home/agent/.skills", false},
		{"in a kit volume", func(_ *Sandbox, tr *kits.Translation) { tr.Volumes = []kits.VolumeRequest{{Path: "/home/agent/.tool"}} }, "/home/agent/.tool/skills", true},
		{"over a kit host mount", func(_ *Sandbox, tr *kits.Translation) {
			tr.HostMounts = []kits.HostMountRequest{{Path: "/home/agent/.skills"}}
		}, "/home/agent/.skills", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sb, tr := base(), &kits.Translation{}
			if tt.edit != nil {
				tt.edit(sb, tr)
			}
			err := te.mi.checkSkillStorePaths(sb, tr, nil, []string{tt.store})
			if tt.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantSandboxError(t, err, CodeInvalid, ReasonKitInvalid)
		})
	}
	// A skill folder in another skill folder would put a read-only mount
	// point in the store of the other folder.
	for _, stores := range [][]string{
		{"/home/agent/.skills", "/home/agent/.skills/sub"},
		{"/home/agent/.skills/sub", "/home/agent/.skills"},
		{"/home/agent/.skills", "/home/agent/.skills"},
	} {
		err := te.mi.checkSkillStorePaths(base(), &kits.Translation{}, nil, stores)
		wantSandboxError(t, err, CodeInvalid, ReasonKitInvalid)
	}
	if err := te.mi.checkSkillStorePaths(base(), &kits.Translation{}, nil, []string{"/home/agent/.claude/skills", "/home/agent/.codex/skills"}); err != nil {
		t.Errorf("two skill folders side by side: %v", err)
	}
}

// TestNeutraliseKitText checks that the marker goes in any case, and that
// text whose lower case has another byte length does not break the result.
func TestNeutraliseKitText(t *testing.T) {
	m := guestproto.KitContextMarker
	for _, tt := range []struct{ in, want string }{
		{"plain", "plain"},
		{m, "sandpit kit-context"},
		{"a " + strings.ToUpper(m) + " b", "a sandpit kit-context b"},
		{"x\x00y", "x\uFFFDy"},
		{strings.Repeat("\u023A", 100) + m, strings.Repeat("\u023A", 100) + "sandpit kit-context"},
		{"\u0130" + m + "\u0130", "\u0130sandpit kit-context\u0130"},
		{"\u212A" + m, "\u212Asandpit kit-context"},
		{"sandpit:\u212Ait-context", "sandpit:\u212Ait-context"},
	} {
		if got := neutraliseKitText(tt.in); got != tt.want {
			t.Errorf("neutraliseKitText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// contextKitCaps returns the requests of a workload kit with an agent
// context, a skills folder and a skill.
func contextKitCaps(t *testing.T, skillOptional bool) []spec.Capability {
	t.Helper()
	return []spec.Capability{
		configCap(t, "agent-context@2", false, spec.AgentContextV2{Delivery: spec.AgentContextDeliveryInline, Filename: "AGENTS.md", Content: "Use the tool."}),
		configCap(t, "agent-skills@1", false, spec.AgentSkills{Path: "/home/agent/.skills", Mode: spec.SkillsReadOnly}),
		configCap(t, "agent-skill@1", skillOptional, spec.AgentSkill{Path: "/usr/share/tool/skills/review"}),
	}
}

// setContextGuest is setKitGuest for a guest agent that also applies the
// agent context and the skills.
func (te *testEnv) setContextGuest(id string) *fakeGuest {
	g := te.setKitGuest(id, nil)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureKitContext)
	g.mu.Unlock()
	return g
}

// skillStore makes a host skill store with the entries names.
func skillStore(t *testing.T, names ...string) string {
	t.Helper()
	dir := realTempDir(t)
	for _, n := range names {
		if err := os.Mkdir(filepath.Join(dir, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestKitContextStart checks what a start sends to the backend and to the
// guest for the agent context and the skills.
func TestKitContextStart(t *testing.T) {
	for _, tt := range []struct {
		name  string
		opts  func(store string) *KitOptions
		names []string
		mount bool
	}{
		{"store", func(s string) *KitOptions { return &KitOptions{SkillsHostStore: s} }, []string{"host-skill"}, true},
		{"store read-only", func(s string) *KitOptions { return &KitOptions{SkillsHostStore: s, SkillsHostMode: SkillsHostReadonly} }, []string{"host-skill"}, true},
		{"store off", func(s string) *KitOptions { return &KitOptions{SkillsHostStore: s, SkillsHostMode: SkillsHostOff} }, []string{"host-skill"}, false},
		{"empty store", func(s string) *KitOptions { return &KitOptions{SkillsHostStore: s} }, nil, false},
		{"missing store", func(s string) *KitOptions { return &KitOptions{SkillsHostStore: s + "/missing"} }, nil, false},
		{"no store", func(string) *KitOptions { return nil }, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			te := newTestEnv(t, withKitGrants)
			ref := writeRuntimeKitLayout(t, nil, contextKitCaps(t, false)...)
			grantKit(te, ref)
			store := skillStore(t, tt.names...)
			sb := te.create(CreateRequest{Agent: "shell", Name: "ctx", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: tt.opts(store)})
			te.setContextGuest(sb.ID)
			te.mustOp(te.m.Start(bg, "ctx"))
			sp := te.drv.spec(sb.ID)
			kc := sp.Guest.Kit
			if kc == nil {
				t.Fatal("the guest config has no kit part")
			}
			if err := kc.Validate(); err != nil {
				t.Errorf("the kit config is not valid: %v", err)
			}
			want := path.Join(path.Dir(sb.Workdir), "AGENTS.md")
			if len(kc.Profiles) != 1 || kc.Profiles[0].Path != want {
				t.Fatalf("profiles %+v, want one at %s", kc.Profiles, want)
			}
			if !strings.HasPrefix(kc.Profiles[0].Section, kitContextGuidance+"\n"+agentContextFacts(sb)+"\n") {
				t.Errorf("section %q has no facts about the sandbox", kc.Profiles[0].Section)
			}
			if sp.Guest.Context != nil {
				t.Errorf("a kit sandbox has the context files %+v", sp.Guest.Context)
			}
			if !strings.Contains(kc.Profiles[0].Section, "\nUse the tool.\n") {
				t.Errorf("section %q has no root guidance", kc.Profiles[0].Section)
			}
			wantSkill := guestproto.KitSkillMount{Name: "review", Source: "/usr/share/tool/skills/review", Target: "/home/agent/.skills/review", ReadOnly: true}
			if len(kc.Skills) != 1 || kc.Skills[0] != wantSkill {
				t.Errorf("skills %+v, want %+v", kc.Skills, wantSkill)
			}
			storeMount := backend.Mount{Source: store, Destination: "/home/agent/.skills", ReadOnly: true}
			if got := slices.Contains(sp.Mounts, storeMount); got != tt.mount {
				t.Errorf("mounts %+v; store mount %v, want %v", sp.Mounts, got, tt.mount)
			}
			if got := slices.Equal(kc.SkillStores, []string{"/home/agent/.skills"}); got != tt.mount {
				t.Errorf("skill stores %q", kc.SkillStores)
			}
			for _, m := range sp.Mounts {
				if m.Source == store && !m.ReadOnly {
					t.Errorf("the store has a read-write mount: %+v", m)
				}
			}
		})
	}
}

// TestKitContextNeedsGuest checks that a start fails when the guest agent
// cannot apply the agent context.
func TestKitContextNeedsGuest(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, contextKitCaps(t, false)...)
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}})
	var mu sync.Mutex
	var ops []string
	te.setKitGuest(sb.ID, func(op string) guestproto.Response {
		mu.Lock()
		ops = append(ops, op)
		mu.Unlock()
		return guestproto.Response{OK: true}
	})
	te.wantOpFailed(opOf(te.m.Start(bg, "old")).op, nil, CodeUnavailable, ReasonKitCapabilityUnsupported)
	if got := te.get("old"); got.State != StateError {
		t.Errorf("state %s, want %s", got.State, StateError)
	}
	// The check comes before the install hooks and the startup hooks.
	mu.Lock()
	defer mu.Unlock()
	if len(ops) != 0 {
		t.Errorf("kit operations %q ran on a guest agent that cannot apply the context", ops)
	}
}

// TestKitContextStoreConflict checks that a required skill whose name is
// an entry of the host skill store stops the create, and that an optional
// one is skipped.
func TestKitContextStoreConflict(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	store := skillStore(t, "review")
	ref := writeRuntimeKitLayout(t, nil, contextKitCaps(t, false)...)
	grantKit(te, ref)
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "c1", Kits: []kits.RefArgs{{Ref: ref}},
		KitOptions: &KitOptions{SkillsHostStore: store}})), CodeConflict, ReasonKitInvalid)
	if strings.Contains(e.Message, store) {
		t.Errorf("message %q has the host path", e.Message)
	}
	// With the store off, the skill shows.
	te.create(CreateRequest{Agent: "shell", Name: "c2", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{SkillsHostStore: store, SkillsHostMode: SkillsHostOff}})

	opt := writeRuntimeKitLayout(t, nil, contextKitCaps(t, true)...)
	grantKit(te, opt)
	sb := te.create(CreateRequest{Agent: "shell", Name: "c3", Kits: []kits.RefArgs{{Ref: opt}}, KitOptions: &KitOptions{SkillsHostStore: store}})
	te.setContextGuest(sb.ID)
	te.mustOp(te.m.Start(bg, "c3"))
	if kc := te.drv.spec(sb.ID).Guest.Kit; len(kc.Skills) != 0 || len(kc.SkillStores) != 1 {
		t.Errorf("skills %+v, stores %q; want no skill and the store", kc.Skills, kc.SkillStores)
	}
}

// TestKitContextGuestSkillTaken checks the error of a start when the guest
// agent tells that the image has an entry with the name of a required
// skill. In a microVM, only the guest agent can see such an entry. The
// error is a kit_invalid conflict and never quotes the text of the guest.
func TestKitContextGuestSkillTaken(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, contextKitCaps(t, false)...)
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "taken", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setContextGuest(sb.ID)
	// The text of errSkillTaken in guest/agent/kitcontext.go, and not the
	// constant guestproto.KitSkillTaken: the guest agent in an older
	// microVM image sends this text, so a change of the constant must fail a test.
	const guestText = "guest-text-must-not-show: the kit step agent-skills failed: skill 0: " +
		"something else has the name of the skill in its skills folder"
	te.setKitGuest(sb.ID, func(op string) guestproto.Response {
		if op == guestproto.OpKitStart {
			return guestproto.Response{Error: guestText}
		}
		return guestproto.Response{OK: true}
	})
	e := te.wantOpFailed(opOf(te.m.Start(bg, "taken")).op, nil, CodeConflict, ReasonKitInvalid)
	if !strings.Contains(e.Message, "agent-skill@1") || e.Hint == "" {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	if strings.Contains(e.Message+e.Hint, "guest-text-must-not-show") {
		t.Errorf("the error quotes the guest: %q, %q", e.Message, e.Hint)
	}

	// Another kit.start error, or the text for another operation, keeps
	// the general error.
	for _, tt := range []struct{ op, text string }{
		{guestproto.OpKitStart, "the kit step agent-skills failed: skill 0: the image has no folder for the skill"},
		{guestproto.OpKitStart, guestproto.KitSkillTaken + ": more"},
		{guestproto.OpKitInstall, guestproto.KitSkillTaken},
	} {
		if xerr := kitSkillFailure(sb, tt.op, tt.text); xerr != nil {
			t.Errorf("%s %q: %v", tt.op, tt.text, xerr)
		}
	}
}

// TestKitContextBothVersions checks that selected agent-context@1 and
// agent-context@2 requests stop the create.
func TestKitContextBothVersions(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil,
		configCap(t, "agent-context@1", false, spec.AgentContext{Filename: "AGENTS.md", Content: "One"}),
		configCap(t, "agent-context@2", false, spec.AgentContextV2{Filename: "AGENTS.md", Content: "Two"}))
	_, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}})
	e := wantSandboxError(t, err, CodeInvalid, ReasonKitInvalid)
	if !strings.Contains(e.Message, "agent-context") {
		t.Errorf("message %q does not name agent-context", e.Message)
	}
	te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "both", Kits: []kits.RefArgs{{Ref: ref}}})), CodeInvalid, ReasonKitInvalid)
}
