package packaging

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// packageScript is a script of the Linux packages that runs on a made-up
// computer: its folders are below dir, and its systemctl writes the arguments
// to dir/systemctl.log.
type packageScript struct {
	t   *testing.T
	dir string
}

func newPackageScript(t *testing.T) *packageScript {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for the Linux packages")
	}
	s := &packageScript{t: t, dir: t.TempDir()}
	s.write("bin/systemctl", `#!/bin/sh
echo "$*" >>"`+s.dir+`/systemctl.log"
case "$*" in *list-units*)
	echo "user@1000.service loaded active running User Manager for UID 1000"
	echo "user@2000.service loaded active running User Manager for UID 2000"
esac
# The manager of one user does not answer.
case "$*" in *--machine=1000@*) exit 1 ;; esac
`)
	return s
}

func (s *packageScript) write(name, text string) {
	s.t.Helper()
	file := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
		s.t.Fatal(err)
	}
}

// process adds the process pid with the program exe and the root folder root.
func (s *packageScript) process(pid int, exe, root string) {
	s.t.Helper()
	dir := "proc/" + strconv.Itoa(pid)
	comm := filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
	s.write(dir+"/comm", comm+"\n")
	for link, to := range map[string]string{"exe": exe, "root": root} {
		if err := os.Symlink(to, filepath.Join(s.dir, dir, link)); err != nil {
			s.t.Fatal(err)
		}
	}
}

// run runs the script and returns its output and the calls of systemctl.
func (s *packageScript) run(name string, args ...string) (output, calls string) {
	s.t.Helper()
	text := strings.NewReplacer(
		"/proc/", s.dir+"/proc/", "/etc/apparmor.d", s.dir+"/apparmor.d", "/usr/share/sandpit", s.dir+"/share",
	).Replace(read(s.t, "packaging/scripts/"+name))
	log := filepath.Join(s.dir, "systemctl.log")
	os.Remove(log)
	cmd := exec.Command("sh", append([]string{"-c", text, name}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+s.dir+"/bin:"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("%s %q: %v\n%s", name, args, err, out)
	}
	b, _ := os.ReadFile(log)
	return string(out), string(b)
}

// me is the name of the user of the test.
func me(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	return u.Username
}

const reloadCall = "--user --machine=2000@.host daemon-reload\n"

func TestPostInstall(t *testing.T) {
	s := newPackageScript(t)
	s.write("share/apparmor/sandpit", "profile")
	for _, args := range [][]string{{"configure", ""}, {"configure"}, {"1"}} {
		out, calls := s.run("postinstall.sh", args...)
		if !strings.Contains(out, "systemctl --user enable --now sandpitd") || !strings.Contains(calls, reloadCall) {
			t.Errorf("install %q: output %q, systemctl %q", args, out, calls)
		}
	}
	if _, err := os.Stat(filepath.Join(s.dir, "apparmor.d/sandpit")); err == nil {
		t.Error("a host without AppArmor 4.0 got the profile")
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "apparmor.d/abi"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write("apparmor.d/abi/4.0", "")
	s.write("bin/aa-enabled", "#!/bin/sh\nexit 1\n")

	// An upgrade with no daemon has nothing to tell.
	s.process(10, "/usr/bin/bash", "/")
	for _, args := range [][]string{{"configure", "0.1.0"}, {"2"}} {
		out, calls := s.run("postinstall.sh", args...)
		if out != "" || !strings.Contains(calls, reloadCall) {
			t.Errorf("upgrade %q: output %q, systemctl %q", args, out, calls)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(s.dir, "apparmor.d/sandpit")); string(b) != "profile" {
		t.Errorf("the AppArmor profile is %q", b)
	}
	// The daemon of a container is not a daemon of this computer.
	s.process(11, "/usr/bin/sandpitd", s.dir)
	if out, _ := s.run("postinstall.sh", "2"); out != "" {
		t.Errorf("upgrade with a daemon in a container: %q", out)
	}
	s.process(12, "/usr/bin/sandpitd (deleted)", "/")
	s.process(13, "/usr/bin/sandpitd", "/")
	if out, calls := s.run("postinstall.sh", "2"); !strings.Contains(out, "\n    "+me(t)+"\n") ||
		!strings.Contains(out, "sandpit daemon restart") || strings.Contains(calls, "restart") {
		t.Errorf("upgrade with a daemon: output %q, systemctl %q", out, calls)
	}
}

func TestPreRemove(t *testing.T) {
	s := newPackageScript(t)
	// The script sends SIGTERM to a real process, which has the place of the
	// daemon.
	daemon := exec.Command("sleep", "600")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- daemon.Wait() }()
	defer daemon.Process.Kill()
	s.process(daemon.Process.Pid, "/usr/bin/sandpitd", "/")
	for _, args := range [][]string{{"upgrade", "2.0.0"}, {"1"}} {
		if out, calls := s.run("preremove.sh", args...); out != "" || calls != "" {
			t.Errorf("upgrade %q: output %q, systemctl %q", args, out, calls)
		}
	}
	select {
	case <-ended:
		t.Fatal("the upgrade stopped the daemon")
	default:
	}
	out, calls := s.run("preremove.sh", "remove")
	if out != "" || !strings.Contains(calls, "--user --machine=2000@.host stop sandpitd.service\n") {
		t.Errorf("remove: output %q, systemctl %q", out, calls)
	}
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "terminated") {
			t.Errorf("the daemon ended with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the removal did not stop the daemon")
	}
	if err := os.RemoveAll(filepath.Join(s.dir, "proc", strconv.Itoa(daemon.Process.Pid))); err != nil {
		t.Fatal(err)
	}
	s.process(20, "/usr/lib/sandpit/sandpit-vmm", "/")
	if out, _ := s.run("preremove.sh", "0"); !strings.Contains(out, "have running sandboxes: "+me(t)+"\n") {
		t.Errorf("remove with sandboxes: %q", out)
	}
}

func TestPostRemove(t *testing.T) {
	s := newPackageScript(t)
	s.write("apparmor.d/sandpit", "profile")
	if out, calls := s.run("postremove.sh", "upgrade", "2.0.0"); out != "" || calls != "" {
		t.Errorf("upgrade: output %q, systemctl %q", out, calls)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "apparmor.d/sandpit")); err != nil {
		t.Errorf("the upgrade removed the AppArmor profile: %v", err)
	}
	out, calls := s.run("postremove.sh", "remove")
	if !strings.Contains(out, "~/.local/share/sandpit") || !strings.Contains(calls, reloadCall) {
		t.Errorf("remove: output %q, systemctl %q", out, calls)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "apparmor.d/sandpit")); err == nil {
		t.Error("the removal left the AppArmor profile")
	}
}
