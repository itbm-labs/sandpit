package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// setupHost is a computer for the tests of setup: a Linux server with
// systemd, no daemon and no problem.
type setupHost struct {
	*harness
	host *fakeHost
	svc  *lingerFake
	// daemon changes each new fake daemon.
	daemon func(*clienttest.Server)
	// ran are the commands that setup ran in the terminal.
	ran []string
	// term answers these commands.
	term func(line string) error
}

// Start makes the fake daemon of the service.
func (s *setupHost) Start(ctx context.Context) error {
	if err := s.svc.installFake.Start(ctx); err != nil {
		return err
	}
	srv := s.svc.srv
	srv.Lock()
	defer srv.Unlock()
	srv.Info.Version = version.Version
	srv.Templates = nil
	srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionAllow}
	srv.ExecFunc = func(x *clienttest.ExecIO) int {
		_, _ = io.WriteString(x.Stdout, "ok\n")
		return 0
	}
	if s.daemon != nil {
		s.daemon(srv)
	}
	return nil
}

// setupManager is the lingerFake of a setupHost with its own Start.
type setupManager struct {
	*lingerFake
	s *setupHost
}

func (m setupManager) Start(ctx context.Context) error { return m.s.Start(ctx) }

func newSetupHost(t *testing.T) *setupHost {
	t.Helper()
	h, f := installHarness(t, service.KindSystemd)
	s := &setupHost{harness: h, svc: f, host: newFakeHost(t)}
	useManager(t, setupManager{f, s}, f.fakeService)
	exe, err := h.probes.executable()
	if err != nil {
		t.Fatal(err)
	}
	s.host.files["/etc/subgid"] = "user:100000:65536\n"
	s.host.files["/proc/sys/kernel/apparmor_restrict_unprivileged_userns"] = "0\n"
	s.host.stats["/usr/bin/sudo"] = true
	delete(s.host.stats, "/dev/kvm")
	h.probes = s.host.probes(t)
	h.probes.goos = "linux"
	h.probes.executable = func() (string, error) { return exe, nil }
	// This sandpit is in PATH.
	look := h.probes.lookPath
	h.probes.lookPath = func(n string) (string, error) {
		if n == programName {
			return exe, nil
		}
		return look(n)
	}
	s.host.stats[bashCompletion[0]] = true
	h.probes.stat = osStatFirst(h.probes.stat)
	h.probes.terminal = func(_ context.Context, argv []string, _ io.Reader, _ io.Writer) error {
		line := shellQuote(argv)
		s.ran = append(s.ran, line)
		if s.term != nil {
			return s.term(line)
		}
		return nil
	}
	h.env["SHELL"] = "/bin/bash"
	return s
}

// answers makes stdin a terminal with these answer lines.
func (s *setupHost) answers(lines ...string) {
	s.harness.term.isTerm = true
	s.stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
}

// has checks that stderr has the texts, in this order.
func (s *setupHost) has(texts ...string) {
	s.t.Helper()
	rest := s.errs()
	for _, x := range texts {
		_, after, ok := strings.Cut(rest, x)
		if !ok {
			s.t.Fatalf("no %q (in this order) in:\n%s", x, s.errs())
		}
		rest = after
	}
}

func (s *setupHost) hasNot(texts ...string) {
	s.t.Helper()
	for _, x := range texts {
		if strings.Contains(s.errs(), x) {
			s.t.Errorf("%q is in:\n%s", x, s.errs())
		}
	}
}

// TestSetupFirstRun answers each question of a new user.
func TestSetupFirstRun(t *testing.T) {
	s := newSetupHost(t)
	s.env["ANTHROPIC_API_KEY"] = "sk-ant-test-value"
	s.answers("", "", "2", "", "1", "n", "")
	s.mustRun(0, "setup")
	s.has(
		"Start it at each login, as a systemd user service? [Y/n]",
		"ok    service: the daemon runs as a systemd user service",
		"ok    sandboxes: the backend gvisor works",
		"Keep them running? [Y/n]",
		"ok    linger:",
		"Which hosts can the sandboxes open?",
		"1) balanced   Allow model APIs,", "2) deny-all ", "3) allow-all",
		"ok    preset: deny-all",
		"Import anthropic from the variable ANTHROPIC_API_KEY? [Y/n]",
		"ok    credentials: the secret store has anthropic",
		"Which agent do you want to prepare?", "1) claude ", "Number [1]:",
		"ok    agent: claude, with the secret anthropic",
		"Prepare the template of claude now?",
		"skip  template: the first run of claude prepares its template",
		"Complete the sandpit commands with the Tab key in bash?",
		"ok    completion: on in bash",
		"Starting a test sandbox from the small image alpine:3.22...",
		"ok    test: a sandbox started and ran a command",
		"Ready. To start, run this command in the folder of your project:",
	)
	if s.out() != "sandpit run claude\n" {
		t.Errorf("stdout: %q", s.out())
	}
	noValue(t, s.harness, "test-value")
	srv := s.svc.srv
	if !s.svc.on || srv.Policy.Default != api.DenyAll || srv.SecretValues["global/anthropic"] != "sk-ant-test-value" {
		t.Errorf("linger %v, preset %s", s.svc.on, srv.Policy.Default)
	}
	if len(srv.Sandboxes) != 0 {
		t.Error("the test sandbox is still there")
	}
	if b, err := os.ReadFile(filepath.Join(s.env["HOME"], ".local/share/bash-completion/completions/sandpit")); err != nil || !strings.Contains(string(b), "__start_sandpit") {
		t.Errorf("completion: %v", err)
	}
	if len(s.ran) != 0 {
		t.Errorf("ran %q", s.ran)
	}
}

// TestSetupSecondRun checks that a second setup asks nothing about the
// finished steps.
func TestSetupSecondRun(t *testing.T) {
	s := newSetupHost(t)
	templates := s.srv.Templates
	s.daemon = func(srv *clienttest.Server) {
		srv.Templates = templates
		srv.Secrets["global/openai"] = api.Secret{Scope: "global", Name: "openai", Kind: api.SecretKindService}
	}
	s.mustRun(0, "setup", "--yes", "--preset", "balanced")
	s.file("config/policy.yaml", "default: balanced\n")
	calls := len(s.svc.calls)
	s.answers()
	s.mustRun(0, "setup")
	s.hasNot("?", "todo", "fail")
	s.has("ok    service:", "ok    sandboxes:", "ok    linger:", "ok    preset: balanced", "ok    credentials: the secret store has openai",
		"ok    agent: codex, with the secret openai", "ok    template: the template of codex is ready", "ok    completion: on in bash", "ok    test:", "Ready.")
	if got := s.svc.calls[calls:]; !slices.Equal(got, []string{"install"}) {
		t.Errorf("service calls %q", got)
	}
	if n := strings.Count(s.errs(), "\n"); n > 20 {
		t.Errorf("the second setup prints %d lines:\n%s", n, s.errs())
	}
}

func TestSetupScript(t *testing.T) {
	s := newSetupHost(t)
	s.env["ANTHROPIC_API_KEY"] = "sk-ant-test-value"
	s.env["GH_TOKEN"] = "ghp_testvalue"
	templates := s.srv.Templates
	s.daemon = func(srv *clienttest.Server) { srv.Templates = templates }

	// With no terminal and no flag, setup changes only the service.
	s.mustRun(0, "setup")
	s.has("Setup has no terminal, so it asks nothing.", "ok    service: the daemon runs as a systemd user service", "skip  linger:", "ok    preset: balanced, the default",
		"skip  credentials: Not imported: anthropic, github. To import: sandpit secret import anthropic github", "skip  completion: off")
	s.hasNot("[Y/n]", "[y/N]", "Number")
	if s.svc.on || s.svc.srv.SecretValues["global/anthropic"] != "" || len(s.svc.srv.RequestsTo("PUT", "/v1/policy")) != 0 {
		t.Error("setup changed something with no flag")
	}

	s.mustRun(0, "setup", "--no-input", "--agent", "claude", "--preset", "deny-all")
	s.has("ok    preset: deny-all", "todo  agent: claude has no credential", "ok    template:", "Still to do:", "agent: Run: sandpit secret login anthropic", "Next, run these commands")
	if s.out() != "sandpit secret login anthropic\nsandpit run claude\n" {
		t.Errorf("stdout: %q", s.out())
	}

	// --yes takes the default answers. The GitHub token needs --import.
	s.mustRun(0, "setup", "--yes")
	s.has("ok    linger:", "ok    preset: deny-all", "Not imported: github", "ok    agent: claude, with the secret anthropic", "ok    completion: on in bash")
	if s.svc.srv.SecretValues["global/github"] != "" {
		t.Error("--yes imported the GitHub token")
	}
	s.mustRun(0, "setup", "--no-input", "--import", "--skip", "completion,test,agent", "--format", "json")
	noValue(t, s.harness, "test")
	var res setupResult
	if err := json.Unmarshal([]byte(s.out()), &res); err != nil {
		t.Fatalf("%v: %s", err, s.out())
	}
	var names []string
	for _, st := range res.Steps {
		names = append(names, st.Name+" "+st.Status)
	}
	if want := "service ok,sandboxes ok,linger ok,preset ok,credentials ok"; !res.Ready || strings.Join(names, ",") != want || !slices.Equal(res.Next, []string{"sandpit run shell"}) {
		t.Errorf("json: %+v", res)
	}
	if s.svc.srv.SecretValues["global/github"] != "ghp_testvalue" {
		t.Error("--import did not import the GitHub token")
	}

	for _, args := range [][]string{{"--yes", "--no-input"}, {"--agent", "shell"}, {"--agent", "nope"}, {"--preset", "x"}, {"--skip", "x"}, {"claude"}} {
		if code := s.run(append([]string{"setup"}, args...)...); code != 125 {
			t.Errorf("setup %q: exit %d, %q", args, code, s.errs())
		}
	}
}

// TestSetupHostProblems checks the commands that correct the host.
func TestSetupHostProblems(t *testing.T) {
	const cmd = "sudo usermod --add-subuids 165536-231071 --add-subgids 165536-231071 user"
	works := false
	setup := func(t *testing.T) *setupHost {
		s := newSetupHost(t)
		works = false
		s.host.files["/etc/subuid"], s.host.files["/etc/subgid"] = "other:100000:65536\n", ""
		s.daemon = func(srv *clienttest.Server) {
			if !works {
				srv.Info.Backends = []api.BackendInfo{{Name: "gvisor", Reason: ptr("/etc/subuid has no subordinate IDs for user")}}
			}
		}
		s.term = func(string) error { works = true; return nil }
		return s
	}
	t.Run("no", func(t *testing.T) {
		s := setup(t)
		s.answers("", "")
		if code := s.run("setup"); code != 1 {
			t.Errorf("exit %d", code)
		}
		// Enter does not run a command with sudo.
		s.has("Your user has no range of 65536 subordinate IDs", "This command corrects it:\n  "+cmd+"\n", "Run it now? It can ask for your password. [y/N]",
			"todo  subids:", "fail  sandboxes: this computer cannot run a sandbox yet. gvisor: not available: /etc/subuid has no", "Still to do:", "subids: Run: "+cmd, "sandpit doctor")
		if len(s.ran) != 0 || s.out() != "sandpit setup\n" {
			t.Errorf("ran %q, stdout %q", s.ran, s.out())
		}
	})
	t.Run("yes", func(t *testing.T) {
		s := setup(t)
		s.answers("y", "")
		s.mustRun(0, "setup", "--skip", "linger,preset,credentials,agent,completion,test")
		s.has("ok    subids: corrected", "ok    sandboxes: the backend gvisor works")
		if !slices.Equal(s.ran, []string{cmd}) {
			t.Errorf("ran %q", s.ran)
		}
	})
	t.Run("--yes", func(t *testing.T) {
		s := setup(t)
		if code := s.run("setup", "--yes"); code != 1 || len(s.ran) != 0 {
			t.Errorf("exit %d, ran %q", code, s.ran)
		}
	})
	t.Run("--fix", func(t *testing.T) {
		s := setup(t)
		s.mustRun(0, "setup", "--no-input", "--fix")
		s.has("Running: sudo usermod", "ok    subids: corrected")
		if want := strings.Replace(cmd, "sudo", "sudo -n", 1); !slices.Equal(s.ran, []string{want}) {
			t.Errorf("ran %q", s.ran)
		}
	})
	t.Run("the command fails", func(t *testing.T) {
		s := setup(t)
		s.term = func(string) error { return errors.New("exit status 1") }
		if code := s.run("setup", "--fix"); code != 1 {
			t.Errorf("exit %d", code)
		}
		s.has("fail  subids: the command failed (exit status 1): "+cmd, "subids: If usermod does not know your user")
	})
	t.Run("no sudo", func(t *testing.T) {
		s := setup(t)
		delete(s.host.stats, "/usr/bin/sudo")
		if code := s.run("setup", "--fix"); code != 1 || len(s.ran) != 0 {
			t.Errorf("exit %d, ran %q", code, s.ran)
		}
		s.has("subids: Run as root: usermod --add-subuids")
	})
	t.Run("a correction after the start of the daemon", func(t *testing.T) {
		// KVM looks good before the daemon runs, but its backend does not
		// work. gVisor then needs the subordinate IDs, and the daemon must
		// start again.
		s := setup(t)
		s.host.stats["/dev/kvm"] = true
		s.mustRun(0, "setup", "--fix")
		s.has("ok    service:", "ok    subids: corrected", "The daemon is stopped.", "ok    sandboxes: the backend gvisor works")
		if got := strings.Join(s.svc.calls, ","); got != "install,start,stop,start" {
			t.Errorf("service calls %q", got)
		}
	})
}

// TestSetupDenyAll checks that setup names the hosts that the first run needs
// when the policy blocks them.
func TestSetupDenyAll(t *testing.T) {
	const allow = "sandpit policy allow network auth.docker.io:443 production.cloudflare.docker.com:443 production.cloudfront.docker.com:443 registry.npmjs.org:443"
	s := newSetupHost(t)
	templates := s.srv.Templates
	s.env["ANTHROPIC_API_KEY"] = "sk-ant-test-value"
	s.daemon = func(srv *clienttest.Server) {
		// The fake then allows only the hosts of the rules.
		srv.CheckResult = nil
		srv.Rules = []api.PolicyRule{{Id: "r1", Decision: api.RuleDecisionAllow, Hosts: []string{"registry-1.docker.io"}}}
	}
	s.answers("", "", "deny-all", "", "claude", "n")
	s.mustRun(0, "setup")
	s.has("2) deny-all   Allow only the hosts that a rule allows. Each agent has rules for its model", "ok    preset: deny-all", "ok    agent: claude, with the secret anthropic",
		"todo  template: the network policy blocks the hosts that the build of the template of claude needs: auth.docker.io:443, ",
		"Still to do:", "  template: Run: "+allow+". The first run of claude then builds the template.", "Next, run these commands")
	s.hasNot("Prepare the template")
	if s.out() != allow+"\nsandpit run claude\n" {
		t.Errorf("stdout: %q", s.out())
	}
	// The commands do not depend on the step of the template.
	s.answers()
	s.mustRun(0, "setup", "--yes", "--agent", "claude", "--skip", "template,test")
	if s.out() != allow+"\nsandpit run claude\n" {
		t.Errorf("--skip template: stdout %q", s.out())
	}
	// The daemon has the template: no host is necessary.
	s.svc.srv.Lock()
	s.svc.srv.Templates = templates
	s.svc.srv.Unlock()
	s.mustRun(0, "setup", "--yes", "--agent", "claude")
	if s.out() != "sandpit run claude\n" {
		t.Errorf("with a template: stdout %q", s.out())
	}

	// With only an AWS key, the agent uses Amazon Bedrock.
	s.svc.srv.Lock()
	delete(s.svc.srv.Secrets, "global/anthropic")
	s.svc.srv.Secrets["global/aws"] = api.Secret{Scope: "global", Name: "aws", Kind: api.SecretKindService}
	s.svc.srv.Unlock()
	s.env["ANTHROPIC_API_KEY"], s.env["AWS_REGION"] = "", "eu-west-1"
	s.mustRun(0, "setup", "--yes", "--agent", "claude")
	s.has("todo  agent: claude has only an AWS key", "agent: Allow the Bedrock host of your region: sandpit policy allow network bedrock-runtime.eu-west-1.amazonaws.com:443")
}

// TestSetupNoRunsc checks that setup installs runsc in a source folder, and
// that a user of another build gets the commands.
func TestSetupNoRunsc(t *testing.T) {
	setup := func(t *testing.T) *setupHost {
		s := newSetupHost(t)
		noRunsc(s.probes, s.host)
		s.daemon = func(srv *clienttest.Server) {
			if !s.host.stats["/usr/bin/runsc"] {
				srv.Info.Backends = []api.BackendInfo{{Name: "gvisor", Reason: ptr(runscpath.ErrNotInstalled.Error())}}
			}
		}
		return s
	}
	s := setup(t)
	if code := s.run("setup", "--yes"); code != 1 {
		t.Errorf("exit %d", code)
	}
	s.has("todo  runsc: gVisor (runsc) is not in PATH", "fail  sandboxes: ", "Still to do:",
		"  runsc: Install gVisor "+runscpath.TestedRelease, "scripts/fetch-runsc.sh -a ")

	s = setup(t)
	src, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(src, "scripts", "fetch-runsc.sh")
	for _, f := range []string{script, filepath.Join(src, "bin", daemonExe())} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.probes.executable = func() (string, error) { return filepath.Join(src, "bin", "sandpit"), nil }
	s.term = func(line string) error {
		if strings.HasPrefix(line, "cp ") {
			s.host.stats["/usr/bin/runsc"] = true
			s.probes.lookPath = func(n string) (string, error) { return "/usr/bin/" + n, nil }
		}
		return nil
	}
	s.answers("y", "")
	s.mustRun(0, "setup", "--skip", "linger,preset,credentials,agent,completion,test")
	s.has("GVisor (runsc) is not in PATH", "The commands download gVisor", "These commands correct it:", "  "+script+" -a ", "Run it now? [y/N]", "ok    runsc: corrected", "ok    sandboxes: the backend gvisor works")
	if len(s.ran) != 3 {
		t.Errorf("ran %q", s.ran)
	}
}

func TestSetupKVM(t *testing.T) {
	s := newSetupHost(t)
	s.host.stats["/dev/kvm"] = true
	s.host.files["/etc/group"] = "kvm:x:109:\n"
	s.probes.openRW = func(string) error { return errors.New("permission denied") }
	s.answers("", "y")
	s.mustRun(0, "setup", "--skip", "linger,preset,credentials,agent,completion,test")
	s.has("ok    sandboxes: the backend gvisor works", "This computer has KVM, but your user cannot use /dev/kvm.", "  sudo usermod -aG kvm user\n", "todo  kvm: corrected, but this session", "kvm: Log out and log in again.")
	if !slices.Equal(s.ran, []string{"sudo usermod -aG kvm user"}) || s.out() != "sandpit run shell\n" {
		t.Errorf("ran %q, stdout %q", s.ran, s.out())
	}
}

// TestSetupNoService checks a computer where the daemon can only run in the
// background.
func TestSetupNoService(t *testing.T) {
	s := newSetupHost(t)
	s.svc.kind = service.KindProcess
	srv, err := clienttest.StartAt(s.svc.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	srv.Info.Version = version.Version
	args := []string{"setup", "--no-input", "--linger", "--skip", "test,agent"}
	s.mustRun(0, args...)
	s.has("ok    service: the daemon runs in the background. It does not start at login: this computer has no per-user service manager", "skip  linger:")
	s.svc.kind = service.KindSystemd
	s.env["SANDPIT_DATA_DIR"] = "/x"
	s.mustRun(0, args...)
	s.has("the service does not get SANDPIT_DATA_DIR")
	s.env["SANDPIT_DATA_DIR"] = ""
	s.mustRun(0, append(args, "--skip", "service")...)
	s.has("ok    service: the daemon runs in the background. To start it at each login: sandpit daemon install.", "skip  linger:")
	s.probes.uid = func() int { return 0 }
	s.mustRun(0, args...)
	s.has("a service is never installed for root")
	if len(s.svc.calls) != 0 {
		t.Errorf("service calls %q", s.svc.calls)
	}
	s.env["SUDO_USER"] = "user"
	if code := s.run(args...); code != 125 || !strings.Contains(s.errs(), "do not run setup with sudo") {
		t.Errorf("sudo: exit %d, %q", code, s.errs())
	}
}

// TestSetupStop checks Ctrl-C and the end of the input at a question.
func TestSetupStop(t *testing.T) {
	s := newSetupHost(t)
	r, w := io.Pipe()
	defer w.Close()
	s.harness.term.isTerm, s.stdin = true, r
	done := make(chan int, 1)
	go func() { done <- s.run("setup") }()
	waitUntil(t, "the question", func() bool { return strings.Contains(s.errs(), "[Y/n]") })
	s.signal(os.Interrupt)
	select {
	case code := <-done:
		if code != 130 || !strings.Contains(s.errs(), "Setup stopped. To go on, run: sandpit setup") || s.out() != "" {
			t.Errorf("exit %d, %q, %q", code, s.errs(), s.out())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Ctrl-C does not stop setup")
	}

	s.stdin = strings.NewReader("y\n")
	if code := s.run("setup"); code != 1 || !strings.Contains(s.errs(), "no answer: EOF") || strings.Contains(s.errs(), "test sandbox") {
		t.Errorf("end of the input: exit %d, %q", code, s.errs())
	}
}

func TestSetupFailedSteps(t *testing.T) {
	s := newSetupHost(t)
	s.daemon = func(srv *clienttest.Server) {
		srv.FailCreate = &api.Error{Code: "internal", Message: "the helper does not start"}
	}
	if code := s.run("setup", "--no-input", "--format", "json"); code != 1 {
		t.Errorf("exit %d", code)
	}
	var res setupResult
	if err := json.Unmarshal([]byte(s.out()), &res); err != nil {
		t.Fatalf("%v: %s", err, s.out())
	}
	last := res.Steps[len(res.Steps)-1]
	if res.Ready || last.Name != "test" || last.Status != "fail" || !strings.Contains(last.Message, "the helper does not start") {
		t.Errorf("json: %+v", res)
	}

	s = newSetupHost(t)
	s.svc.startErr = fmt.Errorf("systemctl --user start sandpitd failed")
	if code := s.run("setup", "--no-input"); code != 1 {
		t.Errorf("exit %d", code)
	}
	s.has("fail  service: ", "systemctl --user start sandpitd failed", "After you correct the problems, run:")
	s.hasNot("sandboxes:", "preset")
}

// TestSetupCredential checks the ways to give the agent a credential.
func TestSetupCredential(t *testing.T) {
	args := []string{"setup", "--skip", "linger,preset,credentials,template,completion,test", "--agent"}
	s := newSetupHost(t)
	s.harness.term.password = "sk-ant-typed-value"
	s.answers("", "key")
	s.mustRun(0, append(args, "claude")...)
	s.has("claude needs a credential for anthropic. The sandbox never sees it.", "1) login  Log in with your account", "2) key ", "3) later ", "Key for anthropic (it does not show;", "ok    agent: claude, with the secret anthropic")
	noValue(t, s.harness, "typed-value")
	if s.svc.srv.SecretValues["global/anthropic"] != "sk-ant-typed-value" {
		t.Error("the key is not set")
	}

	s.harness.term.password = "\n"
	s.answers("2", "")
	s.mustRun(0, append(args, "kiro")...)
	s.has("1) key ", "2) later ", "todo  agent: kiro has no credential", "agent: Run: sandpit secret set kiro")
	s.mustRun(0, append(args, "opencode")...)
	s.has("ok    agent: opencode, with the secret anthropic")
	s.mustRun(0, append(args, "none")...)
	s.has("skip  agent: no agent is selected")
}

// TestSetupPresetOrg checks the preset of an organisation policy.
func TestSetupPresetOrg(t *testing.T) {
	s := newSetupHost(t)
	args := []string{"setup", "--skip", "linger,credentials,agent,completion,test"}
	org := api.OrgPolicy{State: api.OrgPolicyStateActive, MaxPreset: ptr(api.Balanced)}
	s.mustRun(0, args...)
	s.svc.srv.SetOrgPolicy(org)
	s.answers("2")
	s.mustRun(0, args...)
	s.has("1) balanced ", "2) deny-all ", "Number [1]:", "ok    preset: deny-all")
	s.hasNot("allow-all")
	org.Preset = ptr(api.DenyAll)
	s.svc.srv.SetOrgPolicy(org)
	s.answers()
	s.mustRun(0, args...)
	s.has("ok    preset: deny-all, from your organisation")
}

func TestSetupBestAgent(t *testing.T) {
	list := setupAgents()
	for _, tc := range []struct {
		name    string
		set     []string
		logins  []string
		program string
		want    string
	}{
		{name: "nothing", want: "claude"},
		{name: "an OpenAI key", set: []string{"openai"}, want: "codex"},
		{name: "a key of another provider", set: []string{"groq"}, want: "opencode"},
		{name: "a GitHub token", set: []string{"github"}, want: "claude"},
		{name: "a login", logins: []string{"google"}, want: "gemini"},
		{name: "a program", program: "codex", want: "codex"},
		{name: "a key and another program", set: []string{"anthropic"}, program: "codex", want: "claude"},
	} {
		h := newSetupHost(t)
		if tc.program != "" {
			h.host.stats["/usr/bin/"+tc.program] = true
		}
		a := newApp(h.deps())
		a.probes = h.probes
		s := &setupRun{a: a, set: map[string]bool{}, logins: map[string]string{}}
		for _, n := range tc.set {
			s.set[n] = true
		}
		for _, n := range tc.logins {
			s.logins[n] = "a login"
		}
		if got := list[s.bestAgent(list)].Name; got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestSetupOldDaemon starts the new daemon after an update of Sandpit.
func TestSetupOldDaemon(t *testing.T) {
	s := newSetupHost(t)
	args := []string{"setup", "--skip", "linger,preset,credentials,agent,completion,test"}
	starts := 0
	s.daemon = func(srv *clienttest.Server) {
		if starts++; starts == 1 {
			srv.Info.Version = "v0.0.1"
		}
	}
	s.answers("", "n")
	s.mustRun(0, args...)
	s.has("The daemon that runs has version v0.0.1, and this command has version "+version.Version+". Start the new daemon? The sandboxes keep running. [Y/n]", "ok    sandboxes:")
	if starts != 1 {
		t.Errorf("%d starts after a no", starts)
	}
	s.mustRun(0, append(args, "--no-input")...)
	if starts != 2 {
		t.Errorf("%d starts with --no-input", starts)
	}
	s.answers()
	s.mustRun(0, args...)
	s.hasNot("version")
}

// TestSetupLinger checks a server where only root can turn on the
// lingering.
func TestSetupLinger(t *testing.T) {
	s := newSetupHost(t)
	args := []string{"setup", "--skip", "preset,credentials,agent,completion,test"}
	s.svc.lingerErr = errors.New("Could not enable linger: Access denied")
	s.answers("", "y", "y")
	s.mustRun(0, args...)
	s.has("systemd stops the daemon and the sandboxes when you log out. Keep them running? [Y/n]",
		"Only an administrator can let your sandboxes run after you log out.", "  sudo loginctl enable-linger user\n", "Run it now? It can ask for your password. [y/N]", "ok    linger: corrected")
	if !slices.Equal(s.ran, []string{"sudo loginctl enable-linger user"}) {
		t.Errorf("ran %q", s.ran)
	}
	s.answers("n")
	s.mustRun(0, args...)
	s.has("skip  linger: the sandboxes stop when you log out. To keep them: sandpit daemon install --linger")
	// Without a question, setup never runs sudo, also with --yes.
	s.ran = nil
	s.mustRun(0, append(args, "--yes")...)
	s.has("todo  linger:", "linger: Run: sudo loginctl enable-linger user")
	if len(s.ran) != 0 {
		t.Errorf("--yes ran %q", s.ran)
	}
	// A desktop needs no question.
	s.env["DISPLAY"] = ":0"
	s.answers()
	s.mustRun(0, args...)
	s.hasNot("linger")
}

// TestSetupProgram checks the commands of setup when the shell finds no
// sandpit in PATH, or another one.
func TestSetupProgram(t *testing.T) {
	s := newSetupHost(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"lib dir", "bin"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(dir, "lib dir", "sandpit")
	for _, f := range []string{exe, filepath.Join(dir, "lib dir", daemonExe()), filepath.Join(dir, "other")} {
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "bin", "sandpit")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	s.probes.executable = func() (string, error) { return exe, nil }
	look, found := s.probes.lookPath, ""
	s.probes.lookPath = func(n string) (string, error) {
		if n != programName {
			return look(n)
		}
		if found == "" {
			return "", os.ErrNotExist
		}
		return found, nil
	}
	const use = "Your shell does not find this sandpit in PATH. In the commands above, use: "
	for _, found = range []string{"", filepath.Join(dir, "other")} {
		s.mustRun(0, "setup", "--no-input", "--agent", "claude", "--skip", "template,test")
		if want := "'" + exe + "' secret login anthropic\n'" + exe + "' run claude\n"; s.out() != want {
			t.Errorf("PATH has %q: %q, want %q", found, s.out(), want)
		}
		s.has("Still to do:", use+"'"+exe+"'\n")
	}
	found = link
	s.mustRun(0, "setup", "--no-input", "--agent", "claude", "--skip", "template,test")
	if s.out() != "sandpit secret login anthropic\nsandpit run claude\n" {
		t.Errorf("a link in PATH: %q", s.out())
	}
	s.hasNot(use)
}

// TestSetupBashCompletion checks a computer where bash cannot read the file.
func TestSetupBashCompletion(t *testing.T) {
	s := newSetupHost(t)
	delete(s.host.stats, bashCompletion[0])
	s.host.files["/etc/os-release"] = "ID=ubuntu\nID_LIKE=debian\n"
	s.host.stats["/usr/bin/apt-get"] = true
	args := []string{"setup", "--no-input", "--completion", "--skip", "agent,test"}
	for range 2 { // The second run finds the file.
		s.mustRun(0, args...)
		s.has("todo  completion: the file for bash is there, but bash reads it only with the package bash-completion", "completion: Run: sudo apt-get install -y bash-completion. Then open a new terminal")
	}
	s.host.stats["/etc/bash_completion"] = true
	s.mustRun(0, args...)
	s.has("ok    completion: on in bash")
	delete(s.host.stats, "/etc/bash_completion")
	if got := (&app{probes: &probes{goos: "darwin", stat: s.probes.stat}}).completionNeeds(completionPlan{shell: "bash"}); !strings.Contains(got, "brew install bash-completion@2") {
		t.Errorf("macOS: %q", got)
	}
	s.env["SHELL"] = "/usr/bin/fish"
	s.mustRun(0, args...)
	s.has("ok    completion: on in fish")
}

func TestSetupWhere(t *testing.T) {
	s := newSetupHost(t)
	home := s.env["HOME"]
	repo := filepath.Join(home, "app")
	for _, d := range []string{filepath.Join(home, ".git"), filepath.Join(repo, ".git"), filepath.Join(repo, "cmd"), filepath.Join(home, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{home: " in the folder of your project", filepath.Join(home, "other"): " in the folder of your project", repo: " here", filepath.Join(repo, "cmd"): " here"} {
		d := s.deps()
		d.Getwd = func() (string, error) { return dir, nil }
		if got := (&setupRun{a: newApp(d)}).where(); got != want {
			t.Errorf("%s: %q, want %q", dir, got, want)
		}
	}
}

func TestLimitedWriter(t *testing.T) {
	var b strings.Builder
	w := &limitedWriter{w: &b, n: 5}
	for _, x := range []string{"abc", "defg", "h"} {
		if n, err := io.WriteString(w, x); n != len(x) || err != nil {
			t.Errorf("%q: %d, %v", x, n, err)
		}
	}
	if b.String() != "abcde" {
		t.Errorf("got %q", b.String())
	}
}
