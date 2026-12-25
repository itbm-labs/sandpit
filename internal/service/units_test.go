package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestSystemdUnitMatchesPackage checks that the unit of Install is the
// packaged unit apart from ExecStart.
func TestSystemdUnitMatchesPackage(t *testing.T) {
	pkg, err := os.ReadFile("../../packaging/systemd/sandpitd.service")
	if err != nil {
		t.Fatal(err)
	}
	if got := SystemdUnit("/usr/bin/sandpitd"); !bytes.Equal(got, pkg) {
		t.Fatalf("SystemdUnit(/usr/bin/sandpitd) is not packaging/systemd/sandpitd.service:\n%s", got)
	}
	got := strings.Split(string(SystemdUnit("/home/me/.local/bin/sandpitd")), "\n")
	want := strings.Split(string(pkg), "\n")
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if strings.HasPrefix(want[i], "ExecStart=") {
			if got[i] != "ExecStart=/home/me/.local/bin/sandpitd" {
				t.Errorf("line %d = %q", i+1, got[i])
			}
			continue
		}
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i+1, got[i], want[i])
		}
	}
}

func TestSystemdQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/sandpitd":          "/usr/bin/sandpitd",
		"/opt/My Apps/sandpitd":      `"/opt/My Apps/sandpitd"`,
		"/opt/a%n/b$HOME/sandpitd":   "/opt/a%%n/b$$HOME/sandpitd",
		`/opt/a\b"c/sandpitd`:        `"/opt/a\\b\"c/sandpitd"`,
		"/opt/a\nExecStartPre=/x":    `"/opt/a\x0aExecStartPre=/x"`,
		"/opt/a\tb":                  `"/opt/a\x09b"`,
		"/opt/a\xffb":                `"/opt/a\xffb"`,
		"/opt/a;b":                   `"/opt/a;b"`,
		"/opt/it's":                  `"/opt/it's"`,
		"/opt/ünïcode/sandpitd":      "/opt/ünïcode/sandpitd",
		"":                           `""`,
		"/opt/a %i $$ \\x41/sandpit": `"/opt/a %%i $$$$ \\x41/sandpit"`,
	} {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
		if back, err := systemdUnquote(systemdQuote(in)); err != nil || back != in {
			t.Errorf("round trip of %q = %q (%v)", in, back, err)
		}
	}
}

// systemdUnquote reads one word of an ExecStart value as systemd does:
// specifiers (%%), then quotes and C escapes, then variables ($$). It
// accepts only what systemdQuote writes, and fails on anything that
// systemd would expand.
func systemdUnquote(v string) (string, error) {
	var spec strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '%' {
			if i+1 >= len(v) || v[i+1] != '%' {
				return "", errors.New("a specifier")
			}
			i++
		}
		spec.WriteByte(v[i])
	}
	s := spec.String()
	var word strings.Builder
	if strings.HasPrefix(s, `"`) {
		i := 1
		for ; i < len(s) && s[i] != '"'; i++ {
			if s[i] != '\\' {
				word.WriteByte(s[i])
				continue
			}
			if i+1 >= len(s) {
				return "", errors.New("a backslash at the end")
			}
			switch s[i+1] {
			case '\\', '"':
				word.WriteByte(s[i+1])
				i++
			case 'x':
				if i+3 >= len(s) {
					return "", errors.New("a short \\x escape")
				}
				n, err := strconv.ParseUint(s[i+2:i+4], 16, 8)
				if err != nil {
					return "", err
				}
				word.WriteByte(byte(n))
				i += 3
			default:
				return "", fmt.Errorf("the escape \\%c", s[i+1])
			}
		}
		if i != len(s)-1 {
			return "", errors.New("text after the closing quote, or no closing quote")
		}
	} else {
		if strings.ContainsAny(s, " \t\n\"'\\;") {
			return "", errors.New("a separator or quote in a word with no quotes")
		}
		word.WriteString(s)
	}
	w := word.String()
	var out strings.Builder
	for i := 0; i < len(w); i++ {
		if w[i] == '$' {
			if i+1 >= len(w) || w[i+1] != '$' {
				return "", errors.New("a variable")
			}
			i++
		}
		out.WriteByte(w[i])
	}
	return out.String(), nil
}

// FuzzSystemdUnit checks that no daemon path can add a line to the unit,
// and that systemd reads the path back with no change.
func FuzzSystemdUnit(f *testing.F) {
	for _, s := range []string{"/usr/bin/sandpitd", "/a b/c", "/a\nb", "%h/$X", `"\`, "\x00", "/a\r\nExecStartPre=/bin/sh"} {
		f.Add(s)
	}
	lines := strings.Count(unitTemplate, "\n")
	f.Fuzz(func(t *testing.T, p string) {
		unit := string(SystemdUnit(p))
		if !isGeneratedUnit([]byte(unit)) {
			t.Fatalf("the unit of %q is not a generated unit", p)
		}
		if n := strings.Count(unit, "\n"); n != lines {
			t.Fatalf("%d lines, want %d", n, lines)
		}
		if strings.ContainsAny(unit, "\r\x00") {
			t.Fatalf("raw control characters in the unit")
		}
		var exec []string
		for _, l := range strings.Split(unit, "\n") {
			if strings.HasPrefix(l, "ExecStart=") {
				exec = append(exec, strings.TrimPrefix(l, "ExecStart="))
			}
		}
		if len(exec) != 1 {
			t.Fatalf("%d ExecStart lines", len(exec))
		}
		if strings.HasSuffix(exec[0], `\`) && !strings.HasSuffix(exec[0], `"`) {
			t.Fatalf("a continuation backslash: %q", exec[0])
		}
		back, err := systemdUnquote(exec[0])
		if err != nil || back != p {
			t.Fatalf("systemd reads %q as %q (%v)", p, back, err)
		}
	})
}

// plistValue is a decoded property list value.
type plistValue struct {
	kind  string // string, true, false, integer, array, dict
	text  string
	items []plistValue
	dict  map[string]plistValue
}

// decodePlist decodes the property list of LaunchdPlist.
func decodePlist(t *testing.T, data []byte) map[string]plistValue {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	for {
		tok, err := d.Token()
		if err != nil {
			t.Fatalf("no <dict>: %v", err)
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "dict" {
			v, err := readPlist(d, se)
			if err != nil {
				t.Fatal(err)
			}
			return v.dict
		}
	}
}

func readPlist(d *xml.Decoder, se xml.StartElement) (plistValue, error) {
	v := plistValue{kind: se.Name.Local}
	switch se.Name.Local {
	case "string", "integer", "key":
		var s string
		if err := d.DecodeElement(&s, &se); err != nil {
			return v, err
		}
		v.text = s
		return v, nil
	case "true", "false":
		return v, d.Skip()
	case "array", "dict":
		var key string
		v.dict = map[string]plistValue{}
		for {
			tok, err := d.Token()
			if err != nil {
				return v, err
			}
			switch t := tok.(type) {
			case xml.EndElement:
				return v, nil
			case xml.StartElement:
				item, err := readPlist(d, t)
				if err != nil {
					return v, err
				}
				switch {
				case v.kind == "array":
					v.items = append(v.items, item)
				case item.kind == "key":
					key = item.text
				default:
					v.dict[key] = item
				}
			}
		}
	}
	return v, fmt.Errorf("unknown element %s", se.Name.Local)
}

func TestLaunchdPlist(t *testing.T) {
	daemon := "/Applications/Sandpit & Co <beta>.app/Contents/MacOS/sandpitd"
	data, err := LaunchdPlist(LaunchdLabel, daemon, "/Users/me/.local/state/sandpit", false)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte(`<?xml version="1.0" encoding="UTF-8"?>`)) || !bytes.Contains(data, []byte("Sandpit &amp; Co &lt;beta&gt;.app")) {
		t.Errorf("plist:\n%s", data)
	}
	p := decodePlist(t, data)
	check := func(key, kind, text string) {
		t.Helper()
		v, ok := p[key]
		if !ok || v.kind != kind || v.text != text {
			t.Errorf("%s = %+v, want %s %q", key, v, kind, text)
		}
	}
	check("Label", "string", LaunchdLabel)
	check("RunAtLoad", "true", "")
	check("AbandonProcessGroup", "true", "")
	check("ExitTimeOut", "integer", "30")
	check("ProcessType", "string", "Interactive")
	check("StandardOutPath", "string", "/Users/me/.local/state/sandpit/sandpitd.log")
	check("StandardErrorPath", "string", "/Users/me/.local/state/sandpit/sandpitd.log")
	check("WorkingDirectory", "string", "/")
	if _, ok := p["LimitLoadToSessionType"]; ok {
		t.Error("the agent of a graphical session has a session type")
	}
	data, err = LaunchdPlist(LaunchdLabel, daemon, "/Users/me/.local/state/sandpit", true)
	if err != nil {
		t.Fatal(err)
	}
	if v := decodePlist(t, data)["LimitLoadToSessionType"]; v.kind != "string" || v.text != "Background" {
		t.Errorf("LimitLoadToSessionType = %+v", v)
	}
	if args := p["ProgramArguments"].items; len(args) != 1 || args[0].text != daemon {
		t.Errorf("ProgramArguments = %+v", p["ProgramArguments"])
	}
	if ka := p["KeepAlive"].dict["SuccessfulExit"]; ka.kind != "false" {
		t.Errorf("KeepAlive = %+v", p["KeepAlive"])
	}
	if path := p["EnvironmentVariables"].dict["PATH"].text; !strings.Contains(path, "/usr/bin") {
		t.Errorf("PATH = %q", path)
	}
	if ids := p["AssociatedBundleIdentifiers"].items; len(ids) != 1 || ids[0].text != DesktopBundleID {
		t.Errorf("AssociatedBundleIdentifiers = %+v", ids)
	}

	for _, c := range []struct{ label, daemon, logDir string }{
		{"bad label!", "/usr/local/bin/sandpitd", "/tmp/log"},
		{LaunchdLabel, "sandpitd", "/tmp/log"},
		{LaunchdLabel, "/usr/local/bin/../bin/sandpitd", "/tmp/log"},
		{LaunchdLabel, "/usr/local/bin/sandpitd\x07", "/tmp/log"},
		{LaunchdLabel, "/usr/local/bin/sandpitd", "log"},
		{LaunchdLabel, "/usr/local/bin/sand\u202epitd", "/tmp/log"},
		{LaunchdLabel, "", "/tmp/log"},
	} {
		if _, err := LaunchdPlist(c.label, c.daemon, c.logDir, false); err == nil {
			t.Errorf("LaunchdPlist(%q, %q, %q) gives no error", c.label, c.daemon, c.logDir)
		}
	}
}

func TestStartupCommand(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Program Files\Sandpit\sandpitd.exe`:   `"C:\Program Files\Sandpit\sandpitd.exe"`,
		`d:\tools\sandpitd.exe`:                   `"d:\tools\sandpitd.exe"`,
		`\\server\share\Sandpit\sandpitd.exe`:     `"\\server\share\Sandpit\sandpitd.exe"`,
		`C:/Users/me/AppData/Local/sandpitd.exe`:  `"C:/Users/me/AppData/Local/sandpitd.exe"`,
		`C:\Users\Zoë\AppData\Local\sandpitd.exe`: `"C:\Users\Zoë\AppData\Local\sandpitd.exe"`,
	} {
		if got, err := StartupCommand(in); err != nil || got != want {
			t.Errorf("StartupCommand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"sandpitd.exe", `Program Files\sandpitd.exe`, `C:sandpitd.exe`, `C:\a"b\sandpitd.exe`,
		"C:\\a\nb\\sandpitd.exe", `\\?\C:\sandpitd.exe`, `\\.\pipe\x`, `\\server`, "", "/usr/bin/sandpitd",
		"C:\\\xff\\sandpitd.exe",
	} {
		if got, err := StartupCommand(in); err == nil {
			t.Errorf("StartupCommand(%q) = %q, want an error", in, got)
		}
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"Failed to start sandpitd.service\n":              "Failed to start sandpitd.service",
		"line one\nline two\r\n":                          "line one line two",
		"\x1b]0;title\a evil \u202e text":                 "]0;title evil text",
		"  ":                                              "",
		strings.Repeat("x", 400):                          strings.Repeat("x", 300),
		strings.Repeat("x", 300) + "\ny":                  strings.Repeat("x", 300),
		strings.Repeat("x", 299) + " y":                   strings.Repeat("x", 299),
		"Unit sandpitd.service not found.\n\x00\xff\xfe.": "Unit sandpitd.service not found. .",
	} {
		if got := cleanText(in, 300); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExecRunLimitsOutput(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	out, err := execRun(t.Context(), "/bin/sh", "-c", "head -c 200000 /dev/zero; echo oops >&2; exit 3")
	if err == nil || len(out) != maxOutput {
		t.Errorf("output %d bytes, error %v", len(out), err)
	}
	var b limitedBuffer
	n, err := io.WriteString(&b, strings.Repeat("y", maxOutput+10))
	if n != maxOutput+10 || err != nil || len(b.String()) != maxOutput {
		t.Errorf("Write = %d, %v; kept %d", n, err, len(b.String()))
	}
}
