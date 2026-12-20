//go:build linux

package agent

import (
	"bytes"
	"encoding/binary"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// The wire forms of the payloads, as golang.org/x/crypto/ssh writes them.
type (
	ptyReqMsg struct {
		Term                      string
		Cols, Rows, Width, Height uint32
		Modes                     string
	}
	windowChangeMsg struct{ Cols, Rows, Width, Height uint32 }
	envMsg          struct{ Name, Value string }
	stringMsg       struct{ S string }
	directTCPIPMsg  struct {
		Host     string
		Port     uint32
		OrigHost string
		OrigPort uint32
	}
	exitSignalMsg struct {
		Signal     string
		CoreDumped bool
		Error      string
		Lang       string
	}
)

// encodeModes encodes terminal modes as a client does, with TTY_OP_END.
func encodeModes(modes ...termMode) string {
	var b []byte
	for _, m := range modes {
		b = append(b, m.Op)
		b = binary.BigEndian.AppendUint32(b, m.Arg)
	}
	return string(append(b, 0))
}

func TestParsePTYReq(t *testing.T) {
	good := ssh.Marshal(ptyReqMsg{Term: "xterm-256color", Cols: 80, Rows: 24, Width: 640, Height: 480,
		Modes: encodeModes(termMode{ssh.ECHO, 0}, termMode{ssh.VINTR, 3}, termMode{ssh.TTY_OP_ISPEED, 38400})})
	p, err := parsePTYReq(good)
	if err != nil {
		t.Fatal(err)
	}
	if p.Term != "xterm-256color" || p.Cols != 80 || p.Rows != 24 || p.Width != 640 || p.Height != 480 {
		t.Fatalf("parsePTYReq = %+v", p)
	}
	want := []termMode{{ssh.ECHO, 0}, {ssh.VINTR, 3}, {ssh.TTY_OP_ISPEED, 38400}}
	if len(p.modes) != len(want) {
		t.Fatalf("modes = %v, want %v", p.modes, want)
	}
	for i := range want {
		if p.modes[i] != want[i] {
			t.Fatalf("modes = %v, want %v", p.modes, want)
		}
	}

	bad := map[string][]byte{
		"empty":          nil,
		"trailing byte":  append(bytes.Clone(good), 0),
		"cut":            good[:len(good)-1],
		"long term":      ssh.Marshal(ptyReqMsg{Term: strings.Repeat("x", maxSSHTermName+1)}),
		"term with ESC":  ssh.Marshal(ptyReqMsg{Term: "xterm\x1b"}),
		"term with NUL":  ssh.Marshal(ptyReqMsg{Term: "xterm\x00"}),
		"mode cut":       ssh.Marshal(ptyReqMsg{Term: "xterm", Modes: string([]byte{ssh.ECHO, 0, 0})}),
		"too many modes": ssh.Marshal(ptyReqMsg{Term: "xterm", Modes: strings.Repeat(string([]byte{ssh.ECHO, 0, 0, 0, 1}), maxSSHModeCount+1)}),
		"long modes":     ssh.Marshal(ptyReqMsg{Term: "xterm", Modes: strings.Repeat("\x00", maxSSHTermModes+1)}),
	}
	for name, b := range bad {
		if p, err := parsePTYReq(b); err == nil {
			t.Errorf("%s: parsePTYReq accepted %+v", name, p)
		} else if err != errSSHPayload {
			t.Errorf("%s: error %v, want errSSHPayload", name, err)
		}
	}

	// An empty terminal name and no modes are valid. The modes end at
	// TTY_OP_END and at an opcode of 160 or more.
	for _, modes := range []string{"", "\x00garbage", string([]byte{ssh.ECHO, 0, 0, 0, 1, 200, 1})} {
		p, err := parsePTYReq(ssh.Marshal(ptyReqMsg{Modes: modes}))
		if err != nil {
			t.Errorf("modes %q: %v", modes, err)
		}
		if len(p.modes) > 1 {
			t.Errorf("modes %q: parsed %v", modes, p.modes)
		}
	}
	if p, _ := parsePTYReq(ssh.Marshal(ptyReqMsg{Modes: strings.Repeat(string([]byte{ssh.ECHO, 0, 0, 0, 1}), maxSSHModeCount)})); len(p.modes) != maxSSHModeCount {
		t.Errorf("%d modes: parsed %d", maxSSHModeCount, len(p.modes))
	}
}

func TestParseWindowChange(t *testing.T) {
	w, err := parseWindowChange(ssh.Marshal(windowChangeMsg{Cols: 120, Rows: 44, Width: 1, Height: 2}))
	if err != nil || w != (windowChange{Cols: 120, Rows: 44, Width: 1, Height: 2}) {
		t.Fatalf("parseWindowChange = %+v, %v", w, err)
	}
	for _, b := range [][]byte{nil, make([]byte, 15), make([]byte, 17)} {
		if _, err := parseWindowChange(b); err == nil {
			t.Errorf("parseWindowChange accepted %d bytes", len(b))
		}
	}
	for _, c := range []struct {
		rows, cols uint32
		ok         bool
	}{{24, 80, true}, {1, 1, true}, {65535, 65535, true}, {0, 80, false}, {24, 0, false}, {65536, 80, false}, {24, 1 << 31, false}} {
		if validTermSize(c.rows, c.cols) != c.ok {
			t.Errorf("validTermSize(%d, %d) = %v", c.rows, c.cols, !c.ok)
		}
	}
}

func TestParseEnv(t *testing.T) {
	e, err := parseEnv(ssh.Marshal(envMsg{"LANG", "en_GB.UTF-8"}))
	if err != nil || e != (envRequest{"LANG", "en_GB.UTF-8"}) {
		t.Fatalf("parseEnv = %+v, %v", e, err)
	}
	for name, b := range map[string][]byte{
		"empty name":    ssh.Marshal(envMsg{"", "x"}),
		"= in name":     ssh.Marshal(envMsg{"A=B", "x"}),
		"NUL in name":   ssh.Marshal(envMsg{"A\x00", "x"}),
		"NUL in value":  ssh.Marshal(envMsg{"LANG", "x\x00y"}),
		"long name":     ssh.Marshal(envMsg{strings.Repeat("A", maxSSHEnvName+1), "x"}),
		"long value":    ssh.Marshal(envMsg{"LANG", strings.Repeat("x", maxSSHEnvValue+1)}),
		"trailing byte": append(ssh.Marshal(envMsg{"LANG", "C"}), 0),
		"no value":      ssh.Marshal(stringMsg{"LANG"}),
	} {
		if e, err := parseEnv(b); err == nil {
			t.Errorf("%s: parseEnv accepted %+v", name, e)
		}
	}
}

func TestSSHEnvAllowed(t *testing.T) {
	for _, name := range []string{"LANG", "TERM", "COLORTERM", "TZ", "LC_ALL", "LC_CTYPE", "LC_MEASUREMENT", "LC_X_Y"} {
		if !sshEnvAllowed(name) {
			t.Errorf("sshEnvAllowed(%q) = false", name)
		}
	}
	for _, name := range []string{"", "PATH", "LD_PRELOAD", "HOME", "LC_", "LC_all", "LC_A1", "LANGUAGE", "lang", "TERMINFO", "SSH_AUTH_SOCK", "BASH_ENV"} {
		if sshEnvAllowed(name) {
			t.Errorf("sshEnvAllowed(%q) = true", name)
		}
	}
}

func TestParseExecSubsystemSignal(t *testing.T) {
	if cmd, err := parseExec(ssh.Marshal(stringMsg{"echo hi"})); err != nil || cmd != "echo hi" {
		t.Fatalf("parseExec = %q, %v", cmd, err)
	}
	long := strings.Repeat("x", maxSSHCommand)
	if cmd, err := parseExec(ssh.Marshal(stringMsg{long})); err != nil || cmd != long {
		t.Fatalf("parseExec of %d bytes: %v", len(long), err)
	}
	for name, b := range map[string][]byte{
		"empty":     ssh.Marshal(stringMsg{""}),
		"NUL":       ssh.Marshal(stringMsg{"a\x00b"}),
		"too long":  ssh.Marshal(stringMsg{long + "x"}),
		"no string": {0, 0, 0},
		"trailing":  append(ssh.Marshal(stringMsg{"ls"}), 'x'),
		"length":    {0xff, 0xff, 0xff, 0xff, 'a'},
	} {
		if cmd, err := parseExec(b); err == nil {
			t.Errorf("%s: parseExec accepted %q", name, cmd)
		}
	}
	if name, err := parseSubsystem(ssh.Marshal(stringMsg{"sftp"})); err != nil || name != "sftp" {
		t.Fatalf("parseSubsystem = %q, %v", name, err)
	}
	if _, err := parseSubsystem(ssh.Marshal(stringMsg{strings.Repeat("s", maxSSHSubsystem+1)})); err == nil {
		t.Error("parseSubsystem accepted a long name")
	}
	if name, err := parseSignalReq(ssh.Marshal(stringMsg{"INT"})); err != nil || name != "INT" {
		t.Fatalf("parseSignalReq = %q, %v", name, err)
	}
	if _, err := parseSignalReq(ssh.Marshal(stringMsg{strings.Repeat("S", maxSSHSignalName+1)})); err == nil {
		t.Error("parseSignalReq accepted a long name")
	}
}

func TestParseDirectTCPIP(t *testing.T) {
	d, err := parseDirectTCPIP(ssh.Marshal(directTCPIPMsg{"localhost", 8080, "127.0.0.1", 55555}))
	if err != nil || d != (directTCPIP{"localhost", 8080, "127.0.0.1", 55555}) {
		t.Fatalf("parseDirectTCPIP = %+v, %v", d, err)
	}
	for name, b := range map[string][]byte{
		"port 0":     ssh.Marshal(directTCPIPMsg{"localhost", 0, "", 0}),
		"port 65536": ssh.Marshal(directTCPIPMsg{"localhost", 65536, "", 0}),
		"no host":    ssh.Marshal(directTCPIPMsg{"", 80, "", 0}),
		"long host":  ssh.Marshal(directTCPIPMsg{strings.Repeat("h", maxSSHHost+1), 80, "", 0}),
		"cut":        ssh.Marshal(stringMsg{"localhost"}),
		"trailing":   append(ssh.Marshal(directTCPIPMsg{"localhost", 80, "", 0}), 0),
	} {
		if d, err := parseDirectTCPIP(b); err == nil {
			t.Errorf("%s: parseDirectTCPIP accepted %+v", name, d)
		}
	}
}

func TestSSHForwardTarget(t *testing.T) {
	for host, want := range map[string]string{
		"localhost":        "",
		"LocalHost":        "",
		"127.0.0.1":        "127.0.0.1",
		"127.1.2.3":        "127.1.2.3",
		"::1":              "::1",
		"[::1]":            "::1",
		"::ffff:127.0.0.1": "127.0.0.1",
	} {
		addr, ok := sshForwardTarget(host)
		got := ""
		if addr.IsValid() {
			got = addr.String()
		}
		if !ok || got != want {
			t.Errorf("sshForwardTarget(%q) = %q, %v; want %q, true", host, got, ok, want)
		}
	}
	for _, host := range []string{
		"", "0.0.0.0", "::", "10.0.0.1", "192.168.1.1", "169.254.169.254", "8.8.8.8", "example.com",
		"localhost.", "localhost.localdomain", "127.1", "0x7f.0.0.1", "0177.0.0.1", "2130706433",
		"fe80::1%lo", "::1%lo", "[::1", "::2", "::ffff:10.0.0.1", "[]", "127.0.0.1:80",
	} {
		if addr, ok := sshForwardTarget(host); ok {
			t.Errorf("sshForwardTarget(%q) = %v, true; want false", host, addr)
		}
	}
}

func TestExitPayloads(t *testing.T) {
	var st struct{ Status uint32 }
	if err := ssh.Unmarshal(exitStatusPayload(42), &st); err != nil || st.Status != 42 {
		t.Fatalf("exit-status: %+v, %v", st, err)
	}
	var sig exitSignalMsg
	if err := ssh.Unmarshal(exitSignalPayload("TERM", true), &sig); err != nil || sig.Signal != "TERM" || !sig.CoreDumped {
		t.Fatalf("exit-signal: %+v, %v", sig, err)
	}
	for name, s := range sshSignals {
		if got, ok := sshSignalName(s); !ok || got != name {
			t.Errorf("sshSignalName(%v) = %q, %v; want %q", s, got, ok, name)
		}
	}
	if name, ok := sshSignalName(syscall.SIGWINCH); ok {
		t.Errorf("sshSignalName(SIGWINCH) = %q, true", name)
	}
}

func TestSetTermModes(t *testing.T) {
	tm := unix.Termios{Lflag: unix.ECHO | unix.ICANON, Iflag: 0, Cflag: unix.CS8}
	setTermModes(&tm, []termMode{
		{ssh.ECHO, 0}, {ssh.ICRNL, 1}, {ssh.VINTR, 3}, {ssh.VERASE, 255}, {ssh.VKILL, 1 << 20},
		{ssh.TTY_OP_ISPEED, 9600}, {ssh.CS7, 0}, {ssh.CS8, 1}, {99, 1}, {ssh.IUTF8, 1},
	})
	if tm.Lflag&unix.ECHO != 0 || tm.Lflag&unix.ICANON == 0 {
		t.Errorf("Lflag %#x: want ECHO off and ICANON on", tm.Lflag)
	}
	if tm.Iflag&unix.ICRNL == 0 || tm.Iflag&unix.IUTF8 == 0 {
		t.Errorf("Iflag %#x: want ICRNL and IUTF8 on", tm.Iflag)
	}
	if tm.Cflag&unix.CSIZE != unix.CS8 {
		t.Errorf("Cflag %#x: want CS8", tm.Cflag)
	}
	if tm.Cc[unix.VINTR] != 3 || tm.Cc[unix.VERASE] != 0 || tm.Cc[unix.VKILL] != 0 {
		t.Errorf("Cc %v: want VINTR 3 and VERASE, VKILL off", tm.Cc)
	}
}

// FuzzSSHPayload checks the parsers of the SSH payloads. The first byte
// selects the parser. A parser never panics, it keeps its limits, and a
// payload that it accepts is exactly the encoding of its result.
func FuzzSSHPayload(f *testing.F) {
	f.Add(byte(0), ssh.Marshal(ptyReqMsg{Term: "xterm", Cols: 80, Rows: 24, Modes: encodeModes(termMode{ssh.ECHO, 1})}))
	f.Add(byte(1), ssh.Marshal(windowChangeMsg{Cols: 80, Rows: 24}))
	f.Add(byte(2), ssh.Marshal(envMsg{"LC_ALL", "C.UTF-8"}))
	f.Add(byte(3), ssh.Marshal(stringMsg{"echo hi"}))
	f.Add(byte(4), ssh.Marshal(stringMsg{"sftp"}))
	f.Add(byte(5), ssh.Marshal(stringMsg{"TERM"}))
	f.Add(byte(6), ssh.Marshal(directTCPIPMsg{"localhost", 8080, "127.0.0.1", 4000}))
	f.Add(byte(7), []byte("::ffff:127.0.0.1"))
	f.Add(byte(8), []byte{ssh.ECHO, 0, 0, 0, 1, ssh.VINTR, 0, 0, 0, 3, 0})
	f.Fuzz(func(t *testing.T, kind byte, b []byte) {
		switch kind % 9 {
		case 0:
			p, err := parsePTYReq(b)
			if err != nil {
				return
			}
			if len(p.Term) > maxSSHTermName || len(p.Modes) > maxSSHTermModes || len(p.modes) > maxSSHModeCount || !printableASCII(p.Term) {
				t.Fatalf("pty-req out of limits: %+v", p)
			}
			if !bytes.Equal(ssh.Marshal(ptyReqMsg{p.Term, p.Cols, p.Rows, p.Width, p.Height, string(p.Modes)}), b) {
				t.Fatal("pty-req: not the encoding of the result")
			}
			var tm unix.Termios
			setTermModes(&tm, p.modes)
		case 1:
			w, err := parseWindowChange(b)
			if err == nil && !bytes.Equal(ssh.Marshal(windowChangeMsg(w)), b) {
				t.Fatal("window-change: not the encoding of the result")
			}
		case 2:
			e, err := parseEnv(b)
			if err != nil {
				return
			}
			if e.Name == "" || len(e.Name) > maxSSHEnvName || len(e.Value) > maxSSHEnvValue ||
				strings.ContainsAny(e.Name, "=\x00") || strings.ContainsRune(e.Value, 0) {
				t.Fatalf("env out of limits: %q", e.Name)
			}
			if !bytes.Equal(ssh.Marshal(envMsg{e.Name, e.Value}), b) {
				t.Fatal("env: not the encoding of the result")
			}
		case 3:
			cmd, err := parseExec(b)
			if err != nil {
				return
			}
			if cmd == "" || len(cmd) > maxSSHCommand || strings.ContainsRune(cmd, 0) {
				t.Fatal("exec out of limits")
			}
			if !bytes.Equal(ssh.Marshal(stringMsg{cmd}), b) {
				t.Fatal("exec: not the encoding of the result")
			}
		case 4:
			name, err := parseSubsystem(b)
			if err == nil && (len(name) > maxSSHSubsystem || !bytes.Equal(ssh.Marshal(stringMsg{name}), b)) {
				t.Fatal("subsystem: out of limits or not the encoding of the result")
			}
		case 5:
			name, err := parseSignalReq(b)
			if err == nil && (len(name) > maxSSHSignalName || !bytes.Equal(ssh.Marshal(stringMsg{name}), b)) {
				t.Fatal("signal: out of limits or not the encoding of the result")
			}
		case 6:
			d, err := parseDirectTCPIP(b)
			if err != nil {
				return
			}
			if d.Host == "" || len(d.Host) > maxSSHHost || len(d.OrigHost) > maxSSHHost || d.Port == 0 || d.Port > 0xffff {
				t.Fatalf("direct-tcpip out of limits: port %d", d.Port)
			}
			if !bytes.Equal(ssh.Marshal(directTCPIPMsg(d)), b) {
				t.Fatal("direct-tcpip: not the encoding of the result")
			}
			checkForwardTarget(t, d.Host)
		case 7:
			checkForwardTarget(t, string(b))
		case 8:
			modes, err := parseTermModes(b)
			if err != nil {
				return
			}
			if len(modes) > maxSSHModeCount {
				t.Fatalf("%d terminal modes", len(modes))
			}
			for _, m := range modes {
				if m.Op == 0 || m.Op >= 160 {
					t.Fatalf("terminal mode with opcode %d", m.Op)
				}
			}
			var tm unix.Termios
			setTermModes(&tm, modes)
		}
	})
}

// checkForwardTarget checks that sshForwardTarget accepts only
// "localhost" and loopback addresses.
func checkForwardTarget(t *testing.T, host string) {
	addr, ok := sshForwardTarget(host)
	switch {
	case !ok:
	case !addr.IsValid():
		if !strings.EqualFold(host, "localhost") {
			t.Fatal("a name other than localhost is accepted")
		}
	case !addr.IsLoopback() || addr.Zone() != "" || addr.Is4In6():
		t.Fatalf("the address %v is accepted", addr)
	}
}
