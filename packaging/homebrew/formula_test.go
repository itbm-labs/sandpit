// Package homebrew has the test of the Homebrew formula and of
// scripts/homebrew-formula.sh.
package homebrew

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

const script = "../../scripts/homebrew-formula.sh"

// platforms are the tarballs of the formula, in the order of the template.
var platforms = []string{"darwin_arm64", "darwin_amd64", "linux_arm64", "linux_amd64"}

// checksums writes a checksums.txt for the version and returns its path.
// Each tarball has another SHA-256.
func checksums(t *testing.T, version string, platforms ...string) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "%064x  sandpit-guest-src_%s.tar\n", 99, version)
	for i, p := range platforms {
		// The names of an SBOM and of a desktop file have the name of the
		// tarball in them.
		fmt.Fprintf(&b, "%064x  sandpit_%s_%s.tar.gz.sbom.json\n", i+200, version, p)
		fmt.Fprintf(&b, "%064x  sandpit_%s_%s.tar.gz\n", i+1, version, p)
	}
	file := filepath.Join(t.TempDir(), "checksums.txt")
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// formula runs the script and returns the formula.
func formula(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the script needs a POSIX shell")
	}
	out := filepath.Join(t.TempDir(), "Formula", "sandpit.rb")
	if msg, err := exec.Command("sh", append(append([]string{script}, args...), out)...).CombinedOutput(); err != nil {
		if _, serr := os.Stat(out); serr == nil {
			t.Errorf("the script failed, but it wrote %s", out)
		}
		return string(msg), err
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if ruby, err := exec.LookPath("ruby"); err != nil {
		t.Log("ruby is not installed, so the test does not check the syntax of the formula")
	} else if msg, err := exec.Command(ruby, "-c", out).CombinedOutput(); err != nil {
		t.Errorf("the formula is not valid Ruby: %v\n%s", err, msg)
	}
	return string(data), nil
}

func TestFormula(t *testing.T) {
	for _, version := range []string{"1.2.3", "1.2.3-rc.1"} {
		for _, url := range []string{"", "https://mirror.example.com/sandpit"} {
			args := []string{"-v", version, "-c", checksums(t, version, platforms...)}
			base := "https://github.com/itbm-labs/sandpit/releases/download/v" + version
			if url != "" {
				args = append(args, "-u", url+"/")
				base = url
			}
			got, err := formula(t, args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, got)
			}
			if !strings.Contains(got, `version "`+version+`"`) || strings.Contains(got, "{{") {
				t.Errorf("the formula has no version %s, or a name in double braces:\n%s", version, got)
			}
			var want []string
			for i, p := range platforms {
				want = append(want, fmt.Sprintf("url %q sha256 \"%064x\"", base+"/sandpit_"+version+"_"+p+".tar.gz", i+1))
			}
			var have []string
			for _, m := range regexp.MustCompile(`url "([^"]*)"\n\s*sha256 "([^"]*)"`).FindAllStringSubmatch(got, -1) {
				have = append(have, fmt.Sprintf("url %q sha256 %q", m[1], m[2]))
			}
			if strings.Join(have, "\n") != strings.Join(want, "\n") {
				t.Errorf("the downloads of the formula:\n%s\nwant:\n%s", strings.Join(have, "\n"), strings.Join(want, "\n"))
			}
		}
	}
}

func TestFormulaRefusals(t *testing.T) {
	good := checksums(t, "1.2.3", platforms...)
	twice := checksums(t, "1.2.3", append(platforms[:4:4], "linux_amd64")...)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no macOS tarball":  {[]string{"-v", "1.2.3", "-c", checksums(t, "1.2.3", "linux_arm64", "linux_amd64")}, "sandpit_1.2.3_darwin_arm64.tar.gz"},
		"other version":     {[]string{"-v", "1.2.4", "-c", good}, "sandpit_1.2.4_darwin_arm64.tar.gz"},
		"a tarball twice":   {[]string{"-v", "1.2.3", "-c", twice}, "more than one time"},
		"version with a v":  {[]string{"-v", "v1.2.3", "-c", good}, "MAJOR.MINOR.PATCH"},
		"version with code": {[]string{"-v", `1.2.3-#{x}`, "-c", good}, "MAJOR.MINOR.PATCH"},
		"http":              {[]string{"-v", "1.2.3", "-c", good, "-u", "http://example.com"}, "https"},
		"URL with code":     {[]string{"-v", "1.2.3", "-c", good, "-u", `https://example.com/#{x}`}, "https"},
		"no checksums":      {[]string{"-v", "1.2.3"}, "checksums.txt"},
	} {
		if got, err := formula(t, tc.args...); err == nil || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %v, %q; want an error with %q", name, err, got, tc.want)
		}
	}
}

// TestFormulaInstallsAllPrograms checks that the formula installs each
// program and each folder of the macOS tarball.
func TestFormulaInstallsAllPrograms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script needs a POSIX shell")
	}
	template, err := os.ReadFile("sandpit.rb")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "../macos/build-tarball.sh", "list", "arm64").Output()
	if err != nil {
		t.Fatal(err)
	}
	// The list has no man pages.
	if !strings.Contains(string(template), `man1.install Dir["share/man/man1/*"]`) {
		t.Error("the formula does not install the man pages")
	}
	for _, f := range strings.Fields(string(out)) {
		want := `"` + f + `"`
		switch {
		case strings.HasPrefix(f, "sandpit-credential-"):
			want = `*Dir["sandpit-credential-*"]`
		case strings.HasPrefix(f, "lib/"):
			want = `lib.install "lib/sandpit"`
		case strings.HasPrefix(f, "share/"):
			// Homebrew puts the completion files into its own folders.
			want = "generate_completions_from_executable"
		case f == "LICENSE", f == "NOTICE", f == "README.md":
			// Homebrew installs these files itself.
			continue
		}
		if !strings.Contains(string(template), want) {
			t.Errorf("the formula does not install %s: it has no %s", f, want)
		}
	}
}
