//go:build linux

package agent

import (
	"encoding/binary"
	"errors"
	"strings"
)

// The payloads of the SSH requests and channels that the SSH server reads
// (RFC 4254). The SSH client writes them, so the parsers treat them as
// untrusted data. Each string has a length limit. A payload with fewer or
// more bytes than its fields is refused, as OpenSSH refuses it.

const (
	// maxSSHTermName is the longest terminal name of a pty-req request.
	maxSSHTermName = 256
	// maxSSHTermModes is the longest encoded terminal modes of a pty-req
	// request.
	maxSSHTermModes = 4096
	// maxSSHModeCount is the largest number of terminal modes.
	maxSSHModeCount = 256
	// maxSSHEnvName and maxSSHEnvValue limit a variable of an env
	// request.
	maxSSHEnvName  = 64
	maxSSHEnvValue = 4096
	// maxSSHCommand is the longest command of an exec request.
	maxSSHCommand = 256 << 10
	// maxSSHSignalName is the longest signal name of a signal request.
	maxSSHSignalName = 32
	// maxSSHSubsystem is the longest subsystem name.
	maxSSHSubsystem = 64
	// maxSSHHost is the longest host of a direct-tcpip channel.
	maxSSHHost = 255
)

// errSSHPayload is the error of a payload that is not valid. It holds no
// data of the payload.
var errSSHPayload = errors.New("the SSH request is not valid")

// sshReader reads the fields of an SSH payload. After the first error,
// each read gives a zero value and the error stays.
type sshReader struct {
	b   []byte
	bad bool
}

func (r *sshReader) uint32() uint32 {
	if r.bad || len(r.b) < 4 {
		r.bad = true
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *sshReader) bool() bool {
	if r.bad || len(r.b) < 1 {
		r.bad = true
		return false
	}
	v := r.b[0] != 0
	r.b = r.b[1:]
	return v
}

// bytes reads a string field of at most max bytes.
func (r *sshReader) bytes(max int) []byte {
	n := r.uint32()
	if r.bad || uint64(n) > uint64(max) || uint64(n) > uint64(len(r.b)) {
		r.bad = true
		return nil
	}
	v := r.b[:n:n]
	r.b = r.b[n:]
	return v
}

func (r *sshReader) string(max int) string { return string(r.bytes(max)) }

// end returns errSSHPayload when a read failed or when bytes are left.
func (r *sshReader) end() error {
	if r.bad || len(r.b) != 0 {
		return errSSHPayload
	}
	return nil
}

// ptyRequest is the payload of a pty-req request.
type ptyRequest struct {
	Term          string
	Cols, Rows    uint32
	Width, Height uint32 // in pixels
	// Modes are the encoded terminal modes, and modes the parsed form.
	Modes []byte
	modes []termMode
}

// termMode is one encoded terminal mode: an opcode and its argument.
type termMode struct {
	Op  byte
	Arg uint32
}

// parsePTYReq reads a pty-req payload. The terminal name has only
// printable ASCII characters.
func parsePTYReq(b []byte) (ptyRequest, error) {
	r := sshReader{b: b}
	p := ptyRequest{
		Term:   r.string(maxSSHTermName),
		Cols:   r.uint32(),
		Rows:   r.uint32(),
		Width:  r.uint32(),
		Height: r.uint32(),
		Modes:  r.bytes(maxSSHTermModes),
	}
	if err := r.end(); err != nil {
		return ptyRequest{}, err
	}
	if !printableASCII(p.Term) {
		return ptyRequest{}, errSSHPayload
	}
	modes, err := parseTermModes(p.Modes)
	if err != nil {
		return ptyRequest{}, err
	}
	p.modes = modes
	return p, nil
}

// parseTermModes reads encoded terminal modes (RFC 4254, section 8).
// Opcode 0 (TTY_OP_END) ends the list. Opcodes 1 to 159 have a uint32
// argument. Opcodes 160 to 255 are not defined, and they stop the parse.
// An argument that is cut off, and more than maxSSHModeCount modes, are
// errors.
func parseTermModes(b []byte) ([]termMode, error) {
	var out []termMode
	for len(b) > 0 {
		op := b[0]
		if op == 0 || op >= 160 {
			break
		}
		if len(b) < 5 || len(out) == maxSSHModeCount {
			return nil, errSSHPayload
		}
		out = append(out, termMode{Op: op, Arg: binary.BigEndian.Uint32(b[1:5])})
		b = b[5:]
	}
	return out, nil
}

// windowChange is the payload of a window-change request.
type windowChange struct {
	Cols, Rows    uint32
	Width, Height uint32
}

// parseWindowChange reads a window-change payload.
func parseWindowChange(b []byte) (windowChange, error) {
	r := sshReader{b: b}
	w := windowChange{Cols: r.uint32(), Rows: r.uint32(), Width: r.uint32(), Height: r.uint32()}
	if err := r.end(); err != nil {
		return windowChange{}, err
	}
	return w, nil
}

// envRequest is the payload of an env request.
type envRequest struct {
	Name, Value string
}

// parseEnv reads an env payload. The name is not empty and has no '='
// or NUL byte. The value has no NUL byte. The caller checks the name
// against the allow list (sshEnvAllowed).
func parseEnv(b []byte) (envRequest, error) {
	r := sshReader{b: b}
	e := envRequest{Name: r.string(maxSSHEnvName), Value: r.string(maxSSHEnvValue)}
	if err := r.end(); err != nil {
		return envRequest{}, err
	}
	if e.Name == "" || strings.ContainsAny(e.Name, "=\x00") || strings.ContainsRune(e.Value, 0) {
		return envRequest{}, errSSHPayload
	}
	return e, nil
}

// sshEnvAllowed tells if an env request can set the variable name: LANG,
// a locale variable LC_*, TERM, COLORTERM or TZ. The other variables of
// the client never get into the guest.
func sshEnvAllowed(name string) bool {
	switch name {
	case "LANG", "TERM", "COLORTERM", "TZ":
		return true
	}
	rest, ok := strings.CutPrefix(name, "LC_")
	if !ok || rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if c := rest[i]; (c < 'A' || c > 'Z') && c != '_' {
			return false
		}
	}
	return true
}

// parseExec reads the command of an exec request. The command is not
// empty and has no NUL byte.
func parseExec(b []byte) (string, error) {
	r := sshReader{b: b}
	cmd := r.string(maxSSHCommand)
	if err := r.end(); err != nil {
		return "", err
	}
	if cmd == "" || strings.ContainsRune(cmd, 0) {
		return "", errSSHPayload
	}
	return cmd, nil
}

// parseSubsystem reads the name of a subsystem request.
func parseSubsystem(b []byte) (string, error) {
	r := sshReader{b: b}
	name := r.string(maxSSHSubsystem)
	if err := r.end(); err != nil {
		return "", err
	}
	return name, nil
}

// parseSignalReq reads the signal name of a signal request, for example
// "INT". The name has no "SIG" prefix.
func parseSignalReq(b []byte) (string, error) {
	r := sshReader{b: b}
	name := r.string(maxSSHSignalName)
	if err := r.end(); err != nil {
		return "", err
	}
	return name, nil
}

// directTCPIP is the extra data of a direct-tcpip channel.
type directTCPIP struct {
	Host     string
	Port     uint32
	OrigHost string
	OrigPort uint32
}

// parseDirectTCPIP reads the extra data of a direct-tcpip channel. The
// port is 1 to 65535.
func parseDirectTCPIP(b []byte) (directTCPIP, error) {
	r := sshReader{b: b}
	d := directTCPIP{
		Host:     r.string(maxSSHHost),
		Port:     r.uint32(),
		OrigHost: r.string(maxSSHHost),
		OrigPort: r.uint32(),
	}
	if err := r.end(); err != nil {
		return directTCPIP{}, err
	}
	if d.Host == "" || d.Port == 0 || d.Port > 0xffff {
		return directTCPIP{}, errSSHPayload
	}
	return d, nil
}

// sshString encodes a string field.
func sshString(s string) []byte {
	b := make([]byte, 4, 4+len(s))
	binary.BigEndian.PutUint32(b, uint32(len(s)))
	return append(b, s...)
}

// exitStatusPayload is the payload of an exit-status request.
func exitStatusPayload(code uint32) []byte {
	return binary.BigEndian.AppendUint32(nil, code)
}

// exitSignalPayload is the payload of an exit-signal request: the signal
// name with no "SIG" prefix, the core dump flag, an empty message and an
// empty language tag.
func exitSignalPayload(name string, core bool) []byte {
	b := sshString(name)
	if core {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	b = append(b, sshString("")...)
	return append(b, sshString("")...)
}
