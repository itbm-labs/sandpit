// Package editor opens a sandbox in VS Code, Cursor, Zed or another editor of
// Editors over SSH. The CLI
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
	"slices"
	"strings"
)

// Editor is an editor that can open a folder in a sandbox over SSH.
type Editor struct {
	// Name is the name of the editor for --editor, for example code.
	Name string
	// Title is the name of the editor for people, for example VS Code.
	Title string
	// Command is the name of the command-line program of the editor in
	// PATH.
	Command string
	// RemoteExtension is the ID of the extension that opens a folder over
	// SSH. It is empty for an editor that has this feature built in.
	RemoteExtension string
	// SSHURL tells that the editor runs ssh itself and takes an ssh:// URL.
	// The others take the folder URI of the VS Code family.
	SSHURL bool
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
	// former is the name of an earlier version of the program, or nil.
	former *program
	// appPaths are the usual paths of the program of the editor for each
	// OS, when it is not in PATH. $HOME, %LOCALAPPDATA% and %ProgramFiles%
	// are the values of these variables.
	appPaths map[string][]string
}

// program is a command-line program of an editor.
type program struct {
	// command is the name in PATH.
	command string
	// windowsExe is the file name of the program on Windows.
	windowsExe string
}

// Editors are the editors that the package can open, in the order of the
// automatic choice. The automatic choice of Find takes no editor with SSHURL.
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
		Name:                 "code-insiders",
		Title:                "VS Code Insiders",
		Command:              "code-insiders",
		RemoteExtension:      "ms-vscode-remote.remote-ssh",
		ServerHosts:          []string{"update.code.visualstudio.com", "vscode.download.prss.microsoft.com"},
		LocalDownloadSetting: "remote.SSH.localServerDownload",
		LocalDownload:        "always",
		windowsExe:           "Code - Insiders.exe",
		appPaths: map[string][]string{
			"darwin": {
				"/Applications/Visual Studio Code - Insiders.app/Contents/Resources/app/bin/code",
				"$HOME/Applications/Visual Studio Code - Insiders.app/Contents/Resources/app/bin/code",
			},
			"linux": {"/usr/share/code-insiders/bin/code-insiders", "/snap/bin/code-insiders", "/usr/bin/code-insiders"},
			"windows": {
				`%LOCALAPPDATA%\Programs\Microsoft VS Code Insiders\Code - Insiders.exe`,
				`%ProgramFiles%\Microsoft VS Code Insiders\Code - Insiders.exe`,
			},
		},
	},
	{
		// The Remote - SSH extension of Microsoft works only in the
		// editors of Microsoft. Open Remote - SSH downloads the server
		// from the releases of VSCodium on GitHub.
		Name:            "codium",
		Title:           "VSCodium",
		Command:         "codium",
		RemoteExtension: "jeanp413.open-remote-ssh",
		ServerHosts:     []string{"github.com", "release-assets.githubusercontent.com"},
		windowsExe:      "VSCodium.exe",
		appPaths: map[string][]string{
			"darwin": {
				"/Applications/VSCodium.app/Contents/Resources/app/bin/codium",
				"$HOME/Applications/VSCodium.app/Contents/Resources/app/bin/codium",
			},
			"linux": {"/usr/share/codium/bin/codium", "/snap/bin/codium", "/usr/bin/codium"},
			"windows": {
				`%LOCALAPPDATA%\Programs\VSCodium\VSCodium.exe`,
				`%ProgramFiles%\VSCodium\VSCodium.exe`,
			},
		},
	},
	{
		// Windsurf has the name Devin Desktop now. Its SSH support is
		// built in, and other SSH extensions do not work in it.
		Name:        "windsurf",
		Title:       "Windsurf (Devin Desktop)",
		Command:     "devin-desktop",
		ServerHosts: []string{"windsurf-stable.codeiumdata.com"},
		windowsExe:  "Devin.exe",
		former:      &program{command: "windsurf", windowsExe: "Windsurf.exe"},
		appPaths: map[string][]string{
			"darwin": {
				"$HOME/.codeium/windsurf/bin/devin-desktop",
				"/Applications/Devin.app/Contents/Resources/app/bin/devin-desktop",
				"$HOME/Applications/Devin.app/Contents/Resources/app/bin/devin-desktop",
				"/Applications/Windsurf.app/Contents/Resources/app/bin/windsurf",
				"$HOME/Applications/Windsurf.app/Contents/Resources/app/bin/windsurf",
			},
			"linux": {
				"$HOME/.codeium/windsurf/bin/devin-desktop",
				"/usr/bin/devin-desktop",
				"/usr/share/windsurf/bin/windsurf",
				"/usr/bin/windsurf",
			},
			"windows": {
				`%LOCALAPPDATA%\Programs\Devin\Devin.exe`,
				`%LOCALAPPDATA%\Programs\Windsurf\Windsurf.exe`,
			},
		},
	},
	{
		Name:                 "zed",
		Title:                "Zed",
		Command:              "zed",
		SSHURL:               true,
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

// Commands returns the names of the command-line program of the editor, the
// present name first.
func (e Editor) Commands() []string {
	if e.former == nil {
		return []string{e.Command}
	}
	return []string{e.Command, e.former.command}
}

// ByProgram returns the editor with a program file, from Editors. file is
// the name of the file with no folder, for example codium, or on Windows
// "Code - Insiders.exe".
func ByProgram(file string) (Editor, bool) {
	exe := func(pr program) bool { return strings.EqualFold(file, pr.windowsExe) }
	for _, e := range Editors {
		if slices.Contains(e.Commands(), file) || exe(program{windowsExe: e.windowsExe}) || e.former != nil && exe(*e.former) {
			return e, true
		}
	}
	return Editor{}, false
}

// NameList returns the names of Editors as text: "code, cursor or codium".
func NameList() string { return orList(Names()) }

// TitleList returns the titles of Editors as text: "VS Code, Cursor or
// VSCodium".
func TitleList() string {
	t := make([]string, len(Editors))
	for i, e := range Editors {
		t[i] = e.Title
	}
	return orList(t)
}

// orList joins words with commas and a last "or".
func orList(words []string) string {
	last := len(words) - 1
	if last < 1 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:last], ", ") + " or " + words[last]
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
var ErrNoEditor = errors.New("cannot find " + TitleList() + " on this computer")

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
			if p, ok := f.program(e); ok && !e.SSHURL {
				return e, p, nil
			}
		}
		return Editor{}, "", ErrNoEditor
	}
	e, ok := Lookup(name)
	if !ok {
		return Editor{}, "", fmt.Errorf("unknown editor %q: use %s", name, NameList())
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
	if p, ok := f.inPath(program{command: e.Command, windowsExe: e.windowsExe}, goos); ok {
		return p, true
	}
	if e.former != nil {
		if p, ok := f.inPath(*e.former, goos); ok {
			return p, true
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

// inPath returns the program pr from PATH.
func (f Finder) inPath(pr program, goos string) (string, bool) {
	p, err := f.lookPath(pr.command)
	if err != nil || p == "" {
		return "", false
	}
	if goos == "windows" && isBatch(p) {
		// bin\code.cmd is in the install folder, next to Code.exe.
		p = winJoin(winDir(winDir(p)), pr.windowsExe)
	}
	return p, f.runnable(p, goos)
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
