package winjail

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The portable copies of the job flags must equal the Windows values. A
// copy that differs makes an index out of range, so the build fails.
var (
	_ = [1]struct{}{}[limitActiveProcess^windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS]
	_ = [1]struct{}{}[limitJobMemory^windows.JOB_OBJECT_LIMIT_JOB_MEMORY]
	_ = [1]struct{}{}[limitDieOnUnhandledException^windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION]
	_ = [1]struct{}{}[limitBreakawayOK^windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK]
	_ = [1]struct{}{}[limitSilentBreakawayOK^windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK]
	_ = [1]struct{}{}[limitKillOnJobClose^windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE]
	_ = [1]struct{}{}[uiLimitAll^(windows.JOB_OBJECT_UILIMIT_DESKTOP|windows.JOB_OBJECT_UILIMIT_DISPLAYSETTINGS|
		windows.JOB_OBJECT_UILIMIT_EXITWINDOWS|windows.JOB_OBJECT_UILIMIT_GLOBALATOMS|windows.JOB_OBJECT_UILIMIT_HANDLES|
		windows.JOB_OBJECT_UILIMIT_READCLIPBOARD|windows.JOB_OBJECT_UILIMIT_SYSTEMPARAMETERS|windows.JOB_OBJECT_UILIMIT_WRITECLIPBOARD)]
	_ = [1]struct{}{}[synchronize^windows.SYNCHRONIZE]
	_ = [1]struct{}{}[readControl^windows.READ_CONTROL]
)

// newJob makes the job object of the jail for the user with the SID user,
// with the limits of c (see the package documentation). The handle has
// full access; the caller closes it.
func newJob(c *Config, user string) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("make a job object: %w", err)
	}
	if err := limitJob(job, c, user); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// limitJob sets the limits and the access list of the job.
func limitJob(job windows.Handle, c *Config, user string) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = c.limitFlags()
	info.BasicLimitInformation.ActiveProcessLimit = c.activeProcesses()
	info.JobMemoryLimit = uintptr(c.MemoryLimit)
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return fmt.Errorf("set the limits of the job: %w", err)
	}
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: uiLimitAll}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectBasicUIRestrictions,
		uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui))); err != nil {
		return fmt.Errorf("set the UI limits of the job: %w", err)
	}
	// The access list changes after the limits: the handle keeps the
	// full access that it got when the job was made.
	sd, err := windows.SecurityDescriptorFromString(jobSDDL(user))
	if err != nil {
		return fmt.Errorf("make the access list of the job: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("make the access list of the job: %w", err)
	}
	if err := windows.SetSecurityInfo(job, windows.SE_KERNEL_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set the access list of the job: %w", err)
	}
	return nil
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// inJob tells if the process h is in the job (job 0: in any job).
func inJob(h, job windows.Handle) (bool, error) {
	var in int32
	r, _, e := procIsProcessInJob.Call(uintptr(h), uintptr(job), uintptr(unsafe.Pointer(&in)))
	if r == 0 {
		return false, e
	}
	return in != 0, nil
}

// breakawayFlag returns CREATE_BREAKAWAY_FROM_JOB when the daemon is in a
// job that lets a child leave it (JOB_OBJECT_LIMIT_BREAKAWAY_OK), else 0.
// A child of a process in no job, or in a job with
// JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK, needs no flag. A child of a job
// that allows neither stays in it: the flag would make the start fail.
func breakawayFlag() uint32 {
	if in, err := inJob(windows.CurrentProcess(), 0); err != nil || !in {
		return 0
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	// Job handle 0 is the job of this process.
	if err := windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0
	}
	f := info.BasicLimitInformation.LimitFlags
	if f&limitBreakawayOK != 0 && f&limitSilentBreakawayOK == 0 {
		return windows.CREATE_BREAKAWAY_FROM_JOB
	}
	return 0
}

// TakeJob is for the helper. It reads EnvJob, checks that the value is a
// handle to a job that this process is in, removes EnvJob from the
// environment, and makes the handle not inheritable, so that no child,
// for example openvmm.exe, gets a copy. A copy in a child would keep the
// job open after the end of the helper. The helper must keep the handle
// open until it ends: the job, and all its processes, end with the last
// handle. TakeJob returns 0 and no error when EnvJob is not set.
func TakeJob() (windows.Handle, error) {
	v, ok := os.LookupEnv(EnvJob)
	if !ok {
		return 0, nil
	}
	os.Unsetenv(EnvJob)
	n, err := parseJobHandle(v)
	if err != nil {
		return 0, err
	}
	h := windows.Handle(n)
	in, err := inJob(windows.CurrentProcess(), h)
	if err != nil {
		return 0, fmt.Errorf("check the job handle of %s: %w", EnvJob, err)
	}
	if !in {
		return 0, errors.New("the helper is not in the job of " + EnvJob)
	}
	if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return 0, fmt.Errorf("make the job handle not inheritable: %w", err)
	}
	return h, nil
}
