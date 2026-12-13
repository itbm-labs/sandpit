// Package locate finds the programs of Sandpit for the desktop app: the
// command-line tool (sandpit) and the daemon (sandpitd).
//
// Binary looks in these places, in order:
//
//  1. The folder of the app executable, after links. On macOS, this is
//     Contents/MacOS of the app bundle, where the bundle keeps the CLI and
//     the daemon.
//  2. The folders of the PATH variable.
//  3. The usual install folders: /usr/bin, /usr/local/bin and
//     /opt/homebrew/bin on Linux and macOS, and the Sandpit folder of
//     Program Files on Windows.
//
// A program must be a regular file. On Linux and macOS it must also have an
// execute bit. On Windows it must be a .exe file: Windows runs a batch file
// (.bat or .cmd) with cmd.exe, and cmd.exe reads characters of the
// arguments, for example '&' in a build argument, as commands. Binary
// returns an absolute path, so that the app never runs a program from the
// current folder.
package locate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// ErrNotFound tells that Binary found no program of the name.
var ErrNotFound = errors.New("program not found")

// validName is the form of a program name.
var validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// Options change where Binary looks. The zero value uses this computer.
type Options struct {
	// Executable returns the path of the app executable. Nil:
	// os.Executable.
	Executable func() (string, error)
	// EvalSymlinks resolves the links of a path. Nil:
	// filepath.EvalSymlinks.
	EvalSymlinks func(string) (string, error)
	// LookPath finds a program in PATH. Nil: exec.LookPath.
	LookPath func(string) (string, error)
	// Stat reads the information of a file, and follows links. Nil:
	// os.Stat.
	Stat func(string) (fs.FileInfo, error)
	// GOOS is the operating system. Empty: runtime.GOOS.
	GOOS string
	// Getenv reads a variable of the environment. Nil: os.Getenv.
	Getenv func(string) string
}

// Binary finds a program of Sandpit by its name, for example "sandpit" or
// "sandpitd", with the default Options.
func Binary(name string) (string, error) { return Options{}.Binary(name) }

// Binary finds a program of Sandpit by its name. On Windows, it adds
// ".exe" to the name.
func (o Options) Binary(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", fmt.Errorf("bad program name %q", name)
	}
	file := name
	if o.goos() == "windows" {
		file += ".exe"
	}
	var tried []string
	if dir, err := o.exeDir(); err == nil {
		p := filepath.Join(dir, file)
		if o.usable(p) {
			return p, nil
		}
		tried = append(tried, dir)
	}
	// On Windows, find "name.exe": with no extension, the search of
	// the PATH also finds name.bat and name.cmd.
	if p, err := o.lookPath(file); err == nil && filepath.IsAbs(p) && o.usable(p) {
		return p, nil
	}
	tried = append(tried, "PATH")
	for _, dir := range o.installDirs() {
		p := filepath.Join(dir, file)
		if o.usable(p) {
			return p, nil
		}
		tried = append(tried, dir)
	}
	return "", fmt.Errorf("cannot find %s (looked in %s): %w", file, strings.Join(tried, ", "), ErrNotFound)
}

// exeDir returns the folder of the app executable, after links.
func (o Options) exeDir() (string, error) {
	exe, err := o.executable()
	if err != nil {
		return "", err
	}
	if r, err := o.evalSymlinks(exe); err == nil {
		exe = r
	}
	if !filepath.IsAbs(exe) {
		return "", errors.New("the path of the app is not absolute")
	}
	return filepath.Dir(exe), nil
}

// installDirs are the usual install folders of the operating system.
func (o Options) installDirs() []string {
	if o.goos() == "windows" {
		var dirs []string
		for _, k := range []string{"ProgramFiles", "LOCALAPPDATA"} {
			v := o.getenv(k)
			if v == "" || !filepath.IsAbs(v) {
				continue
			}
			if k == "LOCALAPPDATA" {
				dirs = append(dirs, filepath.Join(v, "Programs", "Sandpit"))
			} else {
				dirs = append(dirs, filepath.Join(v, "Sandpit"))
			}
		}
		return dirs
	}
	return []string{"/usr/bin", "/usr/local/bin", "/opt/homebrew/bin"}
}

// usable tells if p is a regular file that the app can run: a file with an
// execute bit, or a .exe file on Windows.
func (o Options) usable(p string) bool {
	if o.goos() == "windows" && !strings.EqualFold(filepath.Ext(p), ".exe") {
		return false
	}
	fi, err := o.stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	return o.goos() == "windows" || fi.Mode().Perm()&0o111 != 0
}

func (o Options) executable() (string, error) {
	if o.Executable != nil {
		return o.Executable()
	}
	return os.Executable()
}

func (o Options) evalSymlinks(p string) (string, error) {
	if o.EvalSymlinks != nil {
		return o.EvalSymlinks(p)
	}
	return filepath.EvalSymlinks(p)
}

func (o Options) lookPath(name string) (string, error) {
	if o.LookPath != nil {
		return o.LookPath(name)
	}
	return exec.LookPath(name)
}

func (o Options) stat(p string) (fs.FileInfo, error) {
	if o.Stat != nil {
		return o.Stat(p)
	}
	return os.Stat(p)
}

func (o Options) goos() string {
	if o.GOOS != "" {
		return o.GOOS
	}
	return runtime.GOOS
}

func (o Options) getenv(k string) string {
	if o.Getenv != nil {
		return o.Getenv(k)
	}
	return os.Getenv(k)
}
