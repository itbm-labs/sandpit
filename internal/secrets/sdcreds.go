package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// credName is the credential name that systemd-creds puts in the encrypted
// file. Decryption checks it.
const credName = "sandpit-secrets"

// sdCredsTimeout limits each systemd-creds command, so that a command that
// waits for a password prompt cannot stop the daemon.
var sdCredsTimeout = 10 * time.Second

// crypter encrypts the secret file.
type crypter interface {
	// mode is a short name for errors, for example "systemd-creds --user".
	mode() string
	encrypt(plain []byte) ([]byte, error)
	decrypt(data []byte) ([]byte, error)
}

// sdCreds runs systemd-creds. With user set, it uses the per-user key
// (systemd 256 and later); else it uses the host key, which works only when
// the process can read it (usually root).
type sdCreds struct {
	bin  string
	user bool
}

func (c *sdCreds) mode() string {
	if c.user {
		return "systemd-creds --user"
	}
	return "systemd-creds"
}

func (c *sdCreds) encrypt(plain []byte) ([]byte, error) {
	return c.run("encrypt", plain)
}

func (c *sdCreds) decrypt(data []byte) ([]byte, error) {
	return c.run("decrypt", data)
}

func (c *sdCreds) run(verb string, in []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sdCredsTimeout)
	defer cancel()
	var args []string
	if c.user {
		args = append(args, "--user")
	}
	args = append(args, verb, "--name="+credName)
	if verb == "decrypt" {
		args = append(args, "--newline=no")
	}
	args = append(args, "-", "-")
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Stdin = bytes.NewReader(in)
	var stdout bytes.Buffer
	stderr := &capBuffer{max: 4096}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	// No terminal, no pager, no colours: the command must never wait for a
	// password prompt.
	cmd.Env = append(os.Environ(), "SYSTEMD_PAGER=cat", "SYSTEMD_COLORS=0", "SYSTEMD_LOG_LEVEL=err")
	// WaitDelay bounds the wait for the output pipes after the command
	// ends. One second was too short on a busy host.
	cmd.WaitDelay = 5 * time.Second
	setNoTTY(cmd)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s %s did not finish in %s", c.mode(), verb, sdCredsTimeout)
		}
		msg := lastLine(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s %s: %s", c.mode(), verb, msg)
	}
	if stdout.Len() == 0 {
		return nil, fmt.Errorf("%s %s: no output", c.mode(), verb)
	}
	return stdout.Bytes(), nil
}

// probe tells if the mode works: it encrypts and decrypts a test value.
func (c *sdCreds) probe() bool {
	want := []byte("sandpit-probe")
	enc, err := c.encrypt(want)
	if err != nil {
		return false
	}
	got, err := c.decrypt(enc)
	return err == nil && bytes.Equal(got, want)
}

// findCrypters returns the systemd-creds modes that work on this host, the
// best first. The user mode comes first, because it needs no root. The host
// key mode comes only if it works with no prompt.
func findCrypters() []crypter {
	bin := sdCredsPath()
	if bin == "" {
		return nil
	}
	var out []crypter
	for _, user := range []bool{true, false} {
		c := &sdCreds{bin: bin, user: user}
		if c.probe() {
			out = append(out, c)
		}
	}
	return out
}

// sdCredsPath finds the systemd-creds program. Tests change it.
var sdCredsPath = func() string {
	p, err := exec.LookPath("systemd-creds")
	if err != nil {
		return ""
	}
	return p
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// capBuffer keeps the first max bytes that are written to it.
type capBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *capBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (b *capBuffer) String() string { return b.buf.String() }

// errNoCrypter is returned when the secret file is encrypted and no
// systemd-creds mode can decrypt it.
var errNoCrypter = errors.New("the secret file is encrypted with systemd-creds, but systemd-creds cannot decrypt it on this host")
