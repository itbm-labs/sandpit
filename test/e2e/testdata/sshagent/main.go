// Command sshagent is an SSH agent client for the SSH agent forwarding
// tests of the e2e suite. The tests copy it into a sandbox and run it with
// sandpit exec. It connects to the socket in SSH_AUTH_SOCK.
//
// Usage:
//
//	sshagent list
//	sshagent sign FINGERPRINT
//	sshagent sign-key AUTHORIZED_KEY
//	sshagent modify
//
// The commands are:
//
//   - list: write one JSON line for each key that the agent shows, with
//     the fingerprint, the type and the comment.
//   - sign: find the key with the SHA256 fingerprint in the list, ask for
//     a signature of SSHSIG data in the namespace "git", and check the
//     signature with the public key. The first line of the output is
//     {"pid":N} with the process ID, before the connection. The last line
//     is {"ok":true}.
//   - sign-key: ask for a signature with the public key in the
//     authorized_keys line AUTHORIZED_KEY, also when the list does not show
//     it.
//   - modify: try to add a key, to remove all keys and to lock the agent.
//     Write one line for each request: "add refused" or "add allowed", and
//     the same for "remove-all" and "lock".
//
// The exit code is 0 for success, 1 when the agent refuses a request or
// fails, and 2 for a usage error.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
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
		if len(os.Args) != 3 {
			usage()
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
				sign(ac, pk)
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
		sign(agent.NewClient(conn), pk)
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
	default:
		usage()
	}
}

// dial connects to the agent socket in SSH_AUTH_SOCK.
func dial() (net.Conn, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, errors.New("SSH_AUTH_SOCK is not set")
	}
	return net.Dial("unix", sock)
}

// sign asks the agent for a signature with pk and checks it.
func sign(ac agent.ExtendedAgent, pk ssh.PublicKey) {
	data := sshsig("git", []byte("tree 0000000000000000000000000000000000000000\n"))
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
	fmt.Fprintln(os.Stderr, "usage: sshagent list | sign FINGERPRINT | sign-key AUTHORIZED_KEY | modify")
	os.Exit(2)
}
