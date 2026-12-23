package sshagent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Sources of an agent socket.
const (
	// SourceSettings is the ssh_agent.socket setting.
	SourceSettings = "settings"
	// SourceSystemd is the ssh-agent user service of systemd.
	SourceSystemd = "systemd"
	// SourceGCR is the SSH agent of GNOME Keyring 46 and later (gcr).
	SourceGCR = "gcr"
	// SourceGnomeKeyring is the SSH agent of older GNOME Keyring versions.
	SourceGnomeKeyring = "gnome-keyring"
	// SourceGPGAgent is the SSH socket of GnuPG.
	SourceGPGAgent = "gpg-agent"
	// Source1Password is the SSH agent of 1Password.
	Source1Password = "1password"
	// SourceBitwarden is the SSH agent of Bitwarden.
	SourceBitwarden = "bitwarden"
	// SourceLaunchd is the SSH_AUTH_SOCK value of launchd on macOS.
	SourceLaunchd = "launchd"
)

// dialTimeout limits each test connection of Discover.
const dialTimeout = 2 * time.Second

// Socket is an agent socket of the host user.
type Socket struct {
	// Path is the path of the socket, as it was configured or found.
	Path string
	// Source tells where the path comes from (SourceSettings, SourceGCR and
	// the other Source constants).
	Source string
}

// SocketError tells why an agent socket is not safe to use or does not
// answer. It contains no secret.
type SocketError struct {
	Path   string
	Reason string
	// Err is the cause, or nil.
	Err error
}

func (e *SocketError) Error() string { return "SSH agent socket " + e.Path + " " + e.Reason }

func (e *SocketError) Unwrap() error { return e.Err }

// Attempt is one socket that Discover tried.
type Attempt struct {
	Socket Socket
	Err    error
}

// DiscoverError tells that Discover found no agent socket that passes the
// checks.
type DiscoverError struct {
	// Configured is true when the path came from ssh_agent.socket.
	Configured bool
	// Tried lists each socket that Discover tried, in order.
	Tried []Attempt
}

func (e *DiscoverError) Error() string {
	if e.Configured && len(e.Tried) == 1 {
		return e.Tried[0].Err.Error() + " (ssh_agent.socket in settings.yaml)"
	}
	// Tell about the first socket that exists but fails a check. A missing
	// socket is normal for most entries of the list.
	for _, a := range e.Tried {
		if !errors.Is(a.Err, fs.ErrNotExist) {
			return "found no usable SSH agent socket: " + a.Err.Error()
		}
	}
	return "found no SSH agent socket; set ssh_agent.socket in settings.yaml"
}

// Unwrap returns the errors of the sockets that Discover tried.
func (e *DiscoverError) Unwrap() []error {
	errs := make([]error, 0, len(e.Tried))
	for _, a := range e.Tried {
		errs = append(errs, a.Err)
	}
	return errs
}

// Candidate is an entry of the fixed discovery list.
type Candidate struct {
	Path   string
	Source string
}

// env holds the values that discovery reads from the host. Tests replace it.
type env struct {
	uid        int
	home       string
	runtimeDir string
	// launchd returns the SSH_AUTH_SOCK value of launchd. It is nil when
	// the host has no launchd.
	launchd func(context.Context) (string, error)
	// first are the entries of the discovery list that only this OS has,
	// for example the agent pipe of Windows. They come first.
	first []Candidate
}

func hostEnv() env {
	home, _ := os.UserHomeDir()
	return env{uid: os.Getuid(), home: home, runtimeDir: runtimeDir(), launchd: launchdSocket, first: osCandidates}
}

// Candidates returns the fixed discovery list for this host, with no
// launchd entry. An entry whose folder is not known (no runtime folder or no
// home folder) is not in the list.
func Candidates() []Candidate { return hostEnv().candidates() }

func (e env) candidates() []Candidate {
	c := append([]Candidate(nil), e.first...)
	if e.runtimeDir != "" {
		c = append(c,
			Candidate{filepath.Join(e.runtimeDir, "ssh-agent.socket"), SourceSystemd},
			Candidate{filepath.Join(e.runtimeDir, "gcr", "ssh"), SourceGCR},
			Candidate{filepath.Join(e.runtimeDir, "keyring", "ssh"), SourceGnomeKeyring},
			Candidate{filepath.Join(e.runtimeDir, "gnupg", "S.gpg-agent.ssh"), SourceGPGAgent},
		)
	}
	if e.home != "" {
		c = append(c,
			Candidate{filepath.Join(e.home, ".1password", "agent.sock"), Source1Password},
			Candidate{filepath.Join(e.home, ".bitwarden-ssh-agent.sock"), SourceBitwarden},
		)
	}
	return c
}

// Discover finds the agent socket of the host user. When configured is not
// empty, it is the only socket that Discover tries: a path that does not
// exist means that no agent is available. A leading "~/" is the home folder
// of the daemon user. Otherwise Discover tries the fixed list (see the
// package documentation). It never reads SSH_AUTH_SOCK from the environment.
//
// Discover connects to each socket to check it, and closes the connection.
// The error is a *DiscoverError.
func Discover(configured string) (Socket, error) {
	return hostEnv().discover(context.Background(), configured)
}

func (e env) discover(ctx context.Context, configured string) (Socket, error) {
	if configured != "" {
		s := Socket{Path: configured, Source: SourceSettings}
		err := e.try(ctx, &s)
		if err != nil {
			return Socket{}, &DiscoverError{Configured: true, Tried: []Attempt{{s, err}}}
		}
		return s, nil
	}
	de := &DiscoverError{}
	for _, c := range e.candidates() {
		s := Socket{Path: c.Path, Source: c.Source}
		if err := e.try(ctx, &s); err != nil {
			de.Tried = append(de.Tried, Attempt{s, err})
			continue
		}
		return s, nil
	}
	if e.launchd != nil {
		s := Socket{Source: SourceLaunchd}
		lctx, cancel := context.WithTimeout(ctx, dialTimeout)
		p, err := e.launchd(lctx)
		cancel()
		switch {
		case err != nil:
			de.Tried = append(de.Tried, Attempt{s, &SocketError{Path: "(launchd)", Reason: "is not known", Err: err}})
		case p != "":
			s.Path = p
			if err := e.try(ctx, &s); err != nil {
				de.Tried = append(de.Tried, Attempt{s, err})
			} else {
				return s, nil
			}
		}
	}
	return Socket{}, de
}

// try expands the path of s, then connects to it and closes the connection.
func (e env) try(ctx context.Context, s *Socket) error {
	p, err := expandPath(s.Path, e.home)
	if err != nil {
		return err
	}
	s.Path = p
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	c, err := dial(ctx, p, e.uid)
	if err != nil {
		return err
	}
	return c.Close()
}

// expandPath expands a leading "~/" and refuses a relative path.
func expandPath(p, home string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home == "" {
			return "", &SocketError{Path: p, Reason: "starts with ~/, but the home folder is not known"}
		}
		p = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(p) {
		return "", &SocketError{Path: p, Reason: "is not an absolute path"}
	}
	return filepath.Clean(p), nil
}

// Dial connects to the agent socket. It does all checks again for each
// connection (see the package documentation), so a socket that changes
// after Discover cannot pass.
func (s Socket) Dial(ctx context.Context) (net.Conn, error) {
	home, _ := os.UserHomeDir()
	p, err := expandPath(s.Path, home)
	if err != nil {
		return nil, err
	}
	return dial(ctx, p, os.Getuid())
}

// dial checks the socket at path, connects to it and checks the peer. uid is
// the user ID of the daemon. A named pipe path (\\.\pipe\NAME, Windows only)
// goes to dialPipe, which checks the process that serves the pipe.
func dial(ctx context.Context, path string, uid int) (net.Conn, error) {
	if isPipePath(path) {
		return dialPipe(ctx, path)
	}
	resolved, err := checkSocket(path, uid)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", resolved)
	if err != nil {
		return nil, &SocketError{Path: path, Reason: "does not answer (" + rootCause(err) + ")", Err: err}
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, &SocketError{Path: path, Reason: "is not a Unix socket"}
	}
	peer, err := peerUID(uc)
	if err != nil {
		c.Close()
		return nil, &SocketError{Path: path, Reason: "gives no peer credentials", Err: err}
	}
	if peer != uid && peer != 0 {
		c.Close()
		return nil, &SocketError{Path: path, Reason: fmt.Sprintf("is served by a process of another user (uid %d)", peer)}
	}
	return c, nil
}

// checkSocket resolves symbolic links in path and checks the socket and its
// folder. It returns the resolved path, which dial connects to.
func checkSocket(path string, uid int) (string, error) {
	resolved, err := realpath.Eval(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &SocketError{Path: path, Reason: "does not exist", Err: err}
		}
		return "", &SocketError{Path: path, Reason: "cannot be read", Err: err}
	}
	fi, err := os.Lstat(resolved)
	if err != nil {
		return "", &SocketError{Path: path, Reason: "cannot be read", Err: err}
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return "", &SocketError{Path: path, Reason: "is not a socket"}
	}
	owner, ok := fileOwner(fi)
	if !ok {
		return "", &SocketError{Path: path, Reason: noOwnerReason()}
	}
	if owner != uid {
		return "", &SocketError{Path: path, Reason: fmt.Sprintf("belongs to another user (uid %d)", owner)}
	}
	dir := filepath.Dir(resolved)
	di, err := os.Stat(dir)
	if err != nil {
		return "", &SocketError{Path: path, Reason: "is in a folder that cannot be read", Err: err}
	}
	owner, ok = fileOwner(di)
	if !ok {
		return "", &SocketError{Path: path, Reason: noOwnerReason()}
	}
	if owner != uid && owner != 0 {
		return "", &SocketError{Path: path, Reason: fmt.Sprintf("is in the folder %s of another user (uid %d)", dir, owner)}
	}
	if di.Mode().Perm()&0o022 != 0 {
		return "", &SocketError{Path: path, Reason: fmt.Sprintf("is in the folder %s that other users can change (mode %04o)", dir, di.Mode().Perm())}
	}
	return resolved, nil
}

// noOwnerReason is the reason for a socket on a system that gives no user
// ID for a file. No socket passes the checks there.
func noOwnerReason() string {
	r := "cannot be checked, because this system gives no user ID for a socket"
	if len(osCandidates) > 0 {
		r += "; use the agent pipe " + osCandidates[0].Path
	}
	return r
}

// rootCause returns the text of the innermost error, for example
// "connection refused". It has no path, so a message does not repeat it.
func rootCause(err error) string {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err.Error()
		}
		err = next
	}
}

// Key is the public data of a key in the host agent.
type Key struct {
	// Fingerprint is the SHA256 fingerprint, for example
	// "SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s". For a
	// certificate, it is the fingerprint of the key in the certificate, as
	// ssh-add -l shows it.
	Fingerprint string
	// Type is the key type, for example "ssh-ed25519".
	Type string
	// Comment is the comment of the key, with no control characters.
	Comment string
}

// KeyOf returns the public data of an agent key.
func KeyOf(k *agent.Key) Key {
	return Key{Fingerprint: keyFingerprint(k.Blob), Type: cleanText(k.Format, maxTypeText), Comment: cleanText(k.Comment, maxCommentText)}
}

// Info is the state of the host agent, for "sandpit doctor" and the system
// information of the API. It has public data only.
type Info struct {
	Available bool
	Socket    string
	Source    string
	// Error tells why no agent is available. It is empty when Available is
	// true.
	Error string
	Keys  []Key
}

// Probe finds the agent socket with Discover and lists the keys of the
// agent. ctx limits the time of the list request.
func Probe(ctx context.Context, configured string) Info {
	return hostEnv().probe(ctx, configured)
}

func (e env) probe(ctx context.Context, configured string) Info {
	s, err := e.discover(ctx, configured)
	if err != nil {
		return Info{Error: err.Error()}
	}
	info := Info{Socket: s.Path, Source: s.Source}
	c, err := dial(ctx, s.Path, e.uid)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	defer c.Close()
	if d, ok := ctx.Deadline(); ok {
		c.SetDeadline(d) //nolint:errcheck // A failed deadline only removes the time limit.
	}
	// A cancel of ctx with no deadline also stops the list request.
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	keys, err := agent.NewClient(c).List()
	if err != nil {
		info.Error = "the SSH agent does not list its keys: " + err.Error()
		return info
	}
	info.Available = true
	for _, k := range keys {
		info.Keys = append(info.Keys, KeyOf(k))
	}
	return info
}
