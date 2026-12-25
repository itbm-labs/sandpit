package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const envArgsFile = `version: 1
args:
  node: "22"
sandboxes:
  web:
    agent: claude
    name: web-dev
    env: {REGION: "${args.region}"}
    setup: ["nvm install ${args.node}", "npm ci"]
`

func TestEnvUpArgsAndSetup(t *testing.T) {
	h, rec := envHarness(t, strings.Replace(envArgsFile, `node: "22"`, "node: \"22\"\n  region:", 1))
	h.mustRun(exitSandpit, "env", "up", "--yes")
	if !strings.Contains(h.errs(), "give it with --arg region=VALUE") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	rec.fail["sh -c npm ci"] = 2
	h.mustRun(1, "env", "up", "--yes", "--arg", "region=eu", "--arg", "node=24")
	if !strings.Contains(h.errs(), "Arguments: node=\"24\", region=\"eu\"") || !strings.Contains(h.errs(), "it continues with this line") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	rec.fail = map[string]int{}
	h.mustRun(0, "env", "up", "--yes", "--arg", "region=eu", "--arg", "node=24")
	if got := rec.list(); !slices.Equal(got, []string{"sh -c nvm install 24", "sh -c npm ci", "sh -c npm ci"}) {
		t.Errorf("commands %q", got)
	}
	h.mustRun(0, "env", "up", "--yes", "--setup", "--arg", "region=eu", "--arg", "node=24")
	if got := rec.list(); len(got) != 5 {
		t.Errorf("commands with --setup %q", got)
	}

	// exec, logs and down need no values of the arguments.
	h.mustRun(0, "env", "exec", "web", "--", "git", "status")
	if got := rec.list(); got[len(got)-1] != "git status" {
		t.Errorf("commands %q", got)
	}
	h.mustRun(0, "env", "logs", "web", "--tail", "5")
	h.mustRun(0, "env", "down", "--rm", "--yes")
	h.mustRun(exitSandpit, "env", "exec", "web", "true")
	if !strings.Contains(h.errs(), "the entry web of") || !strings.Contains(h.errs(), "Run: sandpit env up web") {
		t.Errorf("stderr:\n%s", h.errs())
	}
	h.mustRun(exitSandpit, "env", "up", "--arg", "region")
	if !strings.Contains(h.errs(), "use NAME=VALUE") {
		t.Errorf("stderr:\n%s", h.errs())
	}
}

func TestEnvUpLocalFile(t *testing.T) {
	h, _ := envHarness(t, envFile)
	if err := os.WriteFile(filepath.Join(h.wd, "sandpit.local.yaml"), []byte("sandboxes: {web: {env: {MINE: yes-mine}}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "env", "up", "--dry-run")
	if !strings.Contains(h.out(), "sandpit.yaml with sandpit.local.yaml") || !strings.Contains(h.out(), `sets the variable MINE to "yes-mine"`) {
		t.Errorf("plan:\n%s", h.out())
	}
	h.mustRun(0, "env", "up", "--dry-run", "--no-local")
	if strings.Contains(h.out(), "MINE") {
		t.Errorf("plan with --no-local:\n%s", h.out())
	}
	h.mustRun(0, "env", "up", "--dry-run", "--format", "json")
	if !strings.Contains(h.out(), `"local_file": "`) || strings.Contains(h.out(), `\u003e`) {
		t.Errorf("JSON:\n%s", h.out())
	}
}
