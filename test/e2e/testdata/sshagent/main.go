// Command sshagent is an SSH agent client for the SSH agent forwarding
// tests of the e2e suite. The tests copy it into a sandbox and run it with
// sandpit exec. It connects to the socket in SSH_AUTH_SOCK.
//
// Usage:
//
//	sshagent list
//	sshagent sign FINGERPRINT [NAMESPACE]
//	sshagent sign-key AUTHORIZED_KEY
//	sshagent modify
//	sshagent login HOST_KEY_SEED USER FINGERPRINT [forwarding]
//
// The commands are:
//
//   - list: write one JSON line for each key that the agent shows, with
//     the fingerprint, the type and the comment.
//   - sign: find the key with the SHA256 fingerprint in the list, ask for
//     a signature of SSHSIG data in the NAMESPACE (by default "git"), and
//     check the signature with the public key. The first line of the
//     output is {"pid":N} with the process ID, before the connection. The
//     last line is {"ok":true}.
//   - sign-key: ask for a signature with the public key in the
//     authorized_keys line AUTHORIZED_KEY, also when the list does not show
//     it.
//   - modify: try to add a key, to remove all keys and to lock the agent.
//     Write one line for each request: "add refused" or "add allowed", and
//     the same for "remove-all" and "lock".
//   - login: bind a new SSH session to a server host key with the
//     extension session-bind@openssh.com, then ask for the signature of a
//     public key login of USER in that session with the key with the
//     SHA256 fingerprint, and check the signature. HOST_KEY_SEED is the
//     Ed25519 seed of the host key, in hexadecimal. With "forwarding",
//     the binding is a forwarding binding. The answer to the binding does
//     not change the result. The last line is {"ok":true}.
//
// The exit code is 0 for success, 1 when the agent refuses a request or
// fails, and 2 for a usage error.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	conn, err := dial()
	if err != nil && os.Args[1] != "sign" {
		fail(err)
	}
	switch os.Args[1] {
	case "list":
		defer conn.Close()
		keys, err := agent.NewClient(conn).List()
		if err != nil {
			fail(err)
		}
		for _, k := range keys {
			pk, err := ssh.ParsePublicKey(k.Blob)
			if err != nil {
				fail(err)
			}
			write(map[string]string{"fingerprint": ssh.FingerprintSHA256(pk), "type": k.Format, "comment": k.Comment})
		}
	case "sign":
		if len(os.Args) != 3 && len(os.Args) != 4 {
			usage()
		}
		ns := "git"
		if len(os.Args) == 4 {
			ns = os.Args[3]
		}
		// The pid comes first, so that the test can compare it with the
		// process of the approval, also when the signature fails.
		write(map[string]int{"pid": os.Getpid()})
		if err != nil {
			fail(err)
		}
		defer conn.Close()
		ac := agent.NewClient(conn)
		keys, err := ac.List()
		if err != nil {
			fail(err)
		}
		for _, k := range keys {
			pk, err := ssh.ParsePublicKey(k.Blob)
			if err != nil {
				fail(err)
			}
			if ssh.FingerprintSHA256(pk) == os.Args[2] {
				sign(ac, pk, ns)
				return
			}
		}
		fail(fmt.Errorf("the agent shows no key %s", os.Args[2]))
	case "sign-key":
		if len(os.Args) != 3 {
			usage()
		}
		defer conn.Close()
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(os.Args[2]))
		if err != nil {
			fail(err)
		}
		sign(agent.NewClient(conn), pk, "git")
	case "modify":
		defer conn.Close()
		ac := agent.NewClient(conn)
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fail(err)
		}
		result("add", ac.Add(agent.AddedKey{PrivateKey: priv, Comment: "added@guest"}))
		result("remove-all", ac.RemoveAll())
		result("lock", ac.Lock([]byte("passphrase")))
	case "login":
		if len(os.Args) != 5 && (len(os.Args) != 6 || os.Args[5] != "forwarding") {
			usage()
		}
		defer conn.Close()
		seed, err := hex.DecodeString(os.Args[2])
		if err != nil || len(seed) != ed25519.SeedSize {
			usage()
		}
		hostKey, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
		if err != nil {
			fail(err)
		}
		ac := agent.NewClient(conn)
		login(ac, hostKey, os.Args[3], findKey(ac, os.Args[4]), len(os.Args) == 6)
	default:
		usage()
	}
}

// findKey returns the key with the SHA256 fingerprint fp in the list of
// the agent.
func findKey(ac agent.ExtendedAgent, fp string) ssh.PublicKey {
	keys, err := ac.List()
	if err != nil {
		fail(err)
	}
	for _, k := range keys {
		pk, err := ssh.ParsePublicKey(k.Blob)
		if err != nil {
			fail(err)
		}
		if ssh.FingerprintSHA256(pk) == fp {
			return pk
		}
	}
	fail(fmt.Errorf("the agent shows no key %s", fp))
	return nil
}

// login binds a new session to hostKey, and asks for the signature of a
// public key login of user with pk in that session (RFC 4252, section 7).
func login(ac agent.ExtendedAgent, hostKey ssh.Signer, user string, pk ssh.PublicKey, forwarding bool) {
	sid := make([]byte, 32)
	if _, err := rand.Read(sid); err != nil {
		fail(err)
	}
	hsig, err := hostKey.Sign(rand.Reader, sid)
	if err != nil {
		fail(err)
	}
	bind := ssh.Marshal(struct {
		HostKey, SessionID, Signature []byte
		Forwarding                    bool
	}{hostKey.PublicKey().Marshal(), sid, ssh.Marshal(hsig), forwarding})
	// An agent that does not know the extension answers with a failure.
	_, _ = ac.Extension("session-bind@openssh.com", bind)
	data := ssh.Marshal(struct {
		SessionID             []byte
		Type                  byte
		User, Service, Method string
		HasSignature          bool
		Algorithm             string
		PublicKey             []byte
	}{sid, 50, user, "ssh-connection", "publickey", true, pk.Type(), pk.Marshal()})
	sig, err := ac.Sign(pk, data)
	if err != nil {
		fail(err)
	}
	if err := pk.Verify(data, sig); err != nil {
		fail(fmt.Errorf("the signature is not correct: %w", err))
	}
	write(map[string]bool{"ok": true})
}

// dial connects to the agent socket in SSH_AUTH_SOCK.
func dial() (net.Conn, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, errors.New("SSH_AUTH_SOCK is not set")
	}
	return net.Dial("unix", sock)
}

// sign asks the agent for a signature with pk of SSHSIG data in the
// namespace ns, and checks it.
func sign(ac agent.ExtendedAgent, pk ssh.PublicKey, ns string) {
	data := sshsig(ns, []byte("tree 0000000000000000000000000000000000000000\n"))
	sig, err := ac.Sign(pk, data)
	if err != nil {
		fail(err)
	}
	if err := pk.Verify(data, sig); err != nil {
		fail(fmt.Errorf("the signature is not correct: %w", err))
	}
	write(map[string]bool{"ok": true})
}

// sshsig returns the data that "ssh-keygen -Y sign -n NAMESPACE" signs
// (PROTOCOL.sshsig of OpenSSH).
func sshsig(namespace string, msg []byte) []byte {
	h := sha512.Sum512(msg)
	out := []byte("SSHSIG")
	for _, s := range [][]byte{[]byte(namespace), nil, []byte("sha512"), h[:]} {
		out = binary.BigEndian.AppendUint32(out, uint32(len(s)))
		out = append(out, s...)
	}
	return out
}

// result writes the result of a request that the agent must refuse.
func result(what string, err error) {
	if err != nil {
		fmt.Println(what, "refused")
		return
	}
	fmt.Println(what, "allowed")
}

func write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(b))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "sshagent:", err)
	os.Exit(1)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: sshagent list | sign FINGERPRINT [NAMESPACE] | sign-key AUTHORIZED_KEY | modify | login HOST_KEY_SEED USER FINGERPRINT [forwarding]")
	os.Exit(2)
}
