package winjail

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/winsec"
)

// envChild makes the test binary act as a jailed child process. The value
// is the mode.
const envChild = "WINJAIL_TEST_CHILD"

// childReport is what a child writes to its standard output.
type childReport struct {
	Info      winsec.Info
	SID       string
	JobOK     bool
	JobErr    string
	EnvJobSet bool
	Spawned   int
	SpawnErr  string
}

func TestMain(m *testing.M) {
	if mode := os.Getenv(envChild); mode != "" {
		os.Exit(child(mode))
	}
	os.Exit(m.Run())
}

// child runs in the jail. It writes a childReport as JSON to stdout.
func child(mode string) int {
	var r childReport
	switch mode {
	case "sleep":
		time.Sleep(30 * time.Second)
		return 0
	case "token":
		info, err := winsec.TokenInfo(os.Getpid())
		if err != nil {
			return 2
		}
		r.Info = info
		r.SID, _ = winsec.CurrentUserSID()
	case "job":
		h, err := TakeJob()
		r.JobOK = err == nil && h != 0
		if err != nil {
			r.JobErr = err.Error()
		}
		_, r.EnvJobSet = os.LookupEnv(EnvJob)
	case "spawn":
		// The job allows two processes: this one and one child.
		exe, _ := os.Executable()
		for range 2 {
			cmd := exec.Command(exe)
			cmd.Env = []string{envChild + "=sleep", "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
			// No console: a console would add conhost.exe to the job.
			cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
			if err := cmd.Start(); err != nil {
				r.SpawnErr = err.Error()
				break
			}
			defer cmd.Process.Kill()
			r.Spawned++
		}
	default:
		return 3
	}
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return 4
	}
	return 0
}

// runChild starts the test binary in a jail with the mode, waits for its
// end and returns its report.
func runChild(t *testing.T, mode string, edit func(*Config)) childReport {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	c := Config{
		Exe:         exe,
		Env:         []string{envChild + "=" + mode},
		Stdout:      out,
		Stderr:      out,
		MemoryLimit: JobMemory(0),
		KillOnClose: true,
	}
	if edit != nil {
		edit(&c)
	}
	p, err := Start(c)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := p.Wait(); err != nil {
		t.Fatalf("child %s: %v", mode, err)
	}
	if _, err := out.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var r childReport
	line, _ := bufio.NewReader(out).ReadBytes('\n')
	if err := json.Unmarshal(line, &r); err != nil {
		t.Fatalf("child output %q: %v", line, err)
	}
	return r
}

// TestJailToken checks the token shape: the API peer check must refuse
// the helper.
func TestJailToken(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	r := runChild(t, "token", nil)
	if r.SID != sid || r.Info.SID != sid {
		t.Errorf("child SID %q %q, want %q", r.SID, r.Info.SID, sid)
	}
	if !r.Info.Restricted || r.Info.AppContainer || r.Info.Integrity > winsec.IntegrityMedium {
		t.Errorf("child token %+v", r.Info)
	}
	if err := r.Info.CheckSameUser(sid); err == nil {
		t.Error("the API peer check accepts the jailed token")
	}
}

func TestPassJob(t *testing.T) {
	r := runChild(t, "job", func(c *Config) { c.PassJob = true })
	if !r.JobOK || r.EnvJobSet {
		t.Errorf("TakeJob: %+v", r)
	}
	r = runChild(t, "job", nil)
	if r.JobOK || r.JobErr != "" {
		t.Errorf("TakeJob with no job handle: %+v", r)
	}
}

func TestActiveProcessLimit(t *testing.T) {
	r := runChild(t, "spawn", nil)
	if r.Spawned != 1 || r.SpawnErr == "" {
		t.Errorf("spawn: %+v", r)
	}
}

func TestKillAndIsHelper(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, vmmconf.ConfigFile)
	p, err := Start(Config{
		Exe:         exe,
		Args:        []string{"openvmm", "--config", cfg},
		Env:         []string{envChild + "=sleep"},
		MemoryLimit: JobMemory(0),
		KillOnClose: true,
		PassJob:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	if err := os.WriteFile(filepath.Join(dir, vmmconf.PIDFile), []byte(strconv.Itoa(p.Pid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !IsHelper(p.Pid(), exe, "openvmm", cfg) || !IsHelper(p.Pid(), filepath.Base(exe), "openvmm", cfg) {
		t.Error("IsHelper of the child is false")
	}
	if IsHelper(p.Pid(), exe, "krun", cfg) || IsHelper(p.Pid(), `C:\other.exe`, "openvmm", cfg) ||
		IsHelper(p.Pid(), exe, "openvmm", filepath.Join(dir, "other.json")) {
		t.Error("IsHelper accepts another helper")
	}
	// The child is not sandpit-vmm, so Terminate refuses it.
	if err := Terminate(p.Pid()); err == nil || !strings.Contains(err.Error(), HelperProgram) {
		t.Errorf("Terminate: %v", err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	var ee *ExitError
	if err := p.Wait(); !errors.As(err, &ee) || ee.Code != 1 {
		t.Errorf("Wait after Kill: %v", err)
	}
	if err := p.Kill(); !errors.Is(err, ErrDone) {
		t.Errorf("Kill after Wait: %v", err)
	}
	if IsHelper(p.Pid(), exe, "openvmm", cfg) {
		t.Error("IsHelper of an ended process is true")
	}
}

func TestStartRefusesBadConfig(t *testing.T) {
	if _, err := Start(Config{Exe: "sandpit-vmm.exe", MemoryLimit: JobMemory(0)}); err == nil {
		t.Error("Start with a relative program")
	}
}

func TestJobAccessList(t *testing.T) {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	c := goodConfig()
	job, err := newJob(&c, sid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	// A copy with more access than the access list gives must fail.
	cur := windows.CurrentProcess()
	var weak, strong windows.Handle
	if err := windows.DuplicateHandle(cur, job, cur, &weak, helperJobAccess, false, 0); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(weak)
	const jobObjectSetAttributes = 0x10
	if err := windows.DuplicateHandle(cur, weak, cur, &strong, jobObjectSetAttributes, false, 0); err == nil {
		windows.CloseHandle(strong)
		t.Error("a query handle became a set-attributes handle")
	}
}

// TestStartRefusesClosedFile checks that Start does not copy the handle
// of a closed file: that value is the pseudo handle of this process.
func TestStartRefusesClosedFile(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	_, err = Start(Config{
		Exe:         exe,
		Env:         []string{envChild + "=token"},
		Stdout:      f,
		MemoryLimit: JobMemory(0),
		KillOnClose: true,
	})
	if err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("Start with a closed output file: %v", err)
	}
}
