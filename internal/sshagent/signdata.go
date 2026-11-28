package sshagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// Purposes of a signature, from ParseSignData.
const (
	// PurposeAuth is an SSH login: the data is an SSH user authentication
	// request (RFC 4252, section 7).
	PurposeAuth = "ssh-auth"
	// PurposeSSHSig is a signature of a file or a Git object with
	// "ssh-keygen -Y sign" (the SSHSIG format of OpenSSH). The namespace
	// tells what is signed, for example "git".
	PurposeSSHSig = "sshsig"
	// PurposeUnknown is all other data.
	PurposeUnknown = "unknown"
)

// Limits of text from the guest and from the host agent.
const (
	maxNameText    = 128
	maxTypeText    = 128
	maxCommentText = 256
	maxProcessText = 256
)

// Limits of session-bind@openssh.com data. OpenSSH uses the same limit for
// the session identifier.
const (
	maxSessionID  = 128
	maxBindBlob   = 16 << 10
	sshsigMagic   = "SSHSIG"
	msgUserAuth   = 50
	methodPubkey  = "publickey"
	methodHostKey = "publickey-hostbound-v00@openssh.com"
)

// SignData is what ParseSignData finds in the data to sign. All text is
// from the guest. It has no control characters and a length limit. Use it
// for display only.
type SignData struct {
	// Purpose is PurposeAuth, PurposeSSHSig or PurposeUnknown.
	Purpose string

	// SessionID is the session identifier of an SSH login. It is not for
	// display. The Filter uses it to find the session-bind data of the
	// login.
	SessionID []byte
	// User is the user name of an SSH login.
	User string
	// Service is the service of an SSH login, usually "ssh-connection".
	Service string
	// Method is the authentication method of an SSH login: "publickey", or
	// "publickey-hostbound-v00@openssh.com" when the data also has the
	// server host key.
	Method string
	// Algorithm is the signature algorithm of an SSH login, for example
	// "rsa-sha2-512".
	Algorithm string
	// ServerHostKey is the server host key blob of a
	// "publickey-hostbound-v00@openssh.com" login. The guest supplies it, and
	// nothing checks it.
	ServerHostKey []byte

	// Namespace is the namespace of an SSHSIG signature, for example "git"
	// or "file".
	Namespace string
	// HashAlgorithm is the hash algorithm of an SSHSIG signature, for
	// example "sha512".
	HashAlgorithm string
}

// ParseSignData reads the data of a sign request. Data that is not an SSH
// login and not an SSHSIG signature gives PurposeUnknown. It never fails.
func ParseSignData(data []byte) SignData {
	if sd, ok := parseSSHSig(data); ok {
		return sd
	}
	if sd, ok := parseUserAuth(data); ok {
		return sd
	}
	return SignData{Purpose: PurposeUnknown}
}

// parseSSHSig reads the signed data of PROTOCOL.sshsig:
//
//	byte[6] "SSHSIG"
//	string  namespace
//	string  reserved
//	string  hash_algorithm
//	string  H(message)
func parseSSHSig(data []byte) (SignData, bool) {
	rest, ok := bytes.CutPrefix(data, []byte(sshsigMagic))
	if !ok {
		return SignData{}, false
	}
	ns, rest, ok := readString(rest)
	if !ok || len(ns) == 0 {
		return SignData{}, false
	}
	_, rest, ok = readString(rest) // reserved
	if !ok {
		return SignData{}, false
	}
	hash, rest, ok := readString(rest)
	if !ok {
		return SignData{}, false
	}
	if _, rest, ok = readString(rest); !ok || len(rest) != 0 {
		return SignData{}, false
	}
	return SignData{
		Purpose:       PurposeSSHSig,
		Namespace:     cleanText(string(ns), maxNameText),
		HashAlgorithm: cleanText(string(hash), maxNameText),
	}, true
}

// parseUserAuth reads the signed data of a public key login (RFC 4252,
// section 7, and PROTOCOL of OpenSSH for the host-bound method):
//
//	string  session identifier
//	byte    SSH_MSG_USERAUTH_REQUEST (50)
//	string  user name
//	string  service name
//	string  "publickey" or "publickey-hostbound-v00@openssh.com"
//	boolean TRUE
//	string  public key algorithm name
//	string  public key blob
//	string  server host key (host-bound method only)
func parseUserAuth(data []byte) (SignData, bool) {
	sid, rest, ok := readString(data)
	if !ok || len(sid) == 0 || len(sid) > maxSessionID || len(rest) < 1 || rest[0] != msgUserAuth {
		return SignData{}, false
	}
	user, rest, ok := readString(rest[1:])
	if !ok {
		return SignData{}, false
	}
	service, rest, ok := readString(rest)
	if !ok {
		return SignData{}, false
	}
	method, rest, ok := readString(rest)
	if !ok || string(method) != methodPubkey && string(method) != methodHostKey {
		return SignData{}, false
	}
	if len(rest) < 1 || rest[0] == 0 {
		return SignData{}, false
	}
	alg, rest, ok := readString(rest[1:])
	if !ok {
		return SignData{}, false
	}
	if _, rest, ok = readString(rest); !ok {
		return SignData{}, false
	}
	sd := SignData{
		Purpose:   PurposeAuth,
		SessionID: bytes.Clone(sid),
		User:      cleanText(string(user), maxNameText),
		Service:   cleanText(string(service), maxNameText),
		Method:    string(method),
		Algorithm: cleanText(string(alg), maxNameText),
	}
	if string(method) == methodHostKey {
		hk, r, ok := readString(rest)
		if !ok || len(hk) == 0 {
			return SignData{}, false
		}
		sd.ServerHostKey = bytes.Clone(hk)
		rest = r
	}
	if len(rest) != 0 {
		return SignData{}, false
	}
	return sd, true
}

// SessionBind is the data of the extension session-bind@openssh.com. An
// SSH client sends it after the key exchange, before it asks for a login
// signature.
type SessionBind struct {
	// HostKey is the blob of the server host key.
	HostKey []byte
	// SessionID is the session identifier (the exchange hash).
	SessionID []byte
	// Signature is the signature of SessionID by HostKey, in SSH wire
	// format.
	Signature []byte
	// Forwarding is true when the client forwards the agent to the server,
	// and false when the client uses the agent to log in.
	Forwarding bool
}

// errBadSessionBind is the error of ParseSessionBind. It does not quote the
// data.
var errBadSessionBind = errors.New("the session-bind@openssh.com data is not valid")

// ParseSessionBind reads the contents of a session-bind@openssh.com
// extension request (PROTOCOL.agent of OpenSSH):
//
//	string  hostkey
//	string  session identifier
//	string  signature
//	bool    is_forwarding
func ParseSessionBind(contents []byte) (SessionBind, error) {
	hk, rest, ok := readString(contents)
	if !ok || len(hk) == 0 || len(hk) > maxBindBlob {
		return SessionBind{}, errBadSessionBind
	}
	sid, rest, ok := readString(rest)
	if !ok || len(sid) == 0 || len(sid) > maxSessionID {
		return SessionBind{}, errBadSessionBind
	}
	sig, rest, ok := readString(rest)
	if !ok || len(sig) == 0 || len(sig) > maxBindBlob {
		return SessionBind{}, errBadSessionBind
	}
	if len(rest) != 1 || rest[0] > 1 {
		return SessionBind{}, errBadSessionBind
	}
	return SessionBind{
		HostKey:    bytes.Clone(hk),
		SessionID:  bytes.Clone(sid),
		Signature:  bytes.Clone(sig),
		Forwarding: rest[0] == 1,
	}, nil
}

// Verify checks that Signature is a valid signature of SessionID by HostKey.
func (b SessionBind) Verify() error {
	hk, err := ssh.ParsePublicKey(b.HostKey)
	if err != nil {
		return errBadSessionBind
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(b.Signature, &sig); err != nil {
		return errBadSessionBind
	}
	if err := hk.Verify(b.SessionID, &sig); err != nil {
		return errors.New("the session-bind@openssh.com signature is not valid")
	}
	return nil
}

// readString reads an SSH wire string: a uint32 length, then the bytes.
func readString(b []byte) (s, rest []byte, ok bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])
	if n > uint64(len(b)-4) {
		return nil, nil, false
	}
	return b[4 : 4+n], b[4+n:], true
}

// fingerprint returns the SHA256 fingerprint of a key blob, in the format of
// ssh-keygen -l.
func fingerprint(blob []byte) string {
	h := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(h[:])
}

// keyFingerprint returns the fingerprint of a key blob, as the OpenSSH
// tools (for example ssh-add -l) show it: for a certificate, it is the
// fingerprint of the key in the certificate.
func keyFingerprint(blob []byte) string {
	if pk, err := ssh.ParsePublicKey(blob); err == nil {
		if c, ok := pk.(*ssh.Certificate); ok {
			return fingerprint(c.Key.Marshal())
		}
	}
	return fingerprint(blob)
}

// cleanText makes untrusted text safe to show: it replaces control
// characters, bidi controls and bad UTF-8 with spaces. It cuts the text to
// at most max bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
