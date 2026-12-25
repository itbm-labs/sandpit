package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestDesktopCommand runs the commands that the New sandbox dialog of the
// desktop app shows (desktop/frontend/src/screens/sandboxes/command.ts).
// Each command must send the same request as the dialog. The tests of the
// app read the same file.
func TestDesktopCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the commands of the file are for a POSIX shell")
	}
	file, err := os.ReadFile(filepath.Join("testdata", "desktop-create.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	home := h.wd
	type testCase struct {
		Name     string             `json:"name"`
		Network  string             `json:"network"`
		Request  api.SandboxCreate  `json:"request"`
		Commands []string           `json:"commands"`
		Sent     *api.SandboxCreate `json:"sent"`
	}
	var cases []testCase
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(file), "/home/dev", home)), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("the file has no cases")
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			h := newHarness(t)
			h.env["HOME"] = home
			want := tc.Request
			if tc.Sent != nil {
				want = *tc.Sent
			}
			if want.Workspace != nil {
				if err := os.MkdirAll(*want.Workspace, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range tc.Commands {
				args := shellArgs(t, home, c)
				if code := h.run(args...); code != 0 {
					t.Fatalf("%s: exit code %d\n%s", c, code, h.errs())
				}
			}
			var got api.SandboxCreate
			h.body("POST", "/v1/sandboxes", &got)
			if got.Mode == nil {
				// The daemon uses the mode direct.
				m := api.Direct
				got.Mode = &m
			}
			if g, w := jsonText(t, got), jsonText(t, want); g != w {
				t.Errorf("request:\n got %s\nwant %s", g, w)
			}
			rules := h.srv.RequestsTo("POST", "/v1/policy/rules")
			if tc.Network == "" {
				if len(rules) != 0 {
					t.Errorf("%d rules, want none", len(rules))
				}
				return
			}
			var rule api.PolicyRuleCreate
			h.body("POST", "/v1/policy/rules", &rule)
			name := ""
			if want.Name != nil {
				name = *want.Name
			}
			decision := api.RuleDecision(strings.TrimSuffix(tc.Network, "-all"))
			if rule.Sandbox == nil || *rule.Sandbox != name || rule.Decision != decision || rule.Kind != api.Network || strings.Join(rule.Hosts, " ") != "**" {
				t.Errorf("rule %s, want %s network ** for %s", jsonText(t, rule), decision, name)
			}
		})
	}
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// shellArgs returns the arguments that a shell gives to sandpit for a
// command line.
func shellArgs(t *testing.T, home, line string) []string {
	t.Helper()
	cmd := exec.Command("sh", "-c", `sandpit() { printf '%s\0' "$@"; }`+"\n"+line)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	args := strings.Split(string(out), "\x00")
	return args[:len(args)-1]
}
