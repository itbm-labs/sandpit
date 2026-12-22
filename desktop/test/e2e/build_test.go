//go:build desktope2e && linux

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// The programs of the tests (see the package documentation).
const (
	releaseApp = "sandpit-desktop"
	testApp    = "sandpit-desktop-e2e"
	fakeDaemon = "sandpit-desktop-fake"
)

// binEnv names a folder with the built programs.
const binEnv = "SANDPIT_DESKTOP_E2E_BIN"

var build struct {
	once sync.Once
	dir  string
	tmp  string
	err  error

	// mu guards extra: more folders of built programs, which
	// removeBuild removes.
	mu    sync.Mutex
	extra []string
}

// moduleDir returns the folder of the desktop module.
func moduleDir() string {
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	}
	abs, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return filepath.Join("..", "..")
	}
	return abs
}

// repoDir returns the folder of the repository.
func repoDir() string { return filepath.Dir(moduleDir()) }

// program returns the path of a program of the tests. It builds the
// programs at the first call, unless SANDPIT_DESKTOP_E2E_BIN names a
// folder with them.
func program(t testing.TB, name string) string {
	t.Helper()
	build.once.Do(func() { build.dir, build.err = buildPrograms() })
	if build.err != nil {
		t.Fatal(build.err)
	}
	p := filepath.Join(build.dir, name)
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s is not an executable file", p)
	}
	return p
}

// buildPrograms builds the programs into a temporary folder, or returns
// the folder of SANDPIT_DESKTOP_E2E_BIN.
func buildPrograms() (string, error) {
	if dir := os.Getenv(binEnv); dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", fmt.Errorf("%s: %w", binEnv, err)
		}
		return abs, nil
	}
	mod := moduleDir()
	if _, err := os.Stat(filepath.Join(mod, "frontend", "dist", "index.html")); err != nil {
		return "", fmt.Errorf("the front end of the app is not built (%v): run \"make desktop-frontend\" first", err)
	}
	tmp, err := os.MkdirTemp("", "sandpit-desktop-e2e-bin-")
	if err != nil {
		return "", err
	}
	build.tmp = tmp
	goBin := goTool()
	steps := []struct {
		out, tags, pkg string
		cgo            bool
	}{
		{releaseApp, "production", ".", true},
		{testApp, "production,desktope2e", ".", true},
		{fakeDaemon, "", "./cmd/sandpit-desktop-fake", false},
	}
	for _, s := range steps {
		args := []string{"build", "-trimpath"}
		if s.tags != "" {
			args = append(args, "-tags", s.tags)
		}
		args = append(args, "-o", filepath.Join(tmp, s.out), s.pkg)
		cmd := exec.Command(goBin, args...)
		cmd.Dir = mod
		cgo := "CGO_ENABLED=0"
		if s.cgo {
			cgo = "CGO_ENABLED=1"
		}
		cmd.Env = append(os.Environ(), cgo)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("%s %s: %v\n%s", goBin, strings.Join(args, " "), err, out)
		}
	}
	return tmp, nil
}

// goTool returns the go command: the environment variable GO, or go.
func goTool() string {
	if g := os.Getenv("GO"); g != "" {
		return g
	}
	return "go"
}

// teardown stops the Xvfb server and removes the files of the run.
func teardown() {
	stopDisplay()
	removeBuild()
}

// removeBuild removes the programs that the tests built.
func removeBuild() {
	if build.tmp != "" {
		_ = os.RemoveAll(build.tmp)
	}
	build.mu.Lock()
	defer build.mu.Unlock()
	for _, dir := range build.extra {
		_ = os.RemoveAll(dir)
	}
}
