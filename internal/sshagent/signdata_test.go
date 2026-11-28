package sshagent

import (
	"bytes"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// otherMessage changes the message number of login data to 51.
func otherMessage(d []byte) []byte {
	d = append([]byte(nil), d...)
	n := int(d[3]) // The test session identifiers are shorter than 256 bytes.
	d[4+n] = 51
	return d
}

// sshsigData returns the signed data of an SSHSIG signature.
func sshsigData(namespace, hash string) []byte {
	return cat([]byte(sshsigMagic), wireString([]byte(namespace)), wireString(nil), wireString([]byte(hash)),
		wireString(bytes.Repeat([]byte{7}, 64)))
}

func TestParseSignData(t *testing.T) {
	key := newEd25519(t, 1, "k").pub()
	host := newEd25519(t, 2, "h").pub()
	sid := bytes.Repeat([]byte{3}, 32)

	sd := ParseSignData(userAuthData(sid, "git", key, nil))
	if sd.Purpose != PurposeAuth || sd.User != "git" || sd.Service != "ssh-connection" || sd.Method != methodPubkey ||
		sd.Algorithm != "ssh-ed25519" || !bytes.Equal(sd.SessionID, sid) || sd.ServerHostKey != nil {
		t.Fatalf("login: %+v", sd)
	}
	sd = ParseSignData(userAuthData(sid, "git", key, host))
	if sd.Purpose != PurposeAuth || sd.Method != methodHostKey || !bytes.Equal(sd.ServerHostKey, host.Marshal()) {
		t.Fatalf("host-bound login: %+v", sd)
	}
	sd = ParseSignData(sshsigData("git", "sha512"))
	if sd.Purpose != PurposeSSHSig || sd.Namespace != "git" || sd.HashAlgorithm != "sha512" {
		t.Fatalf("sshsig: %+v", sd)
	}

	for name, data := range map[string][]byte{
		"empty":            nil,
		"random":           []byte("hello, world"),
		"magic only":       []byte(sshsigMagic),
		"empty namespace":  sshsigData("", "sha512"),
		"sshsig trailing":  append(sshsigData("git", "sha512"), 0),
		"login trailing":   append(userAuthData(sid, "git", key, nil), 0),
		"login cut":        userAuthData(sid, "git", key, nil)[:40],
		"host-bound cut":   userAuthData(sid, "git", key, host)[:len(userAuthData(sid, "git", key, host))-1],
		"long session":     userAuthData(bytes.Repeat([]byte{1}, maxSessionID+1), "git", key, nil),
		"empty session":    userAuthData(nil, "git", key, nil),
		"other method":     bytes.Replace(userAuthData(sid, "git", key, nil), []byte("publickey"), []byte("password!"), 1),
		"false boolean":    bytes.Replace(userAuthData(sid, "git", key, nil), []byte("publickey\x01"), []byte("publickey\x00"), 1),
		"other message":    otherMessage(userAuthData(sid, "git", key, nil)),
		"huge length":      {0xff, 0xff, 0xff, 0xff, 50},
		"huge sshsig name": cat([]byte(sshsigMagic), []byte{0x7f, 0xff, 0xff, 0xff}),
	} {
		if sd := ParseSignData(data); sd.Purpose != PurposeUnknown || sd.User != "" || sd.SessionID != nil {
			t.Errorf("%s: %+v", name, sd)
		}
	}
}

func TestParseSignDataCleansText(t *testing.T) {
	key := newEd25519(t, 1, "k").pub()
	sid := bytes.Repeat([]byte{3}, 32)
	sd := ParseSignData(userAuthData(sid, "\x1b[31mroot\n\u202egit", key, nil))
	if sd.User != "[31mroot  git" {
		t.Fatalf("user %q", sd.User)
	}
	sd = ParseSignData(userAuthData(sid, strings.Repeat("a", 1000), key, nil))
	if len(sd.User) > maxNameText+3 || !strings.HasSuffix(sd.User, "...") {
		t.Fatalf("long user has %d bytes", len(sd.User))
	}
	sd = ParseSignData(sshsigData("git\x00\xff", "sha512"))
	if sd.Namespace != "git" {
		t.Fatalf("namespace %q", sd.Namespace)
	}
}

func TestParseSessionBind(t *testing.T) {
	host := newEd25519(t, 8, "host")
	sid := bytes.Repeat([]byte{4}, 48)
	b, err := ParseSessionBind(sessionBind(t, host, sid, true))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.HostKey, host.pub().Marshal()) || !bytes.Equal(b.SessionID, sid) || !b.Forwarding {
		t.Fatalf("bind %+v", b)
	}
	if err := b.Verify(); err != nil {
		t.Fatal(err)
	}
	b.SessionID[0] ^= 1
	if err := b.Verify(); err == nil {
		t.Fatal("changed session passed")
	}

	rsaHost := newRSA(t, "rsa host")
	b, err = ParseSessionBind(sessionBind(t, rsaHost, sid, false))
	if err != nil || b.Forwarding || b.Verify() != nil {
		t.Fatalf("rsa bind: %+v, %v", b, err)
	}

	good := sessionBind(t, host, sid, false)
	for name, data := range map[string][]byte{
		"empty":        nil,
		"cut":          good[:len(good)-1],
		"trailing":     append(append([]byte(nil), good...), 0),
		"bad boolean":  append(append([]byte(nil), good[:len(good)-1]...), 2),
		"long session": sessionBind(t, host, bytes.Repeat([]byte{1}, maxSessionID+1), false),
		"no session":   cat(wireString(host.pub().Marshal()), wireString(nil), wireString([]byte("sig")), []byte{0}),
		"no host key":  cat(wireString(nil), wireString(sid), wireString([]byte("sig")), []byte{0}),
		"no signature": cat(wireString(host.pub().Marshal()), wireString(sid), wireString(nil), []byte{0}),
		"huge length":  {0xff, 0xff, 0xff, 0xff},
	} {
		if _, err := ParseSessionBind(data); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// A bind that parses but has a host key or signature that is not valid.
	for name, data := range map[string][]byte{
		"bad host key":  cat(wireString([]byte("not a key")), wireString(sid), wireString([]byte("sig")), []byte{0}),
		"bad signature": cat(wireString(host.pub().Marshal()), wireString(sid), wireString([]byte("sig")), []byte{0}),
	} {
		b, err := ParseSessionBind(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := b.Verify(); err == nil {
			t.Errorf("%s: verified", name)
		}
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":            "plain",
		"a\tb\nc":          "a b c",
		"\u202eevil":       "evil",
		"bad\xffutf8":      "bad utf8",
		"  spaces  ":       "spaces",
		"line\u2028break":  "line break",
		"zero\u200bwidth":  "zero\u200bwidth",
		"emoji \U0001F600": "emoji \U0001F600",
	} {
		if got := cleanText(in, 64); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanText("abcdef", 3); got != "abc..." {
		t.Errorf("cut: %q", got)
	}
}

// checkClean fails when s has a control character, a bidi control or bad
// UTF-8, or is longer than max plus the cut mark.
func checkClean(t *testing.T, what, s string, max int) {
	t.Helper()
	if len(s) > max+3 {
		t.Fatalf("%s has %d bytes", what, len(s))
	}
	if !utf8.ValidString(s) {
		t.Fatalf("%s is not valid UTF-8", what)
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == unicode.ReplacementChar {
			t.Fatalf("%s has %U", what, r)
		}
	}
}

func FuzzParseSignData(f *testing.F) {
	key := newEd25519(f, 1, "k").pub()
	host := newEd25519(f, 2, "h").pub()
	sid := bytes.Repeat([]byte{3}, 32)
	f.Add(userAuthData(sid, "git", key, nil))
	f.Add(userAuthData(sid, "git", key, host))
	f.Add(sshsigData("git", "sha512"))
	f.Add(sshsigData("file", "sha256"))
	f.Add([]byte(sshsigMagic))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		sd := ParseSignData(data)
		switch sd.Purpose {
		case PurposeAuth:
			if len(sd.SessionID) == 0 || len(sd.SessionID) > maxSessionID {
				t.Fatalf("session identifier of %d bytes", len(sd.SessionID))
			}
			if sd.Method != methodPubkey && sd.Method != methodHostKey {
				t.Fatalf("method %q", sd.Method)
			}
			if (sd.Method == methodHostKey) != (len(sd.ServerHostKey) > 0) {
				t.Fatalf("method %q with %d bytes of host key", sd.Method, len(sd.ServerHostKey))
			}
		case PurposeSSHSig:
			if !bytes.HasPrefix(data, []byte(sshsigMagic)) {
				t.Fatal("sshsig without the magic")
			}
		case PurposeUnknown:
			if sd.User != "" || sd.Namespace != "" || sd.SessionID != nil || sd.ServerHostKey != nil {
				t.Fatalf("unknown data with fields: %+v", sd)
			}
		default:
			t.Fatalf("purpose %q", sd.Purpose)
		}
		for what, s := range map[string]string{"user": sd.User, "service": sd.Service, "algorithm": sd.Algorithm,
			"namespace": sd.Namespace, "hash": sd.HashAlgorithm} {
			checkClean(t, what, s, maxNameText)
		}
	})
}

func FuzzSessionBind(f *testing.F) {
	host := newEd25519(f, 8, "host")
	f.Add(sessionBind(f, host, bytes.Repeat([]byte{4}, 32), false))
	f.Add(sessionBind(f, host, bytes.Repeat([]byte{5}, 64), true))
	f.Add(cat(wireString([]byte("ssh-ed25519")), wireString([]byte{1}), wireString([]byte{2}), []byte{0}))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := ParseSessionBind(data)
		if err != nil {
			return
		}
		if len(b.SessionID) == 0 || len(b.SessionID) > maxSessionID || len(b.HostKey) == 0 || len(b.HostKey) > maxBindBlob ||
			len(b.Signature) == 0 || len(b.Signature) > maxBindBlob {
			t.Fatalf("bind with bad sizes: %d, %d, %d", len(b.HostKey), len(b.SessionID), len(b.Signature))
		}
		fwd := byte(0)
		if b.Forwarding {
			fwd = 1
		}
		if again := cat(wireString(b.HostKey), wireString(b.SessionID), wireString(b.Signature), []byte{fwd}); !bytes.Equal(again, data) {
			t.Fatal("the bind does not encode to the same bytes")
		}
		_ = b.Verify()

		// The Filter forwards only a bind that it can verify.
		up := &recorder{ExtendedAgent: newKeyring(t), extResult: []byte{msgSuccess}}
		flt := NewFilter(t.Context(), up, Options{})
		_, ferr := flt.Extension(ExtSessionBind, data)
		if forwarded := len(up.callList()) > 0; forwarded != (b.Verify() == nil) || forwarded != (ferr == nil) {
			t.Fatalf("forwarded %v, verify %v, extension %v", forwarded, b.Verify(), ferr)
		}
	})
}
