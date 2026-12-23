package sshagent

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// The bounded agent of ssh-agent@1 (Kit Specification v3).
//
// A kit can ask for the SSH agent of the user with limits: the SSHSIG
// namespaces that the agent signs (BoundedOptions.Sign), and the servers
// that the agent logs in to (BoundedOptions.Authenticate). Bounded is the agent that the
// sandbox then sees. It wraps another agent: a Filter when the user
// selects keys, or the connection to the host agent. Serve sends it only
// the list, sign and extension requests.
//
// Bounded applies these rules:
//
//   - A list request goes to the inner agent.
//   - Only the extension session-bind@openssh.com goes on, after Bounded
//     checks its signature. Bounded keeps each checked session binding of
//     the connection, also when the inner agent does not know the
//     extension. A binding that is not valid gets SSH_AGENT_FAILURE, and
//     never goes to the inner agent. Each other extension gets
//     SSH_AGENT_FAILURE.
//   - With Unrestricted, each sign request goes to the inner agent.
//   - Otherwise, an SSHSIG signature goes on only when its namespace is in
//     Sign. A login signature goes on only when all of these are true: a
//     checked binding of the same connection, which is not a forwarding
//     binding, has the session identifier of the login; KnownHosts gives
//     the host key of the binding to a server of Authenticate; the user
//     of the login is the user of that entry, when the entry names one;
//     the key and the algorithm in the login are the key of the request
//     and an algorithm of that key; and, for the method
//     publickey-hostbound-v00@openssh.com, the host key in the login is
//     the host key of the binding. Each other sign request gets
//     SSH_AGENT_FAILURE, and never goes to the inner agent.
//
// The host keys come from files of the host (ReadKnownHosts), never from
// the sandbox.

// ReasonOutOfBounds is the reason of a SignEvent for a sign request that
// the bounds of the kit grant refuse.
const ReasonOutOfBounds = "out-of-bounds"

// Limits of the known hosts files.
const (
	// MaxKnownHostsFile is the largest known hosts file that
	// ReadKnownHosts reads, in bytes.
	MaxKnownHostsFile = 4 << 20
	// maxKnownHostsLine is the longest line that a known hosts file can
	// have. Bounded skips a longer line.
	maxKnownHostsLine = 64 << 10
)

// ErrOutOfBounds is the error of a sign request that the bounds of the kit
// grant refuse. It contains no guest data.
var ErrOutOfBounds = errors.New("the kit grant of the SSH agent does not allow this signature")

// errBindRefused is the error of a session binding that Bounded refuses.
// It wraps agent.ErrExtensionUnsupported, so that Serve answers with
// SSH_AGENT_FAILURE.
var errBindRefused = refusedError{}

type refusedError struct{}

func (refusedError) Error() string { return "the session binding is refused" }
func (refusedError) Unwrap() error { return agent.ErrExtensionUnsupported }

// Destination is one server of BoundedOptions.Authenticate.
type Destination struct {
	// User is the user of the login, or "" for each user.
	User string
	// Host is the host name of the server: a lowercase DNS name.
	Host string
}

// ParseDestination reads a server of ssh-agent@1: "host" or "user@host".
func ParseDestination(s string) (Destination, bool) {
	user, host, found := strings.Cut(s, "@")
	if !found {
		user, host = "", s
	}
	if found && user == "" || host == "" || strings.Contains(host, "@") {
		return Destination{}, false
	}
	return Destination{User: user, Host: strings.ToLower(host)}, true
}

// BoundedOptions configure a Bounded agent.
type BoundedOptions struct {
	// Unrestricted passes each sign request to the inner agent.
	Unrestricted bool
	// Sign are the SSHSIG namespaces that the agent signs, for example
	// "git".
	Sign []string
	// Authenticate are the servers that the agent logs in to.
	Authenticate []Destination
	// KnownHosts gives the host keys of the servers. Nil gives no host
	// key, so the agent makes no login.
	KnownHosts *KnownHosts
	// OnSign is called once for each sign request that Bounded refuses.
	// With ReportAll, it is also called for each sign request that goes to
	// the inner agent, after the inner agent answers. It can be nil.
	OnSign func(SignEvent)
	// ReportAll reports the sign requests that go to the inner agent. Do
	// not set it when the inner agent is a Filter: the Filter reports
	// them.
	ReportAll bool
}

// Bounded is the agent of a kit grant of ssh-agent@1. Use one Bounded for
// each guest connection. It is safe for concurrent use.
type Bounded struct {
	inner agent.ExtendedAgent
	opts  BoundedOptions

	mu    sync.Mutex
	binds []SessionBind
}

var _ agent.ExtendedAgent = (*Bounded)(nil)

// NewBounded returns a Bounded agent over inner.
func NewBounded(inner agent.ExtendedAgent, opts BoundedOptions) *Bounded {
	opts.Sign = slices.Clone(opts.Sign)
	opts.Authenticate = slices.Clone(opts.Authenticate)
	return &Bounded{inner: inner, opts: opts}
}

// List returns the keys of the inner agent.
func (b *Bounded) List() ([]*agent.Key, error) { return b.inner.List() }

// Sign signs data when the bounds allow it.
func (b *Bounded) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return b.SignWithFlags(key, data, 0)
}

// SignWithFlags signs data when the bounds allow it. It refuses a request
// out of the bounds without a call to the inner agent.
func (b *Bounded) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	purpose, ns, ok := b.admit(key, data, flags)
	blob := key.Marshal()
	ev := SignEvent{
		Fingerprint: keyFingerprint(blob),
		KeyType:     cleanText(key.Type(), maxTypeText),
		Purpose:     purpose,
		Namespace:   cleanText(ns, maxNameText),
	}
	if !ok {
		ev.Decision, ev.Reason = DecisionDenied, ReasonOutOfBounds
		b.report(ev)
		return nil, ErrOutOfBounds
	}
	// Send only the RSA SHA-2 flags to the inner agent, as Filter does.
	sig, err := b.inner.SignWithFlags(key, data, flags&(agent.SignatureFlagRsaSha256|agent.SignatureFlagRsaSha512))
	if b.opts.ReportAll {
		ev.Decision, ev.Reason = DecisionAllowed, ReasonNoConfirm
		if err != nil {
			ev.Decision, ev.Reason = DecisionFailed, ReasonAgentError
		}
		b.report(ev)
	}
	return sig, err
}

func (b *Bounded) report(ev SignEvent) {
	if b.opts.OnSign != nil {
		b.opts.OnSign(ev)
	}
}

// admit tells if the bounds allow the sign request. It also returns the
// purpose of the data, and the namespace of an SSHSIG signature.
func (b *Bounded) admit(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (purpose, ns string, ok bool) {
	if raw, isSig := sshsigNamespace(data); isSig {
		ns = string(raw)
		return PurposeSSHSig, ns, b.opts.Unrestricted || slices.Contains(b.opts.Sign, ns)
	}
	if l, isLogin := parseLogin(data); isLogin {
		return PurposeAuth, "", b.opts.Unrestricted || b.admitLogin(key, l, flags)
	}
	return PurposeUnknown, "", b.opts.Unrestricted
}

// admitLogin tells if the bounds allow the login l with the key of the
// request.
func (b *Bounded) admitLogin(key ssh.PublicKey, l login, flags agent.SignatureFlags) bool {
	if len(b.opts.Authenticate) == 0 || b.opts.KnownHosts == nil {
		return false
	}
	if !bytes.Equal(l.key, key.Marshal()) {
		return false
	}
	pk, err := ssh.ParsePublicKey(l.key)
	if err != nil || !loginAlgorithm(pk, l.alg, flags) {
		return false
	}
	b.mu.Lock()
	binds := slices.Clone(b.binds)
	b.mu.Unlock()
	for _, bd := range binds {
		if bd.Forwarding || !bytes.Equal(bd.SessionID, l.sid) {
			continue
		}
		if l.hostbound && !bytes.Equal(bd.HostKey, l.hostKey) {
			continue
		}
		for _, d := range b.opts.Authenticate {
			if d.User != "" && d.User != l.user {
				continue
			}
			if b.opts.KnownHosts.Trusts(d.Host, bd.HostKey) {
				return true
			}
		}
	}
	return false
}

// loginAlgorithm tells if alg is a signature algorithm of the key pk, and
// if the flags of the request ask for that algorithm.
func loginAlgorithm(pk ssh.PublicKey, alg string, flags agent.SignatureFlags) bool {
	rsaFlags := flags & (agent.SignatureFlagRsaSha256 | agent.SignatureFlagRsaSha512)
	var plain, sha256, sha512 string
	switch pk.Type() {
	case ssh.KeyAlgoRSA:
		plain, sha256, sha512 = ssh.KeyAlgoRSA, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512
	case ssh.CertAlgoRSAv01:
		plain, sha256, sha512 = ssh.CertAlgoRSAv01, ssh.CertAlgoRSASHA256v01, ssh.CertAlgoRSASHA512v01
	default:
		return alg == pk.Type()
	}
	switch alg {
	case plain:
		return rsaFlags == 0
	case sha256:
		return rsaFlags == agent.SignatureFlagRsaSha256
	case sha512:
		return rsaFlags == agent.SignatureFlagRsaSha512
	}
	return false
}

// Extension passes session-bind@openssh.com to the inner agent after it
// checks and keeps the binding. It refuses all other extensions.
func (b *Bounded) Extension(extensionType string, contents []byte) ([]byte, error) {
	if extensionType != ExtSessionBind {
		return nil, agent.ErrExtensionUnsupported
	}
	bd, err := ParseSessionBind(contents)
	if err != nil || bd.Verify() != nil {
		return nil, errBindRefused
	}
	b.mu.Lock()
	if len(b.binds) >= maxBinds {
		b.mu.Unlock()
		return nil, errBindRefused
	}
	b.binds = append(b.binds, bd)
	b.mu.Unlock()
	if _, err := b.inner.Extension(extensionType, contents); err != nil {
		// Bounded keeps the binding for its own checks. The answer to
		// the guest is SSH_AGENT_FAILURE, as from an agent that does not
		// know the extension.
		return nil, errBindRefused
	}
	return nil, nil
}

// Add refuses to add a key.
func (b *Bounded) Add(agent.AddedKey) error { return ErrNotAllowed }

// Remove refuses to remove a key.
func (b *Bounded) Remove(ssh.PublicKey) error { return ErrNotAllowed }

// RemoveAll refuses to remove the keys.
func (b *Bounded) RemoveAll() error { return ErrNotAllowed }

// Lock refuses to lock the agent.
func (b *Bounded) Lock([]byte) error { return ErrNotAllowed }

// Unlock refuses to unlock the agent.
func (b *Bounded) Unlock([]byte) error { return ErrNotAllowed }

// Signers gives no signers.
func (b *Bounded) Signers() ([]ssh.Signer, error) { return nil, ErrNotAllowed }

// sshsigNamespace returns the namespace of SSHSIG signed data
// (PROTOCOL.sshsig), with no change. ok is false for other data.
func sshsigNamespace(data []byte) (ns []byte, ok bool) {
	rest, ok := bytes.CutPrefix(data, []byte(sshsigMagic))
	if !ok {
		return nil, false
	}
	ns, rest, ok = readString(rest)
	if !ok || len(ns) == 0 {
		return nil, false
	}
	for range 3 { // reserved, hash algorithm, hash
		if _, rest, ok = readString(rest); !ok {
			return nil, false
		}
	}
	if len(rest) != 0 {
		return nil, false
	}
	return ns, true
}

// login is the signed data of a public key login, with no change.
type login struct {
	sid       []byte
	user      string
	alg       string
	key       []byte
	hostbound bool
	hostKey   []byte
}

// parseLogin reads the signed data of a public key login (see
// parseUserAuth). ok is false for other data.
func parseLogin(data []byte) (login, bool) {
	sid, rest, ok := readString(data)
	if !ok || len(sid) == 0 || len(sid) > maxSessionID || len(rest) < 1 || rest[0] != msgUserAuth {
		return login{}, false
	}
	user, rest, ok := readString(rest[1:])
	if !ok {
		return login{}, false
	}
	if _, rest, ok = readString(rest); !ok { // service
		return login{}, false
	}
	method, rest, ok := readString(rest)
	if !ok || string(method) != methodPubkey && string(method) != methodHostKey {
		return login{}, false
	}
	if len(rest) < 1 || rest[0] != 1 {
		return login{}, false
	}
	alg, rest, ok := readString(rest[1:])
	if !ok {
		return login{}, false
	}
	key, rest, ok := readString(rest)
	if !ok || len(key) == 0 {
		return login{}, false
	}
	l := login{sid: sid, user: string(user), alg: string(alg), key: key}
	if string(method) == methodHostKey {
		hk, r, ok := readString(rest)
		if !ok || len(hk) == 0 {
			return login{}, false
		}
		l.hostbound, l.hostKey, rest = true, hk, r
	}
	if len(rest) != 0 {
		return login{}, false
	}
	return l, true
}

// KnownHosts holds the host keys of a known hosts file of OpenSSH. It is
// safe for concurrent use after ParseKnownHosts.
type KnownHosts struct {
	entries []knownHost
}

// knownHost is one line of a known hosts file.
type knownHost struct {
	revoked  bool
	patterns []string
	key      []byte
}

// ParseKnownHosts reads the lines of known hosts files. It skips a line
// that is not valid, a line longer than 64 KiB, and a line with the
// marker @cert-authority: Bounded checks plain host keys only. A line with
// the marker @revoked revokes its key for all hosts.
func ParseKnownHosts(data []byte) *KnownHosts {
	k := &KnownHosts{}
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		if len(line) > maxKnownHostsLine {
			continue
		}
		k.addLine(line)
	}
	return k
}

// addLine adds one line of a known hosts file.
func (k *KnownHosts) addLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] == '#' {
		return
	}
	marker, hosts, pk, _, _, err := ssh.ParseKnownHosts(line)
	if err != nil || pk == nil {
		return
	}
	e := knownHost{key: pk.Marshal()}
	switch marker {
	case "":
		e.patterns = slices.Clone(hosts)
	case "revoked":
		e.revoked = true
	default:
		return
	}
	k.entries = append(k.entries, e)
}

// Trusts tells if the known hosts give the key blob hostKey to the server
// host (on port 22), and do not revoke it.
func (k *KnownHosts) Trusts(host string, hostKey []byte) bool {
	if k == nil || host == "" {
		return false
	}
	host = strings.ToLower(host)
	trusted := false
	for _, e := range k.entries {
		if !bytes.Equal(e.key, hostKey) {
			continue
		}
		if e.revoked {
			return false
		}
		if !trusted && matchHostPatterns(e.patterns, host) {
			trusted = true
		}
	}
	return trusted
}

// matchHostPatterns tells if the host patterns of a known hosts line match
// host. A negated pattern that matches makes the line not match.
func matchHostPatterns(patterns []string, host string) bool {
	match := false
	for _, p := range patterns {
		neg := strings.HasPrefix(p, "!")
		if neg {
			p = p[1:]
		}
		if !matchHostPattern(p, host) {
			continue
		}
		if neg {
			return false
		}
		match = true
	}
	return match
}

// matchHostPattern tells if one pattern matches host on port 22: a hashed
// name (|1|salt|hash), a name with the wildcards * and ?, or [name]:22.
func matchHostPattern(p, host string) bool {
	if rest, ok := strings.CutPrefix(p, "|1|"); ok {
		salt64, hash64, ok := strings.Cut(rest, "|")
		if !ok {
			return false
		}
		salt, err1 := base64.StdEncoding.DecodeString(salt64)
		want, err2 := base64.StdEncoding.DecodeString(hash64)
		if err1 != nil || err2 != nil || len(salt) != sha1.Size {
			return false
		}
		mac := hmac.New(sha1.New, salt)
		mac.Write([]byte(host))
		return hmac.Equal(mac.Sum(nil), want)
	}
	p = strings.ToLower(p)
	if inner, ok := strings.CutPrefix(p, "["); ok {
		name, port, ok := strings.Cut(inner, "]:")
		if !ok || port != "22" {
			return false
		}
		p = name
	}
	// The wildcards of OpenSSH: * for any text, ? for one character.
	// path.Match also knows [ and \, which a host name does not have.
	if strings.ContainsAny(p, "[\\") {
		return p == host
	}
	ok, err := path.Match(p, host)
	return err == nil && ok
}

// ReadKnownHosts reads the known hosts files at the paths, and parses
// them. A path that does not exist gives no keys. It reads a file only
// when it is a regular file of the daemon user or of root, and at most
// MaxKnownHostsFile bytes of it. It returns the keys of the files that it
// read. The error tells about the first file that fails a check; it names
// no path.
func ReadKnownHosts(paths ...string) (*KnownHosts, error) {
	var all []byte
	var firstErr error
	for _, p := range paths {
		b, err := readKnownHostsFile(p)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		all = append(all, b...)
		all = append(all, '\n')
	}
	return ParseKnownHosts(all), firstErr
}

// errKnownHostsFile is the error of a known hosts file that fails a check.
var errKnownHostsFile = errors.New("a known hosts file is not a regular file of the daemon user or of root, or cannot be read")

// readKnownHostsFile reads one known hosts file. A file that does not
// exist gives no data and no error.
func readKnownHostsFile(p string) ([]byte, error) {
	fi, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if !trustedKeyFile(fi, err) {
		return nil, errKnownHostsFile
	}
	fh, err := os.OpenFile(p, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return nil, errKnownHostsFile
	}
	defer fh.Close()
	if !trustedKeyFile(fh.Stat()) {
		return nil, errKnownHostsFile
	}
	b, err := io.ReadAll(io.LimitReader(fh, MaxKnownHostsFile+1))
	if err != nil || len(b) > MaxKnownHostsFile {
		return nil, errKnownHostsFile
	}
	return b, nil
}
