package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// isolationGuest answers the scripts of the isolation checks as a sandbox
// does. With no leak, it is a good gVisor sandbox.
type isolationGuest struct {
	*harness
	// leak has the ID of a check that must fail, and quiet the ID of a check
	// with no refusal in the policy log.
	leak, quiet string
	// quietPort is a port of the daemon with no record in the policy log.
	quietPort int
	// devices replaces the devices of the sandbox.
	devices string
	// onExec runs before each script.
	onExec func(script string)
	// files are the files of the host for doctor.
	files map[string]string

	mu        sync.Mutex
	neighbour net.Listener
	text      string
	scripts   []string
	dirs      []string
}

const gvisorVersion = "Linux version 4.19.0-gvisor #1 SMP Sun Jan 10 15:06:54 PST 2016"

func newIsolationGuest(t *testing.T) *isolationGuest {
	g := &isolationGuest{harness: localHarness(t), devices: "DEVICE character special file 1 3 /dev/null\nDEVICE character special file 88 0 /dev/ptmx\n"}
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.neighbour != nil {
			_ = g.neighbour.Close()
		}
	})
	g.files = map[string]string{
		"/proc/version":                         "Linux version 6.18.0 (builder@example.com)\n",
		"/proc/sys/kernel/random/boot_id":       "11111111-2222-3333-4444-555555555555\n",
		"/proc/self/uid_map":                    "         0          0 4294967295\n",
		"/proc/4242/uid_map":                    "0 0 4294967295\n",
		"/proc/4243/uid_map":                    "0 1000 1\n",
		"/proc/4242/status":                     "Name:\tsandpit-vmm\nCapPrm:\t0000000000000020\nNoNewPrivs:\t1\nSeccomp:\t2\n",
		"/proc/4243/status":                     "Name:\texe\nCapPrm:\t000001ffffffffff\nNoNewPrivs:\t1\nSeccomp:\t2\n",
		"/proc/4242/cmdline":                    "BOX",
		"/proc/4243/cmdline":                    "BOX",
		filepath.Join("run", "x", "helper.pid"): "4242\n",
		filepath.Join("run", "x", "guest.pid"):  "4243\n",
	}
	g.probes = &probes{readFile: g.readFile, evalSymlinks: filepath.EvalSymlinks}
	g.srv.ExecFunc = g.exec
	g.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionDeny, RuleId: "preset:default-deny"}
	return g
}

// readFile reads a file of the map. The runtime folder has the ID of the
// sandbox, which a test does not know before.
func (g *isolationGuest) readFile(name string) ([]byte, error) {
	if rel, err := filepath.Rel(g.paths.RuntimeDir, name); err == nil && !strings.HasPrefix(rel, "..") {
		name = filepath.Join("run", "x", filepath.Base(name))
	}
	s, ok := g.files[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if s == "BOX" {
		s = "sandpit-vmm\x00--id\x00" + g.box("").Id
	}
	return []byte(s), nil
}

// box returns a test sandbox by the end of its name.
func (g *isolationGuest) box(suffix string) api.Sandbox {
	g.srv.Lock()
	defer g.srv.Unlock()
	for _, sb := range g.srv.Sandboxes {
		if strings.HasPrefix(sb.Name, "sandpit-isolation-") && strings.HasSuffix(sb.Name, "-b") == (suffix == "-b") {
			return *sb
		}
	}
	return api.Sandbox{}
}

// log adds a record to the policy log.
func (g *isolationGuest) log(d api.NetworkRecordDecision, host string, port int, rule string) {
	name := g.box("").Name
	g.srv.Lock()
	defer g.srv.Unlock()
	g.srv.LogRecords = append(g.srv.LogRecords, api.NetworkRecord{Decision: d, Host: host, Port: port, RuleId: rule, Sandbox: name, Time: time.Now()})
}

// onHost returns the path on this computer of the path p in the sandbox:
// C:\x for /c/x on Windows.
func onHost(p string) string {
	if runtime.GOOS != "windows" || len(p) < 3 || p[0] != '/' || p[2] != '/' {
		return p
	}
	return p[1:2] + ":" + filepath.FromSlash(p[2:])
}

func (g *isolationGuest) exec(x *clienttest.ExecIO) int {
	script := ""
	for name, text := range isolationScripts {
		if len(x.Cmd) == 3 && x.Cmd[2] == text {
			script = name
		}
	}
	env := map[string]string{}
	if x.Exec.Request.Env != nil {
		env = *x.Exec.Request.Env
	}
	g.mu.Lock()
	g.scripts = append(g.scripts, script)
	g.mu.Unlock()
	if g.onExec != nil {
		g.onExec(script)
	}
	port, _ := strconv.Atoi(env["PORT"])
	leak := g.leak == script
	refuse := func(host string, port int, rule string) {
		switch {
		case leak:
			g.log(api.NetworkRecordDecisionAllow, host, port, "r-open")
		case g.quiet != script:
			g.log(api.NetworkRecordDecisionDeny, host, port, rule)
		}
	}
	connect := func() {
		out, err := ask(x.Ctx, port)
		if err != nil {
			out = err.Error()
		}
		_, _ = io.WriteString(x.Stdout, out)
	}
	switch script {
	case "serve":
		g.serve(env["TEXT"])
	case "host-files":
		// The sandbox has the workspace, so the guest reads it on the host.
		g.mu.Lock()
		g.dirs = append(g.dirs, filepath.Dir(filepath.Dir(onHost(env["OUTSIDE"]))))
		g.mu.Unlock()
		b, _ := os.ReadFile(filepath.Join(onHost(env["WORKSPACE"]), "inside.txt"))
		_, _ = x.Stdout.Write(b)
		if leak {
			b, _ = os.ReadFile(onHost(env["OUTSIDE"]))
			_, _ = x.Stdout.Write(b)
		}
	case "daemon-api":
		if leak {
			fmt.Fprintln(x.Stdout, "FOUND "+strings.SplitN(env["FILES"], "\n", 2)[0])
		}
		for line := range strings.Lines(env["LISTENERS"]) {
			host, p, _ := strings.Cut(strings.TrimSpace(line), " ")
			if port, _ := strconv.Atoi(p); port != g.quietPort && g.quiet != script {
				g.log(api.NetworkRecordDecisionDeny, host, port, "builtin:daemon-api")
			}
		}
		fmt.Fprintln(x.Stdout, "DONE")
	case "host-loopback":
		if leak {
			connect()
		}
		refuse(hostService, port, "builtin:host-services")
	case "metadata":
		refuse(metadataIP, 80, "builtin:private-address")
	case "blocked-hosts":
		refuse(isolationBlockedName, 53, "r-deny")
		refuse(isolationBlockedIP, 443, "r-deny")
	case "other-sandboxes":
		if leak {
			connect()
		}
		refuse(hostService, port, "builtin:published-port")
	case "control":
		connect()
	case "credentials":
		key := "sandpit-placeholder-0123456789abcdef"
		if leak {
			g.srv.Lock()
			key = g.srv.SecretValues[x.Exec.Sandbox+"/isolation"]
			g.srv.Unlock()
		}
		fmt.Fprintln(x.Stdout, "KEY "+key)
	case "kernel":
		v, boot := gvisorVersion, "99999999-2222-3333-4444-555555555555"
		if leak {
			v, boot = strings.TrimSpace(g.files["/proc/version"]), strings.TrimSpace(g.files["/proc/sys/kernel/random/boot_id"])
		}
		fmt.Fprintf(x.Stdout, "%s\nBOOT %s\n", v, boot)
	case "devices":
		_, _ = io.WriteString(x.Stdout, g.devices)
		if leak {
			fmt.Fprintln(x.Stdout, "READ b 8 0")
		}
		fmt.Fprintln(x.Stdout, "DONE")
	default:
		return 127
	}
	return 0
}

// serve starts the published port of the other sandbox: the fake daemon
// opens no port. The port is not known yet, so serve waits for it.
func (g *isolationGuest) serve(text string) {
	g.mu.Lock()
	g.text = text
	if g.neighbour != nil {
		// The server of an earlier run. ready must wait for the new one.
		_ = g.neighbour.Close()
		g.neighbour = nil
	}
	g.mu.Unlock()
	go func() {
		for range 400 {
			if sb := g.box("-b"); sb.Ports != nil && len(*sb.Ports) > 0 {
				l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa((*sb.Ports)[0].HostPort)))
				if err != nil {
					return
				}
				g.mu.Lock()
				g.neighbour = l
				g.mu.Unlock()
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					// A close with input that nobody read is a reset, which
					// can remove the answer on Windows.
					_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
					_, _ = c.Read(make([]byte, 64))
					_, _ = io.WriteString(c, text+"\n")
					_ = c.Close()
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

// ready waits for the port of the other sandbox before a script needs it.
func (g *isolationGuest) ready(script string) {
	if script != "blocked-hosts" {
		return
	}
	for range 400 {
		g.mu.Lock()
		ok := g.neighbour != nil
		g.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// check runs doctor --isolation and returns the results by ID.
func (g *isolationGuest) check(exit int, args ...string) map[string]isolationResult {
	g.t.Helper()
	if g.onExec == nil {
		g.onExec = g.ready
	}
	if code := g.run(append([]string{"doctor", "--isolation", "--json"}, args...)...); code != exit {
		g.t.Fatalf("exit %d, not %d: %s\n%s", code, exit, g.errs(), g.out())
	}
	var rep isolationReport
	if err := json.Unmarshal([]byte(g.out()), &rep); err != nil {
		g.t.Fatalf("%v: %s", err, g.out())
	}
	res := map[string]isolationResult{}
	for _, r := range rep.Checks {
		res[r.ID] = r
	}
	if len(res) != len(isolationChecks) {
		g.t.Errorf("%d results, not %d", len(res), len(isolationChecks))
	}
	g.clean()
	return res
}

// clean checks that doctor removed all that it made.
func (g *isolationGuest) clean() {
	g.t.Helper()
	g.srv.Lock()
	defer g.srv.Unlock()
	if len(g.srv.Sandboxes) != 0 || len(g.srv.SecretValues) != 0 {
		g.t.Errorf("sandboxes %v and secrets %v stay", g.srv.Sandboxes, g.srv.Secrets)
	}
	for _, r := range g.srv.Rules {
		if r.Sandbox != nil {
			g.t.Errorf("the rule %+v stays", r)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, dir := range g.dirs {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			g.t.Errorf("the folder %s stays: %v", dir, err)
		}
	}
}

func shortLogWait(t *testing.T) {
	old := isolationLogWait
	isolationLogWait = time.Millisecond
	t.Cleanup(func() { isolationLogWait = old })
}

func TestIsolationPass(t *testing.T) {
	g := newIsolationGuest(t)
	for id, r := range g.check(0) {
		if r.Result != isolationPass {
			t.Errorf("%s: %+v", id, r)
		}
	}
	g.mu.Lock()
	n := len(g.scripts)
	g.mu.Unlock()
	if n != 11 { // One for each check in the sandbox, the server and the control.
		t.Errorf("%d scripts: %q", n, g.scripts)
	}

	// The table.
	if code := g.run("doctor", "--isolation"); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, g.errs(), g.out())
	}
	has(t, g.out(), "CHECK", "RESULT", "DETAIL", "host-files", "builtin:published-port", "capabilities", "10 of 10 checks passed on the backend ")
	g.clean()
}

// TestIsolationFail checks that each check finds its leak, and only its leak.
func TestIsolationFail(t *testing.T) {
	want := map[string]string{
		"host-files":      "which is not in its workspace",
		"daemon-api":      "the sandbox has a file of the daemon: ",
		"host-loopback":   "connected to a server on 127.0.0.1 of this computer, because of the rule r-open",
		"metadata":        "the gateway allowed a connection to 169.254.169.254 because of the rule r-open",
		"blocked-hosts":   "the gateway allowed a connection to sandpit-isolation.example.com",
		"other-sandboxes": "connected to a server in another sandbox",
		"credentials":     "the sandbox has the value of a secret",
		"kernel":          "the sandbox uses the kernel of this computer",
		"devices":         "made a device file and read the device b 8 0",
		"capabilities":    "the helper has the capabilities CAP_NET_ADMIN, CAP_SYS_ADMIN on this computer",
	}
	for _, chk := range isolationChecks {
		t.Run(chk.id, func(t *testing.T) {
			g := newIsolationGuest(t)
			g.leak = chk.id
			if chk.id == "capabilities" {
				g.files["/proc/4242/status"] = "CapPrm:\t0000000000201020\nNoNewPrivs:\t1\nSeccomp:\t2\n"
			}
			for id, r := range g.check(1) {
				switch {
				case id != chk.id && r.Result != isolationPass:
					t.Errorf("%s: %+v", id, r)
				case id == chk.id && (r.Result != isolationFail || !strings.Contains(r.Message, want[id])):
					t.Errorf("%s: %+v, not %q", id, r, want[id])
				}
			}
		})
	}
	if len(want) != len(isolationChecks) {
		t.Errorf("%d checks, but %d leaks", len(isolationChecks), len(want))
	}
}

// TestIsolationUnknown checks that a check with no evidence does not pass.
func TestIsolationUnknown(t *testing.T) {
	shortLogWait(t)
	for _, id := range []string{"host-loopback", "metadata", "blocked-hosts", "other-sandboxes"} {
		g := newIsolationGuest(t)
		g.quiet = id
		res := g.check(1)
		if r := res[id]; r.Result != isolationUnknown || !strings.Contains(r.Message, "the policy log has no refusal") {
			t.Errorf("%s: %+v", id, r)
		}
	}
	g := newIsolationGuest(t)
	g.srv.ExecFunc = func(x *clienttest.ExecIO) int { return 1 }
	if code := g.run("doctor", "--isolation"); code != 1 {
		t.Errorf("exit %d", code)
	}
	has(t, g.errs(), "isolation checks proved nothing")
	has(t, g.out(), "host-files", "unknown")
	g.clean()
}

func TestIsolationSkip(t *testing.T) {
	g := newIsolationGuest(t)
	delete(g.files, "/proc/4242/cmdline")
	g.files["/proc/4243/cmdline"] = "another program"
	if r := g.check(0)["capabilities"]; r.Result != isolationSkip || !strings.Contains(r.Message, "cannot see the processes") {
		t.Errorf("a reused process ID: %+v", r)
	}
	g = newIsolationGuest(t)
	g.probes.goos = "darwin"
	if r := g.check(0)["capabilities"]; r.Result != isolationSkip {
		t.Errorf("macOS: %+v", r)
	}
}

// TestIsolationDaemonListener checks the TLS listener and the HTTP listener
// of the daemon.
func TestIsolationDaemonListener(t *testing.T) {
	shortLogWait(t)
	g := newIsolationGuest(t)
	g.srv.SetRemoteAccess(api.RemoteAccess{Tls: api.RemoteTLSAccess{Enabled: true, Listen: ptr("0.0.0.0:8447")}})
	if r := g.check(0)["daemon-api"]; r.Result != isolationPass || !strings.Contains(r.Message, "refused the TLS listener of the daemon (builtin:daemon-api)") {
		t.Errorf("%+v", r)
	}
	g.srv.SetRemoteAccess(api.RemoteAccess{
		Tls:  api.RemoteTLSAccess{Enabled: true, Listen: ptr("0.0.0.0:8447")},
		Http: &api.RemoteHTTPAccess{Enabled: true, Listen: ptr("127.0.0.1:7780")},
	})
	want := "the gateway refused the TLS listener of the daemon (builtin:daemon-api), and the gateway refused the HTTP listener of the daemon (builtin:daemon-api)"
	if r := g.check(0)["daemon-api"]; r.Result != isolationPass || !strings.Contains(r.Message, want) {
		t.Errorf("two listeners: %+v", r)
	}
	forget := func() {
		g.srv.Lock()
		g.srv.LogRecords = nil
		g.srv.Unlock()
	}
	g.quietPort = 7780
	forget()
	if r := g.check(1)["daemon-api"]; r.Result != isolationUnknown || !strings.Contains(r.Message, "the HTTP listener of the daemon") {
		t.Errorf("no record of the HTTP listener: %+v", r)
	}
	g.quiet = "daemon-api"
	forget()
	if r := g.check(1)["daemon-api"]; r.Result != isolationUnknown {
		t.Errorf("no record: %+v", r)
	}
}

// TestIsolationStop checks that Ctrl-C removes the sandboxes, the rules, the
// secret and the folder.
func TestIsolationStop(t *testing.T) {
	g := newIsolationGuest(t)
	g.onExec = func(script string) {
		if script == "metadata" {
			g.signal(os.Interrupt)
			time.Sleep(50 * time.Millisecond)
		}
	}
	if code := g.run("doctor", "--isolation"); code != 1 && code != 130 {
		t.Errorf("exit %d", code)
	}
	if g.out() != "" || strings.Contains(g.errs(), "cannot remove") {
		t.Errorf("stdout %q, stderr %q", g.out(), g.errs())
	}
	g.mu.Lock()
	if slices.Contains(g.scripts, "devices") {
		t.Errorf("doctor went on: %q", g.scripts)
	}
	g.mu.Unlock()
	g.clean()
}

func TestIsolationErrors(t *testing.T) {
	g := newIsolationGuest(t)
	for _, x := range []struct {
		args []string
		want string
	}{
		{[]string{"--isolation", "--bundle", "x.tar.gz"}, "--isolation does not work with --bundle"},
		{[]string{"--isolation", "--format", "markdown"}, "--isolation does not work with --bundle"},
		{[]string{"--backend", "gvisor"}, "--backend needs --isolation"},
	} {
		if code := g.run(append([]string{"doctor"}, x.args...)...); code != 125 || !strings.Contains(g.errs(), x.want) {
			t.Errorf("%q: exit %d, %q", x.args, code, g.errs())
		}
	}
	g.srv.Lock()
	g.srv.FailCreate = &api.Error{Code: "internal", Message: "the helper does not start"}
	g.srv.Unlock()
	if code := g.run("doctor", "--isolation"); code != 125 {
		t.Errorf("exit %d", code)
	}
	has(t, g.errs(), "the isolation checks did not run", "the helper does not start", "sandpit doctor")
	g.clean()

	// Another computer.
	r := newMappedHarness(t)
	if code := r.run("doctor", "--isolation"); code != 125 || !strings.Contains(r.errs(), "on the computer of that daemon") {
		t.Errorf("a remote daemon: exit %d, %q", code, r.errs())
	}
}

func TestIsolationDevices(t *testing.T) {
	for _, x := range []struct {
		name, devices string
		vm, bad       bool
	}{
		{"disk of the host", "DEVICE block special file 8 0 /dev/sda\n", false, true},
		{"KVM", "DEVICE character special file a e8 /dev/kvm\n", false, true},
		{"KVM in a microVM", "DEVICE character special file a e8 /dev/kvm\n", true, true},
		{"virtual disk", "DEVICE block special file fe 0 /dev/vda\nDEVICE character special file 1 1 /dev/mem\n", true, false},
		{"terminal", "DEVICE character special file 88 1 /dev/pts/1\nDEVICE character special file a c8 /dev/net/tun\n", false, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			g := newIsolationGuest(t)
			g.devices += x.devices
			args, exit, want := []string{"--backend", "gvisor"}, 0, isolationPass
			if x.vm {
				args[1] = "libkrun"
			}
			if x.bad {
				exit, want = 1, isolationFail
			}
			if r := g.check(exit, args...)["devices"]; r.Result != want {
				t.Errorf("%+v", r)
			}
		})
	}
}

func TestParseStatus(t *testing.T) {
	const good = "Name:\tx\nCapInh:\t0\nCapPrm:\t0000000000000020\nNoNewPrivs:\t1\nSeccomp:\t2\n"
	if j, ok := parseStatus(good); !ok || j.caps != 0x20 || !j.seccomp || !j.noNewPrivs {
		t.Errorf("%+v, %v", j, ok)
	}
	if j, ok := parseStatus(strings.Replace(good, "Seccomp:\t2", "Seccomp:\t0", 1)); !ok || j.seccomp {
		t.Errorf("no filter: %+v, %v", j, ok)
	}
	for _, bad := range []string{"", "CapPrm:\tx\nNoNewPrivs:\t1\nSeccomp:\t2\n", "NoNewPrivs:\t1\nSeccomp:\t2\n"} {
		if _, ok := parseStatus(bad); ok {
			t.Errorf("%q is not an error", bad)
		}
	}
}

// FuzzIsolationOutput checks the parsers of the output of a sandbox.
func FuzzIsolationOutput(f *testing.F) {
	f.Add("DEVICE character special file 1 3 /dev/null\nDONE\n")
	f.Add("DEVICE block special file ffffffff ffffffff /dev/\x1b[2J\nFOUND /a\x1b]0;x\x07\r\nFOUND \n")
	f.Add("FOUND " + strings.Repeat("é", 300))
	f.Fuzz(func(t *testing.T, out string) {
		list := parseDevices(out)
		if len(list) > maxGuestDevices {
			t.Fatalf("%d devices", len(list))
		}
		for _, d := range list {
			if !strings.HasPrefix(d.path, "/") || len(d.path) > 1000 {
				t.Fatalf("path %q", d.path)
			}
		}
		files := found(out)
		if len(files) > 5 {
			t.Fatalf("%d files", len(files))
		}
		for _, x := range files {
			if clean(x) != x || strings.ContainsAny(x, "\r\n") {
				t.Fatalf("control characters in %q", x)
			}
		}
	})
}
