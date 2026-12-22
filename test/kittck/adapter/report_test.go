package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tcksandbox "github.com/docker/sandbox-kit-spec/v3/tck/sandbox"
)

const testReport = `{
  "tool": "kit-tck",
  "version": "v3.0.0-m.14",
  "suite": "runtime",
  "target": "adapter",
  "conforms": false,
  "results": [{
    "conforms": false,
    "summary": {"checks": 5, "failed": 2, "warned": 1, "skipped": 1, "passed": 1},
    "findings": [
      {"severity": "fail", "check": "docker-auth@1/route", "requirement": "docker-auth@1/route", "detail": "no route\u001b[2J"},
      {"severity": "fail", "check": "volume@1/kept", "requirement": "volume@1/kept", "detail": "lost"},
      {"severity": "warn", "check": "sbx@1/x", "requirement": "sbx@1/x", "detail": "slow"},
      {"severity": "skip", "check": "gpu@1/y", "requirement": "gpu@1/y", "detail": "not claimed"}
    ],
    "passed": ["sbx@1/z"]
  }]
}`

func TestJudge(t *testing.T) {
	rep, err := parseReport([]byte(testReport))
	if err != nil {
		t.Fatal(err)
	}
	waivers, err := parseWaivers([]byte("# environment\ndocker-auth@1/*  # no routes\nnot-used@1/x\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := judge(rep, waivers, &out); code != exitFailed {
		t.Fatalf("exit %d", code)
	}
	text := out.String()
	for _, want := range []string{
		"5 checks, 1 passed, 2 failed (1 waived), 1 warned, 1 skipped",
		"note: no failure matches the waiver not-used@1/x",
		"FAIL volume@1/kept (volume@1/kept): lost",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output has no %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "docker-auth@1/route (") || strings.Contains(text, "\x1b") {
		t.Errorf("output:\n%s", text)
	}
	waivers, _ = parseWaivers([]byte("docker-auth@1/route\nvolume@1/kept\n"))
	out.Reset()
	if code := judge(rep, waivers, &out); code != exitOK {
		t.Fatalf("exit %d with all failures waived:\n%s", code, out.String())
	}
	out.Reset()
	if code := judge(&tckReport{Tool: "kit-tck"}, nil, &out); code != exitFailed {
		t.Fatalf("a report with no checks exits with %d", code)
	}
}

func TestParseWaiversRefuses(t *testing.T) {
	for _, in := range []string{"a\tb\n", "a  b\n", "*\n", "a*b\n", "a**\n", "x\x1b[2J\n"} {
		if _, err := parseWaivers([]byte(in)); err == nil {
			t.Errorf("parseWaivers(%q) takes it", in)
		}
	}
}

// A check name of the suite can have a space.
func TestParseWaiversSpace(t *testing.T) {
	waivers, err := parseWaivers([]byte("SPEC-v3 §7.1.2/exact-version # reason\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(waivers) != 1 || !waivers[0].matches("SPEC-v3 §7.1.2/exact-version", "") ||
		waivers[0].matches("SPEC-v3 §6/env-expanded", "SPEC-v3 §6/env-expanded") {
		t.Fatalf("waivers %+v", waivers)
	}
}

func TestParseReportRefuses(t *testing.T) {
	for _, in := range []string{"", "[]", `{"tool":"other"}`, "{"} {
		if _, err := parseReport([]byte(in)); err == nil {
			t.Errorf("parseReport(%q) takes it", in)
		}
	}
}

func TestCheckReportVerb(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.json")
	waivers := filepath.Join(dir, "waivers.txt")
	if err := os.WriteFile(report, []byte(testReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(waivers, []byte("docker-auth@1/route\nvolume@1/*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	getenv := func(string) string { return "" }
	if code := run(t.Context(), []string{"check-report", "--waivers", waivers, report}, &stdout, &stderr, getenv, nil); code != exitOK {
		t.Fatalf("exit %d: %s %s", code, stdout.String(), stderr.String())
	}
	if code := run(t.Context(), []string{"check-report", report}, &stdout, &stderr, getenv, nil); code != exitFailed {
		t.Fatalf("exit %d with no waivers", code)
	}
	if code := run(t.Context(), []string{"check-report", dir}, &stdout, &stderr, getenv, nil); code != exitFailed {
		t.Fatalf("exit %d for a folder", code)
	}
	if _, err := readLimited(report, 10); err == nil {
		t.Fatal("readLimited takes a file that is too large")
	}
}

// TestShippedWaivers checks that waivers.txt and waivers-rootless.txt
// parse and that each waiver names a check of the pinned runtime suite.
func TestShippedWaivers(t *testing.T) {
	reqs := tcksandbox.Requirements()
	for _, file := range []string{"waivers.txt", "waivers-rootless.txt"} {
		waivers, err := readWaivers(file)
		if err != nil {
			t.Fatal(err)
		}
		if len(waivers) == 0 {
			t.Fatalf("%s has no waiver", file)
		}
		for _, w := range waivers {
			if !slices.ContainsFunc(reqs, func(r string) bool { return w.matches(r, r) }) {
				t.Errorf("%s: the waiver %q names no check of the suite", file, w.pattern)
			}
		}
	}
}
