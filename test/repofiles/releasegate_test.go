package repofiles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGH writes a program gh into a new folder at the start of PATH. It
// answers a comparison with the file compare, and a list of the workflow runs
// with the file runs. The answers have the form that --jq gives. When the file
// runs.next exists, the second list is its content. A list with the text
// "error" makes gh fail. The last job of the run 9 passed, the one of the run
// 10 failed, and the run 11 has no last job.
func fakeGH(t *testing.T, compare, runs, next string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("compare", compare+"\n", 0o644)
	write("runs", strings.ReplaceAll(runs, " ", "\t"), 0o644)
	if next != "" {
		write("runs.next", strings.ReplaceAll(next, " ", "\t"), 0o644)
	}
	write("gh", `#!/bin/sh
dir=$(dirname "$0")
case "$*" in
*/compare/main...abc123*) cat "$dir/compare" ;;
*head_sha=abc123*branch=main*event=push*)
	list=$(cat "$dir/runs")
	[ ! -f "$dir/runs.next" ] || mv "$dir/runs.next" "$dir/runs"
	[ "$list" != error ] || { echo "gh: HTTP 502" >&2; exit 1; }
	printf '%s\n' "$list"
	;;
*/actions/runs/9/jobs*) printf 'Round 1 / Tests (1.4)\tcancelled\nEnd-to-end tests (vz)\tsuccess\n' ;;
*/actions/runs/10/jobs*) printf 'Round 1 / Tests (1.4)\tcancelled\nEnd-to-end tests (vz)\tfailure\n' ;;
*/actions/runs/11/jobs*) printf 'Round 1 / Tests (1.4)\tcancelled\n' ;;
*) echo "gh: unexpected arguments: $*" >&2; exit 1 ;;
esac
`, 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITHUB_REPOSITORY", "itbm-labs/sandpit")
	t.Setenv("RELEASE_GATE_POLL", "0")
}

func TestReleaseGate(t *testing.T) {
	const green = "7 ci.yml completed success https://x/7\n8 desktop.yml completed success https://x/8\n"
	type gateTest struct {
		name                string
		compare, runs, next string
		args                []string
		code                int
		want                string
	}
	tests := []gateTest{
		{name: "green", compare: "identical", runs: green, want: "are green"},
		{name: "an older commit of main", compare: "behind", runs: green, want: "are green"},
		{name: "not on main", compare: "diverged", runs: green, code: 1, want: "not on the branch main"},
		{name: "newer than main", compare: "ahead", runs: green, code: 1, want: "not on the branch main"},
		{name: "red", compare: "identical", runs: green + "9 security.yml completed failure https://x/9\n", code: 1, want: "security.yml: failure, https://x/9"},
		{name: "cancelled", compare: "identical", runs: "7 ci.yml completed cancelled https://x/7\n", code: 1, want: "ci.yml: cancelled"},
		{name: "the newest run counts", compare: "identical", runs: "6 ci.yml completed failure https://x/6\n10 ci.yml completed success https://x/10\n", want: "are green"},
		{name: "wait", compare: "identical", runs: "7 ci.yml in_progress - https://x/7\n", next: green, want: "wait for ci.yml"},
		{name: "wait for the first run", compare: "identical", runs: "", next: green, want: "wait for ci.yml"},
		{name: "wait, then red", compare: "identical", runs: "7 ci.yml queued - https://x/7\n", next: "7 ci.yml completed failure https://x/7\n", code: 1, want: "ci.yml: failure"},
		{name: "too long", compare: "identical", runs: "7 ci.yml queued - https://x/7\n", args: []string{"-t", "0"}, code: 1, want: "after 0 minutes"},
		{name: "no run of ci.yml", compare: "identical", runs: "8 desktop.yml completed success https://x/8\n", args: []string{"-t", "0"}, code: 1, want: "ci.yml"},
		{name: "one failed request", compare: "identical", runs: "error", next: green, want: "wait for the-answer-of-GitHub"},
		{name: "failed requests", compare: "identical", runs: "error", code: 1, want: "cannot read the workflow runs"},
		{name: "optional and red", compare: "identical", runs: green + "9 e2e-vz.yml completed failure https://x/9\n", args: []string{"-o", "e2e-vz.yml"}, want: "::warning title=e2e-vz.yml"},
		{name: "optional and running", compare: "identical", runs: green + "9 e2e-vz.yml in_progress - https://x/9\n", args: []string{"-o", "e2e-vz.yml"}, want: "::warning title=e2e-vz.yml"},
	}
	const mac = " e2e-vz.yml completed cancelled https://x/actions/runs/"
	tests = append(tests, []gateTest{
		{name: "a Mac stopped", compare: "identical", runs: green + "9" + mac + "9\n", want: "are green"},
		{name: "a Mac stopped, and a test failed", compare: "identical", runs: green + "10" + mac + "10\n", code: 1, want: "e2e-vz.yml: cancelled"},
		{name: "a person cancelled the Mac tests", compare: "identical", runs: green + "11" + mac + "11\n", code: 1, want: "e2e-vz.yml: cancelled"},
		{name: "no answer on the Mac tests", compare: "identical", runs: green + "12" + mac + "12\n", code: 1, want: "e2e-vz.yml: cancelled"},
		{name: "optional, and a test failed", compare: "identical", runs: green + "10" + mac + "10\n", args: []string{"-o", "e2e-vz.yml"}, want: "::warning title=e2e-vz.yml"},
	}...)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeGH(t, tt.compare, tt.runs, tt.next)
			code, out, errOut := script(t, t.TempDir(), "release-gate.sh", append(tt.args, "abc123")...)
			if code != tt.code || !strings.Contains(out+errOut, tt.want) {
				t.Errorf("exit %d, want %d and the text %q\n%s%s", code, tt.code, tt.want, out, errOut)
			}
		})
	}
	fakeGH(t, "identical", green+"9"+mac+"9\n", "")
	if code, out, _ := script(t, t.TempDir(), "release-gate.sh", "-o", "e2e-vz.yml", "abc123"); code != 0 || strings.Contains(out, "warning") {
		t.Errorf("optional, and a Mac stopped: exit %d\n%s", code, out)
	}
	for _, args := range [][]string{nil, {"not-a-commit"}, {"-t", "x", "abc123"}} {
		if code, _, _ := script(t, t.TempDir(), "release-gate.sh", args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
