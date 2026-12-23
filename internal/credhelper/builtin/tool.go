package builtin

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits of a run of a tool.
const (
	// maxToolOutput is the largest stdout of a tool for the verb get.
	maxToolOutput = 1 << 20
	// maxToolListOutput is the largest stdout of a tool for one call of
	// the verb list.
	maxToolListOutput = 16 << 20
	// maxToolStderr is the part of the stderr of a tool that the helper
	// reads.
	maxToolStderr = 16 << 10
	// maxSummary is the largest length of the summary of the stderr of a
	// tool in an error text.
	maxSummary = 240
	// minHidden is the shortest part of a key that the summary hides. A
	// shorter part would hide too much of the text.
	minHidden = 3
	// waitDelay is the time that a run waits for the output of a tool
	// after the tool exits. A tool can start a background program that
	// keeps the output open, for example the session program of op.
	waitDelay = 2 * time.Second
)

// tool is the command-line tool of a helper, ready to run.
type tool struct {
	h *Helper
	// path is the absolute path of the tool.
	path string
	// env is the environment of the tool.
	env []string
	// hide are the parts of the key. The summary of an error removes
	// them.
	hide []string
}

// newTool finds the tool of h with the environment env.
func newTool(h *Helper, env []string) (*tool, error) {
	path, ok := findTool(h.Tool, getenv(env, "PATH"), getenv(env, "HOME"), getenv(env, "PATHEXT"))
	if !ok {
		return nil, failed("%s is not installed, or its folder is not in the PATH of the daemon. Install it, or add its folder to PATH", h.toolName)
	}
	return &tool{h: h, path: path, env: toolEnv(env, h.env)}, nil
}

// getenv returns the value of the variable name in env, or "". On
// Windows, the names are not case sensitive.
func getenv(env []string, name string) string {
	v := ""
	for _, kv := range env {
		k, val, ok := strings.Cut(kv, "=")
		if ok && sameEnvName(k, name) {
			v = val
		}
	}
	return v
}

// sameEnvName tells if a and b are the same variable name.
func sameEnvName(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// toolEnv returns env with the variables of extra. A variable of extra
// replaces a variable of env with the same name.
func toolEnv(env, extra []string) []string {
	out := make([]string, 0, len(env)+len(extra))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		replaced := false
		for _, e := range extra {
			if ek, _, _ := strings.Cut(e, "="); sameEnvName(k, ek) {
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}

// toolDirs are the usual install folders of the tools. The helper looks
// in them after the folders of PATH, because the PATH of a service is
// often short: for example, the PATH of a launchd agent on macOS does not
// have the Homebrew folder.
func toolDirs(home string) []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	dirs := []string{"/usr/local/bin", "/opt/homebrew/bin", "/snap/bin", "/usr/lib/google-cloud-sdk/bin"}
	if filepath.IsAbs(home) {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "bin"),
			filepath.Join(home, "google-cloud-sdk", "bin"))
	}
	return dirs
}

// findTool returns the path of the program name in the folders of the
// PATH list pathList, then in the folders of toolDirs. It ignores a folder
// that is not absolute, as exec.LookPath does for the current folder. On
// Windows, it tries the extensions of PATHEXT.
func findTool(name, pathList, home, pathext string) (string, bool) {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = windowsExts(pathext)
	}
	for _, dir := range append(filepath.SplitList(pathList), toolDirs(home)...) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if isExecutable(p) {
				return p, true
			}
		}
	}
	return "", false
}

// windowsExts returns the program extensions of PATHEXT.
func windowsExts(pathext string) []string {
	var exts []string
	for _, e := range strings.Split(strings.ToLower(pathext), ";") {
		if strings.HasPrefix(e, ".") && len(e) > 1 {
			exts = append(exts, e)
		}
	}
	if len(exts) == 0 {
		exts = []string{".com", ".exe", ".bat", ".cmd"}
	}
	return exts
}

// isExecutable tells if p is a regular file that the helper can run.
func isExecutable(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	return runtime.GOOS == "windows" || fi.Mode().Perm()&0o111 != 0
}

// result is the result of a tool that exited.
type result struct {
	stdout []byte
	stderr []byte
	// code is the exit code, or -1 when a signal stopped the tool.
	code int
}

// wipe clears the output, which can have a secret value.
func (res *result) wipe() {
	clear(res.stdout)
	clear(res.stderr)
}

// run runs the tool with the arguments args, an empty stdin and at most
// maxOut bytes of stdout. It returns an error when the tool did not run,
// did not exit in time, or gave more output than maxOut. The caller
// checks the exit code.
func (t *tool) run(ctx context.Context, maxOut int, args ...string) (*result, error) {
	if err := checkBatchArgs(t.path, args); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, t.path, args...)
	cmd.Env = t.env
	out := &capWriter{max: maxOut}
	errOut := &capWriter{max: maxToolStderr}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	res := &result{stdout: out.buf, stderr: errOut.buf}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		res.wipe()
		return nil, &timeoutError{failed("%s did not answer in time", t.h.toolName)}
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		res.code = 0
	case errors.As(err, &ee):
		res.code = ee.ExitCode()
	default:
		res.wipe()
		return nil, failed("cannot run %s: %v", t.h.toolName, pathErr(err))
	}
	if out.over {
		res.wipe()
		return nil, failed("the output of %s is larger than %d bytes", t.h.toolName, maxOut)
	}
	if errOut.over {
		// The limit can cut a part of the key, which redact then does
		// not find. Drop the last line, which the limit cut.
		if i := bytes.LastIndexByte(res.stderr, '\n'); i >= 0 {
			clear(res.stderr[i:])
			res.stderr = res.stderr[:i]
		} else {
			clear(res.stderr)
			res.stderr = nil
		}
	}
	return res, nil
}

// batchSpecial are the characters that cmd.exe reads in the command line
// of a batch file. Go quotes the arguments for programs that read their
// command line as CommandLineToArgvW does, but cmd.exe reads the line
// in another way.
const batchSpecial = "\"&|<>^%!()\r\n"

// checkBatchArgs refuses an argument with a character of batchSpecial
// when the tool is a batch file (.bat or .cmd), as az and gcloud are on
// Windows. cmd.exe runs a batch file, and such a character in an
// argument could make it run another command. The keys of the helpers
// azure and gcp have no such character. The error has no part of the
// arguments.
func checkBatchArgs(path string, args []string) error {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".bat" && ext != ".cmd" {
		return nil
	}
	for _, a := range args {
		if strings.ContainsAny(a, batchSpecial) {
			return badRequest("the tool is a batch file, and the key has a character that is not safe for cmd.exe: %s", batchSpecial[:len(batchSpecial)-2])
		}
	}
	return nil
}

// timeoutError is the error of a run that the context stopped.
type timeoutError struct{ error }

func (e *timeoutError) Unwrap() error { return e.error }

// pathErr returns the cause of a path error, with no path.
func pathErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// errorf returns an error of the class newErr with the text msg and a
// summary of the stderr of res.
func (t *tool) errorf(newErr func(string, ...any) error, res *result, msg string) error {
	if s := t.summary(res.stderr); s != "" {
		return newErr("%s (%s says: %s)", msg, t.h.Tool, s)
	}
	return newErr("%s", msg)
}

// summary returns a short text of the error output of a tool: the first
// line that has the word "error", and the last line when it is another
// line. It removes the parts of the key, replaces control characters and
// cuts the text to maxSummary bytes.
func (t *tool) summary(stderr []byte) string {
	var first, last string
	for _, l := range strings.Split(string(stderr), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if first == "" && strings.Contains(strings.ToLower(l), "error") {
			first = l
		}
		last = l
	}
	s := first
	switch {
	case s == "":
		s = last
	case last != first:
		s += " ... " + last
	}
	return cleanText(t.redact(s), maxSummary)
}

// hiddenMark replaces a part of the key in an error text.
const hiddenMark = "[hidden]"

// redact removes the parts of the key from s. The longest parts go
// first, so that a part of another part stays hidden. A part that is
// shorter than minHidden goes only where it is a full word, so that it
// does not cut other words of the text.
func (t *tool) redact(s string) string {
	parts := make([]string, 0, len(t.hide))
	for _, p := range t.hide {
		if p != "" {
			parts = append(parts, p)
		}
	}
	slices.SortStableFunc(parts, func(a, b string) int { return len(b) - len(a) })
	for _, p := range parts {
		if len(p) >= minHidden {
			s = strings.ReplaceAll(s, p, hiddenMark)
		} else {
			s = replaceWord(s, p)
		}
	}
	return s
}

// replaceWord replaces each p in s with hiddenMark where the characters
// before and after p are not letters, digits or "_".
func replaceWord(s, p string) string {
	var b strings.Builder
	done := 0
	for i := 0; i < len(s); {
		j := strings.Index(s[i:], p)
		if j < 0 {
			break
		}
		start, end := i+j, i+j+len(p)
		before, _ := utf8.DecodeLastRuneInString(s[:start])
		after, _ := utf8.DecodeRuneInString(s[end:])
		if start > 0 && isWordRune(before) || end < len(s) && isWordRune(after) {
			i = start + 1
			continue
		}
		b.WriteString(s[done:start])
		b.WriteString(hiddenMark)
		done, i = end, end
	}
	b.WriteString(s[done:])
	return b.String()
}

// isWordRune tells if r is a letter, a digit or "_".
func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// stderrHas tells if the stderr of res has one of the texts, with no
// regard to case.
func stderrHas(res *result, texts ...string) bool {
	s := strings.ToLower(string(res.stderr))
	for _, t := range texts {
		if strings.Contains(s, strings.ToLower(t)) {
			return true
		}
	}
	return false
}

// capWriter keeps at most max bytes and discards the rest, so that the
// tool can write all its output and exit.
type capWriter struct {
	buf  []byte
	max  int
	over bool
}

// Write keeps the part of p that fits. It always reports all of p as
// written, so that the copy from the tool does not stop.
func (w *capWriter) Write(p []byte) (int, error) {
	n := len(p)
	room := w.max - len(w.buf)
	if n > room {
		w.over = true
		p = p[:max(room, 0)]
	}
	w.buf = append(w.buf, p...)
	return n, nil
}
