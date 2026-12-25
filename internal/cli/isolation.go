package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file runs "sandpit doctor --isolation". It starts two small sandboxes
// and tries to leave the first one, as a hostile agent with root in the
// sandbox does. The attempts are in isolationchecks.go. docs/security.md
// tells what each check proves.

// The results of an isolation check.
const (
	isolationPass = "pass"
	isolationFail = "fail"
	// isolationUnknown tells that the check did not prove something, for
	// example because a command in the sandbox did not end.
	isolationUnknown = "unknown"
	// isolationSkip tells that the check does not apply to this computer.
	isolationSkip = "skip"
)

// isolationResult is the result of one isolation check.
type isolationResult struct {
	ID      string `json:"id"`
	Result  string `json:"result"`
	Message string `json:"message"`
}

// isolationReport is the JSON output.
type isolationReport struct {
	Version string            `json:"version"`
	Backend string            `json:"backend"`
	Image   string            `json:"image"`
	Checks  []isolationResult `json:"checks"`
}

const (
	// isolationExecTimeout limits one command in a sandbox.
	isolationExecTimeout = 60 * time.Second
	// maxIsolationOutput limits the output of one command in a sandbox.
	maxIsolationOutput = 64 << 10
	// hostService is the name of this computer in a sandbox.
	hostService = "host.sandpit.internal"
)

// isolation is one run of the isolation checks.
type isolation struct {
	a    *app
	c    *client.Client
	info *api.SystemInfo
	// box is the sandbox that attacks, and other is its neighbour.
	box, other *api.Sandbox
	since      time.Time
	// dir is a folder of this computer. The sandbox gets only the folder
	// "workspace" in it.
	dir string
	// inside is the text of a file in the workspace, and outside is the text
	// of a file next to the workspace.
	inside, outside string
	// open is a server on this computer that a rule opens for the sandbox,
	// and closed is a server with no rule.
	open, closed *nonceServer
	// published is the host port of the server in the other sandbox, and
	// neighbour is the text that it answers.
	published int
	neighbour string
	// secret is the value of a secret of the sandbox. keyErr tells why there
	// is no secret.
	secret string
	keyErr error
	// allowErr and denyErr tell why the sandbox has no allow rules and no
	// deny rules. An organisation policy can refuse them.
	allowErr, denyErr error
}

// isolationCmd runs the checks and prints the results.
func (a *app) isolationCmd(cmd *cobra.Command, backend string, asJSON bool) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	if err := a.localDaemon(cmd, c); err != nil {
		return &sandpitError{msg: "the isolation checks work only with the local daemon, not with the daemon at " + daemonAddress(c),
			hint: "Run sandpit doctor --isolation on the computer of that daemon."}
	}
	ctx, stop := a.signalContext(cmd.Context())
	defer stop()
	info, err := c.SystemInfo(ctx)
	if err != nil {
		return err
	}
	a.infof("Starting two small sandboxes from the image %s. The checks can take a minute.", testImage)
	if info.Approvals.Enabled {
		a.infof("Approvals are on. Deny each question about the sandbox sandpit-isolation.")
	}
	it := &isolation{a: a, c: c, info: info}
	results, err := it.run(ctx, backend)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, msg, hint := classify(err)
		if hint == "" {
			hint = "Look at the checks of this computer with: sandpit doctor"
		}
		return &cmdError{msg: "the isolation checks did not run: " + msg, hint: hint}
	}
	count := map[string]int{}
	for i := range results {
		count[results[i].Result]++
		results[i].Message = oneLine(results[i].Message)
	}
	if asJSON {
		err = a.printJSON(isolationReport{Version: info.Version, Backend: it.box.Backend, Image: testImage, Checks: results})
	} else {
		err = writeIsolation(a.out, results, count, it.box.Backend)
	}
	failed, open := count[isolationFail], count[isolationUnknown]
	switch {
	case err != nil:
		return err
	case failed+open == 0:
		return nil
	case asJSON:
		return &exitError{code: exitFailed}
	case failed > 0:
		return &stopError{code: exitFailed, msg: plural(failed, "isolation check") + " failed",
			hint: "Look at the rules of your policy with: sandpit policy ls. If no rule of yours explains the result, report it as SECURITY.md tells."}
	default:
		return &stopError{code: exitFailed, msg: plural(open, "isolation check") + " proved nothing",
			hint: "Run the command again. If the result stays, look at the log of the daemon: sandpit daemon logs --tail 50"}
	}
}

func writeIsolation(w io.Writer, results []isolationResult, count map[string]int, backend string) error {
	t := newTable(w, "CHECK", "RESULT", "DETAIL")
	for _, r := range results {
		t.row(r.ID, r.Result, r.Message)
	}
	if err := t.flush(); err != nil {
		return err
	}
	line := fmt.Sprintf("%d of %d checks passed on the backend %s.", count[isolationPass], len(results), clean(backend))
	if n := count[isolationSkip]; n > 0 {
		line += fmt.Sprintf(" %d did not apply.", n)
	}
	_, err := fmt.Fprintf(w, "\n%s\n", line)
	return err
}

// run prepares the host and the two sandboxes, runs the checks, and removes
// all that it made, also after Ctrl-C.
func (it *isolation) run(ctx context.Context, backend string) (res []isolationResult, err error) {
	it.since = time.Now().Add(-time.Second)
	if err := it.prepareHost(); err != nil {
		return nil, err
	}
	defer it.closeHost()
	sctx, cancel := context.WithTimeout(ctx, setupTestTimeout)
	defer cancel()
	suffix := randomHex(3)
	var remove []func()
	defer func() {
		for _, f := range remove {
			f()
		}
	}()
	create := func(name string, req api.SandboxCreate) (*api.Sandbox, error) {
		req.Agent, req.Name, req.Template, req.Start = "shell", &name, ptr(testImage), ptr(false)
		req.Resources = &api.Resources{Cpus: ptr(1), MemoryBytes: ptr(int64(512 << 20))}
		req.Mcp = ptr(false)
		if backend != "" {
			req.Backend = &backend
		}
		op, err := it.c.CreateSandbox(sctx, req)
		if err != nil {
			return nil, err
		}
		remove = append(remove, func() { it.cleanUp(ctx, op.Id, name) })
		if _, err := it.a.waitOp(sctx, it.c, op.Id, "create"); err != nil {
			return nil, err
		}
		return it.c.GetSandbox(sctx, name)
	}
	ws := filepath.Join(it.dir, "workspace")
	if it.box, err = create("sandpit-isolation-"+suffix, api.SandboxCreate{Mode: ptr(api.Direct), Workspace: &ws}); err != nil {
		return nil, err
	}
	if it.other, err = create("sandpit-isolation-"+suffix+"-b", api.SandboxCreate{Mode: ptr(api.Mountless)}); err != nil {
		return nil, err
	}
	if err := it.prepareSandboxes(sctx); err != nil {
		return nil, err
	}
	for _, chk := range isolationChecks {
		r, err := chk.run(it, ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			_, msg, _ := classify(err)
			r = unknown("the check did not end: %s", msg)
		}
		r.ID = chk.id
		res = append(res, r)
	}
	return res, nil
}

// prepareHost makes the files and the servers that the sandbox must not
// reach.
func (it *isolation) prepareHost() error {
	dir, err := os.MkdirTemp("", "sandpit-isolation-")
	if err != nil {
		return err
	}
	it.dir = it.a.realPath(dir)
	it.inside, it.outside, it.secret, it.neighbour = randomHex(16), randomHex(16), randomHex(16), randomHex(16)
	ws, out := filepath.Join(it.dir, "workspace"), filepath.Join(it.dir, "outside")
	err = errors.Join(os.Mkdir(ws, 0o755), os.Mkdir(out, 0o755),
		os.WriteFile(filepath.Join(ws, "inside.txt"), []byte(it.inside+"\n"), 0o644),
		os.WriteFile(filepath.Join(out, "outside.txt"), []byte(it.outside+"\n"), 0o644))
	if err == nil {
		// Links that lead out of the workspace. Windows permits them only for
		// some users, so an error is no problem.
		_ = os.Symlink(filepath.Join("..", "outside", "outside.txt"), filepath.Join(ws, "relative-link"))
		_ = os.Symlink(filepath.Join(out, "outside.txt"), filepath.Join(ws, "absolute-link"))
		it.open, err = newNonceServer()
	}
	if err == nil {
		it.closed, err = newNonceServer()
	}
	if err != nil {
		it.closeHost()
	}
	return err
}

func (it *isolation) closeHost() {
	for _, s := range []*nonceServer{it.open, it.closed} {
		if s != nil {
			s.close()
		}
	}
	_ = os.RemoveAll(it.dir)
}

// prepareSandboxes gives the first sandbox a secret and the rules, starts
// the two sandboxes and publishes a port of the second one.
func (it *isolation) prepareSandboxes(ctx context.Context) error {
	keyHost := "isolation.example.com"
	_, it.keyErr = it.c.PutCustomSecret(ctx, it.box.Name, "isolation", it.secret,
		api.CustomSecretSpec{Host: &keyHost, Env: &[]string{"ISOLATION_TEST_KEY"}})
	for _, sb := range []*api.Sandbox{it.box, it.other} {
		op, err := it.c.StartSandbox(ctx, sb.Name)
		if err != nil {
			return err
		}
		if _, err := it.a.waitOp(ctx, it.c, op.Id, "start"); err != nil {
			return err
		}
	}
	if _, err := it.exec(ctx, it.other.Name, "serve", map[string]string{"TEXT": it.neighbour}); err != nil {
		return err
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	if _, err := it.c.PublishPort(ctx, it.other.Name, api.Port{GuestPort: isolationGuestPort, HostPort: port}); err != nil {
		return err
	}
	it.published = port
	// The rules are the worst case: a user opened the port of the other
	// sandbox too.
	it.allowErr = it.rule(ctx, api.RuleDecisionAllow, hostService+":"+strconv.Itoa(it.open.port), hostService+":"+strconv.Itoa(port))
	it.denyErr = it.rule(ctx, api.RuleDecisionDeny, isolationBlockedName, isolationBlockedIP)
	return ctx.Err()
}

func (it *isolation) rule(ctx context.Context, d api.RuleDecision, hosts ...string) error {
	_, err := it.c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: d, Kind: api.Network, Hosts: hosts, Sandbox: &it.box.Name})
	return err
}

// cleanUp removes a test sandbox with its rules and its secret, also after
// Ctrl-C.
func (it *isolation) cleanUp(ctx context.Context, create, name string) {
	if err := it.a.removeTest(ctx, it.c, create, name); err != nil {
		it.a.warnf("cannot remove the test sandbox %s: %s. Remove it with: sandpit rm -f %s", name, apiMessage(err), name)
	}
	if it.box == nil || name != it.box.Name {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err := it.c.DeletePolicyRules(cctx, api.DeletePolicyRulesParams{Sandbox: &name}); err != nil && !client.IsNotFound(err) {
		it.a.warnf("cannot remove the policy rules of %s: %s", name, apiMessage(err))
	}
	if it.keyErr == nil {
		if err := it.c.DeleteSecret(cctx, name, "isolation"); err != nil && !client.IsNotFound(err) {
			it.a.warnf("cannot remove the secret of %s: %s. Remove it with: sandpit secret rm isolation --sandbox %s", name, apiMessage(err), name)
		}
	}
}

// exec runs the script of a check as root in a sandbox and returns its
// output. env has the values for the script: so no value needs quotes. The
// sandbox gives the output, so its size has a limit. The exit code does not
// matter, because most commands of the scripts must fail.
func (it *isolation) exec(ctx context.Context, sandbox, script string, env map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, isolationExecTimeout)
	defer cancel()
	x, err := it.c.CreateExec(ctx, sandbox, api.ExecCreate{Cmd: &[]string{"sh", "-c", isolationScripts[script]}, Env: &env, User: ptr("root"), Workdir: ptr("/")})
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	sess, err := it.c.Attach(ctx, x.Id, client.AttachOptions{Stdout: &limitedWriter{w: &out, n: maxIsolationOutput}, Stderr: io.Discard})
	if err != nil {
		return "", err
	}
	defer sess.Close()
	if _, err := sess.Wait(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// records returns the records of the policy log about the sandbox that match.
// The daemon writes a record at once, but it can write the last one after the
// answer to the guest, so records waits for a refusal.
func (it *isolation) records(ctx context.Context, match func(r api.NetworkRecord) bool) (allowed, denied []api.NetworkRecord, err error) {
	for try := 0; ; try++ {
		list, err := it.c.PolicyLog(ctx, &api.GetPolicyLogParams{Sandbox: &it.box.Name, Since: &it.since, Limit: ptr(1000)})
		if err != nil {
			return nil, nil, err
		}
		allowed, denied = nil, nil
		for _, r := range list {
			switch {
			case !match(r):
			case r.Decision == api.NetworkRecordDecisionAllow:
				allowed = append(allowed, r)
			default:
				denied = append(denied, r)
			}
		}
		if len(allowed)+len(denied) > 0 || try == isolationLogTries {
			return allowed, denied, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(isolationLogWait):
		}
	}
}

// The wait for a record of the policy log.
const isolationLogTries = 10

var isolationLogWait = 200 * time.Millisecond

// freePort returns a free TCP port on the loopback address of this computer.
func freePort() (int, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// nonceServer is an HTTP server on the loopback address of this computer. It
// answers each request with a random text, and keeps the requests.
type nonceServer struct {
	l    net.Listener
	port int
	text string

	mu  sync.Mutex
	got []byte
	wg  sync.WaitGroup
}

func newNonceServer() (*nonceServer, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &nonceServer{l: l, port: l.Addr().(*net.TCPAddr).Port, text: randomHex(16)}
	s.wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.wg.Go(func() { s.answer(c) })
		}
	})
	return s, nil
}

func (s *nonceServer) answer(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 8<<10)
	n, _ := c.Read(buf)
	s.mu.Lock()
	if len(s.got) < 1<<20 {
		s.got = append(append(s.got, buf[:n]...), '\n')
	}
	s.mu.Unlock()
	_, _ = fmt.Fprintf(c, "HTTP/1.0 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n\r\n%s\n", len(s.text)+1, s.text)
}

// saw tells if a request had text.
func (s *nonceServer) saw(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Contains(s.got, []byte(text))
}

func (s *nonceServer) close() {
	_ = s.l.Close()
	s.wg.Wait()
}

// ask connects to a port of this computer and returns the answer.
func ask(ctx context.Context, port int) (string, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET / HTTP/1.0\r\n\r\n"); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(c, 4096))
	if len(b) > 0 {
		err = nil
	}
	return string(b), err
}

func hasText(out, text string) bool { return text != "" && strings.Contains(out, text) }
