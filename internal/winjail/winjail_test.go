package winjail

import (
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// goodConfig returns a valid configuration of a sandbox helper.
func goodConfig() Config {
	return Config{
		Exe:         `C:\Program Files\Sandpit\bin\sandpit-vmm.exe`,
		Args:        []string{"openvmm", "--config", `C:\Users\me\AppData\Local\sandpit\run\sb\123456789012\vmm.json`},
		Env:         []string{"PATH=C:\\Windows\\System32", "OPENVMM_LOG=warn"},
		MemoryLimit: JobMemory(2 << 30),
		KillOnClose: true,
		PassJob:     true,
	}
}

func TestValidate(t *testing.T) {
	good := goodConfig()
	if err := good.validate(); err != nil {
		t.Fatalf("good config: %v", err)
	}
	tests := []struct {
		name string
		edit func(*Config)
		want string // a part of the error, or "" for no error
	}{
		{"forward slashes", func(c *Config) { c.Exe = "D:/sandpit/sandpit-vmm.exe"; c.Dir = "D:/" }, ""},
		{"no working folder", func(c *Config) { c.Dir = "" }, ""},
		{"app container", func(c *Config) { c.AppContainer = "Sandpit.Sandbox.123456789012" }, ""},
		{"builder", func(c *Config) { c.PassJob = false }, ""},
		{"no kill on close", func(c *Config) { c.PassJob, c.KillOnClose = false, false }, ""},
		{"most processes", func(c *Config) { c.ActiveProcesses = MaxActiveProcesses }, ""},
		{"empty program", func(c *Config) { c.Exe = "" }, "absolute path"},
		{"relative program", func(c *Config) { c.Exe = `bin\sandpit-vmm.exe` }, "absolute path"},
		{"drive only", func(c *Config) { c.Exe = `C:sandpit-vmm.exe` }, "absolute path"},
		{"UNC program", func(c *Config) { c.Exe = `\\server\share\sandpit-vmm.exe` }, "absolute path"},
		{"device path", func(c *Config) { c.Exe = `\\?\C:\sandpit-vmm.exe` }, "absolute path"},
		{"Unix path", func(c *Config) { c.Exe = "/usr/bin/sandpit-vmm" }, "absolute path"},
		{"NUL in program", func(c *Config) { c.Exe = "C:\\a\x00b.exe" }, "absolute path"},
		{"relative folder", func(c *Config) { c.Dir = "run" }, "working folder"},
		{"NUL in argument", func(c *Config) { c.Args = []string{"a\x00b"} }, "NUL"},
		{"no equals sign", func(c *Config) { c.Env = []string{"A=1", "TOKEN"} }, "item 1"},
		{"empty name", func(c *Config) { c.Env = []string{"=C:=C:\\"} }, "item 0"},
		{"NUL in value", func(c *Config) { c.Env = []string{"A=1\x002"} }, "item 0"},
		{"job variable", func(c *Config) { c.Env = []string{strings.ToLower(EnvJob) + "=4"} }, EnvJob},
		{"two times", func(c *Config) { c.Env = []string{"Path=a", "PATH=b"} }, "two times"},
		{"no memory limit", func(c *Config) { c.MemoryLimit = 0 }, "memory limit"},
		{"small memory limit", func(c *Config) { c.MemoryLimit = MinMemoryLimit - 1 }, "memory limit"},
		{"huge memory limit", func(c *Config) { c.MemoryLimit = math.MaxUint64 }, "too large"},
		{"too many processes", func(c *Config) { c.ActiveProcesses = MaxActiveProcesses + 1 }, "process limit"},
		{"pass without kill", func(c *Config) { c.KillOnClose = false }, "KillOnClose"},
		{"bad profile", func(c *Config) { c.AppContainer = "Sandpit/Sandbox" }, "profile"},
		{"long profile", func(c *Config) { c.AppContainer = strings.Repeat("a", MaxProfileName+1) }, "profile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := goodConfig()
			tt.edit(&c)
			err := c.validate()
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("error %v", err)
			case tt.want != "" && err == nil:
				t.Fatal("no error")
			case tt.want != "" && !strings.Contains(err.Error(), tt.want):
				t.Fatalf("error %q does not name %q", err, tt.want)
			}
		})
	}
}

// TestValidateHidesValues checks that an error does not show the text of
// an environment item, which can hold a secret.
func TestValidateHidesValues(t *testing.T) {
	for _, env := range [][]string{{"s3cr3t-value"}, {"=s3cr3t-value"}, {"A=s3cr3t\x00-value"}} {
		c := goodConfig()
		c.Env = env
		err := c.validate()
		if err == nil || strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%q: error %v", env, err)
		}
	}
	if _, err := envBlock([]string{"A=s3cr3t\x00"}); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("envBlock error %v", err)
	}
}

func TestDriveAbsAndExeDir(t *testing.T) {
	for _, p := range []string{`C:\`, `c:\x`, `Z:/a/b`} {
		if !driveAbs(p) {
			t.Errorf("driveAbs(%q) = false", p)
		}
	}
	for _, p := range []string{"", "C:", `C:x`, `1:\x`, `\\a\b`, `\x`, "/x", `CC:\x`} {
		if driveAbs(p) {
			t.Errorf("driveAbs(%q) = true", p)
		}
	}
	for in, want := range map[string]string{
		`C:\a.exe`:                 `C:\`,
		`C:\Program Files\Sandpit`: `C:\Program Files`,
		`D:/x/y/z.exe`:             `D:/x/y`,
	} {
		if got := exeDir(in); got != want {
			t.Errorf("exeDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJobMemory(t *testing.T) {
	if got := JobMemory(0); got != MemoryHeadroom {
		t.Errorf("JobMemory(0) = %d", got)
	}
	if got := JobMemory(4 << 30); got != 5<<30 {
		t.Errorf("JobMemory(4 GiB) = %d", got)
	}
	for _, g := range []uint64{math.MaxInt64, math.MaxInt64 - MemoryHeadroom + 1, math.MaxUint64} {
		if got := JobMemory(g); got != math.MaxInt64 {
			t.Errorf("JobMemory(%d) = %d", g, got)
		}
	}
	c := goodConfig()
	c.MemoryLimit = JobMemory(math.MaxUint64)
	if err := c.validate(); err != nil {
		t.Errorf("largest memory limit: %v", err)
	}
}

func TestLimitFlags(t *testing.T) {
	always := uint32(limitActiveProcess | limitJobMemory | limitDieOnUnhandledException)
	c := goodConfig()
	if got := c.limitFlags(); got != always|limitKillOnJobClose {
		t.Errorf("flags 0x%x", got)
	}
	c.KillOnClose, c.PassJob = false, false
	if got := c.limitFlags(); got != always {
		t.Errorf("flags without KillOnClose 0x%x", got)
	}
	for _, kill := range []bool{true, false} {
		c.KillOnClose = kill
		if c.limitFlags()&(limitBreakawayOK|limitSilentBreakawayOK) != 0 {
			t.Error("the job lets a process leave it")
		}
	}
	if c.activeProcesses() != DefaultActiveProcesses || DefaultActiveProcesses != 2 {
		t.Errorf("default process limit %d", c.activeProcesses())
	}
	c.ActiveProcesses = 5
	if c.activeProcesses() != 5 {
		t.Errorf("process limit %d", c.activeProcesses())
	}
	if uiLimitAll != 0xff {
		t.Errorf("UI limits 0x%x", uiLimitAll)
	}
}

func TestJobSDDL(t *testing.T) {
	const sid = "S-1-5-21-1-2-3-1001"
	want := "D:P(A;;0x120004;;;" + sid + ")(A;;GA;;;SY)(A;;RC;;;OW)"
	if got := jobSDDL(sid); got != want {
		t.Errorf("jobSDDL = %q, want %q", got, want)
	}
	// The helper handle can query and wait, but not set limits
	// (JOB_OBJECT_SET_ATTRIBUTES 0x10), assign processes (0x1) or end the
	// job (JOB_OBJECT_TERMINATE 0x8).
	if helperJobAccess&(0x1|0x8|0x10) != 0 {
		t.Errorf("helper job access 0x%x", helperJobAccess)
	}
}

func TestRestrictingSIDs(t *testing.T) {
	const user = "S-1-5-21-1-2-3-1001"
	logon := []string{"S-1-5-5-0-123456"}
	got := restrictingSIDs(user, logon)
	want := []string{user, logon[0], winsec.SIDEveryone, sidAuthenticatedUsers, sidInteractive, sidUsers, sidRestricted}
	if !slices.Equal(got, want) {
		t.Errorf("restricting SIDs %q, want %q", got, want)
	}
	for _, s := range []string{winsec.SIDAdministrators, sidLocalAdmin, winsec.SIDLocalSystem} {
		if slices.Contains(got, s) {
			t.Errorf("restricting SIDs have %s", s)
		}
	}
	if !slices.Equal(disabledSIDs, []string{winsec.SIDAdministrators, sidLocalAdmin}) {
		t.Errorf("disabled SIDs %q", disabledSIDs)
	}
	// No logon SID (for example a service logon).
	if got := restrictingSIDs(user, nil); got[0] != user || len(got) != 6 {
		t.Errorf("restricting SIDs %q", got)
	}
}

func TestChildEnv(t *testing.T) {
	env := []string{"PATH=x"}
	got := childEnv(env, `C:\Windows`, 0)
	if !slices.Equal(got, []string{"PATH=x", `SYSTEMROOT=C:\Windows`}) {
		t.Errorf("env %q", got)
	}
	got = childEnv([]string{`SystemRoot=D:\Win`}, `C:\Windows`, 1234)
	if !slices.Equal(got, []string{`SystemRoot=D:\Win`, EnvJob + "=1234"}) {
		t.Errorf("env %q", got)
	}
	if got := childEnv(nil, "", 0); len(got) != 0 {
		t.Errorf("env %q", got)
	}
	if env[0] != "PATH=x" || len(env) != 1 {
		t.Error("childEnv changed its input")
	}
}

func TestEnvBlock(t *testing.T) {
	got, err := envBlock([]string{"A=1", "B=ü€😀"})
	if err != nil {
		t.Fatal(err)
	}
	want := append(utf16.Encode([]rune("A=1")), 0)
	want = append(want, utf16.Encode([]rune("B=ü€😀"))...)
	want = append(want, 0, 0)
	if !slices.Equal(got, want) {
		t.Errorf("block %v, want %v", got, want)
	}
	if got, err := envBlock(nil); err != nil || !slices.Equal(got, []uint16{0, 0}) {
		t.Errorf("empty block %v %v", got, err)
	}
}

func TestParseJobHandle(t *testing.T) {
	for in, want := range map[string]uintptr{"4": 4, "1232": 1232, "16777212": 16777212} {
		if got, err := parseJobHandle(in); err != nil || got != want {
			t.Errorf("parseJobHandle(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0", "04", "5", "-4", "+4", "4a", " 4", "4 ", "0x10", "16777216", "99999996", "123456789"} {
		if got, err := parseJobHandle(in); err == nil {
			t.Errorf("parseJobHandle(%q) = %d", in, got)
		}
	}
}

func TestProfileName(t *testing.T) {
	got, err := ProfileName("123456789012")
	if err != nil || got != "Sandpit.Sandbox.123456789012" {
		t.Errorf("ProfileName = %q, %v", got, err)
	}
	for _, id := range []string{"", "a/b", `a\b`, "a:b", strings.Repeat("1", MaxProfileName-len(ProfilePrefix)+1), "x ", "é"} {
		if got, err := ProfileName(id); err == nil {
			t.Errorf("ProfileName(%q) = %q", id, got)
		}
	}
	if _, err := ProfileName(strings.Repeat("1", MaxProfileName-len(ProfilePrefix))); err != nil {
		t.Errorf("longest ID: %v", err)
	}
	for _, n := range []string{"a", "A.b-c_d e", strings.Repeat("z", MaxProfileName)} {
		if !validProfileName(n) {
			t.Errorf("validProfileName(%q) = false", n)
		}
	}
	for _, n := range []string{"", " a", "a ", "a\x00", "a*", strings.Repeat("z", MaxProfileName+1)} {
		if validProfileName(n) {
			t.Errorf("validProfileName(%q) = true", n)
		}
	}
}

func TestExitError(t *testing.T) {
	if got := (&ExitError{Code: 3}).Error(); got != "exit status 3" {
		t.Errorf("error %q", got)
	}
	if got := (&ExitError{Code: 0xC0000005}).Error(); got != "exit code 0xc0000005" {
		t.Errorf("error %q", got)
	}
}

func TestUsableHandle(t *testing.T) {
	for _, h := range []uintptr{4, 0x7c, 1 << 20} {
		if !usableHandle(h) {
			t.Errorf("usableHandle(%#x) = false", h)
		}
	}
	// 0, INVALID_HANDLE_VALUE (the pseudo handle of the current process)
	// and the other pseudo handles (-2 the current thread, -4 the token of
	// the current thread, -6 its effective token).
	for _, h := range []uintptr{0, ^uintptr(0), ^uintptr(1), ^uintptr(3), ^uintptr(5)} {
		if usableHandle(h) {
			t.Errorf("usableHandle(%#x) = true", h)
		}
	}
}

func TestProfileMissing(t *testing.T) {
	for _, r := range []uint32{0x80070002, 0x80070003, 0x80070490} {
		if !profileMissing(r) {
			t.Errorf("profileMissing(0x%08x) = false", r)
		}
	}
	for _, r := range []uint32{0, 0x80070005, 0x80070057, hresultAlreadyExists} {
		if profileMissing(r) {
			t.Errorf("profileMissing(0x%08x) = true", r)
		}
	}
}
