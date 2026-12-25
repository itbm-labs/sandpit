package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests run the test binary itself as a fake command-line tool and as
// a helper program. TestMain runs the fake tool when the file name of the
// program is the name of a tool and envFakeScenario names a scenario
// file. It runs a helper when the file name starts with programPrefix.

// envFakeScenario is the variable with the path of the scenario file of
// the fake tools.
const envFakeScenario = "SANDPIT_FAKE_CLI_SCENARIO"

// fakeExitUnexpected is the exit code of a fake tool for arguments that
// the scenario does not have.
const fakeExitUnexpected = 99

func TestMain(m *testing.M) {
	base := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if os.Getenv(envFakeScenario) != "" && isFakeTool(base) {
		// syscall.Exit, because os.Exit of a test program with coverage
		// writes a warning to the standard error output of the tool.
		syscall.Exit(fakeTool(base))
	}
	if strings.HasPrefix(base, programPrefix) {
		for _, h := range All() {
			if h.Program() == base {
				syscall.Exit(Main(h))
			}
		}
		fmt.Fprintln(os.Stderr, "no such built-in helper:", base)
		syscall.Exit(fakeExitUnexpected)
	}
	code := m.Run()
	if copyDir != "" {
		_ = os.RemoveAll(copyDir)
	}
	os.Exit(code)
}

// isFakeTool tells if name is the name of the tool of a helper.
func isFakeTool(name string) bool {
	for _, h := range All() {
		if h.Tool == name {
			return true
		}
	}
	return false
}

// fakeCall is a call of a fake tool in a scenario: the arguments and the
// answer.
type fakeCall struct {
	Args []string `json:"args"`
	// Stdout is the output. StdoutFile is a file with the output, in
	// testdata; the scenario has the absolute path.
	Stdout     string `json:"stdout,omitempty"`
	StdoutFile string `json:"stdout_file,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	StderrFile string `json:"stderr_file,omitempty"`
	Code       int    `json:"code,omitempty"`
	// Sleep is the time before the answer.
	Sleep time.Duration `json:"sleep,omitempty"`
}

// fakeScenario is the scenario file of the fake tools.
type fakeScenario struct {
	Calls []fakeCall `json:"calls"`
	// Log is the file to which each fake tool adds a fakeRecord.
	Log string `json:"log"`
}

// fakeRecord is what a fake tool saw.
type fakeRecord struct {
	Tool string   `json:"tool"`
	Args []string `json:"args"`
	Env  []string `json:"env"`
}

// fakeTool is the fake command-line tool tool.
func fakeTool(tool string) int {
	data, err := os.ReadFile(os.Getenv(envFakeScenario))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return fakeExitUnexpected
	}
	var sc fakeScenario
	if err := json.Unmarshal(data, &sc); err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return fakeExitUnexpected
	}
	args := os.Args[1:]
	if sc.Log != "" {
		line, _ := json.Marshal(fakeRecord{Tool: tool, Args: args, Env: os.Environ()})
		f, err := os.OpenFile(sc.Log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
	for _, c := range sc.Calls {
		if !slices.Equal(c.Args, args) {
			continue
		}
		time.Sleep(c.Sleep)
		write := func(w *os.File, text, file string) {
			if file != "" {
				b, err := os.ReadFile(file)
				if err != nil {
					fmt.Fprintln(os.Stderr, "fake:", err)
				}
				_, _ = w.Write(b)
			}
			_, _ = w.WriteString(text)
		}
		write(os.Stdout, c.Stdout, c.StdoutFile)
		write(os.Stderr, c.Stderr, c.StderrFile)
		return c.Code
	}
	fmt.Fprintf(os.Stderr, "fake %s: unexpected arguments %q\n", tool, args)
	return fakeExitUnexpected
}

// fake is a folder with the fake tools and a scenario.
type fake struct {
	dir      string
	home     string
	scenario string
	log      string
}

// newFake returns a folder with the fake tools of all helpers, as links to
// the test binary (see linkProgram), and a scenario with calls. A
// StdoutFile or StderrFile of a call is a path in testdata.
func newFake(t *testing.T, calls ...fakeCall) *fake {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{dir: t.TempDir(), home: t.TempDir()}
	for _, h := range All() {
		if err := linkProgram(exe, filepath.Join(f.dir, h.Tool)); err != nil {
			t.Skipf("cannot make a link: %v", err)
		}
	}
	tmp := t.TempDir()
	f.scenario = filepath.Join(tmp, "scenario.json")
	f.log = filepath.Join(tmp, "calls.log")
	for i := range calls {
		calls[i].StdoutFile = testdataPath(t, calls[i].StdoutFile)
		calls[i].StderrFile = testdataPath(t, calls[i].StderrFile)
	}
	data, err := json.Marshal(fakeScenario{Calls: calls, Log: f.log})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.scenario, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// linkProgram makes the link p to the test program exe. On Windows, p gets the
// suffix .exe. Only some users can make a symbolic link there, and Windows
// does not remove a hard link to a program that runs. So it is a hard link to
// a copy of the test program.
func linkProgram(exe, p string) error {
	if runtime.GOOS != "windows" {
		return os.Symlink(exe, p)
	}
	c, err := programCopy()
	if err != nil {
		return err
	}
	return os.Link(c, p+".exe")
}

// copyDir is the folder with the copy of the test program, or empty.
// TestMain removes it.
var copyDir string

// programCopy returns a copy of the test program. All tests use the same copy.
var programCopy = sync.OnceValues(func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	if copyDir, err = os.MkdirTemp("", "sandpit-fake-tool-"); err != nil {
		return "", err
	}
	p := filepath.Join(copyDir, "tool.exe")
	return p, os.WriteFile(p, data, 0o700)
})

// testdataPath returns the absolute path of the file name in testdata, or
// "" for "".
func testdataPath(t *testing.T, name string) string {
	t.Helper()
	if name == "" || filepath.IsAbs(name) {
		return name
	}
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// env returns the environment of a helper that finds the fake tools.
func (f *fake) env(extra ...string) []string {
	return append([]string{"PATH=" + f.dir, "HOME=" + f.home, envFakeScenario + "=" + f.scenario}, extra...)
}

// answer is the result of a run of a helper.
type answer struct {
	code           int
	stdout, stderr string
}

// run runs the helper h with the verb and the request on stdin.
func (f *fake) run(t *testing.T, h *Helper, verb, request string, extraEnv ...string) answer {
	t.Helper()
	return runHelper(context.Background(), h, verb, request, f.env(extraEnv...))
}

// runHelper runs the helper h in this process.
func runHelper(ctx context.Context, h *Helper, verb, request string, env []string) answer {
	var stdout, stderr bytes.Buffer
	code := Run(ctx, h, []string{verb}, strings.NewReader(request), &stdout, &stderr, env)
	return answer{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// calls returns the calls of the fake tools.
func (f *fake) calls(t *testing.T) []fakeRecord {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []fakeRecord
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var r fakeRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// getRequest returns the request of the verb get for key.
func getRequest(key string) string {
	b, _ := json.Marshal(map[string]any{"version": protocolVersion, "key": key})
	return string(b)
}
