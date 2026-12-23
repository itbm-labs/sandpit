package sshagent

import (
	"fmt"
	"strings"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// The SSH agent of Windows
//
// The OpenSSH agent of Windows (the ssh-agent service) serves the named
// pipe \\.\pipe\openssh-ssh-agent. Other agents, for example 1Password,
// can serve the same pipe. On Windows, Discover tries this pipe first.
// The ssh_agent.socket setting can also name a pipe (\\.\pipe\NAME).
//
// For each connection, the daemon checks the process that serves the
// pipe (socket_windows.go). The process must run as the daemon user with
// all the access of that user: its token is not restricted, it is not in
// an AppContainer, and its integrity level is Medium or higher. The other
// accepted process is the ssh-agent service, which runs as LocalSystem:
// its program must be %SystemRoot%\System32\OpenSSH\ssh-agent.exe. The
// daemon connects at the identification level, so the agent can read who
// connects, but it cannot act as the daemon user.
//
// A user that is not an administrator usually may not read the token of a
// LocalSystem process. When the daemon cannot read the token, the process
// must be the running ssh-agent service of the service manager: the same
// process ID, the account LocalSystem, and the program above
// (checkAgentService). Only an administrator can change a service.
//
// This file has the rules with no Windows call, so that the tests run on
// each system.

// OpenSSHPipe is the named pipe of the OpenSSH agent of Windows.
const OpenSSHPipe = `\\.\pipe\openssh-ssh-agent`

// SourceOpenSSH is the named pipe of the OpenSSH agent of Windows
// (OpenSSHPipe).
const SourceOpenSSH = "openssh"

// pipePrefix is the start of the path of a named pipe on this computer.
const pipePrefix = `\\.\pipe\`

// isPipePath tells if p is the path of a named pipe on this computer. The
// case of the prefix does not matter, as on Windows.
func isPipePath(p string) bool {
	return len(p) > len(pipePrefix) && strings.EqualFold(p[:len(pipePrefix)], pipePrefix)
}

// openSSHAgentImage returns the path of the program of the ssh-agent
// service in the Windows folder systemRoot.
func openSSHAgentImage(systemRoot string) string {
	return strings.TrimRight(systemRoot, `\/`) + `\System32\OpenSSH\ssh-agent.exe`
}

// checkPipeServer checks the process that serves an agent pipe. info is
// the token of the process, and sid is the SID of the daemon user. image
// returns the full path of the program of the process. systemRoot is the
// Windows folder, for example C:\Windows.
func checkPipeServer(info winsec.Info, sid string, image func() (string, error), systemRoot string) error {
	if info.SID != winsec.SIDLocalSystem || sid == winsec.SIDLocalSystem {
		return info.CheckSameUser(sid)
	}
	if systemRoot == "" {
		return fmt.Errorf("the process runs as LocalSystem, and the Windows folder is not known")
	}
	img, err := image()
	if err != nil {
		return fmt.Errorf("the process runs as LocalSystem, and its program is not known: %w", err)
	}
	if !strings.EqualFold(img, openSSHAgentImage(systemRoot)) {
		return fmt.Errorf("the process runs as LocalSystem, and its program %s is not the OpenSSH agent", cleanText(img, maxPipeImageText))
	}
	return nil
}

// maxPipeImageText limits the program path in an error.
const maxPipeImageText = 512

// openSSHService is the name of the ssh-agent service of Windows.
const openSSHService = "ssh-agent"

// agentService is the state of the ssh-agent service that the service
// manager of Windows gives.
type agentService struct {
	// Running tells that the service runs.
	Running bool
	// PID is the process ID of the service, or 0.
	PID int
	// BinaryPath is the command line of the service program.
	BinaryPath string
	// StartName is the account of the service.
	StartName string
}

// checkAgentService checks that the process pid, which serves an agent
// pipe, is the ssh-agent service: the service runs in that process, as
// LocalSystem, from %SystemRoot%\System32\OpenSSH\ssh-agent.exe. The
// daemon uses this check when it may not read the token of the process.
// systemRoot is the Windows folder, for example C:\Windows.
func checkAgentService(s agentService, pid int, systemRoot string) error {
	switch {
	case !s.Running || s.PID <= 0 || s.PID != pid:
		return fmt.Errorf("the process %d is not the running %s service", pid, openSSHService)
	case !strings.EqualFold(s.StartName, "LocalSystem"):
		return fmt.Errorf("the %s service does not run as LocalSystem", openSSHService)
	case systemRoot == "":
		return fmt.Errorf("the Windows folder is not known")
	}
	if img := serviceImage(s.BinaryPath, systemRoot); !strings.EqualFold(img, openSSHAgentImage(systemRoot)) {
		return fmt.Errorf("the program %s of the %s service is not the OpenSSH agent", cleanText(s.BinaryPath, maxPipeImageText), openSSHService)
	}
	return nil
}

// serviceImage returns the program of the service command line cmd. It
// removes the quotes around a command line that is only a quoted path, and
// replaces a %SystemRoot% or %windir% at the start with systemRoot. A
// command line with arguments does not change, so it is not a program
// path.
func serviceImage(cmd, systemRoot string) string {
	p := strings.TrimSpace(cmd)
	if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' && !strings.Contains(p[1:len(p)-1], `"`) {
		p = p[1 : len(p)-1]
	}
	for _, v := range []string{"%SystemRoot%", "%windir%"} {
		if len(p) >= len(v) && strings.EqualFold(p[:len(v)], v) {
			return strings.TrimRight(systemRoot, `\/`) + p[len(v):]
		}
	}
	return p
}
