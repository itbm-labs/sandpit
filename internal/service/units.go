package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// packagedExecStart is the ExecStart line of the packaged unit.
const packagedExecStart = "ExecStart=/usr/bin/sandpitd\n"

// unitTemplate is a copy of packaging/systemd/sandpitd.service. A test
// checks that the two stay the same.
const unitTemplate = `# systemd user unit for sandpitd, the Sandpit daemon.
#
# Enable and start it as your own user (not as root):
#   systemctl --user enable --now sandpitd
#
# To keep sandboxes running after you log out, enable lingering:
#   loginctl enable-linger "$USER"

[Unit]
Description=Sandpit daemon (sandboxes for coding agents)
Documentation=https://github.com/itbm-labs/sandpit/blob/main/docs/install.md

[Service]
# sandpitd sends READY=1 when its API listens. Until then, systemd counts
# the start as not done, and it does not send the SIGHUP of a reload, which
# would stop a daemon that does not handle the signal yet.
Type=notify
` + packagedExecStart + `# SIGHUP makes the daemon read policy.yaml and settings.yaml again.
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
# A SIGHUP that comes before the daemon handles it stops the daemon. For
# on-failure, systemd counts that as a clean stop. Start it again.
RestartForceExitStatus=SIGHUP
RestartSec=2s

# Each sandbox has a helper process (sandpit-vmm) and a guest (runsc). They
# must keep running when the daemon stops, restarts or updates. A new daemon
# finds them again. With KillMode=process, systemd stops only the daemon
# process and leaves the sandbox processes alone. Use "sandpit stop" or
# "sandpit rm" to stop sandboxes.
KillMode=process
TimeoutStopSec=30s

# Do not set NoNewPrivileges=yes. The gVisor backend runs the newuidmap and
# newgidmap helpers, which need their set-user-ID bit or file capabilities.

[Install]
WantedBy=default.target
`

// SystemdUnit returns the systemd user unit of the daemon. It is the
// packaged unit (packaging/systemd/sandpitd.service) with daemonPath in
// ExecStart. The path is escaped for systemd: "%" becomes "%%", "$"
// becomes "$$", and a path with a space, a quote, a backslash or a control
// character is put in double quotes with C escapes.
func SystemdUnit(daemonPath string) []byte {
	line := "ExecStart=" + systemdQuote(daemonPath) + "\n"
	return []byte(strings.Replace(unitTemplate, packagedExecStart, line, 1))
}

// isGeneratedUnit tells if data is a unit that SystemdUnit makes: the
// packaged unit with one ExecStart line in place of the packaged one.
func isGeneratedUnit(data []byte) bool {
	pre, post, _ := strings.Cut(unitTemplate, packagedExecStart)
	s := string(data)
	if len(s) < len(pre)+len(post) || !strings.HasPrefix(s, pre) || !strings.HasSuffix(s, post) {
		return false
	}
	line := s[len(pre) : len(s)-len(post)]
	return strings.HasPrefix(line, "ExecStart=") && strings.IndexByte(line, '\n') == len(line)-1
}

// systemdQuote escapes one word of a systemd command line.
func systemdQuote(s string) string {
	var b strings.Builder
	quote := s == ""
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1, r < 0x20, r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, s[i])
			quote = true
		case r == '%':
			b.WriteString("%%")
		case r == '$':
			b.WriteString("$$")
		case r == '\\' || r == '"':
			b.WriteByte('\\')
			b.WriteRune(r)
			quote = true
		case r == ' ' || r == '\'' || r == ';':
			b.WriteRune(r)
			quote = true
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	if quote {
		return `"` + b.String() + `"`
	}
	return b.String()
}

// launchdLabelRE is the form of a launchd label: reverse DNS.
var launchdLabelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,127}$`)

// launchdPATH is the PATH of the daemon under launchd. launchd gives jobs
// only /usr/bin:/bin:/usr/sbin:/sbin. The extra folders hold the tools of
// Homebrew, for example Git and the Docker credential helpers.
const launchdPATH = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// launchdBackground is the line of the property list of an agent that runs
// with no graphical session. A path in the list has no < character of its
// own, so the line is there only for such an agent.
const launchdBackground = "<key>LimitLoadToSessionType</key><string>Background</string>"

// launchdExitTimeOut is the time in seconds that the daemon gets to stop,
// before launchd kills it.
const launchdExitTimeOut = 30

// LaunchdPlist returns the property list of the launchd agent of the
// daemon. The agent:
//   - runs daemonPath at load (RunAtLoad), so it starts at login;
//   - starts the daemon again when it fails (KeepAlive with SuccessfulExit
//     false), but not after a clean stop;
//   - leaves the processes of the daemon alone when the daemon stops
//     (AbandonProcessGroup), so that the sandboxes keep running;
//   - has the process type Interactive. With no type, macOS throttles the
//     CPU and the disk of the daemon, and of the sandboxes that it starts;
//   - sends the output of the daemon to logDir/sandpitd.log;
//   - with background, runs with no graphical session (the session type
//     Background).
//
// The paths must be absolute and clean, with no control characters.
func LaunchdPlist(label, daemonPath, logDir string, background bool) ([]byte, error) {
	if !launchdLabelRE.MatchString(label) {
		return nil, fmt.Errorf("the launchd label %q is not valid", label)
	}
	if err := checkPath("daemon path", daemonPath, false); err != nil {
		return nil, err
	}
	if err := checkPath("log folder", logDir, false); err != nil {
		return nil, err
	}
	logFile := strings.TrimSuffix(logDir, "/") + "/sandpitd.log"
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	key := func(k string) { fmt.Fprintf(&b, "\t<key>%s</key>\n", k) }
	str := func(indent, v string) {
		b.WriteString(indent + "<string>")
		_ = xml.EscapeText(&b, []byte(v))
		b.WriteString("</string>\n")
	}
	key("Label")
	str("\t", label)
	key("ProgramArguments")
	b.WriteString("\t<array>\n")
	str("\t\t", daemonPath)
	b.WriteString("\t</array>\n")
	key("RunAtLoad")
	b.WriteString("\t<true/>\n")
	key("KeepAlive")
	b.WriteString("\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	if background {
		b.WriteString("\t" + launchdBackground + "\n")
	}
	key("AbandonProcessGroup")
	b.WriteString("\t<true/>\n")
	key("ProcessType")
	str("\t", "Interactive")
	key("ExitTimeOut")
	fmt.Fprintf(&b, "\t<integer>%d</integer>\n", launchdExitTimeOut)
	key("ThrottleInterval")
	b.WriteString("\t<integer>2</integer>\n")
	key("WorkingDirectory")
	str("\t", "/")
	key("EnvironmentVariables")
	b.WriteString("\t<dict>\n\t\t<key>PATH</key>\n")
	str("\t\t", launchdPATH)
	b.WriteString("\t</dict>\n")
	key("StandardOutPath")
	str("\t", logFile)
	key("StandardErrorPath")
	str("\t", logFile)
	key("AssociatedBundleIdentifiers")
	b.WriteString("\t<array>\n")
	str("\t\t", DesktopBundleID)
	b.WriteString("\t</array>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

// StartupCommand returns the command line of the start-up entry in the
// HKCU Run key: the path of sandpitd.exe in double quotes. The path must
// be an absolute Windows path with no double quote and no control
// characters.
func StartupCommand(daemonPath string) (string, error) {
	if err := checkPath("daemon path", daemonPath, true); err != nil {
		return "", err
	}
	return `"` + daemonPath + `"`, nil
}
