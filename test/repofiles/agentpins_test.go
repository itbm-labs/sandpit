package repofiles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRaiseAgentPins(t *testing.T) {
	const dockerfile = "ARG BASE=x\nARG CODEX_VERSION=0.99.0\nARG CODEX_INTEGRITY=old\n"
	run := func(t *testing.T, template, text string) (code int, out, errOut, now, made string) {
		dir := releaseRepo(t, map[string]string{"templates/codex/Dockerfile": dockerfile})
		tools, versions := t.TempDir(), t.TempDir()
		for name, text := range map[string]string{
			filepath.Join(tools, "make"):      "#!/bin/sh\necho \"$*\" | tee \"$0.args\"\n",
			filepath.Join(versions, template): text,
		} {
			if err := os.WriteFile(name, []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("MAKE", filepath.Join(tools, "make"))
		code, out, errOut = script(t, dir, "raise-agent-pins.sh", versions)
		b, err := os.ReadFile(filepath.Join(dir, "templates", "codex", "Dockerfile"))
		if err != nil {
			t.Fatal(err)
		}
		args, _ := os.ReadFile(filepath.Join(tools, "make.args"))
		return code, out, errOut, string(b), string(args)
	}
	t.Run("newer", func(t *testing.T) {
		code, out, errOut, now, made := run(t, "codex", "CODEX_VERSION=0.180.0\n")
		if code != 0 || now != strings.Replace(dockerfile, "0.99.0", "0.180.0", 1) || made != "agent-pins AGENTS=codex\n" {
			t.Errorf("exit %d, make %q, Dockerfile:\n%s\n%s", code, made, now, errOut)
		}
		if !strings.Contains(out, "| `codex` | 0.99.0 | 0.180.0 |") || strings.Contains(out, "AGENTS=") {
			t.Errorf("the text of the pull request is:\n%s", out)
		}
	})
	t.Run("not newer", func(t *testing.T) {
		for _, v := range []string{"0.99.0", "0.98.1"} {
			if code, out, _, now, made := run(t, "codex", "CODEX_VERSION="+v+"\n"); code != 0 || out != "" || now != dockerfile || made != "" {
				t.Errorf("%s: exit %d, output %q, make %q, Dockerfile:\n%s", v, code, out, made, now)
			}
		}
	})
	t.Run("bad values", func(t *testing.T) {
		for _, c := range [][2]string{
			{"codex", "CODEX_VERSION=1.0/e;x\n"}, {"codex", "CODEX_VERSION=\n"}, {"codex", "OTHER_VERSION=1.0\n"},
			{"codex", ".*=1.0\n"}, {"other", "CODEX_VERSION=1.0\n"},
		} {
			if code, out, _, now, _ := run(t, c[0], c[1]); code != 1 || out != "" || now != dockerfile {
				t.Errorf("%q: exit %d, output %q, Dockerfile:\n%s", c, code, out, now)
			}
		}
	})
}
