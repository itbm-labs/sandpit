package update

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestValidVersion(t *testing.T) {
	good := []string{"0.1.0", "1.2.3", "10.20.30", "1.3.0-beta.1", "1.0.0-rc.1+build.5", "1.0.0+20261213", "0.1.0-dev"}
	bad := []string{"", "v1.2.3", "1.2", "1", "01.2.3", "1.2.3-", "1.2.3+", "1.2.3 ", "1.2.3\n", "1.2.3-beta..1", "1.2.3-01",
		"1.2.3/../x", strings.Repeat("1", 70) + ".0.0"}
	for _, v := range good {
		if !ValidVersion(v) {
			t.Errorf("ValidVersion(%q) = false", v)
		}
	}
	for _, v := range bad {
		if ValidVersion(v) {
			t.Errorf("ValidVersion(%q) = true", v)
		}
	}
}

func testStatement() Statement {
	sum := sha256.Sum256([]byte("artefact"))
	return Statement{Channel: ChannelStable, Version: "1.2.3", Platform: "linux", Arch: "amd64", Filename: "sandpit-desktop", Size: 8, SHA256: sum[:], Notes: "notes"}
}

func TestStatementBytes(t *testing.T) {
	got := string(testStatement().Bytes())
	sum := sha256.Sum256([]byte("artefact"))
	notes := sha256.Sum256([]byte("notes"))
	want := "sandpit-desktop-update 1\n" +
		"channel stable\n" +
		"version 1.2.3\n" +
		"platform linux\n" +
		"arch amd64\n" +
		"filename sandpit-desktop\n" +
		"size 8\n" +
		"sha256 " + hex.EncodeToString(sum[:]) + "\n" +
		"notes-sha256 " + hex.EncodeToString(notes[:]) + "\n"
	if got != want {
		t.Errorf("statement =\n%s\nwant\n%s", got, want)
	}
	// A statement is never 32 bytes long, so it is never the message of
	// an artefact signature.
	if len(got) == sha256.Size {
		t.Error("the statement has the length of a digest")
	}
}

func TestStatementSignVerify(t *testing.T) {
	pub, priv := testKey(1)
	other, _ := testKey(2)
	s := testStatement()
	sig, err := s.Sign(priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(pub, sig); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := s.Verify(other, sig); err == nil {
		t.Error("Verify takes another key")
	}
	if err := s.Verify(nil, sig); err != ErrNoKey {
		t.Errorf("Verify with no key: %v", err)
	}
	if err := s.Verify(pub, sig[:10]); err == nil {
		t.Error("Verify takes a short signature")
	}
	changes := []func(*Statement){
		func(s *Statement) { s.Channel = ChannelBeta },
		func(s *Statement) { s.Version = "1.2.4" },
		func(s *Statement) { s.Platform = "darwin" },
		func(s *Statement) { s.Arch = "arm64" },
		func(s *Statement) { s.Filename = "sandpit-desktop.tar.gz" },
		func(s *Statement) { s.Size = 9 },
		func(s *Statement) { s.SHA256 = append([]byte{1}, s.SHA256[1:]...) },
		func(s *Statement) { s.Notes = "other notes" },
	}
	for i, ch := range changes {
		c := testStatement()
		ch(&c)
		if err := c.Verify(pub, sig); err == nil {
			t.Errorf("change %d: Verify takes the signature of another statement", i)
		}
	}
	bad := []func(*Statement){
		func(s *Statement) { s.Channel = ChannelOff },
		func(s *Statement) { s.Version = "1.2.3\nchannel beta" },
		func(s *Statement) { s.Platform = "plan9" },
		func(s *Statement) { s.Arch = "386" },
		func(s *Statement) { s.Filename = "" },
		func(s *Statement) { s.Filename = ".." },
		func(s *Statement) { s.Filename = "dir/sandpit-desktop" },
		func(s *Statement) { s.Filename = `dir\sandpit-desktop` },
		func(s *Statement) { s.Filename = "a\nsize 1" },
		func(s *Statement) { s.Filename = "bad\xff" },
		func(s *Statement) { s.Filename = strings.Repeat("a", MaxFilename+1) },
		func(s *Statement) { s.Size = 0 },
		func(s *Statement) { s.Size = MaxArtifactSize + 1 },
		func(s *Statement) { s.SHA256 = s.SHA256[:31] },
	}
	for i, ch := range bad {
		c := testStatement()
		ch(&c)
		if _, err := c.Sign(priv); err == nil {
			t.Errorf("bad statement %d: Sign signs it", i)
		}
	}
	if _, err := s.Sign(priv[:10]); err == nil {
		t.Error("Sign takes a short key")
	}
}

func TestParsePublicKey(t *testing.T) {
	pub, _ := testKey(3)
	got, err := ParsePublicKey(" " + FormatPublicKey(pub) + "\n")
	if err != nil || string(got) != string(pub) {
		t.Fatalf("ParsePublicKey = %x, %v", got, err)
	}
	if _, err := ParsePublicKey(""); err != ErrNoKey {
		t.Errorf("empty key: %v", err)
	}
	for _, s := range []string{"not base64!", "AAAA", FormatPublicKey(pub) + "AA=="} {
		if _, err := ParsePublicKey(s); err == nil || err == ErrNoKey {
			t.Errorf("ParsePublicKey(%q) = %v", s, err)
		}
	}
	// A build with no linker flag has no key.
	if publicKeyB64 == "" {
		if _, err := BuildKey(); err != ErrNoKey {
			t.Errorf("BuildKey: %v", err)
		}
	}
}
