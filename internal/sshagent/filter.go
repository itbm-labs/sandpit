package sshagent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// ExtSessionBind is the only extension that the Filter passes to the host
// agent.
const ExtSessionBind = "session-bind@openssh.com"

// Answer scopes of a Confirmer.
const (
	// ScopeOnce allows one signature.
	ScopeOnce = "once"
	// ScopeSandbox allows this signature and keeps a grant for the key in
	// Grants.
	ScopeSandbox = "sandbox"
)

// Decisions of a SignEvent.
const (
	DecisionAllowed = "allowed"
	DecisionDenied  = "denied"
	// DecisionFailed is an allowed signature that the host agent did not
	// make.
	DecisionFailed = "failed"
)

// Reasons of a SignEvent. They are fixed texts with no guest data.
const (
	// ReasonNoConfirm tells that the sandbox asks no question before a
	// signature.
	ReasonNoConfirm = "no-confirm"
	// ReasonAnswer tells that the Confirmer gave an answer. A time limit
	// with no answer from the user is also a (deny) answer.
	ReasonAnswer = "answer"
	// ReasonGrant tells that an earlier "sandbox" answer allows the key.
	ReasonGrant = "grant"
	// ReasonNotSelected tells that the sandbox does not select the key.
	ReasonNotSelected = "not-selected"
	// ReasonConfirmError tells that the Confirmer gave an error, for
	// example because too many questions wait or the sandbox stops.
	ReasonConfirmError = "confirm-error"
	// ReasonAgentError tells that the host agent gave an error.
	ReasonAgentError = "agent-error"
)

// Limits of the Filter.
const (
	// maxBinds limits the session-bind requests of one connection, as
	// OpenSSH does.
	maxBinds = 16
	// maxKeyFile limits the size of a public key file of a selector.
	maxKeyFile = 64 << 10
)

// Errors of the Filter. They contain no guest data.
var (
	// ErrNotAllowed is returned for a request that the Filter never passes
	// to the host agent.
	ErrNotAllowed = errors.New("the SSH agent filter does not allow this request")
	// ErrKeyNotSelected is returned for a sign request with a key that the
	// sandbox does not select.
	ErrKeyNotSelected = errors.New("the sandbox does not select this SSH key")
	// ErrDenied is returned when the user denies a signature, or when the
	// question fails or has no answer in time.
	ErrDenied = errors.New("the SSH signature is denied")
)

// Process is the guest process that opened an agent connection, as the
// guest reports it. It is untrusted.
type Process struct {
	PID     int
	Command string
	User    string
}

// SignRequest is the data of a question before a signature. All text has no
// control characters and a length limit. It never contains the data to
// sign.
type SignRequest struct {
	// Fingerprint is the SHA256 fingerprint of the key. For a certificate,
	// it is the fingerprint of the key in the certificate, as ssh-add -l
	// shows it.
	Fingerprint string
	// KeyType is the key type, for example "ssh-ed25519".
	KeyType string
	// Comment is the comment of the key in the host agent.
	Comment string
	// Purpose is PurposeAuth, PurposeSSHSig or PurposeUnknown.
	Purpose string
	// User is the user name of an SSH login.
	User string
	// Namespace is the namespace of an SSHSIG signature, for example "git".
	Namespace string
	// ServerHostKey is the SHA256 fingerprint of the server host key of an
	// SSH login, or "".
	ServerHostKey string
	// ServerHostKeyVerified is true when a session-bind@openssh.com request
	// on the same connection has a valid signature by ServerHostKey over the
	// session of the login. When it is false, the guest supplied the host
	// key and nothing checked it.
	ServerHostKeyVerified bool
	// Process is the guest process that asks, as the guest reports it, or
	// nil.
	Process *Process
}

// Answer is the answer to a question before a signature.
type Answer struct {
	Allow bool
	// Scope is ScopeOnce or ScopeSandbox. The Filter uses ScopeOnce for an
	// empty or unknown scope.
	Scope string
}

// Confirmer asks the user before a signature. ConfirmSign holds the caller
// until the user answers, the time limit ends or ctx ends. An error is a
// deny. The approvals manager of the daemon satisfies it through an
// adapter, so this package does not import package approvals.
type Confirmer interface {
	ConfirmSign(ctx context.Context, req SignRequest) (Answer, error)
}

// ConfirmFunc is a function that satisfies Confirmer.
type ConfirmFunc func(ctx context.Context, req SignRequest) (Answer, error)

// ConfirmSign calls f.
func (f ConfirmFunc) ConfirmSign(ctx context.Context, req SignRequest) (Answer, error) {
	return f(ctx, req)
}

// SignEvent reports one sign request. It never contains the data to sign or
// the signature.
type SignEvent struct {
	Fingerprint string
	KeyType     string
	Comment     string
	Purpose     string
	Namespace   string
	// Decision is DecisionAllowed, DecisionDenied or DecisionFailed.
	Decision string
	// Scope is the scope of the answer, or "" when no question was asked.
	// A signature that a grant allows has ScopeSandbox.
	Scope string
	// Reason is one of the Reason constants.
	Reason string
}

// Grants keeps the keys that a "sandbox" answer allows. The daemon keeps one
// Grants for each running sandbox, and the filters of that sandbox share it.
// It is safe for concurrent use. The zero value is ready to use.
type Grants struct {
	mu   sync.Mutex
	keys map[string]bool
}

// Has tells if the key with this fingerprint has a grant.
func (g *Grants) Has(fingerprint string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.keys[fingerprint]
}

// Add keeps a grant for the key with this fingerprint.
func (g *Grants) Add(fingerprint string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.keys == nil {
		g.keys = make(map[string]bool)
	}
	g.keys[fingerprint] = true
}

// Clear removes all grants.
func (g *Grants) Clear() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.keys = nil
}

// Options configure a Filter.
type Options struct {
	// Keys selects the keys that the guest can see and use. Each entry is
	// one of:
	//   - a SHA256 fingerprint, for example "SHA256:uNiVztk...". For a
	//     certificate, the fingerprint of the certificate or of its key
	//     matches.
	//   - the path of a public key file: an absolute path or a path that
	//     starts with "~/". A path that ends in ".pub" is the public key
	//     file. For another path, the Filter reads "<path>.pub", so the
	//     path of a private key also works. It never reads a private key.
	//     The file must be a regular file of the daemon user or of root.
	//     The entry also matches a key whose comment is the path.
	//   - the exact comment of a key.
	// With no entries, the guest sees no keys.
	Keys []string
	// Confirmer asks the user before each signature. With nil, the Filter
	// asks no question.
	Confirmer Confirmer
	// Grants keeps "sandbox" answers. With nil, the Filter keeps no grants
	// and asks again for each signature.
	Grants *Grants
	// OnSign is called once for each sign request, after the decision. It
	// can be nil. It must not block for a long time.
	OnSign func(SignEvent)
	// Process is the guest process of the connection, as the guest reports
	// it. It can be nil.
	Process *Process
}

// Filter is the agent that the guest sees. It implements
// agent.ExtendedAgent over the agent of the host user. Use one Filter for
// each guest connection. It is safe for concurrent use.
type Filter struct {
	ctx      context.Context
	upstream agent.ExtendedAgent
	opts     Options
	home     string

	mu    sync.Mutex
	binds []SessionBind
}

var _ agent.ExtendedAgent = (*Filter)(nil)

// NewFilter returns a Filter over upstream. ctx limits each question to the
// Confirmer: cancel it when the guest connection or the sandbox stops.
func NewFilter(ctx context.Context, upstream agent.ExtendedAgent, opts Options) *Filter {
	home, _ := os.UserHomeDir()
	opts.Keys = append([]string(nil), opts.Keys...)
	if opts.Process != nil {
		opts.Process = &Process{
			PID:     opts.Process.PID,
			Command: cleanText(opts.Process.Command, maxProcessText),
			User:    cleanText(opts.Process.User, maxNameText),
		}
	}
	return &Filter{ctx: ctx, upstream: upstream, opts: opts, home: home}
}

// List returns the keys of the host agent that the sandbox selects.
func (f *Filter) List() ([]*agent.Key, error) {
	keys, err := f.upstream.List()
	if err != nil {
		return nil, err
	}
	return f.selected(keys), nil
}

// selected returns the keys that match an entry of opts.Keys. It reads the
// public key files of path entries each time, so that a changed file takes
// effect at the next request.
func (f *Filter) selected(keys []*agent.Key) []*agent.Key {
	if len(f.opts.Keys) == 0 {
		return nil
	}
	fps := make(map[string]bool)
	comments := make(map[string]bool)
	blobs := make(map[string]bool)
	for _, sel := range f.opts.Keys {
		switch {
		case sel == "":
		case strings.HasPrefix(sel, "SHA256:"):
			fps[strings.TrimRight(sel, "=")] = true
		case strings.HasPrefix(sel, "/") || strings.HasPrefix(sel, "~/"):
			comments[sel] = true
			p := f.expand(sel)
			if p == "" {
				continue
			}
			comments[p] = true
			for _, b := range keyFile(p) {
				blobs[string(b)] = true
			}
		default:
			comments[sel] = true
		}
	}
	var out []*agent.Key
	for _, k := range keys {
		if blobs[string(k.Blob)] || comments[k.Comment] || matchFingerprint(fps, k.Blob) {
			out = append(out, k)
		}
	}
	return out
}

// Selects tells if an entry of the keys of a sandbox selects one of the keys
// of an agent, with the rules of the filter: a SHA256 fingerprint, the path of
// a public key file or the exact comment of a key. The path must be absolute.
func Selects(sel string, keys []Key) bool {
	var fps []string
	if strings.HasPrefix(sel, "SHA256:") {
		fps = append(fps, strings.TrimRight(sel, "="))
	}
	if filepath.IsAbs(sel) {
		for _, b := range keyFile(filepath.Clean(sel)) {
			fps = append(fps, fingerprint(b), keyFingerprint(b))
		}
	}
	return slices.ContainsFunc(keys, func(k Key) bool {
		return sel != "" && k.Comment == sel || slices.Contains(fps, k.Fingerprint)
	})
}

// matchFingerprint tells if the fingerprint of blob, or of the key of a
// certificate blob, is in fps.
func matchFingerprint(fps map[string]bool, blob []byte) bool {
	if len(fps) == 0 {
		return false
	}
	return fps[fingerprint(blob)] || fps[keyFingerprint(blob)]
}

// expand returns the absolute path of a path entry, or "" when the home
// folder is not known.
func (f *Filter) expand(sel string) string {
	if rest, ok := strings.CutPrefix(sel, "~/"); ok {
		if f.home == "" {
			return ""
		}
		return filepath.Join(f.home, rest)
	}
	return filepath.Clean(sel)
}

// keyFile reads the public keys of the path p of an entry. It reads only a
// regular file of the daemon user or of root, so that another user cannot
// select a key with a file in a shared folder. It returns nil when the file
// does not exist, fails a check or has no valid key.
func keyFile(p string) [][]byte {
	if !strings.HasSuffix(p, ".pub") {
		p += ".pub"
	}
	// Stat first, and open with no wait, so that a named pipe cannot block
	// the open. Another user can put a named pipe in place after the stat.
	if !trustedKeyFile(os.Stat(p)) {
		return nil
	}
	fh, err := os.OpenFile(p, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return nil
	}
	defer fh.Close()
	if !trustedKeyFile(fh.Stat()) {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(fh, maxKeyFile))
	if err != nil {
		return nil
	}
	var out [][]byte
	for len(b) > 0 {
		pk, _, _, rest, err := ssh.ParseAuthorizedKey(b)
		if err != nil {
			break
		}
		out = append(out, pk.Marshal())
		b = rest
	}
	return out
}

// trustedKeyFile tells if fi is a regular file of the daemon user or of
// root.
func trustedKeyFile(fi os.FileInfo, err error) bool {
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	owner, ok := fileOwner(fi)
	return ok && (owner == os.Getuid() || owner == 0)
}

// Sign signs data with a selected key.
func (f *Filter) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return f.SignWithFlags(key, data, 0)
}

// SignWithFlags signs data with a selected key, after the question to the
// Confirmer. It passes only the RSA SHA-2 flags to the host agent.
func (f *Filter) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	blob := key.Marshal()
	sd := ParseSignData(data)
	ev := SignEvent{
		Fingerprint: fingerprint(blob),
		KeyType:     cleanText(key.Type(), maxTypeText),
		Purpose:     sd.Purpose,
		Namespace:   sd.Namespace,
	}

	keys, err := f.List()
	if err != nil {
		ev.Decision, ev.Reason = DecisionFailed, ReasonAgentError
		f.report(ev)
		return nil, err
	}
	var k *agent.Key
	for _, c := range keys {
		if bytes.Equal(c.Blob, blob) {
			k = c
			break
		}
	}
	if k == nil {
		ev.Decision, ev.Reason = DecisionDenied, ReasonNotSelected
		f.report(ev)
		return nil, ErrKeyNotSelected
	}
	ev.Fingerprint = keyFingerprint(k.Blob)
	ev.KeyType = cleanText(k.Format, maxTypeText)
	ev.Comment = cleanText(k.Comment, maxCommentText)

	allow, scope, reason := f.decide(ev, sd)
	ev.Scope, ev.Reason = scope, reason
	if !allow {
		ev.Decision = DecisionDenied
		f.report(ev)
		return nil, ErrDenied
	}
	sig, err := f.upstream.SignWithFlags(k, data, flags&(agent.SignatureFlagRsaSha256|agent.SignatureFlagRsaSha512))
	if err != nil {
		ev.Decision, ev.Reason = DecisionFailed, ReasonAgentError
		f.report(ev)
		return nil, err
	}
	ev.Decision = DecisionAllowed
	f.report(ev)
	return sig, nil
}

// decide asks the Confirmer, or uses a grant. It returns the decision, the
// scope and the reason.
func (f *Filter) decide(ev SignEvent, sd SignData) (bool, string, string) {
	if f.opts.Confirmer == nil {
		return true, "", ReasonNoConfirm
	}
	if f.opts.Grants != nil && f.opts.Grants.Has(ev.Fingerprint) {
		return true, ScopeSandbox, ReasonGrant
	}
	req := SignRequest{
		Fingerprint: ev.Fingerprint,
		KeyType:     ev.KeyType,
		Comment:     ev.Comment,
		Purpose:     sd.Purpose,
		User:        sd.User,
		Namespace:   sd.Namespace,
		Process:     f.process(),
	}
	req.ServerHostKey, req.ServerHostKeyVerified = f.serverHostKey(sd)
	ans, err := f.opts.Confirmer.ConfirmSign(f.ctx, req)
	if err != nil {
		return false, "", ReasonConfirmError
	}
	// Only "once" and "sandbox" are valid. Another scope allows this
	// signature only.
	scope := ans.Scope
	if scope != ScopeSandbox {
		scope = ScopeOnce
	}
	if !ans.Allow {
		return false, scope, ReasonAnswer
	}
	if scope == ScopeSandbox && f.opts.Grants != nil {
		f.opts.Grants.Add(ev.Fingerprint)
	}
	return true, scope, ReasonAnswer
}

// process returns a copy of the process data, so that a Confirmer cannot
// change it for the next request.
func (f *Filter) process() *Process {
	if f.opts.Process == nil {
		return nil
	}
	p := *f.opts.Process
	return &p
}

// serverHostKey returns the fingerprint of the server host key of an SSH
// login, and whether a checked session-bind request gives it.
func (f *Filter) serverHostKey(sd SignData) (string, bool) {
	if sd.Purpose != PurposeAuth {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.binds) - 1; i >= 0; i-- {
		if bytes.Equal(f.binds[i].SessionID, sd.SessionID) {
			return keyFingerprint(f.binds[i].HostKey), true
		}
	}
	if len(sd.ServerHostKey) > 0 {
		return keyFingerprint(sd.ServerHostKey), false
	}
	return "", false
}

func (f *Filter) report(ev SignEvent) {
	if f.opts.OnSign != nil {
		f.opts.OnSign(ev)
	}
}

// Extension passes session-bind@openssh.com to the host agent after it
// checks the signature in it. It returns agent.ErrExtensionUnsupported for
// all other extensions.
func (f *Filter) Extension(extensionType string, contents []byte) ([]byte, error) {
	if extensionType != ExtSessionBind {
		return nil, agent.ErrExtensionUnsupported
	}
	b, err := ParseSessionBind(contents)
	if err != nil {
		return nil, err
	}
	if err := b.Verify(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	if len(f.binds) >= maxBinds {
		f.mu.Unlock()
		return nil, errors.New("too many session-bind@openssh.com requests on one connection")
	}
	f.binds = append(f.binds, b)
	f.mu.Unlock()
	return f.upstream.Extension(extensionType, contents)
}

// Add is refused.
func (f *Filter) Add(agent.AddedKey) error { return ErrNotAllowed }

// Remove is refused.
func (f *Filter) Remove(ssh.PublicKey) error { return ErrNotAllowed }

// RemoveAll is refused.
func (f *Filter) RemoveAll() error { return ErrNotAllowed }

// Lock is refused.
func (f *Filter) Lock([]byte) error { return ErrNotAllowed }

// Unlock is refused.
func (f *Filter) Unlock([]byte) error { return ErrNotAllowed }

// Signers is refused: a signer would sign with no checks.
func (f *Filter) Signers() ([]ssh.Signer, error) { return nil, ErrNotAllowed }
