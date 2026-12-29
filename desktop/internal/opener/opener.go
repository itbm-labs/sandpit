// Package opener opens host folders, editors and web pages for the desktop
// app.
//
// The front end of the app is not a trust boundary, so each function checks
// its input here:
//
//   - Folder opens only an absolute, clean path of a folder that exists.
//   - Editor runs only an editor of a fixed list (Editors), or an absolute
//     path whose file name is in that list. The folder is its one argument.
//   - EditorURI runs only an editor of SSHEditors, for example VS Code
//     (code) or Cursor (cursor). It gives it a folder URI of package editor
//     (vscode-remote://ssh-remote+NAME.sandpit/PATH), in the exact form that
//     editor.FolderURI makes, as one argument after --folder-uri.
//   - URL opens only an https URL with a host, with no user information and
//     no control or non-ASCII characters.
//   - Port opens http://IP:PORT/ of a published port. The caller gives an
//     address and a port, not a URL.
//
// The package never runs a shell. Each program gets its arguments as
// separate items, so no character of a path or a URL has a special meaning.
// On Windows, the package never runs a batch file (.bat or .cmd), because
// Windows runs a batch file with cmd.exe, and cmd.exe reads some characters
// of the arguments as commands.
package opener

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/hostopen"
)

// Editors are the editors that the app can run, by the name of their
// command. The order is the order of the automatic choice: the app uses the
// first editor of this list that is on this computer. The automatic choice
// does not use the last two.
var Editors = append(slices.Clone(SSHEditors), "zed", "subl", "idea", "goland")

// autoEditors is the number of editors at the start of Editors that the
// automatic choice tries.
var autoEditors = len(Editors) - 2

// SSHEditors are the editors of Editors that can open a folder in a
// sandbox over SSH (package editor), for example VS Code (code) and Cursor
// (cursor). The order is the order of the automatic choice. The app has no
// ssh:// URLs, so Zed opens only the host folder.
var SSHEditors = sshEditors()

func sshEditors() []string {
	var names []string
	for _, e := range editor.Editors {
		if !e.SSHURL {
			names = append(names, e.Name)
		}
	}
	return names
}

// MaxPath is the longest path in bytes that the package takes.
const MaxPath = 4096

// MaxURL is the longest URL in bytes that the package takes.
const MaxURL = hostopen.MaxURL

// Errors of the package. The errors contain no part of a URL.
var (
	// ErrEditor tells that an editor setting is not a name of Editors or
	// an absolute path to one of them.
	ErrEditor = errors.New("the editor must be one of " + strings.Join(Editors, ", ") + ", or the absolute path of one of these programs, with no arguments")
	// ErrURL tells that a URL is not an https URL that the app can open.
	ErrURL = errors.New("the app opens only https URLs with a host, with no user name, no password and no spaces, of at most 8192 bytes")
	// ErrPort tells that a browser cannot open the address of a port.
	ErrPort = errors.New("a browser cannot open the host address of the port")
	// ErrNoProgram tells that no program could open the folder.
	ErrNoProgram = errors.New("no program on this computer could open the folder")
	// ErrEditorURI tells that a folder URI is not a URI of package editor.
	ErrEditorURI = errors.New("the folder URI must have the form vscode-remote://ssh-remote+NAME.sandpit/PATH that Sandpit makes")
	// ErrNoSSHEditor tells that the editor setting names an editor that
	// cannot open a folder over SSH, or that the automatic choice finds no
	// such editor.
	ErrNoSSHEditor = errors.New("only " + editor.TitleList() + " can open a sandbox over SSH, and the app cannot find one of them on this computer")
)

// Runner starts a program. It does not wait for the end of the program.
type Runner interface {
	Start(ctx context.Context, name string, args ...string) error
}

// RunnerFunc is a Runner from a function.
type RunnerFunc func(ctx context.Context, name string, args ...string) error

// Start calls f.
func (f RunnerFunc) Start(ctx context.Context, name string, args ...string) error {
	return f(ctx, name, args...)
}

// Opener opens folders, editors and URLs. The zero value uses the programs
// of this computer.
type Opener struct {
	// Runner starts the programs. Nil: ExecRunner.
	Runner Runner
	// LookPath finds a program in PATH. Nil: exec.LookPath.
	LookPath func(string) (string, error)
	// Stat reads the information of a file, and follows links. Nil:
	// os.Stat.
	Stat func(string) (fs.FileInfo, error)
	// OpenURL opens a checked URL in the browser. Nil: package hostopen,
	// which uses the BROWSER variable and the program of the system.
	OpenURL func(ctx context.Context, u *url.URL) error
	// GOOS is the operating system. Empty: runtime.GOOS.
	GOOS string
	// Getenv reads a variable of the environment. Nil: os.Getenv.
	Getenv func(string) string
}

func (o *Opener) runner() Runner {
	if o.Runner != nil {
		return o.Runner
	}
	return ExecRunner{}
}

func (o *Opener) lookPath(name string) (string, error) {
	if o.LookPath != nil {
		return o.LookPath(name)
	}
	return exec.LookPath(name)
}

func (o *Opener) stat(name string) (fs.FileInfo, error) {
	if o.Stat != nil {
		return o.Stat(name)
	}
	return os.Stat(name)
}

func (o *Opener) goos() string {
	if o.GOOS != "" {
		return o.GOOS
	}
	return runtime.GOOS
}

func (o *Opener) getenv(k string) string {
	if o.Getenv != nil {
		return o.Getenv(k)
	}
	return os.Getenv(k)
}

// Folder opens a folder in the file manager of the system. The path must be
// absolute and clean, and the folder must exist.
func (o *Opener) Folder(ctx context.Context, path string) error {
	if err := o.CheckFolder(path); err != nil {
		return err
	}
	var reasons []string
	for _, argv := range o.folderCommands() {
		prog, err := o.program(argv[0])
		if err != nil {
			reasons = append(reasons, err.Error())
			continue
		}
		if err := o.runner().Start(ctx, prog, append(argv[1:], path)...); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", filepath.Base(prog), err))
			continue
		}
		return nil
	}
	return fmt.Errorf("%w: %s", ErrNoProgram, strings.Join(reasons, "; "))
}

// CheckFolder checks that path is an absolute, clean path of a folder that
// exists.
func (o *Opener) CheckFolder(path string) error {
	if err := checkPath("folder", path, o.goos()); err != nil {
		return err
	}
	fi, err := o.stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the folder %s does not exist", quote(path))
		}
		// The message has the path already.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return fmt.Errorf("cannot read the folder %s: %w", quote(path), err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", quote(path))
	}
	return nil
}

// folderCommands returns the command lines that open a folder, in order,
// with no path.
func (o *Opener) folderCommands() [][]string {
	switch o.goos() {
	case "darwin":
		return [][]string{{"/usr/bin/open"}}
	case "windows":
		root := o.getenv("SystemRoot")
		if root == "" || !filepath.IsAbs(root) {
			root = `C:\Windows`
		}
		return [][]string{{root + `\explorer.exe`}}
	default:
		return [][]string{{"xdg-open"}, {"gio", "open"}}
	}
}

// macPrograms are the usual paths of the programs of Editors that are not in
// package editor.
var macPrograms = map[string][]string{
	"subl":   {"/usr/local/bin/subl", "/opt/homebrew/bin/subl", "/Applications/Sublime Text.app/Contents/SharedSupport/bin/subl"},
	"idea":   {"/usr/local/bin/idea", "/opt/homebrew/bin/idea"},
	"goland": {"/usr/local/bin/goland", "/opt/homebrew/bin/goland"},
}

// installed finds an editor that is not in PATH in its usual install folder.
// An app that the user opens from the Finder has only /usr/bin, /bin,
// /usr/sbin and /sbin in PATH, so there the PATH has no editor.
func (o *Opener) installed(name string) (string, bool) {
	if _, ok := editor.Lookup(name); ok {
		_, p, err := o.finder().Find(name)
		return p, err == nil
	}
	if o.goos() == "darwin" {
		for _, p := range macPrograms[name] {
			if fi, err := o.stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
				return p, true
			}
		}
	}
	return "", false
}

// program returns the absolute path of a program: an absolute path stays,
// and a name is found in PATH or in the usual install folder of the editor.
// On Windows, it refuses a batch file.
func (o *Opener) program(name string) (string, error) {
	p := name
	if !isAbs(name, o.goos()) {
		var err error
		for _, c := range commands(name) {
			if p, err = o.lookPath(c); err == nil {
				break
			}
		}
		if err != nil {
			var ok bool
			if p, ok = o.installed(name); !ok {
				return "", fmt.Errorf("%s is not in PATH", name)
			}
		}
	}
	if o.goos() == "windows" {
		switch strings.ToLower(filepath.Ext(p)) {
		case ".exe", ".com":
		default:
			return "", fmt.Errorf("%s is not a .exe file; Windows runs other programs with cmd.exe, so the app does not run them", quote(p))
		}
	}
	return p, nil
}

// commands returns the names of the program of an editor in PATH. Most
// editors have one name, which is the name of the editor.
func commands(name string) []string {
	if ed, ok := editor.Lookup(name); ok {
		return ed.Commands()
	}
	return []string{name}
}

// Available tells if an editor of Editors is on this computer. It returns
// false for a name that is not in Editors.
func (o *Opener) Available(name string) bool {
	if !slices.Contains(Editors, name) {
		return false
	}
	_, err := o.program(name)
	return err == nil
}

// CheckEditor checks an editor setting. The empty setting selects an editor
// automatically. Else the setting is a name of Editors, or an absolute,
// clean path whose file name is a name of Editors. On Windows, the file
// name can end with ".exe". A setting never has arguments.
func CheckEditor(editor string) error { return checkEditor(editor, runtime.GOOS) }

func checkEditor(editor, goos string) error {
	if editor == "" {
		return nil
	}
	if slices.Contains(Editors, editor) {
		return nil
	}
	if len(editor) > MaxPath || !utf8.ValidString(editor) || hasControl(editor) {
		return ErrEditor
	}
	if !isAbs(editor, goos) || cleanFor(editor, goos) != editor {
		return ErrEditor
	}
	if !slices.Contains(Editors, editorBase(editor, goos)) {
		return ErrEditor
	}
	return nil
}

// editorBase returns the name of the editor of an editor path. It is the
// name in the table of package editor. For another program, it is the file
// name, and on Windows with no ".exe" and in lower case.
func editorBase(p, goos string) string {
	if goos == "windows" {
		b := p[strings.LastIndexAny(p, `\/`)+1:]
		if ed, ok := editor.ByProgram(b); ok {
			return ed.Name
		}
		b = strings.ToLower(b)
		return strings.TrimSuffix(b, ".exe")
	}
	b := p[strings.LastIndex(p, "/")+1:]
	if ed, ok := editor.ByProgram(b); ok && slices.Contains(ed.Commands(), b) {
		return ed.Name
	}
	return b
}

// Editor opens folder in an editor. editor is the editor setting (see
// CheckEditor). With the empty setting, Editor uses the first editor of the
// automatic choice that is on this computer, else the file manager of the
// system. The folder is the one argument of the editor.
func (o *Opener) Editor(ctx context.Context, editor, folder string) error {
	goos := o.goos()
	if err := checkEditor(editor, goos); err != nil {
		return err
	}
	if err := o.CheckFolder(folder); err != nil {
		return err
	}
	prog, err := o.findEditor(editor)
	if err != nil {
		return err
	}
	if prog == "" {
		return o.Folder(ctx, folder)
	}
	if err := o.runner().Start(ctx, prog, folder); err != nil {
		return fmt.Errorf("start the editor %s: %w", filepath.Base(prog), err)
	}
	return nil
}

// findEditor returns the program of an editor setting. It returns "" when
// the setting is empty and no editor of the automatic choice is on this
// computer.
func (o *Opener) findEditor(editor string) (string, error) {
	goos := o.goos()
	if editor == "" {
		for _, name := range Editors[:autoEditors] {
			if p, err := o.program(name); err == nil {
				return p, nil
			}
		}
		return "", nil
	}
	if !isAbs(editor, goos) {
		p, err := o.program(editor)
		if err != nil {
			return "", fmt.Errorf("cannot find the editor %s: %w", editor, err)
		}
		return p, nil
	}
	fi, err := o.stat(editor)
	if err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("the editor %s is not a file", quote(editor))
	}
	if goos != "windows" && fi.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("the editor %s is not an executable file", quote(editor))
	}
	return o.program(editor)
}

// SSHEditor returns the editor of an editor setting (see CheckEditor) that
// opens a folder in a sandbox over SSH, with its program:
//
//   - The empty setting selects the first editor of SSHEditors that is in
//     PATH or in the usual install folder of the editor. ok is false when
//     none is on this computer.
//   - A setting of SSHEditors, for example code or cursor, selects that
//     editor. It is an error when the editor is not on this computer.
//   - An absolute path whose file name is a name of SSHEditors selects that
//     program. It must be an executable file.
//   - Any other editor gives ok false: it cannot open a folder over SSH.
//
// On Windows, the program of VS Code and Cursor is the .exe file of the
// window (for example Code.exe), never the code.cmd file in PATH.
func (o *Opener) SSHEditor(setting string) (name, prog string, ok bool, err error) {
	goos := o.goos()
	if err := checkEditor(setting, goos); err != nil {
		return "", "", false, err
	}
	switch {
	case setting == "":
		ed, p, err := o.finder().Find("")
		if errors.Is(err, editor.ErrNoEditor) {
			return "", "", false, nil
		}
		if err != nil {
			return "", "", false, err
		}
		return ed.Name, p, true, nil
	case isAbs(setting, goos):
		name = editorBase(setting, goos)
		if !slices.Contains(SSHEditors, name) {
			return "", "", false, nil
		}
		p, err := o.findEditor(setting)
		if err != nil {
			return "", "", false, err
		}
		return name, p, true, nil
	case slices.Contains(SSHEditors, setting):
		ed, p, err := o.finder().Find(setting)
		if err != nil {
			return "", "", false, err
		}
		return ed.Name, p, true, nil
	}
	return "", "", false, nil
}

// finder returns the finder of package editor, with the functions of o.
func (o *Opener) finder() editor.Finder {
	return editor.Finder{LookPath: o.lookPath, Stat: o.stat, Getenv: o.getenv, GOOS: o.goos()}
}

// UserSSHConfig returns the path of the SSH configuration file of the user
// (~/.ssh/config), with the home folder from the HOME variable of Getenv
// (USERPROFILE on Windows). See editor.UserConfigPath.
func (o *Opener) UserSSHConfig() (string, error) {
	return editor.UserConfigPath(o.getenv, o.goos())
}

// CheckEditorURI checks a folder URI for EditorURI: it must be a URI that
// editor.FolderURI makes, for a host alias of package editor. The error
// contains no part of the URI.
func CheckEditorURI(uri string) error {
	if len(uri) > MaxURL {
		return ErrEditorURI
	}
	if _, _, err := editor.ParseFolderURI(uri); err != nil {
		return ErrEditorURI
	}
	return nil
}

// EditorURI opens a folder in a sandbox over SSH in an editor of
// SSHEditors:
//
//	PROG --folder-uri URI
//
// setting is the editor setting (see SSHEditor). uri must pass
// CheckEditorURI. The URI is one argument, and no shell runs. EditorURI
// does not wait for the end of the editor.
func (o *Opener) EditorURI(ctx context.Context, setting, uri string) error {
	if err := CheckEditorURI(uri); err != nil {
		return err
	}
	name, prog, ok, err := o.SSHEditor(setting)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoSSHEditor
	}
	if err := o.runner().Start(ctx, prog, "--folder-uri", uri); err != nil {
		return fmt.Errorf("start the editor %s: %w", name, err)
	}
	return nil
}

// ParseURL checks a URL for URL and returns it parsed. It takes only an
// https URL with a host, with no user information, of at most MaxURL bytes,
// with no space, control or non-ASCII character. The error contains no part
// of the URL.
func ParseURL(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > MaxURL || !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return nil, ErrURL
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f || r >= 0x80 || r == '\\' }) {
		return nil, ErrURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return nil, ErrURL
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, ErrURL
		}
	}
	return u, nil
}

// URL opens an https URL in the browser of the host. See ParseURL.
func (o *Opener) URL(ctx context.Context, raw string) error {
	u, err := ParseURL(raw)
	if err != nil {
		return err
	}
	if o.OpenURL != nil {
		return o.OpenURL(ctx, u)
	}
	return hostopen.Open(ctx, u, nil)
}

// PortURL returns the URL of a port that a sandbox publishes on the host:
// http://IP:PORT/. The URL never has a host name, a path or a query. An
// address for all interfaces (0.0.0.0 or ::) gives the loopback address,
// because not every browser can connect to it.
func PortURL(addr netip.AddrPort) (*url.URL, error) {
	ip := addr.Addr().Unmap()
	if !ip.IsValid() || ip.Zone() != "" || ip.IsMulticast() || addr.Port() == 0 {
		return nil, ErrPort
	}
	if ip.IsUnspecified() {
		if ip.Is4() {
			ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		} else {
			ip = netip.IPv6Loopback()
		}
	}
	return &url.URL{Scheme: "http", Host: netip.AddrPortFrom(ip, addr.Port()).String(), Path: "/"}, nil
}

// Port opens a port that a sandbox publishes on the host in the browser of
// the host. See PortURL.
func (o *Opener) Port(ctx context.Context, addr netip.AddrPort) error {
	u, err := PortURL(addr)
	if err != nil {
		return err
	}
	if o.OpenURL != nil {
		return o.OpenURL(ctx, u)
	}
	// Open takes only https URLs. OpenKit takes also http URLs, and checks
	// the URL again.
	return hostopen.Opener{}.OpenKit(ctx, u)
}

// checkPath checks that p is an absolute, clean path with no control
// characters.
func checkPath(what, p, goos string) error {
	switch {
	case p == "":
		return fmt.Errorf("the %s is not set", what)
	case len(p) > MaxPath:
		return fmt.Errorf("the %s path is too long", what)
	case !utf8.ValidString(p) || hasControl(p):
		return fmt.Errorf("the %s path has a control character or is not valid UTF-8", what)
	case !isAbs(p, goos):
		return fmt.Errorf("the %s path %s is not absolute", what, quote(p))
	case cleanFor(p, goos) != p:
		return fmt.Errorf("the %s path %s is not clean", what, quote(p))
	}
	return nil
}

// isAbs tells if p is an absolute path of goos: a path that starts with "/"
// on Unix, and a drive path (C:\x) or a UNC path (\\server\share) on
// Windows.
func isAbs(p, goos string) bool {
	if goos != "windows" {
		return strings.HasPrefix(p, "/")
	}
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0] | 0x20
		return c >= 'a' && c <= 'z'
	}
	return strings.HasPrefix(p, `\\`) && !strings.HasPrefix(p, `\\?\`) && !strings.HasPrefix(p, `\\.\`)
}

// cleanFor cleans a path with the rules of goos. On Unix, it cleans with
// forward slashes on all hosts.
func cleanFor(p, goos string) string {
	if goos == "windows" {
		if runtime.GOOS == "windows" {
			return filepath.Clean(p)
		}
		// Clean a Windows path on another host: only check for "." and
		// ".." elements and doubled separators.
		parts := strings.FieldsFunc(p[2:], func(r rune) bool { return r == '\\' || r == '/' })
		for _, e := range parts {
			if e == "." || e == ".." {
				return ""
			}
		}
		return p
	}
	c := filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
	if runtime.GOOS == "windows" {
		c = strings.ReplaceAll(c, `\`, "/")
	}
	return c
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
	})
}

// quote quotes a path for an error message, with control characters
// escaped.
func quote(p string) string {
	if len(p) > 512 {
		p = p[:512] + "..."
	}
	return fmt.Sprintf("%q", p)
}
