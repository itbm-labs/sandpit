package winjail

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// procThreadAttributeSecurityCapabilities is
// PROC_THREAD_ATTRIBUTE_SECURITY_CAPABILITIES.
const procThreadAttributeSecurityCapabilities = 0x00020009

// securityCapabilities is SECURITY_CAPABILITIES.
type securityCapabilities struct {
	AppContainerSid *windows.SID
	Capabilities    *windows.SIDAndAttributes
	CapabilityCount uint32
	Reserved        uint32
}

// Process is a process that Start started in a jail.
type Process struct {
	pid int

	mu   sync.Mutex
	proc windows.Handle
	// job is the handle of the daemon to the job. It is 0 with PassJob:
	// then the process holds the only handle.
	job  windows.Handle
	done bool

	waitOnce sync.Once
	waitErr  error
}

// Start starts the program of c in a new jail (see the package
// documentation) and returns the process. With c.PassJob the process runs
// on when the daemon ends; else it ends with the daemon (with
// c.KillOnClose). The caller must call Wait to free the handles.
func Start(c Config) (*Process, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	user, err := winsec.CurrentUserSID()
	if err != nil {
		return nil, err
	}
	var ac *windows.SID
	if c.AppContainer != "" {
		if ac, err = profileSID(c.AppContainer, true); err != nil {
			return nil, err
		}
	}
	tok, err := jailToken(ac)
	if err != nil {
		return nil, err
	}
	defer tok.Close()
	job, err := newJob(&c, user)
	if err != nil {
		return nil, err
	}
	p, err := start(&c, tok, job, ac)
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	return p, nil
}

// inheritable keeps the handles that the process gets, and closes the
// copies of the daemon.
type inheritable []windows.Handle

func (l *inheritable) close() {
	for _, h := range *l {
		windows.CloseHandle(h)
	}
	*l = nil
}

// dup adds an inheritable copy of h with the access access (0: the same
// access as h).
func (l *inheritable) dup(h windows.Handle, access uint32) (windows.Handle, error) {
	cur := windows.CurrentProcess()
	opts := uint32(0)
	if access == 0 {
		opts = windows.DUPLICATE_SAME_ACCESS
	}
	var out windows.Handle
	if err := windows.DuplicateHandle(cur, h, cur, &out, access, true, opts); err != nil {
		return 0, err
	}
	*l = append(*l, out)
	return out, nil
}

// std adds an inheritable copy of f, or a handle to the NUL device when f
// is nil. write tells the direction of a NUL handle. The handle of f must
// be a file, a pipe or a device: the Fd of a closed file is
// INVALID_HANDLE_VALUE, which is also the pseudo handle of this process,
// and a copy of it would give the jailed process full access to the
// daemon.
func (l *inheritable) std(f *os.File, write bool) (windows.Handle, error) {
	if f != nil {
		fd := f.Fd()
		if !usableHandle(fd) {
			return 0, errors.New("the file is closed")
		}
		if t, err := windows.GetFileType(windows.Handle(fd)); err != nil || t == windows.FILE_TYPE_UNKNOWN {
			return 0, errors.New("the handle is not a file, a pipe or a device")
		}
		return l.dup(windows.Handle(fd), 0)
	}
	access := uint32(windows.GENERIC_READ)
	if write {
		access = windows.GENERIC_WRITE
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	nul, err := windows.UTF16PtrFromString("NUL")
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(nul, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, fmt.Errorf("open the NUL device: %w", err)
	}
	*l = append(*l, h)
	return h, nil
}

// start makes the process in the job. On success the process owns the job
// handle: it is closed (PassJob) or kept in the Process.
func start(c *Config, tok windows.Token, job windows.Handle, ac *windows.SID) (*Process, error) {
	var handles inheritable
	defer handles.close()
	stdin, err := handles.std(nil, false)
	if err != nil {
		return nil, err
	}
	stdout, err := handles.std(c.Stdout, true)
	if err != nil {
		return nil, fmt.Errorf("pass the output handle: %w", err)
	}
	stderr, err := handles.std(c.Stderr, true)
	if err != nil {
		return nil, fmt.Errorf("pass the error output handle: %w", err)
	}
	var childJob windows.Handle
	if c.PassJob {
		if childJob, err = handles.dup(job, helperJobAccess); err != nil {
			return nil, fmt.Errorf("pass the job handle: %w", err)
		}
	}

	block, err := envBlock(childEnv(c.Env, os.Getenv("SYSTEMROOT"), uintptr(childJob)))
	if err != nil {
		return nil, err
	}
	exe, err := windows.UTF16PtrFromString(c.Exe)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16FromString(windows.ComposeCommandLine(append([]string{c.Exe}, c.Args...)))
	if err != nil {
		return nil, err
	}
	dir := c.Dir
	if dir == "" {
		dir = exeDir(c.Exe)
	}
	dirp, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}

	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	list := append([]windows.Handle(nil), handles...)
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&list[0]), uintptr(len(list))*unsafe.Sizeof(list[0])); err != nil {
		return nil, fmt.Errorf("set the inherited handles: %w", err)
	}
	var caps *securityCapabilities
	if ac != nil {
		caps = &securityCapabilities{AppContainerSid: ac}
		if err := attrs.Update(procThreadAttributeSecurityCapabilities, unsafe.Pointer(caps), unsafe.Sizeof(*caps)); err != nil {
			return nil, fmt.Errorf("set the AppContainer: %w", err)
		}
	}
	si := &windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{
			Cb:        uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
			Flags:     windows.STARTF_USESTDHANDLES,
			StdInput:  stdin,
			StdOutput: stdout,
			StdErr:    stderr,
		},
		ProcThreadAttributeList: attrs.List(),
	}
	// DETACHED_PROCESS: no console, so no conhost.exe in the job.
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT |
		windows.DETACHED_PROCESS | windows.CREATE_SUSPENDED | windows.CREATE_DEFAULT_ERROR_MODE)
	breakaway := breakawayFlag()
	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(tok, exe, &line[0], nil, nil, true, flags|breakaway, &block[0], dirp, &si.StartupInfo, &pi)
	if err != nil && breakaway != 0 && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// An outer job of a nested job can refuse the breakaway. Then
		// the job of the helper nests in the job of the daemon.
		err = windows.CreateProcessAsUser(tok, exe, &line[0], nil, nil, true, flags, &block[0], dirp, &si.StartupInfo, &pi)
	}
	runtime.KeepAlive(list)
	runtime.KeepAlive(caps)
	runtime.KeepAlive(block)
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", c.Exe, err)
	}
	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		abort(pi)
		return nil, fmt.Errorf("put the process in its job: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		abort(pi)
		return nil, fmt.Errorf("resume the process: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	p := &Process{pid: int(pi.ProcessId), proc: pi.Process}
	if c.PassJob {
		// The process holds the only handle now.
		windows.CloseHandle(job)
	} else {
		p.job = job
	}
	return p, nil
}

// abort ends a suspended process that did not start.
func abort(pi windows.ProcessInformation) {
	windows.TerminateProcess(pi.Process, 1)
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
}

// Pid returns the process ID.
func (p *Process) Pid() int { return p.pid }

// Wait waits for the end of the process, then closes its handles. With
// the job handle of the daemon (no PassJob), it also closes the job, so
// Windows ends the other processes of the job (with KillOnClose). Wait
// returns an *ExitError when the exit code is not 0. Each call returns the
// same result.
func (p *Process) Wait() error {
	p.waitOnce.Do(func() { p.waitErr = p.wait() })
	return p.waitErr
}

func (p *Process) wait() error {
	if _, err := windows.WaitForSingleObject(p.proc, windows.INFINITE); err != nil {
		return fmt.Errorf("wait for process %d: %w", p.pid, err)
	}
	var code uint32
	cerr := windows.GetExitCodeProcess(p.proc, &code)
	p.mu.Lock()
	p.done = true
	windows.CloseHandle(p.proc)
	if p.job != 0 {
		windows.CloseHandle(p.job)
		p.job = 0
	}
	p.mu.Unlock()
	switch {
	case cerr != nil:
		return fmt.Errorf("read the exit code of process %d: %w", p.pid, cerr)
	case code != 0:
		return &ExitError{Code: code}
	}
	return nil
}

// Kill ends the process. With the job handle of the daemon (no PassJob),
// it ends all processes of the job. With PassJob, the job closes when the
// process ends, so Windows ends the other processes of the job too. Kill
// returns ErrDone after Wait returned.
func (p *Process) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return ErrDone
	}
	var err error
	if p.job != 0 {
		err = windows.TerminateJobObject(p.job, 1)
	} else {
		err = windows.TerminateProcess(p.proc, 1)
	}
	if err == nil {
		return nil
	}
	// TerminateProcess of a process that is ending gives access denied.
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		if ev, werr := windows.WaitForSingleObject(p.proc, 0); werr == nil && ev == windows.WAIT_OBJECT_0 {
			return nil
		}
	}
	return fmt.Errorf("end process %d: %w", p.pid, err)
}
