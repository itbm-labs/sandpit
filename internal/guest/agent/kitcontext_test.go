//go:build linux

package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/guestproto"
)

// profileBlock returns the managed section of a profile with its lines.
func profileBlock(section string) string {
	return guestproto.KitProfileBegin + "\n" + section + guestproto.KitProfileEnd + "\n"
}

// TestWriteKitProfile checks that the guest agent puts the section in a
// profile, keeps the other text, the owner and the mode, and refuses
// files that it must not change.
func TestWriteKitProfile(t *testing.T) {
	_, uid, gid := agentUserForTest()
	root := t.TempDir()
	p := guestproto.KitProfile{Path: "/home/agent/AGENTS.md", Section: "## Sandpit\n"}
	file := filepath.Join(root, "home/agent/AGENTS.md")

	changed, err := writeKitProfile(root, uid, gid, p)
	if err != nil || !changed {
		t.Fatalf("new profile: %v, %v", changed, err)
	}
	checkTestFile(t, file, profileBlock(p.Section), 0o644, uid)
	if fi, err := os.Stat(filepath.Join(root, "home/agent")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("new folder: %v %v", fi, err)
	}
	if changed, err := writeKitProfile(root, uid, gid, p); err != nil || changed {
		t.Errorf("same profile: %v, %v", changed, err)
	}

	// The text of the user and the mode stay. The new section replaces
	// the section of the earlier start.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, file, "# Mine\n\n"+profileBlock("old\n")+"\nMore of mine.\n", 0o600)
	p.Section = "## Sandpit\n\nNew.\n"
	if _, err := writeKitProfile(root, uid, gid, p); err != nil {
		t.Fatal(err)
	}
	checkTestFile(t, file, "# Mine\n\n"+profileBlock(p.Section)+"\nMore of mine.\n", 0o600, 0)

	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, dir string)
		want  error
	}{
		{"symbolic link", func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, "target"), "keep", 0o644)
			if err := os.Symlink(filepath.Join(dir, "target"), filepath.Join(dir, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
		}, errAgentFileLink},
		{"folder", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "AGENTS.md"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, errAgentFileNotReg},
		{"too large", func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("x", guestproto.MaxKitProfileBytes+1), 0o644)
		}, guestproto.ErrKitProfileTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "home/agent")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			tt.setup(t, dir)
			if _, err := writeKitProfile(root, uid, gid, p); !errors.Is(err, tt.want) {
				t.Errorf("error %v, want %v", err, tt.want)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "target")); err == nil && string(b) != "keep" {
				t.Errorf("the target of the link changed: %q", b)
			}
		})
	}

	t.Run("link in the path", func(t *testing.T) {
		root := t.TempDir()
		other := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "home"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(root, "home/agent")); err != nil {
			t.Fatal(err)
		}
		if _, err := writeKitProfile(root, uid, gid, p); err == nil {
			t.Error("the guest agent followed a link in the path")
		}
		if entries, _ := os.ReadDir(other); len(entries) != 0 {
			t.Errorf("the guest agent wrote in the target of the link: %v", entries)
		}
	})

	if os.Geteuid() != 0 {
		return
	}
	t.Run("file of another user", func(t *testing.T) {
		root := t.TempDir()
		f := filepath.Join(root, "home/agent/AGENTS.md")
		writeTestFile(t, f, "theirs", 0o644)
		if err := os.Chown(f, uid+1, gid); err != nil {
			t.Fatal(err)
		}
		if _, err := writeKitProfile(root, uid, gid, p); !errors.Is(err, errAgentFileOwner) {
			t.Errorf("error %v", err)
		}
	})
	t.Run("hard link to a file of root", func(t *testing.T) {
		root := t.TempDir()
		secret := filepath.Join(root, "etc/secret")
		writeTestFile(t, secret, "root only", 0o600)
		dir := filepath.Join(root, "home/agent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(secret, filepath.Join(dir, "AGENTS.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := writeKitProfile(root, uid, gid, p); err == nil {
			t.Error("the guest agent changed a hard link to a file of root")
		}
		if got := readTestFile(t, secret); got != "root only" {
			t.Errorf("the file of root has %q", got)
		}
	})
	t.Run("folder of another user", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "home/agent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(dir, uid+1, gid); err != nil {
			t.Fatal(err)
		}
		if _, err := writeKitProfile(root, uid, gid, p); err == nil {
			t.Error("the guest agent wrote in a folder of another user")
		}
	})
}

// TestLinkKitSkill checks the link of a skill of a kit image.
func TestLinkKitSkill(t *testing.T) {
	_, uid, gid := agentUserForTest()
	root := t.TempDir()
	s := guestproto.KitSkillMount{Name: "review", Source: "/usr/share/tool/skills/review", Target: "/home/agent/.skills/review", ReadOnly: true}
	src := filepath.Join(root, s.Source)
	if err := linkKitSkill(root, uid, gid, s, src); !errors.Is(err, errSkillNoSource) {
		t.Fatalf("no source: %v", err)
	}
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := linkKitSkill(root, uid, gid, s, src); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, s.Target)
	if got, err := os.Readlink(link); err != nil || got != s.Source {
		t.Fatalf("link %q, %v", got, err)
	}
	var st syscall.Stat_t
	if err := syscall.Lstat(link, &st); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 && int(st.Uid) != uid {
		t.Errorf("the link belongs to %d, want %d", st.Uid, uid)
	}
	// The link of an earlier start stays.
	if err := linkKitSkill(root, uid, gid, s, src); err != nil {
		t.Errorf("second link: %v", err)
	}

	other := s
	other.Source = "/opt/other/review"
	if err := os.MkdirAll(filepath.Join(root, other.Source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := linkKitSkill(root, uid, gid, other, filepath.Join(root, other.Source)); !errors.Is(err, errSkillTaken) {
		t.Errorf("link with another source: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := linkKitSkill(root, uid, gid, s, src); !errors.Is(err, errSkillTaken) {
		t.Errorf("folder at the target: %v", err)
	}
}

// TestKitContextStart checks the two kit steps in OpKitStart: the
// profiles and the skills, an optional skill that the guest agent skips,
// and a required skill that stops the start. No log line has a path, a
// section or a skill name.
func TestKitContextStart(t *testing.T) {
	_, uid, _ := agentUserForTest()
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		Files: []guestproto.KitFile{{Path: "/home/agent/.sandpit-kits/01-tool.md", Content: []byte("Body"), Mode: 0o644, Overwrite: true}},
		Profiles: []guestproto.KitProfile{
			{Path: "/home/agent/AGENTS.md", Section: "## Sandpit\n\n- [tool](/home/agent/.sandpit-kits/01-tool.md)\n"},
			{Path: "/home/agent/.claude/CLAUDE.md", Section: "## Sandpit\n"},
		},
		Skills: []guestproto.KitSkillMount{
			{Name: "review", Source: "/usr/share/tool/skills/review", Target: "/home/agent/.skills/review", ReadOnly: true},
			{Name: "absent", Source: "/usr/share/tool/skills/absent", Target: "/home/agent/.skills/absent", ReadOnly: true, Optional: true},
			{Name: "taken", Source: "/usr/share/tool/skills/taken", Target: "/home/agent/.skills/taken", ReadOnly: true, Optional: true},
		},
	}}
	g := startGuest(t, cfg, func(o *options) {
		writeTestFile(t, o.root.path("/home/agent/AGENTS.md"), "# Mine\n", 0o644)
		writeTestFile(t, o.root.path("/usr/share/tool/skills/review/SKILL.md"), "skill", 0o644)
		writeTestFile(t, o.root.path("/usr/share/tool/skills/taken/SKILL.md"), "skill", 0o644)
		writeTestFile(t, o.root.path("/home/agent/.skills/taken/SKILL.md"), "mine", 0o644)
	})
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	home := g.opts.root.path("/home/agent")
	checkTestFile(t, filepath.Join(home, "AGENTS.md"), "# Mine\n\n"+profileBlock(cfg.Kit.Profiles[0].Section), 0o644, 0)
	checkTestFile(t, filepath.Join(home, ".claude/CLAUDE.md"), profileBlock(cfg.Kit.Profiles[1].Section), 0o644, uid)
	checkTestFile(t, filepath.Join(home, ".sandpit-kits/01-tool.md"), "Body", 0o644, uid)
	if got, err := os.Readlink(filepath.Join(home, ".skills/review")); err != nil || got != "/usr/share/tool/skills/review" {
		t.Errorf("link %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".skills/absent")); err == nil {
		t.Error("the optional skill with no folder has a link")
	}
	if got := readTestFile(t, filepath.Join(home, ".skills/taken/SKILL.md")); got != "mine" {
		t.Errorf("the skill folder of the user has %q", got)
	}
	log := g.log.String()
	for _, s := range []string{"/home/agent", "AGENTS", "Sandpit", "review", "absent", "taken", ".skills"} {
		if strings.Contains(log, s) {
			t.Errorf("the guest log has %q:\n%s", s, log)
		}
	}
	if !strings.Contains(log, "kit skill 1: skipped") || !strings.Contains(log, "kit skill 2: skipped") {
		t.Errorf("the guest log does not tell that the optional skills are skipped:\n%s", log)
	}

	// A required skill whose target is in use stops the start, and the
	// workload cannot start.
	cfg.Kit.Skills[2].Optional = false
	g = startGuest(t, cfg, func(o *options) {
		writeTestFile(t, o.root.path("/usr/share/tool/skills/review/SKILL.md"), "skill", 0o644)
		writeTestFile(t, o.root.path("/usr/share/tool/skills/taken/SKILL.md"), "skill", 0o644)
		writeTestFile(t, o.root.path("/home/agent/.skills/taken/SKILL.md"), "mine", 0o644)
	})
	resp := g.kitCall(guestproto.OpKitStart)
	if resp.OK || !strings.Contains(resp.Error, "skill 2") {
		t.Fatalf("kit.start = %+v", resp)
	}
	// The daemon compares the end of the error with this text
	// (kitSkillTaken in internal/sandbox/kit_context.go).
	if !strings.HasSuffix(resp.Error, "something else has the name of the skill in its skills folder") {
		t.Errorf("error %q does not end with the text that the daemon knows", resp.Error)
	}
	if strings.Contains(resp.Error, "taken") || strings.Contains(resp.Error, "/home") {
		t.Errorf("error %q has a name or a path", resp.Error)
	}
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID}); err == nil {
		t.Error("the workload started after a failed kit.start")
	}

	// A profile that the guest agent must not change stops the start.
	cfg.Kit.Skills = nil
	g = startGuest(t, cfg, func(o *options) {
		if err := os.MkdirAll(o.root.path("/home/agent/AGENTS.md"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	if resp := g.kitCall(guestproto.OpKitStart); resp.OK || !strings.Contains(resp.Error, "profile 0") {
		t.Fatalf("kit.start = %+v", resp)
	}
}

// TestKitContextFeature checks that the hello answer lists the feature.
func TestKitContextFeature(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpHealth})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range resp.Features {
		found = found || f == guestproto.FeatureKitContext
	}
	if !found {
		t.Errorf("features %q", resp.Features)
	}
}

// imageEntriesChildEnv tells TestImageEntries that it runs in its child
// process with its own mount namespace.
const imageEntriesChildEnv = "SANDPIT_TEST_IMAGE_ENTRIES_CHILD"

// TestImageEntries checks that imageEntries gives the entries of the image
// below the mount of a skill store, and no entries for a skills folder
// that the image does not have. It runs in a child process with its own
// mount namespace, so no mount stays on the host.
func TestImageEntries(t *testing.T) {
	if os.Getenv(imageEntriesChildEnv) == "1" {
		imageEntriesChild(t)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("a bind mount needs root")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestImageEntries$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), imageEntriesChildEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Skipf("start the child in a new mount namespace: %v", err)
	}
	text := string(out)
	switch {
	case err == nil && strings.Contains(text, "--- PASS: TestImageEntries"):
	case err == nil && strings.Contains(text, "--- SKIP: TestImageEntries"):
		t.Skipf("the child skipped:\n%s", text)
	default:
		t.Fatalf("the child failed: %v\n%s", err, text)
	}
}

// imageEntriesChild runs in the child process of TestImageEntries.
func imageEntriesChild(t *testing.T) {
	// No mount of this namespace goes to the namespace of the host.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatalf("make the mounts private: %v", err)
	}
	root := t.TempDir()
	parent := filepath.Join(root, "home", "agent")
	skills := filepath.Join(parent, "skills")
	if err := os.MkdirAll(filepath.Join(skills, "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, "store")
	if err := os.MkdirAll(filepath.Join(store, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(store, skills, "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(skills, unix.MNT_DETACH) })
	var st unix.Stat_t
	if err := unix.Stat(skills, &st); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "views")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := imageEntries(base, 0, parent, "skills", &st)
	if err != nil || !slices.Equal(got, []string{"review"}) {
		t.Fatalf("entries %q, %v; want the entry of the image", got, err)
	}
	// The folder of the bind mount goes.
	if _, err := os.Stat(filepath.Join(base, "0.image")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder of the image entries stays: %v", err)
	}
	// A skills folder that the image does not have has no entries.
	if got, err := imageEntries(base, 1, parent, "other", &st); err != nil || len(got) != 0 {
		t.Errorf("missing folder: %q, %v", got, err)
	}
	// With no mount of the store, the bind mount shows the store: the
	// guest agent cannot see below it, so it refuses.
	if err := unix.Unmount(skills, unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	if err := unix.Stat(skills, &st); err != nil {
		t.Fatal(err)
	}
	if _, err := imageEntries(base, 2, parent, "skills", &st); err == nil {
		t.Error("a skills folder with no mount passed")
	}
}
