package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The tests of scripts/sdk-version.sh. Each test copies the script into a
// new folder tree, because the script finds the repository from its own
// path.

// versionTree makes a folder tree with the script and a version.go with
// the version v. It returns the root of the tree.
func versionTree(t *testing.T, v string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the script needs a POSIX shell")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh in PATH")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "sdk-version.sh"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "scripts", "sdk-version.sh"), string(script))
	writeFile(t, filepath.Join(root, "internal", "version", "version.go"),
		"package version\n\nvar (\n\t// Version is the release version, for example \"0.1.0\".\n\tVersion = \""+v+"\"\n\tCommit = \"\"\n)\n")
	return root
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runVersion runs the script of the tree with args. It returns the
// output (stdout and stderr) and the exit code.
func runVersion(t *testing.T, root string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join(root, "scripts", "sdk-version.sh")}, args...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err == nil {
		return out.String(), 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return out.String(), ee.ExitCode()
	}
	t.Fatalf("run the script: %v", err)
	return "", 0
}

func TestSDKVersionPrint(t *testing.T) {
	root := versionTree(t, "0.1.0-dev")
	for _, c := range []struct{ in, npm, py string }{
		{"", "0.1.0-dev", "0.1.0.dev0"},
		{"1.2.0", "1.2.0", "1.2.0"},
		{"v1.2.0", "1.2.0", "1.2.0"},
		{"1.2.0-rc.1", "1.2.0-rc.1", "1.2.0rc1"},
		{"1.2.0-rc1", "1.2.0-rc.1", "1.2.0rc1"},
		{"1.2.0-rc", "1.2.0-rc", "1.2.0rc0"},
		{"10.20.30-alpha.2", "10.20.30-alpha.2", "10.20.30a2"},
		{"1.0.0-beta.10", "1.0.0-beta.10", "1.0.0b10"},
		{"0.1.0-dev.3", "0.1.0-dev.3", "0.1.0.dev3"},
	} {
		args := []string{"--print"}
		if c.in != "" {
			args = append(args, c.in)
		}
		out, code := runVersion(t, root, args...)
		want := "SDK_NPM_VERSION=" + c.npm + "\nSDK_PYTHON_VERSION=" + c.py + "\n"
		if code != 0 || out != want {
			t.Errorf("--print %q: exit %d, %q; want %q", c.in, code, out, want)
		}
	}
	for _, bad := range []string{"1.2", "1.2.0.0", "01.2.0", "1.2.0+build.1", "1.2.0-RC1", "1.2.0-pre", "1.2.0-rc.01", "1.2.0-rc-1", "x", "v", ""} {
		args := []string{"--print", bad}
		if out, code := runVersion(t, root, args...); code != 2 || !strings.Contains(out, "sdk-version.sh: ") {
			t.Errorf("--print %q: exit %d, %q", bad, code, out)
		}
	}
	for _, args := range [][]string{nil, {"--nope"}, {"--print", "1.0.0", "2.0.0"}, {"1.0.0", "2.0.0"}} {
		if out, code := runVersion(t, root, args...); code != 2 || !strings.Contains(out, "Usage:") {
			t.Errorf("%q: exit %d, %q", args, code, out)
		}
	}
}

func TestSDKVersionNoSDK(t *testing.T) {
	root := versionTree(t, "0.1.0-dev")
	if out, code := runVersion(t, root, "--check"); code != 0 || !strings.Contains(out, "nothing to check") {
		t.Errorf("--check: exit %d, %q", code, out)
	}
	if out, code := runVersion(t, root, "1.0.0"); code != 0 || !strings.Contains(out, "changed no file") {
		t.Errorf("write: exit %d, %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(root, "sdk")); !os.IsNotExist(err) {
		t.Errorf("the script made the sdk folder: %v", err)
	}
}

// The SDK files of the test, in the format of npm and of a usual
// pyproject.toml.
const (
	testPackageJSON = `{
  "name": "sandpit-sdk",
  "version": "0.0.1",
  "type": "module",
  "dependencies": {
    "undici": "7.30.3"
  }
}
`
	testPackageLock = `{
  "name": "sandpit-sdk",
  "version": "0.0.1",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {
      "name": "sandpit-sdk",
      "version": "0.0.1",
      "dependencies": {
        "undici": "7.30.3"
      }
    },
    "node_modules/undici": {
      "version": "7.30.3",
      "license": "MIT"
    }
  }
}
`
	testPyproject = `[build-system]
requires = ["hatchling"]
version = "not-this-one"

[project]
name = "sandpit-sdk"
version = "0.0.1"
requires-python = ">=3.10"

[tool.other]
version = "1.0"
`
)

func TestSDKVersionWriteAndCheck(t *testing.T) {
	root := versionTree(t, "0.1.0-dev")
	ts := filepath.Join(root, "sdk", "typescript")
	py := filepath.Join(root, "sdk", "python")
	writeFile(t, filepath.Join(ts, "package.json"), testPackageJSON)
	writeFile(t, filepath.Join(ts, "package-lock.json"), testPackageLock)
	writeFile(t, filepath.Join(py, "pyproject.toml"), testPyproject)

	if out, code := runVersion(t, root, "--check"); code != 1 || !strings.Contains(out, `sdk/typescript/package.json has the version "0.0.1"; it must be "0.1.0-dev"`) ||
		!strings.Contains(out, "version.ts does not exist") || !strings.Contains(out, "_version.py does not exist") ||
		!strings.Contains(out, "run: scripts/sdk-version.sh 0.1.0-dev") {
		t.Errorf("--check before the write: exit %d, %q", code, out)
	}
	if out, code := runVersion(t, root, "0.1.0-dev"); code != 0 || !strings.Contains(out, "sdk/typescript: version 0.1.0-dev") ||
		!strings.Contains(out, "sdk/python: version 0.1.0.dev0") {
		t.Fatalf("write: exit %d, %q", code, out)
	}
	if out, code := runVersion(t, root, "--check"); code != 0 {
		t.Errorf("--check after the write: exit %d, %q", code, out)
	}
	wantPackage := strings.Replace(testPackageJSON, `"version": "0.0.1"`, `"version": "0.1.0-dev"`, 1)
	if got := readFile(t, filepath.Join(ts, "package.json")); got != wantPackage {
		t.Errorf("package.json:\n%s", got)
	}
	wantLock := strings.ReplaceAll(testPackageLock, `"version": "0.0.1"`, `"version": "0.1.0-dev"`)
	if got := readFile(t, filepath.Join(ts, "package-lock.json")); got != wantLock {
		t.Errorf("package-lock.json:\n%s", got)
	}
	wantPy := strings.Replace(testPyproject, `version = "0.0.1"`, `version = "0.1.0.dev0"`, 1)
	if got := readFile(t, filepath.Join(py, "pyproject.toml")); got != wantPy {
		t.Errorf("pyproject.toml:\n%s", got)
	}
	wantTS := "// Code generated by scripts/sdk-version.sh. DO NOT EDIT.\nexport const VERSION = \"0.1.0-dev\";\n"
	if got := readFile(t, filepath.Join(ts, "src", "version.ts")); got != wantTS {
		t.Errorf("version.ts: %q", got)
	}
	wantVersionPy := "# Code generated by scripts/sdk-version.sh. DO NOT EDIT.\n__version__ = \"0.1.0.dev0\"\n"
	if got := readFile(t, filepath.Join(py, "src", "sandpit_sdk", "_version.py")); got != wantVersionPy {
		t.Errorf("_version.py: %q", got)
	}

	// A release version for the packages, and a check of that version.
	if out, code := runVersion(t, root, "v1.2.0-rc.1"); code != 0 {
		t.Fatalf("write 1.2.0-rc.1: exit %d, %q", code, out)
	}
	if out, code := runVersion(t, root, "--check", "1.2.0-rc.1"); code != 0 {
		t.Errorf("--check 1.2.0-rc.1: exit %d, %q", code, out)
	}
	if got := readFile(t, filepath.Join(py, "pyproject.toml")); !strings.Contains(got, `version = "1.2.0rc1"`) || !strings.Contains(got, `version = "not-this-one"`) {
		t.Errorf("pyproject.toml:\n%s", got)
	}
	// The committed version of the Go code no longer agrees.
	out, code := runVersion(t, root, "--check")
	if code != 1 || !strings.Contains(out, `package-lock.json (packages "") has the version "1.2.0-rc.1"; it must be "0.1.0-dev"`) ||
		!strings.Contains(out, `pyproject.toml has the version "1.2.0rc1"; it must be "0.1.0.dev0"`) {
		t.Errorf("--check after a release write: exit %d, %q", code, out)
	}
	if strings.Contains(readFile(t, filepath.Join(ts, "package-lock.json")), `"version": "1.2.0-rc.1",
      "license": "MIT"`) {
		t.Errorf("the script changed the version of a dependency")
	}
}

func TestSDKVersionDynamicPythonVersion(t *testing.T) {
	root := versionTree(t, "0.1.0-dev")
	py := filepath.Join(root, "sdk", "python")
	text := "[project]\nname = \"sandpit-sdk\"\ndynamic = [\"version\"]\n"
	writeFile(t, filepath.Join(py, "pyproject.toml"), text)
	if out, code := runVersion(t, root, "0.1.0-dev"); code != 0 {
		t.Fatalf("write: exit %d, %q", code, out)
	}
	if got := readFile(t, filepath.Join(py, "pyproject.toml")); got != text {
		t.Errorf("pyproject.toml changed:\n%s", got)
	}
	if out, code := runVersion(t, root, "--check"); code != 0 {
		t.Errorf("--check: exit %d, %q", code, out)
	}
}

func TestSDKVersionBadPackageFile(t *testing.T) {
	root := versionTree(t, "0.1.0-dev")
	path := filepath.Join(root, "sdk", "typescript", "package.json")
	text := "{\"name\": \"sandpit-sdk\", \"version\": \"0.0.1\"}\n"
	writeFile(t, path, text)
	if out, code := runVersion(t, root, "1.0.0"); code != 1 || !strings.Contains(out, "has no version in the expected place") {
		t.Errorf("write: exit %d, %q", code, out)
	}
	if got := readFile(t, path); got != text {
		t.Errorf("the script changed the file: %q", got)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the script left a temporary file: %v", entries)
	}
}
