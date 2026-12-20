package editor

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// IncludeComment is the comment line that AddInclude puts above the
// Include line.
const IncludeComment = "# Added by sandpit editor. Remove it with: sandpit editor remove"

// MaxUserConfig is the largest ~/.ssh/config that the package changes.
const MaxUserConfig = 1 << 20

// ErrLinkedConfig tells that ~/.ssh/config is a symbolic link. The package
// does not change such a file.
var ErrLinkedConfig = errors.New("the SSH configuration file of the user is a symbolic link, so sandpit editor does not change it")

// IncludeLine returns the Include line for path, the config file in the
// form of Files.IncludePath.
func IncludeLine(path string) string { return `Include "` + path + `"` }

// lineArgs reads one line of an SSH configuration. It returns the keyword
// in lower case and the arguments, with the quotes and the escapes of ssh
// removed. It returns "" for an empty line or a comment.
func lineArgs(line string) (keyword string, args []string) {
	line = strings.TrimRight(line, "\r\n")
	line = strings.TrimLeft(line, " \t")
	if line == "" || line[0] == '#' {
		return "", nil
	}
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return strings.ToLower(line), nil
	}
	keyword = strings.ToLower(line[:i])
	rest := strings.TrimLeft(line[i:], " \t")
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimLeft(rest[1:], " \t")
	}
	return keyword, splitArgs(rest)
}

// splitArgs splits the arguments of a line as ssh does (argv_split): a
// space or a tab ends an argument outside quotes, " and ' quote, a
// backslash escapes \, ", ' and (outside quotes) a space, and a "#" at the
// start of an argument starts a comment.
func splitArgs(s string) []string {
	var args []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) || s[i] == '#' {
			break
		}
		var b strings.Builder
		var quote byte
		for ; i < len(s); i++ {
			c := s[i]
			switch {
			case c == '\\' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"' || s[i+1] == '\\' || (quote == 0 && s[i+1] == ' ')):
				i++
				b.WriteByte(s[i])
				continue
			case quote == 0 && (c == ' ' || c == '\t'):
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
				continue
			case quote != 0 && c == quote:
				quote = 0
				continue
			default:
				b.WriteByte(c)
				continue
			}
			break
		}
		args = append(args, b.String())
	}
	return args
}

// namesPath tells if the argument of an Include line is path. On Windows,
// ssh also takes "\" in place of "/".
func namesPath(arg, path string) bool {
	return arg == path || strings.ReplaceAll(arg, `\`, "/") == path
}

// includeOnly tells if line is an Include line with only the argument
// path.
func includeOnly(line, path string) bool {
	kw, args := lineArgs(line)
	return kw == "include" && len(args) == 1 && namesPath(args[0], path)
}

// HasInclude tells if the SSH configuration data includes the file path
// before its first Host or Match line. An Include line after a Host or a
// Match line belongs to that block, so it does not count.
func HasInclude(data []byte, path string) bool {
	for _, line := range strings.Split(string(data), "\n") {
		kw, args := lineArgs(line)
		switch kw {
		case "host", "match":
			return false
		case "include":
			for _, a := range args {
				if namesPath(a, path) {
					return true
				}
			}
		}
	}
	return false
}

// AddInclude returns data with IncludeComment, the Include line for path
// and an empty line at the top. For empty data, it adds no empty line.
// An Include line after a Host line belongs
// to that block, so the line goes first. The lines end with "\r\n" when
// data has "\r\n". AddInclude returns data as it is when HasInclude is
// true.
func AddInclude(data []byte, path string) []byte {
	if HasInclude(data, path) {
		return data
	}
	nl := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		nl = "\r\n"
	}
	head := IncludeComment + nl + IncludeLine(path) + nl
	if len(data) > 0 {
		head += nl
	}
	return append([]byte(head), data...)
}

// RemoveInclude returns data without the Include lines that name only the
// file path. It also removes IncludeComment directly above such a line,
// and then one empty line after it, as AddInclude added them. It does not
// change other lines: an Include line that also names other files stays.
func RemoveInclude(data []byte, path string) []byte {
	lines := strings.SplitAfter(string(data), "\n")
	keep := make([]bool, len(lines))
	for i := range lines {
		keep[i] = true
	}
	for i, line := range lines {
		if !includeOnly(line, path) {
			continue
		}
		keep[i] = false
		if i > 0 && keep[i-1] && trimEOL(lines[i-1]) == IncludeComment {
			keep[i-1] = false
			if j := i + 1; j < len(lines) && trimEOL(lines[j]) == "" && strings.HasSuffix(lines[j], "\n") {
				keep[j] = false
			}
		}
	}
	var b strings.Builder
	for i, line := range lines {
		if keep[i] {
			b.WriteString(line)
		}
	}
	return []byte(b.String())
}

// trimEOL removes the line end of line.
func trimEOL(line string) string {
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
}

// UserConfigPath returns the path of the SSH configuration file of the
// user: ~/.ssh/config, with the folder from HOME, or from USERPROFILE on
// Windows. getenv nil uses os.Getenv; goos "" is runtime.GOOS.
func UserConfigPath(getenv func(string) string, goos string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	home := getenv("HOME")
	if goos == "windows" {
		home = getenv("USERPROFILE")
	}
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot find the home folder: %w", err)
		}
		home = h
	}
	if !isAbsPath(home, goos) {
		return "", fmt.Errorf("the home folder %s is not an absolute path", quotePath(home))
	}
	return nativeJoin(goos, home, ".ssh", "config"), nil
}

// readUserConfig reads the SSH configuration file of the user. A file
// that does not exist gives no data, exists false and no error. A symbolic
// link gives ErrLinkedConfig.
func readUserConfig(userConfig string) (data []byte, mode fs.FileMode, exists bool, err error) {
	fi, err := os.Lstat(userConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o600, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, 0, true, ErrLinkedConfig
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, true, fmt.Errorf("%s is not a regular file", userConfig)
	}
	data, err = readLimited(userConfig, MaxUserConfig)
	if err != nil {
		return nil, 0, true, err
	}
	return data, fi.Mode().Perm(), true, nil
}

// IncludeState is the state of the Include line in ~/.ssh/config.
type IncludeState int

// The states of the Include line.
const (
	// IncludePresent: the file includes the config file.
	IncludePresent IncludeState = iota
	// IncludeAdded: the package added the line.
	IncludeAdded
	// IncludeDeclined: the user said no, so the file did not change.
	IncludeDeclined
	// IncludeLinked: the file is a symbolic link, so it did not change.
	// Add the line by hand.
	IncludeLinked
)

// Prompter asks the user a yes or no question. The CLI asks in the
// terminal, and the desktop app asks in a dialog.
type Prompter interface {
	Confirm(question string) (bool, error)
}

// Always is a Prompter that says yes with no question, for --yes.
type Always struct{}

// Confirm returns true.
func (Always) Confirm(string) (bool, error) { return true, nil }

// IncludeQuestion returns the question of EnsureInclude.
func IncludeQuestion(userConfig, includePath string) string {
	return fmt.Sprintf("Add this line at the top of %s, so that ssh and the editor find the sandboxes?\n  %s\n", userConfig, IncludeLine(includePath))
}

// Included tells if the SSH configuration file of the user includes the
// config file of f before its first Host or Match line. It reads a
// symbolic link too.
func Included(userConfig string, f Files) (bool, error) {
	path, err := f.IncludePath()
	if err != nil {
		return false, err
	}
	data, err := readLimited(userConfig, MaxUserConfig)
	if err != nil {
		return false, err
	}
	return HasInclude(data, path), nil
}

// EnsureInclude adds the Include line of the config file of f to the SSH
// configuration file of the user, after a question to p. It makes the file
// (mode 0600, folder mode 0700) when it does not exist, keeps the mode of
// a file that exists, and writes it atomically. It does not change a
// symbolic link: it returns IncludeLinked.
func EnsureInclude(userConfig string, f Files, p Prompter) (IncludeState, error) {
	path, err := f.IncludePath()
	if err != nil {
		return 0, err
	}
	data, mode, exists, err := readUserConfig(userConfig)
	if errors.Is(err, ErrLinkedConfig) {
		linked, rerr := readLimited(userConfig, MaxUserConfig)
		if rerr == nil && HasInclude(linked, path) {
			return IncludePresent, nil
		}
		return IncludeLinked, nil
	}
	if err != nil {
		return 0, err
	}
	if HasInclude(data, path) {
		return IncludePresent, nil
	}
	ok, err := p.Confirm(IncludeQuestion(userConfig, path))
	if err != nil {
		return 0, err
	}
	if !ok {
		return IncludeDeclined, nil
	}
	if !exists {
		if err := os.MkdirAll(filepath.Dir(userConfig), 0o700); err != nil {
			return 0, err
		}
	}
	if err := writeFileAtomic(userConfig, AddInclude(data, path), mode); err != nil {
		return 0, err
	}
	return IncludeAdded, nil
}

// HasIncludeLine tells if the SSH configuration file of the user has an
// Include line of the config file of f that RemoveInclude removes, at any
// place in the file.
func HasIncludeLine(userConfig string, f Files) (bool, error) {
	path, err := f.IncludePath()
	if err != nil {
		return false, err
	}
	data, err := readLimited(userConfig, MaxUserConfig)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if includeOnly(line, path) {
			return true, nil
		}
	}
	return false, nil
}

// DropInclude removes the Include lines of the config file of f from the
// SSH configuration file of the user (see RemoveInclude). It returns false
// when the file has no such line. It does not change a symbolic link: it
// returns ErrLinkedConfig.
func DropInclude(userConfig string, f Files) (bool, error) {
	path, err := f.IncludePath()
	if err != nil {
		return false, err
	}
	data, mode, exists, err := readUserConfig(userConfig)
	if err != nil || !exists {
		return false, err
	}
	out := RemoveInclude(data, path)
	if bytes.Equal(out, data) {
		return false, nil
	}
	if err := writeFileAtomic(userConfig, out, mode); err != nil {
		return false, err
	}
	return true, nil
}
