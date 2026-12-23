package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// maxLine is the longest command line of the demo shell.
const maxLine = 4096

// demoExec runs the demo shell for the agent session and for a login
// shell (a command that starts with /bin/sh, as TerminalService.Open
// sends). It runs clienttest.DefaultExec for other commands.
func demoExec(x *clienttest.ExecIO) int {
	agent := x.Exec != nil && x.Exec.Request.Agent != nil && *x.Exec.Request.Agent
	if !agent && len(x.Cmd) > 0 && x.Cmd[0] != "/bin/sh" {
		return clienttest.DefaultExec(x)
	}
	name := "sandbox"
	if x.Exec != nil && x.Exec.Sandbox != "" {
		name = x.Exec.Sandbox
	}
	sh := &shell{out: x.Stdout, prompt: "demo@" + name + ":~$ "}
	in := make(chan []byte)
	go func() {
		defer close(in)
		buf := make([]byte, 4096)
		for {
			n, err := x.Stdin.Read(buf)
			if n > 0 {
				b := append([]byte(nil), buf[:n]...)
				select {
				case in <- b:
				case <-x.Ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	sh.start(agent)
	for {
		select {
		case <-x.Ctx.Done():
			return 0
		case sig := <-x.Signals:
			if code, done := sh.signal(sig); done {
				return code
			}
		case b, ok := <-in:
			if !ok {
				return 0
			}
			if code, done := sh.feed(b); done {
				return code
			}
		}
	}
}

// shell is a demo shell with simple line editing. It runs no real
// program: each command prints fixed demo text.
type shell struct {
	out    io.Writer
	prompt string
	line   []byte
}

func (s *shell) printf(format string, args ...any) {
	fmt.Fprintf(s.out, format, args...)
}

// start writes the banner and the first prompt.
func (s *shell) start(agent bool) {
	what := "a demo shell"
	if agent {
		what = "the demo agent session"
	}
	s.printf("Sandpit demo terminal: %s of sandpit-desktop-fake.\r\n", what)
	s.printf("No program runs here. Type help to see the commands.\r\n")
	s.printf("%s", s.prompt)
}

// signal handles a signal frame. It returns true when the shell ends.
func (s *shell) signal(sig string) (int, bool) {
	switch sig {
	case "SIGINT":
		s.line = s.line[:0]
		s.printf("^C\r\n%s", s.prompt)
		return 0, false
	case "SIGHUP":
		return 129, true
	case "SIGTERM":
		return 143, true
	}
	return 0, false
}

// feed handles input bytes. It returns true when the shell ends.
func (s *shell) feed(b []byte) (int, bool) {
	for _, c := range b {
		switch {
		case c == '\r' || c == '\n':
			s.printf("\r\n")
			line := strings.TrimSpace(string(s.line))
			s.line = s.line[:0]
			if code, done := s.run(line); done {
				return code, true
			}
			s.printf("%s", s.prompt)
		case c == 0x7f || c == 0x08:
			if len(s.line) > 0 {
				s.line = s.line[:len(s.line)-1]
				s.printf("\b \b")
			}
		case c == 0x03:
			s.line = s.line[:0]
			s.printf("^C\r\n%s", s.prompt)
		case c == 0x04:
			if len(s.line) == 0 {
				s.printf("exit\r\n")
				return 0, true
			}
		case c >= 0x20 && c < 0x7f:
			if len(s.line) < maxLine {
				s.line = append(s.line, c)
				s.printf("%c", c)
			}
		}
	}
	return 0, false
}

// demoFiles are the files that ls shows.
var demoFiles = []string{"README.md", "go.mod", "main.go", "internal/", "web/"}

// run runs one command line. It returns true when the shell ends.
func (s *shell) run(line string) (int, bool) {
	if line == "" {
		return 0, false
	}
	f := strings.Fields(line)
	switch f[0] {
	case "help":
		s.printf("Commands: echo TEXT, ls, pwd, whoami, uname, colours, clear, exit [CODE].\r\n")
	case "echo":
		s.printf("%s\r\n", strings.Join(f[1:], " "))
	case "ls":
		s.printf("%s\r\n", strings.Join(demoFiles, "  "))
	case "pwd":
		s.printf("/home/demo/src/my-app\r\n")
	case "whoami":
		s.printf("demo\r\n")
	case "uname":
		s.printf("Linux\r\n")
	case "colours":
		for i := 31; i <= 36; i++ {
			s.printf("\x1b[%dmcolour %d\x1b[0m ", i, i)
		}
		s.printf("\r\n")
	case "clear":
		s.printf("\x1b[2J\x1b[H")
	case "exit":
		code := 0
		if len(f) > 1 {
			if n, err := strconv.Atoi(f[1]); err == nil && n >= 0 && n <= 255 {
				code = n
			}
		}
		return code, true
	default:
		s.printf("%s: command not found\r\n", f[0])
	}
	return 0, false
}
