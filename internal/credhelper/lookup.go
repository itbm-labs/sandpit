package credhelper

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Config is the configuration of a Runner. FromSettings makes it from the
// settings of the daemon.
type Config struct {
	// Dirs are the folders that have helpers, in the order of the search.
	// A path that is not absolute is ignored.
	Dirs []string
	// ExeDir is the folder of the daemon binary, which has the built-in
	// helpers. The search uses it after Dirs. "" means no such folder.
	ExeDir string
	// Timeout is the longest time of a get or list call. Zero means
	// config.DefaultHelperTimeout. The verb version has at most
	// VersionTimeout.
	Timeout time.Duration
	// PassEnv are the names of more variables of the daemon environment
	// that a helper gets.
	PassEnv []string
	// Commands are the commands of the helper ExecName by key
	// (credential_helpers.commands): a program and its arguments.
	Commands map[string][]string
}

// VersionTimeout is the longest time of a version call.
const VersionTimeout = 5 * time.Second

// The limits of the cache time of a helper value. They are the limits of
// the setting credential_helpers.cache_ttl.
const (
	MinCacheTTL     = config.MinHelperCacheTTL
	MaxCacheTTL     = config.MaxHelperCacheTTL
	DefaultCacheTTL = config.DefaultHelperCacheTTL
)

// FromSettings returns the configuration of the settings s:
// credential_helpers.dirs (paths.Paths.CredentialHelpersDir when it is
// empty), the folder of the running program, credential_helpers.timeout
// and credential_helpers.pass_env.
func FromSettings(p paths.Paths, s config.Settings) Config {
	dirs := slices.Clone(s.CredentialHelpers.Dirs)
	if len(dirs) == 0 {
		dirs = []string{p.CredentialHelpersDir()}
	}
	return Config{
		Dirs:    dirs,
		ExeDir:  exeDir(),
		Timeout: s.CredentialHelperTimeout(),
		PassEnv: slices.Clone(s.CredentialHelpers.PassEnv),
		// The settings of a daemon do not change after the load.
		Commands: s.CredentialHelpers.Commands,
	}
}

// exeDir returns the folder of the running program, with no symbolic
// links, or "".
var exeDir = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := realpath.Eval(exe); err == nil {
		exe = real
	}
	return filepath.Dir(exe)
})

// timeout returns the timeout of a get or list call.
func (c Config) timeout() time.Duration {
	if c.Timeout <= 0 {
		return config.DefaultHelperTimeout
	}
	return c.Timeout
}

// searchDirs returns the folders of the search, clean and with no
// duplicates.
func (c Config) searchDirs() []string {
	var out []string
	for _, d := range append(slices.Clone(c.Dirs), c.ExeDir) {
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		d = filepath.Clean(d)
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// programSuffix is the file name suffix of a program on this system.
func programSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// ProgramName returns the file name of the program of the helper name:
// sandpit-credential-<name>, with ".exe" on Windows.
func ProgramName(name string) string { return ProgramPrefix + name + programSuffix() }

// nameOfProgram returns the helper name of a program file name, or false.
func nameOfProgram(file string) (string, bool) {
	if !strings.HasPrefix(file, ProgramPrefix) {
		return "", false
	}
	n := strings.TrimPrefix(file, ProgramPrefix)
	if s := programSuffix(); s != "" {
		if !strings.HasSuffix(strings.ToLower(n), s) {
			return "", false
		}
		n = n[:len(n)-len(s)]
	}
	return n, ValidName(n)
}

// unsafeError returns the error of a helper that is not safe to run.
// problem tells why. It can have host paths, so it goes in Detail and
// Hint only.
func unsafeError(name, problem string) *Error {
	return &Error{
		Helper: name,
		Code:   -1,
		Err:    ErrUnsafe,
		Detail: problem,
		Hint:   sentence(problem) + " Make the helper program and its folder belong to the user of the daemon or to root, and remove the write access of the group and of other users (for example with chmod go-w).",
	}
}

// sentence returns a problem as a sentence for a hint.
func sentence(problem string) string {
	r, n := utf8.DecodeRuneInString(problem)
	return cleanText(string(unicode.ToUpper(r))+problem[n:], 400) + "."
}

// find returns the path of the program of the helper name with no
// symbolic links. It looks in each folder of the search in order. The
// first folder that has the program gives it. The program must pass the
// owner checks (checkProgram), else find returns ErrUnsafe and does not
// look in the next folders.
func (r *Runner) find(c Config, name string) (string, error) {
	if !ValidName(name) {
		return "", &Error{Helper: cleanText(name, MaxNameLen), Code: -1, Err: ErrInvalid,
			Reason: fmt.Sprintf("a helper name has 1 to %d lower case letters, digits and '-'", MaxNameLen)}
	}
	if name == ExecName {
		return "", &Error{Helper: name, Code: -1, Err: ErrInvalid, Reason: "the helper " + ExecName + " is a part of the daemon and has no program"}
	}
	dirs := c.searchDirs()
	for _, d := range dirs {
		p := filepath.Join(d, ProgramName(name))
		if _, err := os.Lstat(p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return "", unsafeError(name, fmt.Sprintf("cannot examine %s: %v", p, pathErr(err)))
		}
		real, problem, _ := r.checkProgram(d, p)
		if problem != "" {
			return "", unsafeError(name, problem)
		}
		return real, nil
	}
	e := &Error{Helper: name, Code: -1, Err: ErrNoHelper, Hint: hintFor(name, ErrNoHelper, 0)}
	if len(dirs) > 0 {
		e.Detail = fmt.Sprintf("the folders %s do not have %s", strings.Join(dirs, ", "), ProgramName(name))
	}
	return "", e
}

// Find returns the path of the program of the helper name, with no
// symbolic links. The program is in the first folder of the search that
// has it. The program file must be a regular file. The file, the folder
// that has it in the search, and the folder of the file after the
// symbolic links must each belong to the daemon user or root (on Windows:
// the daemon user, SYSTEM, Administrators or TrustedInstaller), and the
// group and other users must not be able to write to them. Find does not
// look in the next folders when the program is not safe.
func (r *Runner) Find(name string) (string, error) { return r.find(r.config(), name) }

// Check tells if a secret can get its value from the key of the helper name.
// The daemon must find the program of the helper (Find). For ExecName, the
// settings must have a command with the key, and its program must be safe.
// Check does not run a program.
func (r *Runner) Check(name, key string) error {
	c := r.config()
	if name == ExecName {
		_, err := r.command(c, key)
		return err
	}
	_, err := r.find(c, name)
	return err
}

// checkProgram checks the program p in the folder dir of the search. It
// returns the path with no symbolic links, or the problem. reason is the
// problem with no path.
func (r *Runner) checkProgram(dir, p string) (real, problem, reason string) {
	if problem := r.owner.check(dir, true); problem != "" {
		return "", problem, noPath(problem, "the folder", dir)
	}
	real, err := realpath.Eval(p)
	if err != nil {
		return "", fmt.Sprintf("cannot follow the links of %s: %v", p, pathErr(err)), "cannot follow the links of the helper program"
	}
	if !filepath.IsAbs(real) {
		if real, err = filepath.Abs(real); err != nil {
			return "", fmt.Sprintf("cannot find the absolute path of %s: %v", p, pathErr(err)), "cannot find the absolute path of the helper program"
		}
	}
	if rd := filepath.Dir(real); rd != filepath.Clean(dir) {
		if problem := r.owner.check(rd, true); problem != "" {
			return "", problem, noPath(problem, "the folder", rd)
		}
	}
	if problem := r.owner.check(real, false); problem != "" {
		return "", problem, noPath(problem, "the helper program", real)
	}
	return real, "", ""
}

// noPath returns the problem of ownerRule.check with the text kind in the place
// of the path.
func noPath(problem, kind, path string) string {
	return strings.ReplaceAll(strings.ReplaceAll(problem, kind+" "+path, kind), path, kind)
}

// pathErr returns the cause of a path error, with no path, because the
// caller names the path.
func pathErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Helper is a helper program that the search finds.
type Helper struct {
	// Name is the helper name.
	Name string
	// Path is the path of the program, with no symbolic links when the
	// program is safe.
	Path string
	// Protocol is the protocol version that the verb version gives, or
	// 0.
	Protocol int
	// Version is the helper_version that the verb version gives, or "".
	Version string
	// Problem tells why the daemon does not run the program, or "". It can
	// have host paths.
	Problem string
	// Reason is Problem with no host path.
	Reason string
	// VersionError tells why the verb version failed, or "". It never has
	// data of the helper.
	VersionError string
}

// MaxHelpers is the largest number of helpers that Helpers gives.
const MaxHelpers = 256

// helperFiles returns the helper programs in the folders of the search,
// at most MaxHelpers. When two folders have the same name, the first
// folder gives it, as in a get.
func helperFiles(c Config) []Helper {
	seen := map[string]bool{}
	var out []Helper
	for _, d := range c.searchDirs() {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			n, ok := nameOfProgram(e.Name())
			if !ok || n == ExecName || seen[n] || e.IsDir() {
				continue
			}
			seen[n] = true
			out = append(out, Helper{Name: n, Path: filepath.Join(d, e.Name())})
			if len(out) == MaxHelpers {
				return out
			}
		}
	}
	return out
}

// sortHelpers sorts helpers by name.
func sortHelpers(list []Helper) {
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
}
