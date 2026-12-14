package orgpolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"aead.dev/minisign"
)

// checkErrorText fails when an error text is not valid UTF-8 or holds a
// control character, so that an error cannot change a log or a terminal.
func checkErrorText(t *testing.T, err error) {
	t.Helper()
	msg := err.Error()
	if !utf8.ValidString(msg) {
		t.Fatalf("the error is not valid UTF-8: %q", msg)
	}
	for _, r := range msg {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			t.Fatalf("the error holds the control character %U: %q", r, msg)
		}
	}
}

func FuzzParseDocument(f *testing.F) {
	f.Add([]byte(testDoc))
	f.Add([]byte(minimalDoc))
	f.Add([]byte(minimalDoc + "network:\n  rules:\n    - deny: http\n      hosts: [x]\n      methods: [POST]\n      paths: [/a]\n"))
	f.Add([]byte(minimalDoc + "kits:\n  allowed: [\"**\", \"a/*/b:1\"]\n  denied_capabilities: [x@1]\n"))
	f.Add([]byte(minimalDoc + "a: &a [*a]\n"))
	f.Add([]byte("---\n---\n"))
	f.Add([]byte("apiVersion: [\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := ParseDocument(data)
		if err != nil {
			if d != nil {
				t.Fatal("a document and an error")
			}
			checkErrorText(t, err)
			return
		}
		if err := d.Validate(); err != nil {
			t.Fatalf("a parsed document is not valid: %v", err)
		}
		if _, err := json.Marshal(d); err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		c := (&Bundle{Doc: *d}).Constraints()
		for _, p := range c.KitsAllowed {
			MatchKitRef(p, "ghcr.io/acme/kits/node:1.2")
			if !MatchKitRef(p, p) && !strings.ContainsAny(p, "*") {
				t.Fatalf("the pattern %q does not match itself", p)
			}
		}
		c.KitCapabilityAllowed("com.docker.sandbox/docker-auth@1")
		c.BackendAllowed("libkrun")
		if d.Metadata.Serial < 1 || !d.Metadata.Expires.After(d.Metadata.Issued) {
			t.Fatalf("metadata %+v", d.Metadata)
		}
	})
}

func FuzzVerifyBundle(f *testing.F) {
	k := newTestKey(f)
	other := newTestKey(f)
	f.Add([]byte(testDoc), k.sign(f, testDoc), k.pub)
	f.Add([]byte(minimalDoc), k.sign(f, minimalDoc), k.pub)
	f.Add([]byte(minimalDoc), k.sign(f, minimalDoc), other.pub)
	f.Add([]byte(minimalDoc), minisign.SignWithComments(mustSecret(f, k.sec), []byte(minimalDoc), CommentPrefix, "x"), k.pub)
	f.Add([]byte(testDoc), []byte("untrusted comment: x\nRWQ=\ntrusted comment: y\nAAAA\n"), k.pub)
	f.Add([]byte(""), []byte(""), []byte(""))
	f.Fuzz(func(t *testing.T, doc, sig, keyFile []byte) {
		var keys []PublicKey
		key, kerr := ParsePublicKey(keyFile)
		if kerr == nil {
			keys = []PublicKey{key}
		}
		b, err := VerifyBundle(doc, sig, keys, testNow)
		if err != nil {
			checkErrorText(t, err)
		}
		switch {
		case err == nil, errors.Is(err, ErrExpired):
			if b == nil || kerr != nil {
				t.Fatalf("bundle %v, key error %v", b, kerr)
			}
			if errors.Is(err, ErrInvalid) {
				t.Fatalf("both errors: %v", err)
			}
			if !minisign.Verify(key.key, doc, sig) {
				t.Fatal("VerifyBundle accepts a signature that minisign refuses")
			}
			sum := sha256.Sum256(doc)
			if b.Digest != "sha256:"+hex.EncodeToString(sum[:]) || b.KeyID != key.ID() {
				t.Fatalf("bundle %+v", b)
			}
			if !strings.HasPrefix(b.Comment, CommentPrefix) {
				t.Fatalf("trusted comment %q", b.Comment)
			}
			if err := b.Doc.Validate(); err != nil {
				t.Fatalf("the document of a bundle is not valid: %v", err)
			}
		default:
			if b != nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("VerifyBundle = %v, %v", b, err)
			}
		}
	})
}

func FuzzParsePublicKey(f *testing.F) {
	k := newTestKey(f)
	f.Add(k.pub)
	f.Add([]byte(k.key.String()))
	f.Add(k.sec)
	f.Add([]byte("untrusted comment: x\r\nRWQ=\r\n"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		key, err := ParsePublicKey(data)
		if err != nil {
			checkErrorText(t, err)
			return
		}
		if len(key.ID()) != 16 {
			t.Fatalf("ID %q", key.ID())
		}
		again, err := ParsePublicKey([]byte(key.String()))
		if err != nil || again.ID() != key.ID() || again.String() != key.String() {
			t.Fatalf("String does not parse again: %v", err)
		}
		text, err := key.MarshalText()
		if err != nil {
			t.Fatal(err)
		}
		again, err = ParsePublicKey(text)
		if err != nil || again.ID() != key.ID() || again.String() != key.String() {
			t.Fatalf("MarshalText does not parse again: %v", err)
		}
	})
}
