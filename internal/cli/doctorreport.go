package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/daemonlog"
	"github.com/itbm-labs/sandpit/internal/scrub"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file makes the reports of doctor that leave this computer: the text
// for a bug report and, with doctorbundle.go, the diagnostics bundle. All
// text of a report goes through a scrub.Scrubber.

// identity are the names of the user and of this computer.
type identity struct {
	user, fullName, host, home string
	// domain is the domain of the login name on Windows, for example of a
	// company. It is empty on other systems.
	domain string
	// environ is the environment of the CLI.
	environ []string
}

func hostIdentity() identity {
	id := identity{environ: os.Environ()}
	if u, err := user.Current(); err == nil {
		// On Windows, the login name has the domain in front.
		i := strings.LastIndexByte(u.Username, '\\')
		id.domain, id.user = u.Username[:max(i, 0)], u.Username[i+1:]
		id.fullName, id.home = u.Name, u.HomeDir
	}
	if h, err := os.UserHomeDir(); err == nil {
		id.home = h
	}
	id.host, _ = localHostname()
	return id
}

// report is what a report of doctor needs.
type report struct {
	checks []check
	info   *api.SystemInfo
	// sandboxes are the sandboxes of the daemon. The scrubber gives the
	// sandbox at index i the name sandbox-<i+1>.
	sandboxes []api.Sandbox
	scrub     *scrub.Scrubber
}

// newReport runs the checks and prepares the scrubber.
func (a *app) newReport(ctx context.Context) *report {
	r := &report{checks: a.doctorChecks(ctx)}
	r.info = a.sysInfo
	if r.info != nil {
		if cl, err := a.client(); err == nil {
			lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			r.sandboxes, _ = cl.ListSandboxes(lctx, nil)
			cancel()
		}
	}
	slices.SortFunc(r.sandboxes, func(x, y api.Sandbox) int { return x.CreatedAt.Compare(y.CreatedAt) })
	r.scrub = a.scrubber(r)
	return r
}

// proxyPasswords returns the password in the URL of a proxy as it is in the
// URL and as the proxy gets it.
func proxyPasswords(raw string) []string {
	if _, rest, ok := strings.Cut(raw, "://"); ok {
		raw = rest
	}
	i := strings.LastIndexByte(raw, '@')
	if i < 0 {
		return nil
	}
	_, pw, _ := strings.Cut(raw[:i], ":")
	out := []string{pw}
	if dec, err := url.PathUnescape(pw); err == nil {
		out = append(out, dec)
	}
	return out
}

// upstreamProxy is network.upstream_proxy in the text of settings.yaml. Group 1
// is its value, with the quotes.
var upstreamProxy = regexp.MustCompile(`upstream_proxy["']?[ \t]*:[ \t]*("(?:[^"\\\n]|\\.)*"|'(?:[^'\n]|'')*'|[^\r\n]+)`)

// settingsProxies returns the values of network.upstream_proxy in
// settings.yaml. It reads the text and not only the settings: a file with an
// error is a frequent reason for a report, and the CLI has no settings then.
func (a *app) settingsProxies() []string {
	p, err := a.d.Paths()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(p.SettingsFile())
	if err != nil {
		return nil
	}
	var out []string
	if s, err := config.Load(p.SettingsFile()); err == nil && s.Network.UpstreamProxy != "" {
		out = append(out, s.Network.UpstreamProxy)
	}
	for _, m := range upstreamProxy.FindAllSubmatch(data, -1) {
		var v string
		if err := yaml.Unmarshal(m[1], &v); err != nil {
			v = string(m[1])
		}
		out = append(out, v)
	}
	return out
}

// scrubber returns a scrubber that knows the private values of this user, of
// the folders of Sandpit and of the sandboxes.
func (a *app) scrubber(r *report) *scrub.Scrubber {
	idf := a.probes.identity
	if idf == nil {
		idf = hostIdentity
	}
	id := idf()
	o := scrub.Options{User: id.user, UserName: id.fullName, Host: id.host, Home: id.home,
		Folders: map[string]string{}, Private: map[string]string{}, Names: map[string]string{}}
	if short, _, ok := strings.Cut(id.host, "."); ok {
		o.Names[short] = "[host]"
	}
	// A proxy on this computer has no private name, and other servers have the
	// same host.
	if ip, err := netip.ParseAddr(a.proxyHost); a.proxyHost != "" && a.proxyHost != "localhost" && (err != nil || !ip.IsLoopback()) {
		o.Names[a.proxyHost] = "[proxy]"
	}
	switch strings.ToLower(id.domain) {
	case "", "azuread", "microsoftaccount", "workgroup", strings.ToLower(id.host):
	default:
		o.Names[id.domain] = "[domain]"
	}
	for _, kv := range id.environ {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case !ok:
		case scrub.SecretName(k):
			o.Secrets = append(o.Secrets, v)
		case strings.HasSuffix(strings.ToLower(k), "_proxy"):
			o.Secrets = append(o.Secrets, proxyPasswords(v)...)
		}
	}
	for _, v := range a.settingsProxies() {
		o.Secrets = append(o.Secrets, proxyPasswords(v)...)
	}
	// A path can be a link, for example /tmp on macOS.
	add := func(m map[string]string, path, text string) {
		if path == "" {
			return
		}
		m[path] = text
		if real := a.realPath(path); m[real] == "" {
			m[real] = text
		}
	}
	if p, err := a.d.Paths(); err == nil {
		for text, dir := range map[string]string{"<config>": p.ConfigDir, "<data>": p.DataDir, "<state>": p.StateDir, "<runtime>": p.RuntimeDir} {
			add(o.Folders, dir, text)
		}
	}
	if r.info != nil {
		for _, k := range []string{"config", "data", "state", "runtime"} {
			add(o.Folders, r.info.Paths[k], "<"+k+">")
		}
	}
	for i := range r.sandboxes {
		sb := &r.sandboxes[i]
		alias := sandboxAlias(i)
		o.Names[sb.Name] = alias
		dirs := map[string]string{str(sb.Workspace): "<workspace of " + alias + ">"}
		if sb.Clone != nil {
			dirs[sb.Clone.Source] = "<workspace of " + alias + ">"
		}
		for _, m := range sb.Mounts {
			if dirs[m.Source] == "" {
				dirs[m.Source] = "<mount of " + alias + ">"
			}
		}
		delete(dirs, "")
		for dir, text := range dirs {
			if o.Private[dir] == "" {
				add(o.Private, dir, text)
			}
			// The name of a project is private too.
			if base := dir[strings.LastIndexAny(dir, `/\`)+1:]; o.Names[base] == "" {
				o.Names[base] = "[folder]"
			}
		}
	}
	// A folder of Sandpit is not private, also when a sandbox has it.
	for dir := range o.Folders {
		delete(o.Private, dir)
	}
	return scrub.New(o)
}

func sandboxAlias(i int) string { return "sandbox-" + strconv.Itoa(i+1) }

// text returns text with no private data and with no control characters.
func (r *report) text(text string) string { return clean(r.scrub.Text(text)) }

// doctorText returns the checks as text. It leaves out the SSH keys.
func (r *report) doctorText() string {
	var b bytes.Buffer
	writeChecks(&b, r.cleanChecks())
	return b.String()
}

// cleanChecks returns the checks with no private data. The public keys of the
// SSH agent are private data: they tell who the user is.
func (r *report) cleanChecks() []check {
	out := slices.Clone(r.checks)
	for i := range out {
		c := &out[i]
		c.Keys = nil
		c.Name, c.Message, c.Hint = r.text(c.Name), r.text(c.Message), r.text(c.Hint)
	}
	return out
}

// versionText returns the output of sandpit version for a report.
func (r *report) versionText() string {
	var b bytes.Buffer
	v := versionInfo{Daemon: r.info}
	v.fill()
	v.write(&b, "not reachable")
	return b.String()
}

// hostText returns the operating system and the kernel of this computer, for
// example "Ubuntu 24.04.3 LTS, kernel 6.8.0-45-generic, x86-64".
func (a *app) hostText() string {
	var name, kernel string
	first := func(cmd string, args ...string) string {
		out, err := a.probes.stdout(cmd, args...)
		if err != nil {
			return ""
		}
		return clean(truncate(firstLine(strings.TrimSpace(out)), 120))
	}
	switch a.probes.goos {
	case "darwin":
		name = strings.TrimSpace("macOS " + first("sw_vers", "-productVersion"))
		kernel = first("uname", "-r")
	case "windows":
		name = "Windows"
		if v := first("cmd", "/d", "/c", "ver"); v != "" {
			name = v
		}
	default:
		name = "Linux"
		if data, err := a.probes.readFile("/etc/os-release"); err == nil {
			sc := bufio.NewScanner(bytes.NewReader(data))
			for sc.Scan() {
				if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "PRETTY_NAME="); ok {
					name = clean(truncate(strings.Trim(v, `"'`), 120))
				}
			}
		}
		if v, ok := a.readSysctl("/proc/sys/kernel/osrelease"); ok {
			kernel = clean(truncate(firstLine(v), 120))
		}
	}
	if kernel != "" {
		name += ", kernel " + kernel
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x86-64"
	}
	return name + ", " + arch
}

// markdown returns the text for the bug form in .github/ISSUE_TEMPLATE. Its
// headings are the names of the fields of the form.
func (a *app) markdown(r *report) string {
	var b strings.Builder
	section := func(name, text string) { fmt.Fprintf(&b, "### %s\n\n%s\n\n", name, text) }
	hostOS := map[string]string{"linux": "Linux", "darwin": "macOS", "windows": "Windows"}[runtime.GOOS]
	section("What happened?", "Tell us what you did, what you expected and what happened.")
	section("Steps to reproduce", "1. ")
	section("Part of Sandpit", "For example: Network policy or gateway")
	section("Backend", "For example: libkrun, gvisor, vz or openvmm")
	section("Agent", "For example: claude, or no agent")
	section("Host operating system", hostOS)
	section("Version of the operating system, and architecture", r.text(a.hostText()))
	section("How did you install Sandpit?", "For example: from source")
	section(`Output of "sandpit version"`, fence(r.versionText()))
	section(`Output of "sandpit doctor"`, fence(r.doctorText()))
	section("Log lines about the problem", fence(a.problemLines(r)))
	section("Diagnostics bundle", "Optional: the archive of sandpit doctor --bundle sandpit.tar.gz")
	section("Before you send the report", "- [ ] I looked for an open issue about the same problem.\n"+
		"- [ ] I removed secrets and private data from the texts above.")
	return strings.TrimSuffix(b.String(), "\n")
}

// fence puts text in a code block of Markdown.
func fence(text string) string {
	mark := "```"
	for strings.Contains(text, mark) {
		mark += "`"
	}
	return mark + "text\n" + strings.TrimRight(text, "\n") + "\n" + mark
}

// maxProblemLines is the number of lines of the daemon log in a bug report.
const maxProblemLines = 20

// problemLines returns the last warnings and errors of the daemon log.
func (a *app) problemLines(r *report) string {
	if a.remote() {
		return "The daemon is on a remote host. Run sandpit doctor on the server for the log lines."
	}
	p, err := a.d.Paths()
	if err != nil {
		return ""
	}
	text, err := logTail(p.DaemonLog(), math.MaxInt)
	if err != nil {
		return "no daemon log"
	}
	var out []string
	for line := range strings.Lines(text) {
		if strings.Contains(line, `"level":"WARN"`) || strings.Contains(line, `"level":"ERROR"`) {
			out = append(out, line)
		}
	}
	out = out[max(len(out)-maxProblemLines, 0):]
	for i := range out {
		out[i] = truncate(strings.TrimSpace(r.text(out[i])), 1000)
	}
	if len(out) == 0 {
		return "The daemon log has no warnings and no errors."
	}
	return strings.Join(out, "\n")
}

// logTail returns the last n lines of a log file, at most maxLogTail bytes.
func logTail(file string, n int) (string, error) {
	f, err := openShared(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", file)
	}
	var b strings.Builder
	// The daemon rotates its log, so the last lines can be in an old file.
	old := slices.DeleteFunc(daemonlog.Files(file), func(name string) bool { return name == file })
	if err := writeTail(&b, old, f, n); err != nil {
		return "", err
	}
	text := b.String()
	if over := len(text) - maxLogTail; over > 0 {
		// Only complete lines: a part of a line can hide a secret from the
		// scrubber.
		_, text, _ = strings.Cut(text[over-1:], "\n")
	}
	return text, nil
}
