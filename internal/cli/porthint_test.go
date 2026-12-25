package cli

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// listenPort returns a listening port of the program.
func listenPort(port int, program string) api.ListeningPort {
	p := api.ListeningPort{GuestPort: port}
	if program != "" {
		p.Process = &program
	}
	return p
}

// addListening adds a running sandbox whose programs listen on ports.
func (h *harness) addListening(name string, ports ...api.ListeningPort) *api.Sandbox {
	return h.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", ListeningPorts: &ports})
}

// autoPublish sets ports.auto_publish of the fake daemon.
func (h *harness) autoPublish(mode api.DaemonSettingsPortsAutoPublish) {
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Settings.PortsAutoPublish = &mode
}

// rows returns the lines of a table, with one space between the cells.
func rows(out string) []string {
	var list []string
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		list = append(list, strings.Join(strings.Fields(l), " "))
	}
	return list
}

func TestPortLsListening(t *testing.T) {
	h := newHarness(t)
	agentPort := listenPort(54545, "claude")
	agentPort.Agent = ptr(true)
	h.addListening("web", listenPort(3000, "node"), listenPort(5173, "vi\x1b[31mte\nx"), listenPort(8000, ""), agentPort)
	h.addListening("quiet")
	h.mustRun(0, "port", "publish", "web", "8080:3000")
	h.mustRun(0, "port", "ls", "web")
	want := []string{
		"HOST GUEST STATE PROGRAM CONNECTIONS ERROR",
		"127.0.0.1:8080 3000/tcp listening node 0 -",
		`- 5173/tcp listening, not published vi\x1b[31mte\nx - -`,
		"- 8000/tcp listening, not published - - -",
	}
	if got := rows(h.out()); !slices.Equal(got, want) {
		t.Errorf("table:\n%s\nwant:\n%s", h.out(), strings.Join(want, "\n"))
	}
	h.mustRun(0, "port", "ls")
	if got := rows(h.out()); len(got) != 4 || !strings.HasPrefix(got[0], "SANDBOX HOST") || !strings.HasPrefix(got[2], "web - 5173/tcp listening, not published") {
		t.Errorf("table of all sandboxes:\n%s", h.out())
	}

	// Scripts get the published ports only.
	h.mustRun(0, "port", "ls", "web", "-q")
	if h.out() != "127.0.0.1:8080\n" {
		t.Errorf("ls -q = %q", h.out())
	}
	h.mustRun(0, "port", "ls", "--format", "json")
	var ports []api.Port
	if err := json.Unmarshal([]byte(h.out()), &ports); err != nil || len(ports) != 1 || ports[0].GuestPort != 3000 {
		t.Errorf("json: %v %q", err, h.out())
	}

	// A port that the daemon published itself says so.
	h.srv.Lock()
	for _, sb := range h.srv.Sandboxes {
		if sb.Name == "web" {
			(*sb.Ports)[0].Auto = ptr(true)
		}
	}
	h.srv.Unlock()
	h.mustRun(0, "port", "ls", "web")
	if got := rows(h.out()); !strings.Contains(got[1], "3000/tcp listening, auto-published node") {
		t.Errorf("table:\n%s", h.out())
	}
	h.mustRun(0, "inspect", "web")
	for _, w := range []string{"127.0.0.1:8080 -> 3000/tcp (listening, auto-published)", `5173 (vi\x1b[31mte\nx) (listening, not published)`} {
		if !strings.Contains(h.out(), w) {
			t.Errorf("inspect has no %q:\n%s", w, h.out())
		}
	}
	if strings.Contains(h.out(), "54545") {
		t.Errorf("inspect shows a port of the agent:\n%s", h.out())
	}
}

// The end of an attach tells one time which ports are not published.
func TestPortHint(t *testing.T) {
	h := newHarness(t)
	agentPort := listenPort(54545, "claude")
	agentPort.Agent = ptr(true)
	published := listenPort(9000, "node")
	h.addListening("one", listenPort(5173, "node\x1b[2J"), published, agentPort)
	h.addListening("two", listenPort(8000, "python3"), listenPort(3000, ""))
	h.addListening("none", agentPort)
	var many []api.ListeningPort
	for i := range 11 {
		many = append(many, listenPort(4000+i, "node"))
	}
	h.addListening("many", many...)
	h.mustRun(0, "port", "publish", "one", "9000:9000")

	for _, tc := range []struct {
		name string
		want string
	}{
		{"one", "Port 5173 (node\\x1b[2J) listens in sandbox one and is not published.\nPublish it with: sandpit port publish one 5173\n"},
		{"two", "The ports 3000 and 8000 (python3) listen in sandbox two and are not published.\nPublish them with: sandpit port publish two 3000 8000\n"},
		{"many", "The ports 4000 (node), 4001 (node), 4002 (node), 4003 (node), 4004 (node), 4005 (node), 4006 (node), 4007 (node) and 3 more listen in sandbox many and are not published.\n" +
			"See all ports with: sandpit port ls many\nPublish them with: sandpit port publish many 4000 4001 4002 4003 4004 4005 4006 4007\n"},
		{"none", ""},
	} {
		h.mustRun(0, "attach", tc.name)
		if got := h.errs(); !strings.HasSuffix(got, tc.want) || (tc.want == "" && strings.Contains(got, "publish")) {
			t.Errorf("attach %s: stderr = %q, want the end %q", tc.name, got, tc.want)
		}
		if n := strings.Count(h.errs(), "not published"); n > 1 {
			t.Errorf("attach %s: %d messages", tc.name, n)
		}
	}
	h.mustRun(0, "attach", "one", "-q")
	if strings.Contains(h.errs(), "published") {
		t.Errorf("attach -q: stderr = %q", h.errs())
	}
	// Ask with no terminal: only the message.
	h.autoPublish(api.PortsAutoPublishAsk)
	h.mustRun(0, "attach", "one")
	if !strings.HasSuffix(h.errs(), "Publish it with: sandpit port publish one 5173\n") || strings.Contains(h.errs(), "[y/N]") {
		t.Errorf("ask with no terminal: stderr = %q", h.errs())
	}
}

// The exit code of the agent stays the same, and run shows the message too.
func TestPortHintExitCode(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		h.srv.Lock()
		defer h.srv.Unlock()
		for _, sb := range h.srv.Sandboxes {
			sb.ListeningPorts = &[]api.ListeningPort{listenPort(5173, "node")}
		}
		return 3
	}
	h.srv.Unlock()
	h.mustRun(3, "run", "claude", h.workspace("app"))
	if !strings.Contains(h.errs(), "Publish it with: sandpit port publish claude-app 5173") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// With ports.auto_publish: ask, the user answers after the agent ended. The
// session does not take the answer.
func TestPortHintAsk(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		publish bool
	}{{"y\n", true}, {"n\n", false}, {"\n", false}} {
		h := newHarness(t)
		h.autoPublish(api.PortsAutoPublishAsk)
		h.addListening("box", listenPort(5173, "node"), listenPort(8000, "python3"))
		h.srv.Lock()
		h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
			buf := make([]byte, 5)
			_, _ = io.ReadFull(x.Stdin, buf)
			return 0
		}
		h.srv.Unlock()
		h.term.isTerm = true
		pr, pw := io.Pipe()
		h.stdin = pr
		done := make(chan int, 1)
		go func() { done <- h.run("attach", "box") }()
		if _, err := pw.Write([]byte("exit\r")); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the question", func() bool { return strings.Contains(h.errs(), "[y/N]") })
		if _, err := pw.Write([]byte(tc.answer)); err != nil {
			t.Fatal(err)
		}
		if code := <-done; code != 0 {
			t.Fatalf("exit %d: %q", code, h.errs())
		}
		pw.Close()
		if !strings.Contains(h.errs(), "Publish them on this computer (127.0.0.1)? [y/N] ") {
			t.Errorf("stderr = %q", h.errs())
		}
		posts := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/ports"))
		switch {
		case tc.publish:
			if posts != 2 || !strings.Contains(h.errs(), "Published 127.0.0.1:5173 -> 5173/tcp") || !strings.Contains(h.errs(), "Published 127.0.0.1:8000 -> 8000/tcp") {
				t.Errorf("%d requests, stderr = %q", posts, h.errs())
			}
		default:
			if posts != 0 || !strings.HasSuffix(h.errs(), "Publish them later with: sandpit port publish box 5173 8000\n") {
				t.Errorf("answer %q: %d requests, stderr = %q", tc.answer, posts, h.errs())
			}
		}
	}
}

// A signal ends the attach with no message about the ports: the terminal
// can be gone.
func TestPortHintSignal(t *testing.T) {
	h := newHarness(t)
	h.autoPublish(api.PortsAutoPublishAsk)
	sb := h.addListening("box", listenPort(5173, "node"))
	h.term.isTerm = true
	pr, pw := io.Pipe()
	defer pw.Close()
	h.stdin = pr
	done := make(chan int, 1)
	go func() { done <- h.run("attach", "box") }()
	waitUntil(t, "attach subscribes to the signal", func() bool {
		x, ok := h.srv.Exec(sb.Id + ".agent")
		return ok && x.Attaches > 0 && h.signal(syscall.SIGHUP)
	})
	if code := <-done; code != 129 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	if strings.Contains(h.errs(), "5173") {
		t.Errorf("stderr = %q", h.errs())
	}
}
