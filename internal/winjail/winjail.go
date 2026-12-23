package winjail

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// EnvJob is the environment variable that tells the helper the value of
// the job handle that it got from the daemon (a decimal number). TakeJob
// reads it.
const EnvJob = "SANDPIT_VMM_JOB"

// HelperProgram is the base name of the helper program. Terminate stops
// only a process of this program.
const HelperProgram = "sandpit-vmm"

const (
	// DefaultActiveProcesses is the process limit of the job when
	// Config.ActiveProcesses is 0: the helper and openvmm.exe.
	DefaultActiveProcesses = 2
	// MaxActiveProcesses is the largest process limit of a job.
	MaxActiveProcesses = 64
	// MinMemoryLimit is the smallest memory limit of a job (64 MiB).
	MinMemoryLimit = 64 << 20
	// MemoryHeadroom is the memory of the helper and of openvmm.exe on top
	// of the guest memory (1 GiB). JobMemory adds it.
	MemoryHeadroom = 1 << 30
	// MaxProfileName is the longest AppContainer profile name.
	MaxProfileName = 64
	// ProfilePrefix starts the AppContainer profile name of a sandbox.
	ProfilePrefix = "Sandpit.Sandbox."
)

// Config tells Start what to run and how to limit it.
type Config struct {
	// Exe is the absolute path of the program on a drive, for example
	// C:\Program Files\Sandpit\bin\sandpit-vmm.exe. A UNC path and a
	// device path (\\?\ or \\.\) are refused.
	Exe string
	// Args are the arguments after the program name. Start makes the
	// command line with the rules of CommandLineToArgvW.
	Args []string
	// Env is the full environment of the process, as "NAME=value" items.
	// Start adds SYSTEMROOT when it is not set, and EnvJob with PassJob.
	Env []string
	// Dir is the working folder: an absolute path on a drive. When it is
	// empty, it is the folder of Exe.
	Dir string
	// Stdout and Stderr receive the output of the process, for example
	// the log file of the helper. When nil, the output goes to the NUL
	// device. Standard input is always the NUL device.
	Stdout, Stderr *os.File
	// MemoryLimit is the most memory, in bytes, that all processes of the
	// job together can commit. It must be at least MinMemoryLimit. Use
	// JobMemory to add MemoryHeadroom to the guest memory.
	MemoryLimit uint64
	// ActiveProcesses is the most processes that run in the job at the
	// same time. 0 means DefaultActiveProcesses. The most is
	// MaxActiveProcesses.
	ActiveProcesses uint32
	// KillOnClose makes Windows end all processes of the job when the last
	// handle to the job closes (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE).
	KillOnClose bool
	// PassJob gives the only handle to the job to the process, so that
	// the job lives as long as the process and not as long as the daemon.
	// The helper of a sandbox uses it; a builder VM does not. PassJob
	// needs KillOnClose, else the processes of the job could run on with
	// no way to stop them.
	PassJob bool
	// AppContainer is the name of an AppContainer profile (see
	// ProfileName). When it is set, the process also runs in that
	// AppContainer with no capabilities. Start makes the profile when it
	// does not exist.
	AppContainer string
}

// validate checks the configuration with the path rules of Windows, on
// each system, so that the tests run everywhere.
func (c *Config) validate() error {
	if !driveAbs(c.Exe) {
		return fmt.Errorf("the program %q is not an absolute path on a drive", c.Exe)
	}
	if c.Dir != "" && !driveAbs(c.Dir) {
		return fmt.Errorf("the working folder %q is not an absolute path on a drive", c.Dir)
	}
	for _, a := range c.Args {
		if strings.IndexByte(a, 0) >= 0 {
			return errors.New("an argument has a NUL character")
		}
	}
	seen := make(map[string]bool, len(c.Env))
	for i, kv := range c.Env {
		// The error names the item by its index: the text can hold a
		// secret value.
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" || strings.IndexByte(kv, 0) >= 0 {
			return fmt.Errorf("environment item %d is not NAME=value", i)
		}
		key := strings.ToUpper(name)
		if key == EnvJob {
			return fmt.Errorf("the environment must not set %s", EnvJob)
		}
		if seen[key] {
			return fmt.Errorf("the environment sets %s two times", name)
		}
		seen[key] = true
	}
	switch {
	case c.MemoryLimit < MinMemoryLimit:
		return fmt.Errorf("the memory limit of the job (%d bytes) is less than %d bytes", c.MemoryLimit, MinMemoryLimit)
	case c.MemoryLimit > math.MaxInt64:
		return fmt.Errorf("the memory limit of the job (%d bytes) is too large", c.MemoryLimit)
	case c.ActiveProcesses > MaxActiveProcesses:
		return fmt.Errorf("the process limit of the job (%d) is more than %d", c.ActiveProcesses, MaxActiveProcesses)
	case c.PassJob && !c.KillOnClose:
		return errors.New("PassJob needs KillOnClose")
	case c.AppContainer != "" && !validProfileName(c.AppContainer):
		return fmt.Errorf("bad AppContainer profile name %q", c.AppContainer)
	}
	return nil
}

// driveAbs tells if p is an absolute path on a drive, for example C:\x or
// C:/x.
func driveAbs(p string) bool {
	if len(p) < 3 || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	letter := p[0] | 0x20
	return letter >= 'a' && letter <= 'z' && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// exeDir returns the folder of the program path exe (see driveAbs).
func exeDir(exe string) string {
	i := strings.LastIndexAny(exe, `\/`)
	if i <= 2 {
		return exe[:3]
	}
	return exe[:i]
}

// activeProcesses returns the process limit of the job.
func (c *Config) activeProcesses() uint32 {
	if c.ActiveProcesses == 0 {
		return DefaultActiveProcesses
	}
	return c.ActiveProcesses
}

// JobMemory returns the memory limit of a job for a VM with guest bytes
// of memory: guest plus MemoryHeadroom. It does not overflow.
func JobMemory(guest uint64) uint64 {
	if guest > math.MaxInt64-MemoryHeadroom {
		return math.MaxInt64
	}
	return guest + MemoryHeadroom
}

// The limit flags of a job (JOBOBJECT_BASIC_LIMIT_INFORMATION.LimitFlags).
// job_windows.go checks that they equal the values of
// golang.org/x/sys/windows.
const (
	limitActiveProcess           = 0x00000008
	limitJobMemory               = 0x00000200
	limitDieOnUnhandledException = 0x00000400
	limitBreakawayOK             = 0x00000800
	limitSilentBreakawayOK       = 0x00001000
	limitKillOnJobClose          = 0x00002000
)

// uiLimitAll are all UI limits of a job
// (JOBOBJECT_BASIC_UI_RESTRICTIONS): handles, read and write of the
// clipboard, system parameters, display settings, global atoms, desktop
// and exit of Windows.
const uiLimitAll = 0x01 | 0x02 | 0x04 | 0x08 | 0x10 | 0x20 | 0x40 | 0x80

// limitFlags returns the limit flags of the job. The flags never let a
// process leave the job.
func (c *Config) limitFlags() uint32 {
	f := uint32(limitActiveProcess | limitJobMemory | limitDieOnUnhandledException)
	if c.KillOnClose {
		f |= limitKillOnJobClose
	}
	return f
}

// Access rights of a job object.
const (
	jobObjectQuery = 0x0004     // JOB_OBJECT_QUERY
	synchronize    = 0x00100000 // SYNCHRONIZE
	readControl    = 0x00020000 // READ_CONTROL

	// helperJobAccess is the access of the job handle that the helper
	// gets: it can keep the job and read its limits, but not change them.
	helperJobAccess = jobObjectQuery | synchronize
)

// jobSDDL returns the access list of a job: query, synchronise and read
// access for the user with the SID sid, full access for LocalSystem, and
// an OWNER RIGHTS entry that leaves the owner only read access to the
// access list. So no process of the user can open the job with more
// access, or change its access list.
func jobSDDL(sid string) string {
	return fmt.Sprintf("D:P(A;;0x%x;;;%s)(A;;GA;;;SY)(A;;RC;;;OW)", helperJobAccess|readControl, sid)
}

// Well-known SIDs of the restricting list.
const (
	sidInteractive        = "S-1-5-4"
	sidAuthenticatedUsers = "S-1-5-11"
	sidRestricted         = "S-1-5-12"
	sidUsers              = "S-1-5-32-545"
	sidLocalAdmin         = "S-1-5-114"
)

// disabledSIDs are the SIDs that the token keeps only for deny entries.
var disabledSIDs = []string{winsec.SIDAdministrators, sidLocalAdmin}

// restrictingSIDs returns the restricting SIDs of the token for the user
// SID user and the logon SIDs logon. The user SID keeps the access to the
// files of the user. The logon SID keeps the access to the window station
// and the named objects of the session. The other SIDs keep the access to
// the files of the system.
func restrictingSIDs(user string, logon []string) []string {
	out := append([]string{user}, logon...)
	return append(out, winsec.SIDEveryone, sidAuthenticatedUsers, sidInteractive, sidUsers, sidRestricted)
}

// childEnv returns the environment of the process: env, plus SYSTEMROOT
// with the value systemRoot when env does not set it and systemRoot is
// not empty, plus EnvJob when job is not 0.
func childEnv(env []string, systemRoot string, job uintptr) []string {
	out := make([]string, 0, len(env)+2)
	out = append(out, env...)
	hasRoot := false
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); strings.EqualFold(name, "SYSTEMROOT") {
			hasRoot = true
		}
	}
	if !hasRoot && systemRoot != "" {
		out = append(out, "SYSTEMROOT="+systemRoot)
	}
	if job != 0 {
		out = append(out, EnvJob+"="+strconv.FormatUint(uint64(job), 10))
	}
	return out
}

// envBlock returns the environment block of CreateProcess for env with
// CREATE_UNICODE_ENVIRONMENT: each item ends with a zero, and one more
// zero ends the block.
func envBlock(env []string) ([]uint16, error) {
	if len(env) == 0 {
		return []uint16{0, 0}, nil
	}
	var b []uint16
	for i, kv := range env {
		if strings.IndexByte(kv, 0) >= 0 {
			return nil, fmt.Errorf("environment item %d has a NUL character", i)
		}
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	return append(b, 0), nil
}

// maxHandle is the largest handle value that parseJobHandle accepts.
// Windows keeps handle values below 2^24.
const maxHandle = 1 << 24

// parseJobHandle reads the value of EnvJob: a decimal handle value. A
// kernel handle value is a multiple of 4 and not 0.
func parseJobHandle(s string) (uintptr, error) {
	if s == "" || len(s) > 8 || strings.TrimLeft(s, "0123456789") != "" || s[0] == '0' {
		return 0, fmt.Errorf("bad %s value", EnvJob)
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil || v == 0 || v%4 != 0 || v >= maxHandle {
		return 0, fmt.Errorf("bad %s value", EnvJob)
	}
	return uintptr(v), nil
}

// ProfileName returns the AppContainer profile name of the sandbox with
// the ID id: ProfilePrefix and the ID.
func ProfileName(id string) (string, error) {
	name := ProfilePrefix + id
	if id == "" || !validProfileName(name) {
		return "", fmt.Errorf("bad sandbox ID %q for an AppContainer profile", id)
	}
	return name, nil
}

// validProfileName tells if name is a valid AppContainer profile name: 1
// to 64 characters from A-Z, a-z, 0-9, '.', '-', '_' and space. The name
// must not start or end with a space.
func validProfileName(name string) bool {
	if name == "" || len(name) > MaxProfileName || name[0] == ' ' || name[len(name)-1] == ' ' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '-', c == '_', c == ' ':
		default:
			return false
		}
	}
	return true
}

// hresultAlreadyExists is HRESULT_FROM_WIN32(ERROR_ALREADY_EXISTS).
const hresultAlreadyExists = 0x800700B7

// profileMissing tells if the HRESULT r of DeleteAppContainerProfile says
// that the profile does not exist: HRESULT_FROM_WIN32 of
// ERROR_FILE_NOT_FOUND, ERROR_PATH_NOT_FOUND or ERROR_NOT_FOUND.
func profileMissing(r uint32) bool {
	switch r {
	case 0x80070002, 0x80070003, 0x80070490:
		return true
	}
	return false
}

// usableHandle tells if h can be a handle that Start copies to the
// process. 0 is no handle. A negative value is a pseudo handle, for
// example INVALID_HANDLE_VALUE (-1), which is also the pseudo handle of
// the current process.
func usableHandle(h uintptr) bool { return int(h) > 0 }

// ExitError tells that a process ended with an exit code that is not 0.
type ExitError struct {
	// Code is the exit code of the process.
	Code uint32
}

func (e *ExitError) Error() string {
	if e.Code > 0xffff {
		return fmt.Sprintf("exit code 0x%08x", e.Code)
	}
	return "exit status " + strconv.FormatUint(uint64(e.Code), 10)
}

// ErrDone tells that a process already ended and was waited for.
var ErrDone = errors.New("the process already ended")
