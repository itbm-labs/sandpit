package cli

import (
	"archive/tar"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// configFile is the settings file in a report.
const configFile = "<config>" + string(filepath.Separator) + "settings.yaml"

// readBundle returns the files of a bundle by their names, and checks the
// headers of the archive.
func readBundle(t *testing.T, file string) map[string]string {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for tr := tar.NewReader(zr); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || h.Typeflag != tar.TypeReg {
			t.Errorf("header %+v", h)
		}
		name, ok := strings.CutPrefix(h.Name, "sandpit-diagnostics/")
		if !ok {
			t.Errorf("the file %s is not in the folder of the bundle", h.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = string(data)
	}
}

// The private values of leakHarness. None of them can be in a report. The
// values look like real keys, but they are not.
var leaks = []string{
	"sk-ant-api03-LEAKleakLEAKleak0123456789",
	"ghp_LEAKleakLEAKleakLEAKleak0123456789ab",
	"AKIALEAKLEAKLEAKLEAK",
	"xoxb-1234567890-LEAKleakLEAK",
	"opaque-LEAK-value-of-the-environment",
	"opaque-LEAK-token",
	"opaque-LEAK-password",
	"T0LEAK/B0LEAK/webhookLEAK",
	"bGVha2VkLXByaXZhdGUta2V5LWxpbmU",
	"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJsZWFrIn0.LEAKsignature",
	"sandpit_abcdef012345_LEAKleakLEAKleak",
	"SHA256:LEAKfingerprint",
	"zoe", "Zoe Example", "zoebook",
	"zoe@example.com",
	"secret-client",
	"moon-launch",
	"/srv/", "Volumes/Clients",
	// The parts of a password around a character that ends a URL in a text.
	"Pr0xyLEAK", "Tail99LEAK",
	"opaque-LEAK-plugin",
	"envproxyLEAK",
}

// leakHarness is a harness with private data in each source of a report: the
// environment, the settings, the logs, the sandboxes, the SSH agent and the
// answers of the daemon.
func leakHarness(t *testing.T) *harness {
	h := localHarness(t)
	home := filepath.Join(t.TempDir(), "home", "zoe")
	host := newFakeHost(t)
	host.files["/etc/subuid"] = "zoe:100000:65536\n"
	host.files["/etc/subgid"] = "zoe:100000:65536\n"
	host.files["/etc/os-release"] = "NAME=x\nPRETTY_NAME=\"Example Linux 12\"\n"
	host.files["/proc/sys/kernel/osrelease"] = "6.8.0-45-generic\n"
	host.run = func(name string, args ...string) (string, error) {
		if name == "journalctl" {
			return "sandpitd: open " + home + "/work/secret-client: no\nAuthorization: Bearer " + leaks[5] + "\n", nil
		}
		return "", errors.New("exit status 1")
	}
	h.probes = host.probes(t)
	h.probes.goos = "linux"
	h.probes.username = func() string { return "zoe" }
	h.probes.identity = func() identity {
		return identity{user: "zoe", fullName: "Zoe Example", host: "zoebook.example.com", home: home,
			environ: []string{"SOME_SERVICE_TOKEN=" + leaks[4], "ANTHROPIC_API_KEY=" + leaks[0], "PATH=/usr/bin", "EMPTY_TOKEN=",
				"http_proxy=http://zoe:envproxyLEAK%21@proxy.example.com:3128"}}
	}
	h.env["HTTPS_PROXY"] = "http://zoe:" + leaks[6] + "@proxy.example.com:3128"

	h.writeSettingsFile(`resources:
  memory: 8GiB
event_sinks:
  - name: chat
    type: http
    endpoint: https://hooks.example.com/services/` + leaks[7] + `
    format: ocsf
ssh_agent:
  socket: ` + home + `/.ssh/agent.sock
network:
  upstream_proxy: "http://zoe:Pr0xyLEAK'Tail99LEAK@proxy.example.com:3128"
drivers:
  plugins:
    - {name: one, path: ` + hosttest.Path("/opt/one") + `, sha256: ` + strings.Repeat("a", 64) + `, args: ["--api-token", "opaque-LEAK-plugin"]}
`)

	ws := filepath.Join(home, "work", "secret-client", "moon-launch")
	// The report has the sandboxes in the order of their creation.
	started := time.Now()
	h.srv.AddSandbox(api.Sandbox{Name: "claude-moon-launch", Id: "0123456789ab", CreatedAt: started.Add(-time.Hour), Agent: "claude", Workspace: &ws, State: api.SandboxStateError,
		Error:     ptr("open " + ws + "/.env: token " + leaks[1] + "\x1b[2J"),
		StartedAt: &started,
		Labels:    &map[string]string{"client": "secret-client"},
		Mounts:    []api.Mount{{Source: "/srv/secret-client/data set/x", Destination: "/data"}},
		Template:  api.TemplateRef{Ref: "registry.secret-client.example/zoe/base:1"},
		Warnings:  &[]string{"the mount /srv/secret-client/data set/x is read-only", "the folder /Volumes/Clients/a is slow"}})
	h.srv.AddSandbox(api.Sandbox{Name: "claude", Id: "../../config", Agent: "claude", Workspace: &ws, State: api.SandboxStateStopped})
	h.srv.Lock()
	h.srv.Info.Uid = ptr(1000)
	h.srv.Info.Paths["state"] = h.paths.StateDir
	h.srv.Info.Backends = []api.BackendInfo{{Name: "gvisor", Available: true, Details: &map[string]string{"runsc": home + "/bin/runsc"}}}
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Available: true, Keys: &[]api.SSHKey{{Comment: ptr("zoe@zoebook"), Fingerprint: ptr(leaks[11]), Type: ptr("ssh-ed25519")}}}
	h.srv.Info.Client = nil
	h.srv.Unlock()

	log := strings.Join([]string{
		`{"time":"2026-12-25T03:35:16Z","level":"INFO","msg":"sandpitd starts","socket":"` + h.paths.RuntimeDir + `/sandpitd.sock"}`,
		`{"level":"INFO","msg":"the user zoe on zoebook.example.com, Zoe Example <zoe@example.com>"}`,
		`{"level":"WARN","msg":"the sink failed","url":"https://hooks.example.com/services/` + leaks[7] + `","key":"` + leaks[2] + `"}`,
		`{"level":"ERROR","msg":"open ` + ws + `/main.go: no","headers":"{\"authorization\":\"` + leaks[5] + `\",\"x\":\"` + leaks[3] + `\"}"}`,
		`{"level":"WARN","msg":"the value ` + base64.StdEncoding.EncodeToString([]byte(leaks[4])) + ` and ` + leaks[4] + ` and ` + leaks[9] + `"}`,
		`{"level":"WARN","msg":"-----BEGIN OPENSSH PRIVATE KEY-----\n` + leaks[8] + `\n-----END OPENSSH PRIVATE KEY-----\n","token":"` + leaks[10] + `"}`,
		`{"level":"WARN","msg":"the proxy refused the login Pr0xyLEAK'Tail99LEAK and envproxyLEAK! of zoe"}`,
		`{"level":"INFO","msg":"sandbox claude-moon-launch started in ` + h.paths.DataDir + `/sandboxes/0123456789ab"}`,
	}, "\n") + "\n"
	run := h.paths.SandboxRuntimeDir("0123456789ab")
	for _, d := range []string{h.paths.StateDir, run} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(h.paths.DaemonLog(), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	guest := "sandpit-init: starts\n\x1b]0;title\x07ANTHROPIC_API_KEY=" + leaks[0] + "\ncd " + ws + " && password=" + leaks[6] + "\n"
	if err := os.WriteFile(filepath.Join(run, "vmm.log"), []byte(guest), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// checkNoLeak fails the test when text has a private value of leakHarness,
// also in base64.
func checkNoLeak(t *testing.T, name, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, l := range leaks {
		if strings.Contains(lower, strings.ToLower(l)) || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte(l))) {
			t.Errorf("%s has the private value %q:\n%s", name, l, text)
		}
	}
	if regexp.MustCompile(`S-1-5-21-\d`).MatchString(text) {
		t.Errorf("%s has the ID of the Windows account:\n%s", name, text)
	}
	if regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`).MatchString(text) {
		t.Errorf("%s has a control character: %q", name, text)
	}
}

// TestDoctorBundle checks that the bundle has the diagnostics, and none of
// the private values in the sources.
func TestDoctorBundle(t *testing.T) {
	h := leakHarness(t)
	file := filepath.Join(t.TempDir(), "sandpit.tar.gz")
	h.mustRun(0, "doctor", "--bundle", file)
	files := readBundle(t, file)
	for name, text := range files {
		checkNoLeak(t, name, text)
		if !strings.Contains(h.out(), name) {
			t.Errorf("the output does not have the file %s:\n%s", name, h.out())
		}
		if !strings.Contains(files["README.txt"], name) && name != "README.txt" {
			t.Errorf("README.txt does not have the file %s", name)
		}
		if strings.HasSuffix(name, ".json") && !json.Valid([]byte(text)) {
			t.Errorf("%s is not JSON:\n%s", name, text)
		}
	}
	has(t, h.out(), "FILE", "SIZE", "CONTENT", "The bundle is "+file+". Sandpit sent it to nobody.", "Look at the files before you share them:", "tar -xzf "+file)
	has(t, files["README.txt"], "Look at the files before you share them")
	has(t, files["doctor.txt"], "Client: ", "Daemon: 0.1.0-fake", "ok    backend gvisor", "Ready: new sandboxes use gVisor.", "65536 IDs for [user]", configFile)
	has(t, files["doctor.json"], `"id": "ready"`)
	has(t, files["system.json"], "Example Linux 12, kernel 6.8.0-45-generic", `"HTTPS_PROXY"`, `"default_backend": "gvisor"`, `"runsc": "~/[hidden]"`)
	has(t, files["settings.json"], `"key": "resources.memory"`, "https://hooks.example.com/[hidden]", `"value": "~/.ssh/agent.sock"`)
	has(t, files["sandboxes.json"], `"name": "sandbox-1"`, `"id": "0123456789ab"`, `"state": "error"`, `"template": "custom"`,
		"open <workspace of sandbox-1>: token [hidden]", "the mount <mount of sandbox-1> is read-only", "/Volumes/[hidden] is slow")
	has(t, files["logs/sandpitd.log"], "sandpitd starts", "<runtime>/sandpitd.sock", "sandbox sandbox-1 started in <data>/sandboxes/0123456789ab",
		"https://hooks.example.com/[hidden]", "the user [user] on [host]")
	has(t, files["logs/sandbox-1.log"], "sandpit-init: starts", "ANTHROPIC_API_KEY=[hidden]", "cd <workspace of sandbox-1>")
	has(t, files["logs/journal.txt"], "sandpitd: open ~/[hidden]: no")
	if len(files) != 9 {
		t.Errorf("%d files: %s", len(files), h.out())
	}

	// It does not replace a file.
	if code := h.run("doctor", "--bundle", file); code != 125 || !strings.Contains(h.errs(), "exists") {
		t.Errorf("a file that exists: exit %d, %q", code, h.errs())
	}
	if code := h.run("doctor", "--bundle", "x.zip"); code != 125 || !strings.Contains(h.errs(), "must end with .tar.gz or .tgz") {
		t.Errorf("x.zip: exit %d, %q", code, h.errs())
	}
	if code := h.run("doctor", "--bundle", filepath.Join(t.TempDir(), "no", "x.tgz")); code != 125 || !strings.Contains(h.errs(), "cannot write the bundle") {
		t.Errorf("no folder: exit %d, %q", code, h.errs())
	}
	if code := h.run("doctor", "--bundle", "x.tgz", "--format", "markdown"); code != 125 || !strings.Contains(h.errs(), "do not work together") {
		t.Errorf("markdown: exit %d, %q", code, h.errs())
	}

	second := filepath.Join(t.TempDir(), "sandpit.tgz")
	h.mustRun(0, "doctor", "--json", "--bundle", second)
	var res struct {
		Bundle string
		Files  []bundleFile
	}
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Bundle != second || len(res.Files) != len(files) {
		t.Errorf("json: %v, %s", err, h.out())
	}
}

// TestDoctorBundleNoDaemon checks the bundle of a computer where the daemon
// does not run: that is a frequent reason for a bug report.
func TestDoctorBundleNoDaemon(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	h.probes = newFakeHost(t).probes(t)
	h.writeSettingsFile("backend: [\n")
	file := filepath.Join(t.TempDir(), "x.tgz")
	h.mustRun(0, "doctor", "--bundle", file)
	files := readBundle(t, file)
	has(t, files["doctor.txt"], "Daemon: not reachable", "fail  settings")
	has(t, files["settings.json"], `"error": "the settings file `+strings.ReplaceAll(configFile, `\`, `\\`)+` has an error`)
	has(t, files["system.json"], `"daemon": null`)
	has(t, files["logs/sandpitd.log"], "There is no log file.")
}

// TestDoctorBadSettings checks that the report has no password of the proxy
// when the settings file has an error, so that the CLI cannot load it.
func TestDoctorBadSettings(t *testing.T) {
	for name, text := range map[string]string{
		"a wrong value":       "network:\n  upstream_proxy: \"http://zoe:Pr0xyLEAK'Tail99LEAK@proxy.example.com:3128\"\nbackend: 7up\n",
		"no YAML":             "network:\n  upstream_proxy: 'http://zoe:Pr0xyLEAK''Tail99LEAK@proxy.example.com:3128' # x\nbackend: [\n",
		"no quotes, one line": "{network: {upstream_proxy: http://zoe:Pr0xyLEAK'Tail99LEAK@proxy.example.com:3128, x: y}, backend: 7up}",
	} {
		t.Run(name, func(t *testing.T) {
			h := leakHarness(t)
			h.writeSettingsFile(text)
			h.mustRun(0, "doctor", "--format", "markdown")
			checkNoLeak(t, "the bug report", h.out())
			has(t, h.out(), "fail  settings", "the proxy refused the login [hidden] and ")
		})
	}
}

// TestReportProxyHost checks that a report hides the name of the proxy, and
// keeps a loopback address, which other servers of this computer have too.
func TestReportProxyHost(t *testing.T) {
	for host, want := range map[string]string{
		"proxy.corp": "connect to [proxy]:8080 failed",
		"10.1.2.3":   "connect to [proxy]:8080 failed",
		"127.0.0.1":  "connect to 127.0.0.1:8080 failed",
		"::1":        "connect to ::1:8080 failed",
		"localhost":  "connect to localhost:8080 failed",
	} {
		a := newApp(newHarness(t).deps())
		a.proxyHost = host
		if got := a.scrubber(&report{}).Text("connect to " + host + ":8080 failed"); got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
	}
}

// TestDoctorBundleRemote checks that a bundle for a remote daemon has no logs
// of this computer.
func TestDoctorBundleRemote(t *testing.T) {
	h := newMappedHarness(t)
	file := filepath.Join(t.TempDir(), "x.tgz")
	h.mustRun(0, "doctor", "--bundle", file)
	files := readBundle(t, file)
	has(t, files["logs/README.txt"], "Run sandpit doctor --bundle on the server for the logs.")
	has(t, files["system.json"], `"remote": true`)
	if _, ok := files["logs/sandpitd.log"]; ok {
		t.Error("the bundle has the log of this computer")
	}
}

// TestBundleLogTail checks that the last lines of a log never have a part of
// a private key that starts before them.
func TestBundleLogTail(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.log")
	key := strings.Repeat("bGVha2VkLXByaXZhdGUta2V5LWxpbmU\n", 50)
	text := "start\n-----BEGIN PRIVATE KEY-----\n" + key + "-----END PRIVATE KEY-----\n" + "a\nb\nc\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	a := newApp(h.deps())
	a.probes = newFakeHost(t).probes(t)
	r := &report{}
	r.scrub = a.scrubber(r)
	if got := r.log(file, 100); got != "start\n[hidden]\na\nb\nc\n" {
		t.Errorf("log = %q", got)
	}
	if got := r.log(file, 2); got != "b\nc\n" {
		t.Errorf("last 2 lines = %q", got)
	}
	// The cut is in the middle of the key.
	if got := r.log(file, 10); got != "[hidden]\na\nb\nc\n" {
		t.Errorf("last 10 lines = %q", got)
	}
	// A long log keeps only complete lines.
	if err := os.WriteFile(file, []byte(strings.Repeat("token="+strings.Repeat("x", 94)+"\n", 20000)), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := logTail(file, 15000)
	if err != nil || len(got) > maxLogTail || len(got) < maxLogTail-101 || !strings.HasPrefix(got, "token=") {
		t.Errorf("tail of a long log: %v, %d bytes, starts with %.20q", err, len(got), got)
	}
}

// TestDoctorMarkdown checks the text for the bug form: it has the fields of
// the form and no private values.
func TestDoctorMarkdown(t *testing.T) {
	h := leakHarness(t)
	h.mustRun(0, "doctor", "--format", "markdown")
	checkNoLeak(t, "the bug report", h.out())
	has(t, h.out(), "Client: ", "Daemon: 0.1.0-fake", "Ready: new sandboxes use gVisor.", "\nExample Linux 12, kernel 6.8.0-45-generic, ",
		`"msg":"the sink failed"`)
	if strings.Contains(h.out(), "sandpitd starts") {
		t.Errorf("the log lines have an information line:\n%s", h.out())
	}
	form, err := os.ReadFile("../../.github/ISSUE_TEMPLATE/bug_report.yml")
	if err != nil {
		t.Fatal(err)
	}
	var want, got []string
	for _, m := range regexp.MustCompile(`(?m)^      label: (.+)$`).FindAllStringSubmatch(string(form), -1) {
		want = append(want, m[1])
	}
	for _, m := range regexp.MustCompile(`(?m)^### (.+)$`).FindAllStringSubmatch(h.out(), -1) {
		got = append(got, m[1])
	}
	if len(want) == 0 || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("the headings are %q, and the fields of the form are %q", got, want)
	}
	if got := fence("a\n```\nb"); got != "````text\na\n```\nb\n````" {
		t.Errorf("fence = %q", got)
	}
}
