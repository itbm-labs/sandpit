package credhelper

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests run the test binary itself as a fake helper. TestMain runs
// fakeMain when the binary runs as a helper: the helper gets EnvMarker=1.
// The test process never has EnvMarker, unless a developer sets it.

func TestMain(m *testing.M) {
	if os.Getenv(EnvMarker) == "1" && len(os.Args) == 2 {
		// syscall.Exit, because os.Exit of a test program with coverage
		// writes a warning to the standard error output of the helper.
		syscall.Exit(fakeMain())
	}
	if os.Getenv(EnvMarker) == "1" && len(os.Args) == 3 && os.Args[1] == "command" {
		os.Exit(commandMain(os.Args[2]))
	}
	code := m.Run()
	if fakeRoot != "" {
		os.RemoveAll(fakeRoot)
	}
	os.Exit(code)
}

// echoed is the value of the key "echo": what the fake helper saw.
type echoed struct {
	Args  []string `json:"args"`
	Env   []string `json:"env"`
	Stdin string   `json:"stdin"`
	Dir   string   `json:"dir"`
}

// fakeMain is the fake helper. Its name (the part of the file name after
// ProgramPrefix) and the key choose what it does.
func fakeMain() int {
	name, _ := nameOfProgram(filepath.Base(os.Args[0]))
	verb := os.Args[1]
	in, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	switch verb {
	case VerbVersion:
		if name == "fake-badversion" {
			fmt.Print(`{"version":1,"name":"Bad Name"}`)
			return 0
		}
		fmt.Printf(`{"version":1,"name":%q,"helper_version":"1.2.3"}`, name)
		return 0
	case VerbList:
		if name == "fake-nolist" {
			fmt.Fprintln(os.Stderr, "this helper cannot list its keys")
			return ExitBadRequest
		}
		fmt.Print(`{"version":1,"keys":[{"key":"echo","description":"Echo\u0007 the call"},{"key":"exit:2"},{"key":"echo"}]}`)
		return 0
	case VerbGet:
	case "sleep-forever":
		// The child of the key "sleep-child".
		if home := os.Getenv("HOME"); home != "" {
			_ = os.WriteFile(filepath.Join(home, "child.pid"), []byte(fmt.Sprint(os.Getpid())), 0o600)
		}
		time.Sleep(time.Minute)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "unknown verb")
		return 9
	}
	var req struct {
		Version int    `json:"version"`
		Key     string `json:"key"`
	}
	if err := json.Unmarshal(in, &req); err != nil || req.Version != ProtocolVersion {
		fmt.Fprintln(os.Stderr, "bad request")
		return ExitBadRequest
	}
	k := req.Key
	switch {
	case k == "echo":
		dir, _ := os.Getwd()
		b, _ := json.Marshal(echoed{Args: os.Args, Env: os.Environ(), Stdin: string(in), Dir: dir})
		out, _ := json.Marshal(map[string]any{"version": 1, "value": string(b)})
		os.Stdout.Write(out)
	case strings.HasPrefix(k, "exit:"):
		var code int
		fmt.Sscanf(strings.TrimPrefix(k, "exit:"), "%d", &code)
		fmt.Fprintf(os.Stderr, "no luck for key %s\x1b[31m\nline two\n", k)
		return code
	case k == "sleep":
		time.Sleep(time.Minute)
	case k == "sleep-child":
		cmd := exec.Command(os.Args[0], "sleep-forever")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			return 1
		}
		time.Sleep(time.Minute)
	case k == "exit-child":
		// The helper exits at once, but its child keeps stdout open.
		cmd := exec.Command(os.Args[0], "sleep-forever")
		cmd.Stdout = os.Stdout
		if err := cmd.Start(); err != nil {
			return 1
		}
		fmt.Print(`{"version":1,"value":"from-exit-child"}`)
		return 0
	case k == "big":
		chunk := strings.Repeat("x", 64<<10)
		for range 40 {
			if _, err := os.Stdout.WriteString(chunk); err != nil {
				return 1
			}
		}
	case k == "garbage":
		fmt.Print("not json, but secret-garbage-ZQXJ")
	case k == "badvalue":
		fmt.Fprintln(os.Stderr, "the value is s3cr3t-value-xyz")
		fmt.Print(`{"version":1,"value":"s3cr3t-value-xyz","extra":true}`)
	case k == "expires":
		fmt.Print(`{"version":1,"value":"v-expires","expires_at":"2030-01-02T03:04:05Z"}`)
	case k == "empty":
		fmt.Print(`{"version":1,"value":""}`)
	case k == "v2":
		fmt.Print(`{"version":2,"value":"x"}`)
	default:
		fmt.Printf(`{"version":1,"value":%q}`, "value-of-"+k)
	}
	return 0
}

// fakeRoot is the folder of the copy of the test binary, from fakeBinary.
var (
	fakeOnce sync.Once
	fakeRoot string
	fakeBin  string
	fakeErr  error
)

// fakeBinary returns a copy of the test binary in a private folder. The
// tests link it into their folders.
func fakeBinary(t *testing.T) string {
	t.Helper()
	fakeOnce.Do(func() {
		fakeRoot, fakeErr = os.MkdirTemp("", "credhelper-fake-")
		if fakeErr != nil {
			return
		}
		fakeBin = filepath.Join(fakeRoot, "bin")
		fakeErr = copyExe(fakeBin)
	})
	if fakeErr != nil {
		t.Fatal(fakeErr)
	}
	return fakeBin
}

// copyExe copies the test binary to dst with mode 0755.
func copyExe(dst string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer src.Close()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, src); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, 0o755)
}

// helperDir returns a new folder with the fake helpers of names, as hard
// links of the copy of the test binary. A hard link shares the owner and
// the mode with the copy, so a test that changes them uses ownHelper.
func helperDir(t *testing.T, names ...string) string {
	t.Helper()
	bin := fakeBinary(t)
	dir := realTempDir(t)
	for _, n := range names {
		if err := os.Link(bin, filepath.Join(dir, ProgramName(n))); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// realTempDir returns a new folder with no symbolic link in its path. On
// macOS, /tmp is a link to /private/tmp, and the runner gives real paths.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// ownHelper copies the test binary to a helper of its own in dir, so that
// the test can change its owner and mode.
func ownHelper(t *testing.T, dir, name string) string {
	t.Helper()
	fakeBinary(t)
	p := filepath.Join(dir, ProgramName(name))
	if err := copyExe(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// newTestRunner returns a runner with the configuration c.
func newTestRunner(c Config) *Runner {
	return NewRunner(Options{Config: func() Config { return c }})
}
