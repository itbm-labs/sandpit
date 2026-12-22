package paths

import (
	"regexp"
	"strings"
	"testing"
)

const testSID = "S-1-5-21-1004336348-1177238915-682003330-1001"

func TestPipeName(t *testing.T) {
	// The name must not change between versions: the CLI of one version
	// finds the daemon of another version by it.
	for dir, want := range map[string]string{
		`C:\Users\me\AppData\Local\sandpit\run`: `\\.\pipe\sandpitd-` + testSID + `-33262805`,
		`c:\users\ME\appdata\local\SANDPIT\run`: `\\.\pipe\sandpitd-` + testSID + `-33262805`,
		`D:\sandpit-run`:                        `\\.\pipe\sandpitd-` + testSID + `-70b9d727`,
	} {
		if got := PipeName(testSID, dir); got != want {
			t.Errorf("PipeName(%q) = %q, want %q", dir, got, want)
		}
	}
	re := regexp.MustCompile(`^\\\\\.\\pipe\\sandpitd-S-1-5-21-[0-9-]+-[0-9a-f]{8}$`)
	a, b := PipeName(testSID, `C:\a\run`), PipeName(testSID, `C:\b\run`)
	if !re.MatchString(a) || !re.MatchString(b) {
		t.Errorf("names %q, %q", a, b)
	}
	if a == b {
		t.Error("two runtime folders give one pipe")
	}
	if PipeName("S-1-5-21-1-2-3-1002", `C:\a\run`) == a {
		t.Error("two users give one pipe")
	}
	if !strings.HasPrefix(a, PipePrefix) {
		t.Errorf("%q has no prefix %q", a, PipePrefix)
	}
	// Windows allows 256 characters in a pipe name.
	if long := PipeName("S-1-5-21-4294967295-4294967295-4294967295-4294967295", `C:\a\run`); len(long) > 256 {
		t.Errorf("name of %d bytes", len(long))
	}
}

func TestWindowsRuntimeDir(t *testing.T) {
	short := `C:\Users\me\AppData\Local`
	if got, want := windowsRuntimeDir(short), short+`\sandpit\run`; got != want {
		t.Errorf("short: %q, want %q", got, want)
	}
	if got, want := windowsRuntimeDir(short+`\`), short+`\sandpit\run`; got != want {
		t.Errorf("with a separator at the end: %q, want %q", got, want)
	}
	// The longest local folder that keeps sandpit\run.
	limit := maxWindowsSocketPath - sandboxSocketRoom - len(`\sandpit\run`)
	edge := `C:\Users\` + strings.Repeat("u", limit-len(`C:\Users\`))
	if len(edge) != limit {
		t.Fatalf("edge has %d bytes, want %d", len(edge), limit)
	}
	if got, want := windowsRuntimeDir(edge), edge+`\sandpit\run`; got != want {
		t.Errorf("edge: %q, want %q", got, want)
	}
	if got, want := windowsRuntimeDir(edge+"u"), edge+`u\sp`; got != want {
		t.Errorf("edge plus one: %q, want %q", got, want)
	}
	// A sandbox socket in the default folder fits an AF_UNIX path.
	sock := windowsRuntimeDir(edge) + `\sb\0123456789ab\` + strings.Repeat("s", 24)
	if len(sock) > maxWindowsSocketPath {
		t.Errorf("socket path of %d bytes", len(sock))
	}
}
