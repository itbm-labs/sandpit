// Package editor opens a sandbox in VS Code, Cursor or Zed over SSH. The CLI
// (sandpit editor), the terminal dashboard and the desktop app use it.
//
// The editor runs the ssh program of the host, and ssh reads an entry of
// the SSH configuration of Sandpit. This package writes the entries:
//
//   - Each sandbox gets a host alias, for example claude-my-app.sandpit
//     (see Alias).
//   - ProxyCommand runs "sandpit editor proxy NAME". That command connects
//     its stdin and stdout to the SSH endpoint of the daemon API
//     (client.DialSSH). The guest agent of the sandbox is the SSH server.
//     No TCP port opens on the host or in the guest.
//   - The public host key of the sandbox comes from the daemon. It goes
//     into a known_hosts file of Sandpit, and ssh checks it
//     (StrictHostKeyChecking yes).
//   - ssh offers no key, no password and no agent, and it forwards no
//     agent. The access check of the API is the authentication.
//
// The files are in the folder of paths.Paths.EditorSSHDir: config and
// known_hosts, with mode 0600. A lock file in the same folder stops two
// processes from changing them at the same time. The SSH configuration of
// the user (~/.ssh/config) gets one Include line for the config file, and
// only after a question (Prompter). This package never changes a
// ~/.ssh/config that is a symbolic link.
//
// The config file also has a block for the sandboxes that have no block of
// their own (see RenderWildcards). So the file stays valid when the user
// makes a new sandbox.
//
// The editor gets the folder as one argument, never through a shell.
// Editor.URI makes the URI.
//
// Data from the daemon and from a guest is untrusted: sandbox names, user
// names, host keys and guest folders. The package checks each value before
// it goes into a file or a URI, and it writes the host key again in its
// normal form, so that no option or comment of the daemon goes into
// known_hosts. The error texts contain no host key.
package editor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Editor is an editor that can open a folder in a sandbox over SSH.
type Editor struct {
	// Name is the name of the editor for --editor: code, cursor or zed.
	Name string
	// Title is the name of the editor for people, for example VS Code.
	Title string
	// Command is the name of the command-line program of the editor in
	// PATH.
	Command string
	// RemoteExtension is the ID of the extension that opens a folder over
	// SSH. It is empty when the editor needs no extension. Then it takes a
	// ssh:// URL.
	RemoteExtension string
	// OtherExtensions are the IDs of other extensions that also open a
	// folder over SSH.
	OtherExtensions []string
	// ServerHosts are the hosts from which the extension downloads the
	// server of the editor into the sandbox, on port 443.
	ServerHosts []string
	// LocalDownloadSetting is the setting of the extension that makes the
	// editor download its server on the host and copy it into the sandbox.
	// It is empty when the extension has no such setting.
	LocalDownloadSetting string
	// LocalDownload is the value of LocalDownloadSetting.
	LocalDownload string

	// windowsExe is the file name of the program of the editor on Windows.
	windowsExe string
	// appPaths are the usual paths of the program of the editor for each
	// OS, when it is not in PATH. $HOME, %LOCALAPPDATA% and %ProgramFiles%
	// are the values of these variables.
	appPaths map[string][]string
}

// Editors are the editors that the package can open, in the order of the
// automatic choice. The automatic choice of Find takes only an editor with a
// RemoteExtension.
var Editors = []Editor{
	{
		Name:                 "code",
		Title:                "VS Code",
		Command:              "code",
		RemoteExtension:      "ms-vscode-remote.remote-ssh",
		ServerHosts:          []string{"update.code.visualstudio.com", "vscode.download.prss.microsoft.com"},
		LocalDownloadSetting: "remote.SSH.localServerDownload",
		LocalDownload:        "always",
		windowsExe:           "Code.exe",
		appPaths: map[string][]string{
			"darwin": {
				"/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code",
				"$HOME/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code",
			},
			"linux": {"/usr/share/code/bin/code", "/snap/bin/code", "/usr/bin/code"},
			"windows": {
				`%LOCALAPPDATA%\Programs\Microsoft VS Code\Code.exe`,
				`%ProgramFiles%\Microsoft VS Code\Code.exe`,
			},
		},
	},
	{
		Name:            "cursor",
		Title:           "Cursor",
		Command:         "cursor",
		RemoteExtension: "anysphere.remote-ssh",
		OtherExtensions: []string{"ms-vscode-remote.remote-ssh"},
		ServerHosts:     []string{"downloads.cursor.com", "cursor.blob.core.windows.net"},
		windowsExe:      "Cursor.exe",
		appPaths: map[string][]string{
			"darwin": {
				"/Applications/Cursor.app/Contents/Resources/app/bin/cursor",
				"$HOME/Applications/Cursor.app/Contents/Resources/app/bin/cursor",
			},
			"linux":   {"/usr/share/cursor/bin/cursor", "/opt/Cursor/resources/app/bin/cursor", "/usr/bin/cursor"},
			"windows": {`%LOCALAPPDATA%\Programs\cursor\Cursor.exe`},
		},
	},
	{
		Name:                 "zed",
		Title:                "Zed",
		Command:              "zed",
		ServerHosts:          []string{"zed.dev"},
		LocalDownloadSetting: "upload_binary_over_ssh",
		LocalDownload:        "true for the SSH host",
		windowsExe:           "Zed.exe",
		appPaths: map[string][]string{
			"darwin": {
				"/Applications/Zed.app/Contents/MacOS/cli",
				"$HOME/Applications/Zed.app/Contents/MacOS/cli",
			},
			// Some distributions have another program with the name zed.
			"linux":   {"$HOME/.local/bin/zed", "/usr/bin/zeditor"},
			"windows": {`%LOCALAPPDATA%\Programs\Zed\Zed.exe`},
		},
	},
}

// Names returns the names of Editors.
func Names() []string {
	n := make([]string, len(Editors))
	for i, e := range Editors {
		n[i] = e.Name
	}
	return n
}

// Lookup returns the editor with the name, from Editors.
func Lookup(name string) (Editor, bool) {
	for _, e := range Editors {
		if e.Name == name {
			return e, true
		}
	}
	return Editor{}, false
}

// ErrNoEditor tells that no editor of the automatic choice is on this
// computer.
var ErrNoEditor = errors.New("cannot find VS Code (code) or Cursor (cursor) on this computer")

// Finder finds the program of an editor. The zero value looks on this
// computer.
type Finder struct {
	// LookPath finds a program in PATH. Nil: exec.LookPath.
	LookPath func(string) (string, error)
	// Stat reads the information of a file, and follows links. Nil:
	// os.Stat.
	Stat func(string) (fs.FileInfo, error)
	// Getenv reads a variable of the environment, for the usual paths of
	// the programs. Nil: os.Getenv.
	Getenv func(string) string
	// GOOS is the operating system. Empty: runtime.GOOS.
	GOOS string
}

// Find finds the program of the editor name on this computer. See
// Finder.Find.
func Find(name string) (Editor, string, error) { return Finder{}.Find(name) }

// Find finds the program of the editor name. With the empty name, it
// returns the first editor of Editors that it finds. It looks in PATH
// first, then in the usual install folders of the OS. It never runs a
// program. On Windows, it never returns a batch file (.cmd or .bat),
// because Windows runs a batch file with cmd.exe, and cmd.exe reads some
// characters of the arguments as commands. For the code.cmd file in PATH,
// it returns the Code.exe file of the same install.
func (f Finder) Find(name string) (Editor, string, error) {
	if name == "" {
		for _, e := range Editors {
			if p, ok := f.program(e); ok && e.RemoteExtension != "" {
				return e, p, nil
			}
		}
		return Editor{}, "", ErrNoEditor
	}
	e, ok := Lookup(name)
	if !ok {
		return Editor{}, "", fmt.Errorf("unknown editor %q: use %s", name, strings.Join(Names(), " or "))
	}
	p, ok := f.program(e)
	if !ok {
		return Editor{}, "", fmt.Errorf("cannot find %s on this computer: install it, or put its program %s in PATH", e.Title, e.Command)
	}
	return e, p, nil
}

func (f Finder) goos() string {
	if f.GOOS != "" {
		return f.GOOS
	}
	return runtime.GOOS
}

func (f Finder) getenv(k string) string {
	if f.Getenv != nil {
		return f.Getenv(k)
	}
	return os.Getenv(k)
}

func (f Finder) lookPath(name string) (string, error) {
	if f.LookPath != nil {
		return f.LookPath(name)
	}
	return exec.LookPath(name)
}

func (f Finder) stat(name string) (fs.FileInfo, error) {
	if f.Stat != nil {
		return f.Stat(name)
	}
	return os.Stat(name)
}

// program returns the program of the editor e.
func (f Finder) program(e Editor) (string, bool) {
	goos := f.goos()
	if p, err := f.lookPath(e.Command); err == nil && p != "" {
		if goos != "windows" {
			if f.runnable(p, goos) {
				return p, true
			}
		} else if !isBatch(p) {
			if f.runnable(p, goos) {
				return p, true
			}
		} else if exe := winJoin(winDir(winDir(p)), e.windowsExe); f.runnable(exe, goos) {
			// bin\code.cmd is in the install folder, next to Code.exe.
			return exe, true
		}
	}
	for _, p := range e.appPaths[goos] {
		p = f.expand(p, goos)
		if p != "" && f.runnable(p, goos) {
			return p, true
		}
	}
	return "", false
}

// expand replaces the variables at the start of a usual path. It returns
// "" when a variable is not set.
func (f Finder) expand(p, goos string) string {
	for _, v := range []string{"$HOME", "%LOCALAPPDATA%", "%ProgramFiles%"} {
		rest, ok := strings.CutPrefix(p, v)
		if !ok {
			continue
		}
		name := strings.Trim(v, "$%")
		val := f.getenv(name)
		if val == "" || !isAbsPath(val, goos) {
			return ""
		}
		return strings.TrimRight(val, `/\`) + rest
	}
	return p
}

// runnable tells if p is an absolute path of a regular file that the user
// can run.
func (f Finder) runnable(p, goos string) bool {
	if !isAbsPath(p, goos) || (goos == "windows" && isBatch(p)) {
		return false
	}
	fi, err := f.stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	return goos == "windows" || fi.Mode().Perm()&0o111 != 0
}

// isBatch tells if p is a Windows batch file.
func isBatch(p string) bool {
	l := strings.ToLower(p)
	return strings.HasSuffix(l, ".cmd") || strings.HasSuffix(l, ".bat")
}

// isAbsPath tells if p is an absolute path on goos.
func isAbsPath(p, goos string) bool {
	if goos != "windows" {
		return strings.HasPrefix(p, "/")
	}
	if strings.HasPrefix(p, `\\`) {
		return len(p) > 2
	}
	return len(p) >= 3 && (p[0]|0x20 >= 'a' && p[0]|0x20 <= 'z') && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// winDir returns the folder of the Windows path p.
func winDir(p string) string {
	i := strings.LastIndexAny(p, `/\`)
	if i < 0 {
		return ""
	}
	return p[:i]
}

// winJoin joins a Windows folder and a file name.
func winJoin(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + `\` + name
}

// nativeJoin joins the parts with the separator of goos. On the OS of the
// program, it is filepath.Join.
func nativeJoin(goos string, parts ...string) string {
	if goos == runtime.GOOS {
		return filepath.Join(parts...)
	}
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	return strings.Join(parts, sep)
}
