package repofiles

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeReleases is a server that gives the files of releases as GitHub does:
// releases/latest/download goes to releases/download/TAG, and this goes to
// another address with a query. All other paths give an error.
type fakeReleases struct {
	*httptest.Server
	mu     sync.Mutex
	latest string
	// folders has the folder with the files of each tag.
	folders map[string]string
}

// publish serves the folder dir for tag. latest is the newest release.
func (f *fakeReleases) publish(tag, dir, latest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.folders[tag], f.latest = dir, latest
}

func newFakeReleases(t *testing.T, latest string, folders map[string]string) *fakeReleases {
	t.Helper()
	f := &fakeReleases{latest: latest, folders: folders}
	const base = "/itbm-labs/sandpit/releases/"
	mux := http.NewServeMux()
	mux.HandleFunc(base+"latest/download/{name}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		latest := f.latest
		f.mu.Unlock()
		http.Redirect(w, r, "http://"+r.Host+base+"download/"+latest+"/"+r.PathValue("name"), http.StatusFound)
	})
	// A tag can have a "/" in its name, and a file cannot.
	mux.HandleFunc(base+"download/{path...}", func(w http.ResponseWriter, r *http.Request) {
		tag, name := filepath.Split(r.PathValue("path"))
		f.mu.Lock()
		dir, ok := f.folders[strings.TrimSuffix(tag, "/")]
		f.mu.Unlock()
		if _, err := os.Stat(filepath.Join(dir, name)); !ok || name == "" || err != nil {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "http://"+r.Host+"/asset?file="+filepath.Join(dir, name)+"&sig=a%2Fb%3D", http.StatusFound)
	})
	mux.HandleFunc("/asset", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, r.URL.Query().Get("file"))
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// needTools skips a test on a computer without the programs. The workflow
// release-dry-run.yml installs them all and sets SANDPIT_REPOSITORY_TESTS, so
// that no test is left out there.
func needTools(t *testing.T, tools ...string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the packages are for Linux")
	}
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("SANDPIT_REPOSITORY_TESTS") != "" {
				t.Fatalf("%s is not installed", tool)
			}
			t.Skipf("%s is not installed", tool)
		}
	}
}

// run runs a command and returns its output.
func run(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func mustRun(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := run(t, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

// packageKey makes a new key of the packages and sets the variables of
// package-repository.sh as the release workflow does. It returns the file of
// the private key.
func packageKey(t *testing.T) string {
	t.Helper()
	return packageKeyOf(t, false)
}

// packageKeyOf is packageKey. With extended, the private key is expired, and
// only the public key has a later date.
func packageKeyOf(t *testing.T, extended bool) string {
	t.Helper()
	// gpg-agent cannot use a long path for its socket.
	dir, err := os.MkdirTemp("", "spkey")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, home := range []string{"home", "key/gnupg"} {
			_ = exec.Command("gpgconf", "--homedir", filepath.Join(dir, home), "--kill", "all").Run()
		}
		os.RemoveAll(dir)
	})
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	generate := []string{"--homedir", home, "--batch", "--quiet", "--passphrase", "", "--quick-generate-key", "Test <test@example.com>", "rsa3072", "sign", "1y"}
	if extended {
		generate = append([]string{"--faked-system-time", "20200101T000000"}, generate...)
	}
	mustRun(t, "gpg", generate...)
	private := mustRun(t, "gpg", "--homedir", home, "--batch", "--armor", "--export-secret-keys")
	if extended {
		keys := mustRun(t, "gpg", "--homedir", home, "--batch", "--with-colons", "--list-keys")
		m := regexp.MustCompile(`(?m)^fpr:+([0-9A-F]+):`).FindStringSubmatch(keys)
		if m == nil {
			t.Fatalf("no fingerprint in\n%s", keys)
		}
		mustRun(t, "gpg", "--homedir", home, "--batch", "--quiet", "--quick-set-expire", m[1], "2y")
	}
	public := filepath.Join(dir, "public.asc")
	if err := os.WriteFile(public, []byte(mustRun(t, "gpg", "--homedir", home, "--batch", "--armor", "--export")), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SANDPIT_PACKAGE_KEY", private)
	t.Setenv("SANDPIT_PACKAGE_PUBLIC_KEY", public)
	code, out, errOut := script(t, dir, "package-repository.sh", "key", filepath.Join(dir, "key"))
	if code != 0 {
		t.Fatalf("package-repository.sh key: exit %d\n%s", code, errOut)
	}
	for line := range strings.Lines(out) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		t.Setenv(name, value)
	}
	if os.Getenv("SANDPIT_PACKAGE_GNUPGHOME") == "" || strings.Contains(out, "PRIVATE KEY") {
		t.Fatalf("package-repository.sh key wrote:\n%s", out)
	}
	return os.Getenv("SANDPIT_PACKAGE_KEY_FILE")
}

// TestPackageKey checks when the release has package repositories.
func TestPackageKey(t *testing.T) {
	needTools(t, "gpg", "gpgconf")
	dir := t.TempDir()
	none := filepath.Join(dir, "none.asc")
	t.Setenv("SANDPIT_PACKAGE_KEY", "")
	t.Setenv("SANDPIT_PACKAGE_GNUPGHOME", "")
	t.Setenv("SANDPIT_PACKAGE_PUBLIC_KEY", none)
	// No key at all: the release goes on, and the log tells why it has no
	// repositories.
	code, out, errOut := script(t, dir, "package-repository.sh", "key", "key")
	if code != 0 || out != "" || !strings.Contains(errOut, "::notice::The secret SANDPIT_PACKAGE_KEY is not set") {
		t.Errorf("no key: exit %d, output %q, error %q", code, out, errOut)
	}
	for _, args := range [][]string{{"apt", "out", "a.deb"}, {"dnf", "-v", "1.2.3", "out", "a.rpm"}, {"sign", "a.rpm"}} {
		code, out, _ := script(t, dir, "package-repository.sh", args...)
		if _, err := os.Stat(filepath.Join(dir, "out")); code != 0 || !strings.Contains(out, "no key of the packages") || err == nil {
			t.Errorf("%s with no key: exit %d, output %q, folder %v", args[0], code, out, err)
		}
	}

	packageKey(t)
	good := os.Getenv("SANDPIT_PACKAGE_PUBLIC_KEY")
	private := os.Getenv("SANDPIT_PACKAGE_KEY")
	packageKey(t)
	for _, tc := range []struct{ name, private, public, want string }{
		{"only the public key", "", good, "the secret SANDPIT_PACKAGE_KEY is not set"},
		{"only the private key", private, none, "does not exist"},
		{"another key", os.Getenv("SANDPIT_PACKAGE_KEY"), good, "has the fingerprint"},
		{"not a key", "hello", good, "is not an OpenPGP private key"},
	} {
		t.Setenv("SANDPIT_PACKAGE_KEY", tc.private)
		t.Setenv("SANDPIT_PACKAGE_PUBLIC_KEY", tc.public)
		code, out, errOut := script(t, dir, "package-repository.sh", "key", filepath.Join(dir, "k"))
		if code != 1 || out != "" || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit %d, output %q, error %q", tc.name, code, out, errOut)
		}
	}
}

// TestExtendedPackageKey checks that a new expiry date in packages.asc is
// sufficient: the secret stays the same, and the users get the new date.
func TestExtendedPackageKey(t *testing.T) {
	needTools(t, "gpg", "gpgconf", "dpkg-deb")
	packageKeyOf(t, true)
	dir := t.TempDir()
	deb := buildDeb(t, dir, "1.2.3", "amd64")
	if code, _, errOut := script(t, dir, "package-repository.sh", "apt", "out", deb); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	keys := mustRun(t, "gpg", "--batch", "--with-colons", "--show-keys", filepath.Join(dir, "out", "sandpit-packages.asc"))
	if !strings.Contains(keys, "pub:-:") {
		t.Errorf("the public key for the users is not good:\n%s", keys)
	}
}

// buildDeb makes a small package with the name sandpit.
func buildDeb(t *testing.T, dir, version, arch string) string {
	t.Helper()
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "DEBIAN"), 0o755); err != nil {
		t.Fatal(err)
	}
	control := fmt.Sprintf("Package: sandpit\nVersion: %s\nArchitecture: %s\nMaintainer: Test <test@example.com>\nDescription: Sandboxes\n Two\n .\n lines.\n", version, arch)
	if err := os.WriteFile(filepath.Join(src, "DEBIAN", "control"), []byte(control), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "sandpit_"+strings.ReplaceAll(version, "~", "-")+"_"+arch+".deb")
	mustRun(t, "dpkg-deb", "--root-owner-group", "--build", src, file)
	return file
}

// TestAptRepository installs the apt repository of a release from a server
// that sends the same redirects as GitHub.
func TestAptRepository(t *testing.T) {
	needTools(t, "apt-get", "dpkg", "dpkg-deb", "gpg", "gpgconf", "gpgv")
	arch := strings.TrimSpace(mustRun(t, "dpkg", "--print-architecture"))
	packageKey(t)
	// Each release is one hour newer than the last one: apt asks the server
	// only for a list that is newer than its own.
	upload := time.Now().Add(-24 * time.Hour)
	release := func(version string) string {
		upload = upload.Add(time.Hour)
		dir := t.TempDir()
		debs := []string{buildDeb(t, dir, version, arch), buildDeb(t, dir, version, "riscv64")}
		out := filepath.Join(dir, "repository")
		if code, _, errOut := script(t, dir, "package-repository.sh", append([]string{"apt", out}, debs...)...); code != 0 {
			t.Fatalf("exit %d\n%s", code, errOut)
		}
		for _, f := range []string{"Packages", "InRelease", "sandpit.sources", "sandpit.repo", "sandpit-packages.asc"} {
			if err := os.Chtimes(filepath.Join(out, f), upload, upload); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(out, f), filepath.Join(dir, f)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	first, second := release("0.2.0"), release("0.10.0")
	srv := newFakeReleases(t, "v0.2.0", map[string]string{"v0.2.0": first, "v0.10.0": second})

	// apt runs as a normal user, with its own folders.
	top := t.TempDir()
	for _, d := range []string{"etc/sources.list.d", "etc/preferences.d", "etc/trusted.gpg.d", "state/lists/partial", "cache/archives/partial"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(top, "status"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// addSources puts the file of the release dir into sources.list.d, with
	// the address of the server.
	addSources := func(dir string) {
		b, err := os.ReadFile(filepath.Join(dir, "sandpit.sources"))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Replace(string(b), "https://github.com/", srv.URL+"/", 1)
		if err := os.WriteFile(filepath.Join(top, "etc/sources.list.d/sandpit.sources"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	addSources(first)
	apt := func(args ...string) (string, error) {
		return run(t, "apt-get", append([]string{
			"-q", "-o", "Dir::Etc=" + top + "/etc", "-o", "Dir::Etc::sourcelist=/dev/null", "-o", "Dir::Etc::trusted=/dev/null",
			"-o", "Dir::State=" + top + "/state", "-o", "Dir::State::status=" + top + "/status", "-o", "Dir::Cache=" + top + "/cache",
			"-o", "Debug::NoLocking=1", "-o", "APT::Sandbox::User=", "-o", "Acquire::http::Proxy=DIRECT", "-o", "APT::Update::Error-Mode=any",
		}, args...)...)
	}
	// candidate is the package that apt selects, with its address.
	candidate := func() string {
		t.Helper()
		if out, err := apt("update"); err != nil || strings.Contains(out, "\nW:") || strings.Contains(out, "\nN:") {
			t.Fatalf("apt-get update: %v\n%s", err, out)
		}
		out, err := apt("--print-uris", "download", "sandpit")
		if err != nil {
			t.Fatalf("apt-get download: %v\n%s", err, out)
		}
		return out
	}
	if out := candidate(); !strings.Contains(out, "/latest/download/sandpit_0.2.0_"+arch+".deb'") {
		t.Errorf("apt selects:\n%s", out)
	}
	// apt sees a new release with no change on the computer.
	srv.publish("v0.10.0", second, "v0.10.0")
	if out := candidate(); !strings.Contains(out, "/latest/download/sandpit_0.10.0_"+arch+".deb'") {
		t.Errorf("after the new release, apt selects:\n%s", out)
	}
	if out, err := apt("--download-only", "--no-install-recommends", "-y", "install", "sandpit"); err != nil {
		t.Errorf("apt-get install: %v\n%s", err, out)
	} else if got, _ := filepath.Glob(top + "/cache/archives/sandpit_*.deb"); len(got) != 1 {
		t.Errorf("apt downloaded %q\n%s", got, out)
	}

	// apt refuses a list that is not the signed one.
	b, err := os.ReadFile(filepath.Join(second, "Packages"))
	if err != nil {
		t.Fatal(err)
	}
	broken := t.TempDir()
	srv.publish("v0.11.0", broken, "v0.11.0")
	bad := func(files map[string]string) {
		t.Helper()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(broken, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := apt("update"); err == nil {
			t.Errorf("apt-get update takes a changed repository:\n%s", out)
		}
	}
	other := release("0.11.0")
	inRelease, err := os.ReadFile(filepath.Join(other, "InRelease"))
	if err != nil {
		t.Fatal(err)
	}
	bad(map[string]string{"InRelease": string(inRelease), "Packages": strings.ReplaceAll(string(b), "0.10.0", "0.11.0")})
	bad(map[string]string{"InRelease": strings.Replace(string(inRelease), "Suite: stable", "Suite: staple", 1)})
	// The repository of another key.
	packageKey(t)
	third := release("0.12.0")
	srv.publish("v0.11.0", third, "v0.11.0")
	if out, err := apt("update"); err == nil {
		t.Errorf("apt-get update takes a repository of another key:\n%s", out)
	}
}

// TestDNFRepository installs the dnf repository of a release from a server that
// sends the same redirects as GitHub.
func TestDNFRepository(t *testing.T) {
	needTools(t, "dnf", "createrepo_c", "rpmkeys", "rpmsign", "gpg", "gpgconf")
	if os.Geteuid() != 0 {
		if os.Getenv("SANDPIT_REPOSITORY_TESTS") != "" {
			t.Fatal("dnf install needs root: run this test with sudo")
		}
		t.Skip("dnf install needs root")
	}
	keyFile := packageKey(t)
	files := t.TempDir()
	config := filepath.Join(files, "nfpm.yaml")
	text := "name: sandpit\narch: ${ARCH}\nversion: 1.2.3\nmaintainer: Test <test@example.com>\ndescription: Sandboxes\n" +
		"rpm:\n  compression: zstd:19\n  signature:\n    key_file: " + keyFile + "\n"
	if err := os.WriteFile(config, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	var rpms []string
	for _, arch := range []string{"amd64", "arm64"} {
		t.Setenv("ARCH", arch)
		file := filepath.Join(files, "sandpit-1.2.3-1."+arch+".rpm")
		mustRun(t, "go", "run", nfpmPackage(t), "package", "--config", config, "--packager", "rpm", "--target", file)
		rpms = append(rpms, file)
	}
	// The packages of nfpm have a good signature, and so do the packages that
	// the script signs.
	db := t.TempDir()
	mustRun(t, "rpmkeys", "--dbpath", db, "--import", os.Getenv("SANDPIT_PACKAGE_PUBLIC_KEY"))
	checkSig := func(file string) bool {
		out, err := run(t, "rpmkeys", "--dbpath", db, "--checksig", "--define", "_pkgverify_level signature", file)
		return err == nil && strings.Contains(out, "signatures OK")
	}
	if !checkSig(rpms[0]) {
		t.Error("the package of nfpm has no good signature")
	}
	unsigned := filepath.Join(files, "unsigned.rpm")
	if err := os.WriteFile(config, []byte(strings.Split(text, "  signature:")[0]), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "go", "run", nfpmPackage(t), "package", "--config", config, "--packager", "rpm", "--target", unsigned)
	if checkSig(unsigned) {
		t.Error("the package without a key has a signature")
	}
	if code, _, errOut := script(t, files, "package-repository.sh", "sign", unsigned); code != 0 || !checkSig(unsigned) {
		t.Errorf("sign: exit %d\n%s", code, errOut)
	}
	srv := newFakeReleases(t, "v1.2.3", map[string]string{"v1.2.3": files})
	releases := srv.URL + "/itbm-labs/sandpit/releases"
	out := filepath.Join(t.TempDir(), "dnf")
	args := append([]string{"dnf", "-v", "1.2.3", "-u", releases, out}, rpms...)
	if code, _, errOut := script(t, files, "package-repository.sh", args...); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	srv.publish("dnf/repodata", out, "v1.2.3")

	// The apt command writes the file for /etc/yum.repos.d.
	deb := buildDeb(t, files, "1.2.3", "amd64")
	repo := filepath.Join(t.TempDir(), "repository")
	if code, _, errOut := script(t, files, "package-repository.sh", "apt", repo, deb); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	b, err := os.ReadFile(filepath.Join(repo, "sandpit-packages.asc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(files, "sandpit-packages.asc"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(filepath.Join(repo, "sandpit.repo"))
	if err != nil {
		t.Fatal(err)
	}
	top := t.TempDir()
	if err := os.WriteFile(filepath.Join(top, "sandpit.repo"), []byte(strings.ReplaceAll(string(b), "https://github.com/", srv.URL+"/")), 0o644); err != nil {
		t.Fatal(err)
	}
	// The server of the test is on this computer.
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")
	dnf := func(args ...string) (string, error) {
		return run(t, "dnf", append([]string{
			"-y", "--installroot=" + top + "/root", "--releasever=1", "--setopt=reposdir=" + top, "--setopt=cachedir=" + top + "/cache",
			"--setopt=logdir=" + top, "--setopt=persistdir=" + top + "/state", "--forcearch=x86_64",
		}, args...)...)
	}
	if text, err := dnf("install", "--downloadonly", "sandpit"); err != nil || !strings.Contains(text, "1.2.3-1") {
		t.Errorf("dnf install: %v\n%s", err, text)
	}
	// dnf refuses metadata that is not the signed one.
	md := filepath.Join(out, "repomd.xml")
	if b, err = os.ReadFile(md); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(md, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, err := dnf("--refresh", "install", "--downloadonly", "sandpit"); err == nil {
		t.Errorf("dnf takes changed metadata:\n%s", text)
	}
}

// nfpmPackage returns the nfpm command with the version of the Makefile.
func nfpmPackage(t *testing.T) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^NFPM_VERSION \?= (v\S+)$`).FindStringSubmatch(read(t, "Makefile"))
	if m == nil {
		t.Fatal("the Makefile names no version of nfpm")
	}
	return "github.com/goreleaser/nfpm/v2/cmd/nfpm@" + m[1]
}

// TestCompareSignedPackage checks that the signature of a published .rpm package
// is not a difference, and that other bytes are.
func TestCompareSignedPackage(t *testing.T) {
	needTools(t, "od", "sha256sum")
	// rpm makes a lead of 96 bytes, and a signature header with one entry of
	// 16 bytes for the text sig.
	rpm := func(sig, content string) string {
		header := []byte{0x8e, 0xad, 0xe8, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, byte(len(sig))}
		b := append(make([]byte, 96), header...)
		b = append(b, make([]byte, 16)...)
		b = append(b, sig...)
		for len(b)%8 != 0 {
			b = append(b, 0)
		}
		return string(b) + content
	}
	// The SBOM of a package has the SHA-256 of the package (packaging/sbom).
	build := func(data, module string) string {
		dir := t.TempDir()
		sbom := fmt.Sprintf("{\"documentNamespace\": \"a.rpm-%x\", \"name\": \"%s\"}\n", sha256.Sum256([]byte(data)), module)
		list := fmt.Sprintf("%x  a.rpm\n%x  a.rpm.sbom.json\n", sha256.Sum256([]byte(data)), sha256.Sum256([]byte(sbom)))
		for name, text := range map[string]string{"a.rpm": data, "a.rpm.sbom.json": sbom, "checksums.txt": list} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	published := build(rpm("a long signature with 41 bytes in its data", "content"), "cobra")
	for _, tt := range []struct {
		data, module string
		code         int
		want         string
	}{
		{rpm("x", "content"), "cobra", 0, "same       a.rpm (without the signature)"},
		{rpm("x", "content"), "cobra", 0, "all 2 files are the same"},
		{rpm("x", "content"), "other", 1, "DIFFERENT  a.rpm.sbom.json"},
		{rpm("x", "Content"), "cobra", 1, "DIFFERENT  a.rpm\n"},
		{"not a package", "cobra", 1, "DIFFERENT  a.rpm\n"},
	} {
		code, out, errOut := script(t, t.TempDir(), "release-compare.sh", published, build(tt.data, tt.module))
		if code != tt.code || !strings.Contains(out, tt.want) {
			t.Errorf("exit %d, want %d and the text %q\n%s%s", code, tt.code, tt.want, out, errOut)
		}
	}
}

// TestAURPackage checks the files of the AUR package: the version and the
// checksums, that .SRCINFO agrees with PKGBUILD, and the scripts of the package.
func TestAURPackage(t *testing.T) {
	needTools(t, "bash", "awk")
	const amd64, arm64 = "aa11", "bb22"
	sum := func(s string) string { return strings.Repeat(s, 16) }
	dir := t.TempDir()
	list := filepath.Join(dir, "checksums.txt")
	text := sum(amd64) + "  sandpit_1.2.3_amd64.deb\n" + sum(arm64) + "  sandpit_1.2.3_arm64.deb\n"
	if err := os.WriteFile(list, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"1.2", "1.2.3-rc.1", "v1.2.3", "1.2.4"} {
		if code, _, errOut := script(t, dir, "aur-package.sh", "-v", version, "-c", list, "out"); code != 1 {
			t.Errorf("version %s: exit %d, want 1\n%s", version, code, errOut)
		}
	}
	if code, _, errOut := script(t, dir, "aur-package.sh", "-v", "1.2.3", "-c", list, "out"); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	out := filepath.Join(dir, "out")
	// bash reads PKGBUILD as makepkg does, and prints the fields of .SRCINFO.
	const fields = `. ./PKGBUILD
p() { k=$1; shift; for v; do printf '\t%s = %s\n' "$k" "$v"; done; }
echo "pkgbase = $pkgname"
p pkgdesc "$pkgdesc"; p pkgver "$pkgver"; p pkgrel "$pkgrel"; p url "$url"; p install "$install"
p arch "${arch[@]}"; p license "${license[@]}"; p depends "${depends[@]}"; p optdepends "${optdepends[@]}"
p provides "${provides[@]}"; p conflicts "${conflicts[@]}"; p options "${options[@]}"
p source_x86_64 "${source_x86_64[@]}"; p sha256sums_x86_64 "${sha256sums_x86_64[@]}"
p source_aarch64 "${source_aarch64[@]}"; p sha256sums_aarch64 "${sha256sums_aarch64[@]}"
printf '\npkgname = %s\n' "$pkgname"`
	bash := func(code string) string {
		cmd := exec.Command("bash", "-euc", code)
		cmd.Dir = out
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		return string(b)
	}
	got, err := os.ReadFile(filepath.Join(out, ".SRCINFO"))
	if err != nil {
		t.Fatal(err)
	}
	if want := bash(fields); string(got) != want {
		t.Errorf(".SRCINFO is\n%s\nbut PKGBUILD has\n%s", got, want)
	}
	for _, want := range []string{"/v1.2.3/sandpit_1.2.3_amd64.deb", sum(amd64), sum(arm64)} {
		if !strings.Contains(string(got), want) {
			t.Errorf(".SRCINFO has no %s", want)
		}
	}
	names := bash(". ./sandpit-bin.install; declare -F")
	for _, name := range []string{"post_install", "post_upgrade", "pre_remove", "post_remove"} {
		if !strings.Contains(names, " "+name+"\n") {
			t.Errorf("sandpit-bin.install has no function %s", name)
		}
	}
}
