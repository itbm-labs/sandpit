package sshagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

func TestIsPipePath(t *testing.T) {
	for _, c := range []struct {
		p  string
		ok bool
	}{
		{OpenSSHPipe, true},
		{`\\.\PIPE\openssh-ssh-agent`, true},
		{`\\.\pipe\x`, true},
		{`\\.\pipe\`, false},
		{`\\?\pipe\x`, false},
		{`C:\Users\me\agent.sock`, false},
		{"/run/user/1000/ssh-agent.socket", false},
	} {
		if got := isPipePath(c.p); got != c.ok {
			t.Errorf("isPipePath(%q) = %v, want %v", c.p, got, c.ok)
		}
	}
}

func TestCheckPipeServer(t *testing.T) {
	const me = "S-1-5-21-1-2-3-1001"
	const root = `C:\Windows`
	user := winsec.Info{SID: me, Integrity: winsec.IntegrityMedium}
	system := winsec.Info{SID: winsec.SIDLocalSystem, Integrity: winsec.IntegritySystem}
	image := func(p string) func() (string, error) {
		return func() (string, error) { return p, nil }
	}
	noImage := func() (string, error) { return "", errors.New("access denied") }
	for _, c := range []struct {
		name  string
		info  winsec.Info
		image func() (string, error)
		root  string
		ok    bool
	}{
		{"same user", user, noImage, root, true},
		{"same user, high integrity", winsec.Info{SID: me, Integrity: winsec.IntegrityHigh}, noImage, root, true},
		{"another user", winsec.Info{SID: "S-1-5-21-1-2-3-1002", Integrity: winsec.IntegrityMedium}, noImage, root, false},
		{"restricted token", winsec.Info{SID: me, Restricted: true, Integrity: winsec.IntegrityMedium}, noImage, root, false},
		{"AppContainer", winsec.Info{SID: me, AppContainer: true, Integrity: winsec.IntegrityMedium}, noImage, root, false},
		{"low integrity", winsec.Info{SID: me, Integrity: winsec.IntegrityLow}, noImage, root, false},
		{"no SID", winsec.Info{}, noImage, root, false},
		{"OpenSSH service", system, image(`C:\Windows\System32\OpenSSH\ssh-agent.exe`), root, true},
		{"OpenSSH service, other case", system, image(`c:\windows\system32\openssh\SSH-AGENT.EXE`), root, true},
		{"OpenSSH service, root with a slash", system, image(`C:\Windows\System32\OpenSSH\ssh-agent.exe`), root + `\`, true},
		{"another LocalSystem program", system, image(`C:\Windows\System32\svchost.exe`), root, false},
		{"ssh-agent in another folder", system, image(`C:\Users\Public\OpenSSH\ssh-agent.exe`), root, false},
		{"LocalSystem with no image", system, noImage, root, false},
		{"LocalSystem with no Windows folder", system, image(`C:\Windows\System32\OpenSSH\ssh-agent.exe`), "", false},
	} {
		err := checkPipeServer(c.info, me, c.image, c.root)
		if (err == nil) != c.ok {
			t.Errorf("%s: error %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// When the daemon may not read the token of the pipe server, the server
// must be the running ssh-agent service with the OpenSSH program.
func TestCheckAgentService(t *testing.T) {
	const root = `C:\Windows`
	const pid = 4242
	good := agentService{Running: true, PID: pid, BinaryPath: `C:\Windows\System32\OpenSSH\ssh-agent.exe`, StartName: "LocalSystem"}
	with := func(f func(*agentService)) agentService {
		s := good
		f(&s)
		return s
	}
	for _, c := range []struct {
		name string
		s    agentService
		pid  int
		root string
		ok   bool
	}{
		{"OpenSSH service", good, pid, root, true},
		{"quoted path", with(func(s *agentService) { s.BinaryPath = `"C:\Windows\System32\OpenSSH\ssh-agent.exe"` }), pid, root, true},
		{"SystemRoot variable", with(func(s *agentService) { s.BinaryPath = `%SystemRoot%\System32\OpenSSH\ssh-agent.exe` }), pid, root, true},
		{"windir variable, other case", with(func(s *agentService) { s.BinaryPath = `%WINDIR%\system32\openssh\SSH-AGENT.EXE` }), pid, root, true},
		{"account in other case", with(func(s *agentService) { s.StartName = "localsystem" }), pid, root, true},
		{"other process", good, pid + 1, root, false},
		{"not running", with(func(s *agentService) { s.Running = false }), pid, root, false},
		{"no process ID", with(func(s *agentService) { s.PID = 0 }), 0, root, false},
		{"other account", with(func(s *agentService) { s.StartName = `.\someone` }), pid, root, false},
		{"other program", with(func(s *agentService) { s.BinaryPath = `C:\Users\Public\ssh-agent.exe` }), pid, root, false},
		{"Program Files install", with(func(s *agentService) { s.BinaryPath = `"C:\Program Files\OpenSSH\ssh-agent.exe"` }), pid, root, false},
		{"arguments", with(func(s *agentService) { s.BinaryPath = `C:\Windows\System32\OpenSSH\ssh-agent.exe -d` }), pid, root, false},
		{"quoted path and arguments", with(func(s *agentService) { s.BinaryPath = `"C:\Windows\System32\OpenSSH\ssh-agent.exe" -d` }), pid, root, false},
		{"no Windows folder", good, pid, "", false},
	} {
		err := checkAgentService(c.s, c.pid, c.root)
		if (err == nil) != c.ok {
			t.Errorf("%s: error %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// The OS entries come first in the discovery list.
func TestCandidatesFirst(t *testing.T) {
	e := env{home: "/home/u", first: []Candidate{{Path: OpenSSHPipe, Source: SourceOpenSSH}}}
	c := e.candidates()
	if len(c) == 0 || c[0].Path != OpenSSHPipe || c[0].Source != SourceOpenSSH {
		t.Fatalf("candidates %v, want the pipe first", c)
	}
	if len(c) != 3 {
		t.Errorf("candidates %v, want the pipe and the two home entries", c)
	}
}

// Off Windows, a pipe path is refused with a clear error.
func TestDialPipeOffWindows(t *testing.T) {
	if len(osCandidates) != 0 {
		t.Skip("this system has named pipes")
	}
	_, err := dial(context.Background(), OpenSSHPipe, 0)
	var se *SocketError
	if !errors.As(err, &se) || !strings.Contains(se.Reason, "only Windows") {
		t.Errorf("dial of a pipe: %v", err)
	}
}
