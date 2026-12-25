//go:build unix

package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// repository is the folder of the repository, or a skip in the containers.
func repository(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("there is no repository")
	}
	return root
}

// keyLines returns the lines of allowed_signers with a key.
func keyLines(text string) []string {
	var out []string
	for l := range strings.Lines(text) {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// installerKeys returns the lines of release_keys in install.sh.
func installerKeys(t *testing.T, text string) []string {
	t.Helper()
	_, rest, _ := strings.Cut(text, "release_keys() {\n\tcat <<'EOF'\n")
	keys, _, ok := strings.Cut("\n"+rest, "\nEOF\n")
	if !ok {
		t.Fatal("install.sh has no release_keys")
	}
	return keyLines(keys)
}

// TestReleaseKeys checks that the installer and sandpit upgrade have the
// same public keys.
func TestReleaseKeys(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repository(t), "packaging", "release", "allowed_signers"))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := keyLines(string(data)), installerKeys(t, script(t)); !slices.Equal(a, b) {
		t.Errorf("allowed_signers has %q, and install.sh has %q; run scripts/release-key.sh sync", a, b)
	}
}

// TestReleaseKeyScript goes through the steps of docs/dev/releasing.md ("The
// release key") in a copy of the files.
func TestReleaseKeyScript(t *testing.T) {
	root := repository(t)
	dir := t.TempDir()
	const signers, installer = "packaging/release/allowed_signers", "scripts/install.sh"
	for _, f := range []string{signers, installer, "scripts/release-key.sh", "scripts/sign-checksums.sh", "scripts/package-repository.sh"} {
		data, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The test starts with no key, also after the project has one.
	write := func(f, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(f string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write(signers, "# a comment\n")
	write(installer, withKeys(t, script(t)))
	before := read(installer)
	run := func(env []string, name string, args ...string) (string, string, bool) {
		t.Helper()
		cmd := exec.Command("sh", append([]string{filepath.Join(dir, "scripts", name)}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err == nil
	}
	secret := func(key string) []string {
		data, err := os.ReadFile(key)
		if err != nil {
			t.Fatal(err)
		}
		return []string{"SANDPIT_RELEASE_KEY=" + strings.TrimSpace(string(data))}
	}
	file := filepath.Join(dir, "key")

	key, line := newKey(t)
	next, nextLine := newKey(t)
	// No secret and no key: only the cosign signature.
	if out, _, ok := run([]string{"SANDPIT_RELEASE_KEY="}, "release-key.sh", "prepare", file); !ok || out != "" {
		t.Errorf("prepare with nothing: %q, %v", out, ok)
	}
	// Only the secret: a warning.
	if out, msg, ok := run(secret(key), "release-key.sh", "prepare", file); !ok || out != "SANDPIT_RELEASE_KEY_FILE="+file+"\n" || !strings.Contains(msg, "::warning::") {
		t.Errorf("prepare with only the secret: %q, %q, %v", out, msg, ok)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the key file: %v, %v", fi, err)
	}

	if _, msg, ok := run(nil, "release-key.sh", "add", key+".pub"); !ok {
		t.Fatal(msg)
	}
	for f, got := range map[string][]string{signers: keyLines(read(signers)), installer: installerKeys(t, read(installer))} {
		if !slices.Equal(got, []string{line}) {
			t.Errorf("%s has the keys %q, want %q", f, got, line)
		}
	}
	if s := read(installer); withKeys(t, s) != before {
		t.Error("the script changed other parts of install.sh")
	}
	if fi, err := os.Stat(filepath.Join(dir, installer)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("install.sh: %v, %v", fi, err)
	}
	if _, msg, ok := run(nil, "release-key.sh", "add", key+".pub"); ok || !strings.Contains(msg, "has this key already") {
		t.Errorf("add again: %q, %v", msg, ok)
	}
	if _, msg, ok := run(nil, "release-key.sh", "add", key); ok || !strings.Contains(msg, "is not an ed25519 public key") {
		t.Errorf("add of a private key: %q, %v", msg, ok)
	}

	// The key without the secret, and another secret, stop the release.
	if _, msg, ok := run([]string{"SANDPIT_RELEASE_KEY="}, "release-key.sh", "prepare", file); ok || !strings.Contains(msg, "secret SANDPIT_RELEASE_KEY is not set") {
		t.Errorf("prepare with no secret: %q, %v", msg, ok)
	}
	if _, msg, ok := run(secret(next), "release-key.sh", "prepare", file); ok || !strings.Contains(msg, "is not in packaging/release/allowed_signers") {
		t.Errorf("prepare with another key: %q, %v", msg, ok)
	}
	if _, msg, ok := run([]string{"SANDPIT_RELEASE_KEY=made-up"}, "release-key.sh", "prepare", file); ok || !strings.Contains(msg, "is not a private OpenSSH key") {
		t.Errorf("prepare with a wrong secret: %q, %v", msg, ok)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the key file stays after an error")
	}
	if out, msg, ok := run(secret(key), "release-key.sh", "prepare", file); !ok || out != "SANDPIT_RELEASE_KEY_FILE="+file+"\n" || msg != "" {
		t.Errorf("prepare: %q, %q, %v", out, msg, ok)
	}

	// The signature of the release job is good for the installer.
	shim := t.TempDir()
	if err := os.WriteFile(filepath.Join(shim, "cosign"), []byte("#!/bin/sh\necho bundle >\"${2#--bundle=}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := "PATH=" + shim + ":" + os.Getenv("PATH")
	s := newServer(t)
	s.release(t, "0.1.0")
	write("checksums.txt", string(s.get("0.1.0", "checksums.txt")))
	sums := filepath.Join(dir, "checksums.txt")
	for _, env := range [][]string{{path, "SANDPIT_RELEASE_KEY_FILE=" + file}, {path, "SANDPIT_RELEASE_KEY_FILE="}} {
		if out, msg, ok := run(env, "sign-checksums.sh", sums, sums+".sigstore.json"); !ok {
			t.Fatalf("sign: %s%s", out, msg)
		}
		if read("checksums.txt.sigstore.json") != "bundle\n" {
			t.Error("no cosign bundle")
		}
		if env[1] != "SANDPIT_RELEASE_KEY_FILE=" {
			s.set("0.1.0", "checksums.txt.sig", []byte(read("checksums.txt.sig")))
		} else if _, err := os.Stat(sums + ".sig"); err == nil {
			t.Error("a signature with no key")
		}
	}
	h := newHost(t, s, []string{"sh"}, "curl", "ssh-keygen")
	h.script = read(installer)
	h.mustRun(0, []string{"The signature of the release 0.1.0 is good."}, "--prefix", h.home+"/p")

	// The next key, and the end of the old one.
	if _, msg, ok := run(nil, "release-key.sh", "add", next+".pub"); !ok {
		t.Fatal(msg)
	}
	write(signers, "# a comment\n"+nextLine+"\n")
	if _, msg, ok := run(nil, "release-key.sh", "sync"); !ok {
		t.Fatal(msg)
	}
	if got := installerKeys(t, read(installer)); !slices.Equal(got, []string{nextLine}) {
		t.Errorf("keys after sync: %q", got)
	}
}

// TestGoReleaser checks the parts of .goreleaser.yaml that the installer
// and sandpit upgrade need.
func TestGoReleaser(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repository(t), ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type files []struct{ Glob string }
	var c struct {
		Archives []struct {
			NameTemplate string `yaml:"name_template"`
			Files        []struct{ Src, Dst string }
		}
		Checksum struct {
			NameTemplate string `yaml:"name_template"`
			Algorithm    string
			ExtraFiles   files `yaml:"extra_files"`
		}
		Release struct {
			ExtraFiles files `yaml:"extra_files"`
		}
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Archives) != 1 || c.Archives[0].NameTemplate != "{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}" {
		t.Errorf("the installer does not know the names of the archives: %+v", c.Archives)
	}
	dst := map[string]string{}
	for _, f := range c.Archives[0].Files {
		dst[f.Src] = f.Dst
	}
	for src, want := range map[string]string{
		"bin/runsc/{{ .Arch }}/runsc":      "lib/sandpit/runsc",
		"bin/runsc/{{ .Arch }}/gvisor-bin": "lib/sandpit/gvisor-bin",
		"packaging/licenses/*.txt":         "licenses",
	} {
		if dst[src] != want {
			t.Errorf("the archive has %s at %q, want %q", src, dst[src], want)
		}
	}
	if c.Checksum.NameTemplate != "checksums.txt" || c.Checksum.Algorithm != "sha256" {
		t.Errorf("checksum: %+v", c.Checksum)
	}
	// checksums.txt covers each extra file of the release. Only its own
	// signature and the apt repository, which has a signature too, are not in
	// it.
	want := slices.Clone(c.Checksum.ExtraFiles)
	if !slices.ContainsFunc(want, func(f struct{ Glob string }) bool { return f.Glob == "scripts/install.sh" }) {
		t.Error("the release has no scripts/install.sh")
	}
	want = append(want, struct{ Glob string }{"dist/repository/*"}, struct{ Glob string }{"dist/checksums.txt.si[g]"})
	if !slices.Equal(c.Release.ExtraFiles, want) {
		t.Errorf("release.extra_files is %+v, want %+v", c.Release.ExtraFiles, want)
	}
}
