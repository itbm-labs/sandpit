package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/updater"

	"github.com/itbm-labs/sandpit/desktop/internal/update"
)

// testKeyPEM returns a release key and its PKCS#8 PEM form.
func testKeyPEM(t *testing.T, seed byte) (ed25519.PublicKey, string) {
	t.Helper()
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = seed
	}
	priv := ed25519.NewKeyFromSeed(s)
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return priv.Public().(ed25519.PublicKey), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func runCmd(t *testing.T, getenv func(string) string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, getenv, &out, &errOut)
	return code, out.String(), errOut.String()
}

func writeZip(t *testing.T, name string, entries map[string]string) {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for n, data := range entries {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(data))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTarGz(t *testing.T, name string, entries map[string]string) {
	t.Helper()
	var b bytes.Buffer
	gw := gzip.NewWriter(&b)
	tw := tar.NewWriter(gw)
	for n, data := range entries {
		h := &tar.Header{Name: n, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(n, "/") {
			h = &tar.Header{Name: n, Mode: 0o755, Typeflag: tar.TypeDir}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(data))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// artefacts writes a Linux tarball and a macOS zip into a new folder.
func artefacts(t *testing.T) (dir, linux, mac string) {
	t.Helper()
	dir = t.TempDir()
	linux = filepath.Join(dir, "sandpit-desktop_1.4.0_linux_amd64.tar.gz")
	writeTarGz(t, linux, map[string]string{"sandpit-desktop": "#!/bin/sh\necho 1.4.0\n"})
	mac = filepath.Join(dir, "Sandpit_1.4.0_darwin_arm64.app.zip")
	writeZip(t, mac, map[string]string{"Sandpit.app/Contents/MacOS/sandpit-desktop": "binary", "Sandpit.app/Contents/Info.plist": "plist"})
	return dir, linux, mac
}

func TestWriteVerify(t *testing.T) {
	pub, keyPEM := testKeyPEM(t, 1)
	dir, linux, mac := artefacts(t)
	notes := filepath.Join(dir, "NOTES.md")
	if err := os.WriteFile(notes, []byte("## Changes\n- Faster start.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "stable.json")
	code, _, stderr := runCmd(t, env(map[string]string{KeyEnv: keyPEM}), "write",
		"--version", "1.4.0", "--channel", "stable", "--base-url", "https://github.com/itbm-labs/sandpit/releases/download/v1.4.0",
		"--notes-file", notes, "--published", "2026-12-01T10:00:00Z", "--output", out,
		"linux/amd64="+linux, "darwin/arm64="+mac)
	if code != 0 {
		t.Fatalf("write: exit %d: %s", code, stderr)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("PRIVATE")) {
		t.Fatal("the manifest has the private key")
	}
	m, err := update.ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest: %v\n%s", err, data)
	}
	if err := m.Verify(pub); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if m.Version != "1.4.0" || m.Channel != "stable" || m.Notes != "## Changes\n- Faster start.\n" || m.PublishedAt != "2026-12-01T10:00:00Z" ||
		len(m.Artifacts) != 2 || m.Artifacts[0].URL != "https://github.com/itbm-labs/sandpit/releases/download/v1.4.0/sandpit-desktop_1.4.0_linux_amd64.tar.gz" ||
		m.Artifacts[1].Key() != "darwin/arm64" || m.Artifacts[1].Filename != "Sandpit_1.4.0_darwin_arm64.app.zip" {
		t.Errorf("manifest = %+v", m)
	}

	code, stdout, stderr := runCmd(t, env(nil), "verify", "--public-key", update.FormatPublicKey(pub), "--files", dir, out)
	if code != 0 || !strings.Contains(stdout, "version 1.4.0 on the stable channel is good: 2 artefacts") {
		t.Fatalf("verify: exit %d: %s%s", code, stdout, stderr)
	}
	other, _ := testKeyPEM(t, 2)
	if code, _, stderr := runCmd(t, env(nil), "verify", "--public-key", update.FormatPublicKey(other), out); code != 1 || !strings.Contains(stderr, "release key") {
		t.Errorf("verify with another key: exit %d: %s", code, stderr)
	}
	// A changed artefact file.
	if err := os.WriteFile(linux, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCmd(t, env(nil), "verify", "--public-key", update.FormatPublicKey(pub), "--files", dir, out); code != 1 || !strings.Contains(stderr, "bytes") {
		t.Errorf("verify with a changed file: exit %d: %s", code, stderr)
	}

	code, stdout, _ = runCmd(t, env(map[string]string{KeyEnv: keyPEM}), "public-key")
	if code != 0 || strings.TrimSpace(stdout) != update.FormatPublicKey(pub) {
		t.Errorf("public-key = %d, %q", code, stdout)
	}
}

func TestWriteStdout(t *testing.T) {
	_, keyPEM := testKeyPEM(t, 1)
	dir := t.TempDir()
	exe := filepath.Join(dir, "sandpit-desktop.exe")
	if err := os.WriteFile(exe, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCmd(t, env(map[string]string{KeyEnv: keyPEM}), "write",
		"--version", "2.0.0-beta.1", "--channel", "beta", "--base-url", "https://example.com/dl/", "windows/amd64="+exe)
	if code != 0 {
		t.Fatalf("write: exit %d: %s", code, stderr)
	}
	m, err := update.ParseManifest([]byte(stdout))
	if err != nil || m.Artifacts[0].URL != "https://example.com/dl/sandpit-desktop.exe" || m.PublishedAt == "" {
		t.Fatalf("manifest = %+v, %v", m, err)
	}
}

func TestWriteRefuses(t *testing.T) {
	_, keyPEM := testKeyPEM(t, 1)
	dir, linux, mac := artefacts(t)
	good := map[string]string{KeyEnv: keyPEM}
	flags := []string{"--version", "1.4.0", "--channel", "stable", "--base-url", "https://example.com/dl/"}
	badTar := filepath.Join(dir, "two.tar.gz")
	writeTarGz(t, badTar, map[string]string{"a": "1", "b": "2"})
	dirTar := filepath.Join(dir, "dir.tar.gz")
	writeTarGz(t, dirTar, map[string]string{"sandpit-desktop/": "", "sandpit-desktop/sandpit-desktop": "x"})
	noApp := filepath.Join(dir, "noapp.zip")
	writeZip(t, noApp, map[string]string{"sandpit-desktop": "x"})
	plain := filepath.Join(dir, "sandpit-desktop")
	if err := os.WriteFile(plain, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ecKey := func() string {
		der, _ := x509.MarshalPKIXPublicKey(ed25519.PublicKey(make([]byte, 32)))
		return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}()
	// The text for a missing file is not the same on each system.
	missing := filepath.Join(dir, "missing")
	_, err := os.Stat(missing)
	noFile := errors.Unwrap(err).Error()
	secret := "-----BEGIN PRIVATE KEY-----\nU0VDUkVUU0VDUkVU\n-----END PRIVATE KEY-----\n"
	cases := []struct {
		name string
		env  map[string]string
		args []string
		code int
		want string
	}{
		{"no key", nil, append(flags, "linux/amd64="+linux), 1, "SANDPIT_UPDATE_KEY is not set"},
		{"public key", map[string]string{KeyEnv: ecKey}, append(flags, "linux/amd64="+linux), 1, "PRIVATE KEY"},
		{"bad key", map[string]string{KeyEnv: secret}, append(flags, "linux/amd64="+linux), 1, "not a PKCS#8 private key"},
		{"version", good, []string{"--version", "v1.4.0", "--channel", "stable", "--base-url", "https://example.com/", "linux/amd64=" + linux}, 2, "--version"},
		{"channel", good, []string{"--version", "1.4.0", "--channel", "off", "--base-url", "https://example.com/", "linux/amd64=" + linux}, 2, "--channel"},
		{"http", good, []string{"--version", "1.4.0", "--channel", "stable", "--base-url", "http://example.com/", "linux/amd64=" + linux}, 2, "--base-url"},
		{"query", good, []string{"--version", "1.4.0", "--channel", "stable", "--base-url", "https://example.com/?a=b", "linux/amd64=" + linux}, 2, "--base-url"},
		{"published", good, append([]string{"--published", "today"}, append(flags, "linux/amd64="+linux)...), 2, "--published"},
		{"no artefacts", good, flags, 2, "at least one artefact"},
		{"spec", good, append(flags, linux), 2, "PLATFORM/ARCH=FILE"},
		{"platform", good, append(flags, "freebsd/amd64="+linux), 2, "platform"},
		{"arch", good, append(flags, "linux/386="+linux), 2, "architecture"},
		{"twice", good, append(flags, "linux/amd64="+linux, "linux/amd64="+plain), 1, "two artefacts"},
		{"missing", good, append(flags, "linux/amd64="+missing), 1, noFile},
		{"folder", good, append(flags, "linux/amd64="+dir), 1, "not a regular file"},
		{"empty", good, append(flags, "linux/amd64="+empty), 1, "size"},
		{"two entries", good, append(flags, "linux/amd64="+badTar), 1, "exactly one entry"},
		{"folder entry", good, append(flags, "linux/amd64="+dirTar), 1, "not a folder"},
		{"mac no bundle", good, append(flags, "darwin/arm64="+noApp), 1, "app bundle"},
		{"mac plain", good, append(flags, "darwin/arm64="+plain), 1, "app bundle"},
		{"linux zip with bundle", good, append(flags, "linux/arm64="+mac), 1, "not a folder"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runCmd(t, env(c.env), append([]string{"write"}, c.args...)...)
			if code != c.code || !strings.Contains(stderr, c.want) {
				t.Fatalf("exit %d, stderr %q; want exit %d and %q", code, stderr, c.code, c.want)
			}
			if stdout != "" {
				t.Errorf("stdout = %q", stdout)
			}
			if strings.Contains(stderr, "U0VDUkVU") {
				t.Errorf("the error shows a part of the key: %s", stderr)
			}
		})
	}
}

func TestUsage(t *testing.T) {
	if code, _, stderr := runCmd(t, env(nil)); code != 2 || !strings.Contains(stderr, "Usage:") {
		t.Errorf("no arguments: %d, %q", code, stderr)
	}
	if code, stdout, _ := runCmd(t, env(nil), "--help"); code != 0 || !strings.Contains(stdout, "public-key") {
		t.Errorf("--help: %d, %q", code, stdout)
	}
	if code, _, stderr := runCmd(t, env(nil), "sign"); code != 2 || !strings.Contains(stderr, `unknown command "sign"`) {
		t.Errorf("unknown command: %d, %q", code, stderr)
	}
	if code, _, _ := runCmd(t, env(nil), "write", "--help"); code != 0 {
		t.Errorf("write --help: %d", code)
	}
	if code, _, stderr := runCmd(t, env(nil), "write", "--nope"); code != 2 || !strings.Contains(stderr, "nope") {
		t.Errorf("bad flag: %d, %q", code, stderr)
	}
	if code, _, stderr := runCmd(t, env(nil), "verify", "--public-key", "AAAA", "m.json"); code != 2 || !strings.Contains(stderr, "--public-key") {
		t.Errorf("verify with a bad key: %d, %q", code, stderr)
	}
	if code, _, _ := runCmd(t, env(nil), "verify"); code != 2 {
		t.Errorf("verify with no manifest: %d", code)
	}
	if code, _, stderr := runCmd(t, env(nil), "public-key", "x"); code != 2 || !strings.Contains(stderr, "no arguments") {
		t.Errorf("public-key with an argument: %d, %q", code, stderr)
	}
}

// fakeHost is the host of a real Wails updater.
type fakeHost struct{}

func (fakeHost) Emit(string, ...any) bool                              { return true }
func (fakeHost) OnEvent(string, func(any)) func()                      { return func() {} }
func (fakeHost) OpenWindow(updater.WindowOptions) updater.WindowHandle { return nil }
func (fakeHost) Quit()                                                 {}

// TestAppReadsManifest: the app finds, downloads and checks a release of
// a manifest that the command made, through the endpoint provider of
// Wails over https.
func TestAppReadsManifest(t *testing.T) {
	pub, keyPEM := testKeyPEM(t, 1)
	dir := t.TempDir()
	payload := []byte("#!/bin/sh\necho 1.4.0\n")
	exe := filepath.Join(dir, "sandpit-desktop")
	if err := os.WriteFile(exe, payload, 0o755); err != nil {
		t.Fatal(err)
	}
	var manifest []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/desktop-updates/stable.json":
			_, _ = w.Write(manifest)
		case "/v1.4.0/sandpit-desktop":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	notes := filepath.Join(dir, "NOTES.md")
	if err := os.WriteFile(notes, []byte("## What's Changed\r\n* Faster start by @alice in #1\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := run([]string{"write", "--version", "1.4.0", "--channel", "stable", "--base-url", srv.URL + "/v1.4.0/", "--notes-file", notes, "linux/amd64=" + exe},
		env(map[string]string{KeyEnv: keyPEM}), &out, &bytes.Buffer{})
	if code != 0 {
		t.Fatalf("write: exit %d", code)
	}
	manifest = out.Bytes()
	parsed, err := update.ParseManifest(manifest)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if want := "## What's Changed\n* Faster start by @alice in #1\n"; parsed.Notes != want {
		t.Fatalf("manifest Notes = %q, want %q", parsed.Notes, want)
	}

	engine := updater.New(fakeHost{})
	m, err := update.New(update.Options{
		Engine:      engine,
		Version:     "1.3.0",
		PublicKey:   pub,
		URL:         srv.URL + "/desktop-updates/{{channel}}.json",
		HTTPClient:  srv.Client(),
		Installable: func() (bool, string) { return true, "" },
		Platform:    "linux",
		Arch:        "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := m.Check(context.Background())
	if err != nil || st.State != update.StateAvailable || st.Release.Version != "1.4.0" {
		t.Fatalf("Check = %+v, %v", st, err)
	}
	if want := "## What's Changed\n* Faster start by @alice in #1"; st.Release.Notes != want {
		t.Fatalf("Release.Notes = %q, want %q", st.Release.Notes, want)
	}
	if _, err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for m.Status().State != update.StateReady {
		if st := m.Status(); st.State == update.StateError || time.Now().After(deadline) {
			t.Fatalf("status = %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	p := engine.DownloadedPath()
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(p)) })
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("staged file = %q, %v", got, err)
	}
}
