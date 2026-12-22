// Package opener opens host folders, editors and web pages for the desktop
// app.
//
// The front end of the app is not a trust boundary, so each function checks
// its input here:
//
//   - Folder opens only an absolute, clean path of a folder that exists.
//   - Editor runs only an editor of a fixed list (Editors), or an absolute
//     path whose file name is in that list. The folder is its one argument.
//   - URL opens only an https URL with a host, with no user information and
//     no control or non-ASCII characters.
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

	"github.com/itbm/sandpit/internal/hostopen"
)

// Editors are the editors that the app can run, by the name of their
// command. The order is the order of the automatic choice: the app uses the
// first editor of this list that is in PATH. The automatic choice uses only
// the first four.
var Editors = []string{"code", "cursor", "zed", "subl", "idea", "goland"}

// autoEditors is the number of editors at the start of Editors that the
// automatic choice tries.
const autoEditors = 4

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
	// ErrNoProgram tells that no program could open the folder.
	ErrNoProgram = errors.New("no program on this computer could open the folder")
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
		return fmt.Errorf("cannot read the folder %s: %w", quote(path), errors.Unwrap(err))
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

// program returns the absolute path of a program: an absolute path stays,
// and a name is found in PATH. On Windows, it refuses a batch file.
func (o *Opener) program(name string) (string, error) {
	p := name
	if !isAbs(name, o.goos()) {
		var err error
		if p, err = o.lookPath(name); err != nil {
			return "", fmt.Errorf("%s is not in PATH", name)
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

// Available tells if an editor of Editors is in PATH. It returns false for
// a name that is not in Editors.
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

// editorBase returns the command name of an editor path: the file name, and
// on Windows with no ".exe" and in lower case.
func editorBase(p, goos string) string {
	if goos == "windows" {
		b := p[strings.LastIndexAny(p, `\/`)+1:]
		b = strings.ToLower(b)
		return strings.TrimSuffix(b, ".exe")
	}
	return p[strings.LastIndex(p, "/")+1:]
}

// Editor opens folder in an editor. editor is the editor setting (see
// CheckEditor). With the empty setting, Editor uses the first editor of the
// automatic choice in PATH, else the file manager of the system. The
// folder is the one argument of the editor.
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
// the setting is empty and no editor of the automatic choice is in PATH.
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
