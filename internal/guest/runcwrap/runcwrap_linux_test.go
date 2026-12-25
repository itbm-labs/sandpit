package runcwrap

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// cert returns a PEM block with the text as its content. The wrapper does
// not examine the certificates.
func cert(text string) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(text)}))
}

// certs returns the texts of the certificates in the file p.
func certs(t *testing.T, p string) []string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for {
		var b *pem.Block
		if b, data = pem.Decode(data); b == nil {
			return out
		}
		out = append(out, string(b.Bytes))
	}
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

// The command lines come from the containerd shim (go-runc) and from
// BuildKit.
func TestParseArgs(t *testing.T) {
	for _, c := range []struct {
		args string
		want command
	}{
		{"--root /var/run/docker/runtime-runc/moby --log /run/b/log.json --log-format json --systemd-cgroup create --bundle /run/b --pid-file /run/b/init.pid --console-socket /tmp/p.sock c1",
			command{root: "/var/run/docker/runtime-runc/moby", name: "create", bundle: "/run/b", id: "c1"}},
		{"--root /r --log /l --log-format json start c1", command{root: "/r", name: "start", bundle: ".", id: "c1"}},
		{"--root /r --log /l exec --process /tmp/runc-process1 --detach --pid-file /p.pid c1",
			command{root: "/r", name: "exec", bundle: ".", process: "/tmp/runc-process1", id: "c1"}},
		{"--log /b/runc-log.json --log-format json run --bundle /b --keep r1", command{root: "/run/runc", name: "run", bundle: "/b", id: "r1"}},
		{"--root=/r run -b=/b --no-pivot r1", command{root: "/r", name: "run", bundle: "/b", id: "r1"}},
		{"--root /r exec -t -u 0 -e A=B c1 sh -c --bundle", command{root: "/r", name: "exec", bundle: ".", id: "c1"}},
		{"exec --user 0 -- c1 sh", command{root: "/run/runc", name: "exec", bundle: ".", id: "c1"}},
		{"--version", command{root: "/run/runc", bundle: "."}},
		{"--root", command{root: "/run/runc", bundle: "."}},
		{"", command{root: "/run/runc", bundle: "."}},
	} {
		if got := parseArgs(strings.Fields(c.args)); got != c.want {
			t.Errorf("runc %s\n got %+v\nwant %+v", c.args, got, c.want)
		}
	}
	if got := (command{root: "/var/run/docker/runtime-runc/moby"}).netnsDir(); got != "/var/run/docker/netns" {
		t.Errorf("netnsDir = %s", got)
	}
}

func FuzzParseArgs(f *testing.F) {
	f.Add("--root /r create --bundle /b c1")
	f.Add("exec -- ")
	f.Add("- -- --= -=x --root=")
	f.Fuzz(func(t *testing.T, s string) {
		args := strings.Split(s, " ")
		c := parseArgs(args)
		if c.name != "" && !slices.Contains(args, c.name) {
			t.Errorf("the name %q is not an argument", c.name)
		}
	})
}

func TestFindRunc(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "sandpit-init")
	write(t, self, "self")
	symlink(t, self, filepath.Join(dir, "links/runc"))
	write(t, filepath.Join(dir, "noexec/runc"), "x")
	if err := os.MkdirAll(filepath.Join(dir, "folder/runc"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "bin/runc")
	write(t, real, "runc")
	for _, p := range []string{self, real} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := strings.Join([]string{dir + "/links", "", "rel", dir + "/noexec", dir + "/folder", dir + "/bin"}, ":")
	if got, err := findRunc(path, self); err != nil || got != real {
		t.Errorf("findRunc = %q, %v, want %s", got, err, real)
	}
}

func TestReadState(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "c1/state.json"), `{"init_process_pid":42,"config":{"mounts":[{"source":"/s","destination":"/d"}]}}`)
	write(t, filepath.Join(root, "c2/state.json"), `{"id":"c2"}`)
	st, err := readState(command{root: root, id: "c1"})
	if err != nil || st.InitPID != 42 || len(st.Config.Mounts) != 1 || st.Config.Mounts[0].Destination != "/d" {
		t.Errorf("state = %+v, %v", st, err)
	}
	for _, id := range []string{"", ".", "..", "../c1", "c2", "c3"} {
		if _, err := readState(command{root: root, id: id}); err == nil {
			t.Errorf("the ID %q gives a state", id)
		}
	}
}

func TestCAEnv(t *testing.T) {
	m := MountDir + "/"
	got := caEnv([]string{"PATH=/bin"}, true)
	want := []string{
		"PATH=/bin", "SSL_CERT_FILE=" + m + bundleName, "CURL_CA_BUNDLE=" + m + bundleName,
		"GIT_SSL_CAINFO=" + m + bundleName, "REQUESTS_CA_BUNDLE=" + m + bundleName, "NODE_EXTRA_CA_CERTS=" + m + caName,
	}
	if !slices.Equal(got, want) {
		t.Errorf("env = %q", got)
	}
	// The own values of the container stay, also an empty one. The path of
	// a system bundle is not an own value: the bundle has its content.
	own := []string{
		"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt", "CURL_CA_BUNDLE=/own.pem",
		"GIT_SSL_CAINFO=", "NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt",
	}
	got = caEnv(own, true)
	want = []string{"SSL_CERT_FILE=" + m + bundleName, own[1], own[2], own[3], "REQUESTS_CA_BUNDLE=" + m + bundleName}
	if !slices.Equal(got, want) {
		t.Errorf("env = %q", got)
	}
	if own[0] != "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt" {
		t.Error("caEnv changed its argument")
	}
	if got := caEnv(nil, false); !slices.Equal(got, []string{"NODE_EXTRA_CA_CERTS=" + m + caName}) {
		t.Errorf("env with no bundle = %q", got)
	}
}

// testSpec is a config.json with a field that the wrapper does not know in
// each object.
const testSpec = `{"ociVersion":"1.2.1","new":{"a":[1,2]},
"process":{"user":{"uid":3},"args":["sh"],"env":["A=<b>&"],"scheduler":{"x":1}},
"root":{"path":"rootfs","readonly":true},
"mounts":[{"destination":"/proc","type":"proc","source":"proc"},
{"destination":"/dev","type":"tmpfs","source":"tmpfs","options":["nosuid","mode=755"],"uidMappings":[{"hostID":7}]}],
"linux":{"maskedPaths":["/proc/kcore"]}}`

func TestEditSpec(t *testing.T) {
	out, err := editSpec([]byte(testSpec), "/store/x", true)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	if json.Unmarshal([]byte(testSpec), &before) != nil || json.Unmarshal(out, &after) != nil {
		t.Fatalf("not JSON: %s", out)
	}
	env := after["process"].(map[string]any)["env"].([]any)
	if len(env) != 6 || env[0] != "A=<b>&" || env[1] != "SSL_CERT_FILE=/dev/.sandpit/ca-certificates.crt" {
		t.Errorf("env = %v", env)
	}
	// Without the changes, it is the same configuration.
	after["process"].(map[string]any)["env"] = env[:1]
	mounts := after["mounts"].([]any)
	want := map[string]any{
		"destination": "/dev/.sandpit", "type": "bind", "source": "/store/x",
		"options": []any{"bind", "ro", "nosuid", "nodev", "noexec", "private"},
	}
	if len(mounts) != 3 || !reflect.DeepEqual(mounts[2], want) {
		t.Fatalf("mounts = %v", mounts)
	}
	after["mounts"] = mounts[:2]
	if !reflect.DeepEqual(before, after) {
		t.Errorf("other fields changed\n got %v\nwant %v", after, before)
	}
	for _, bad := range []string{``, `[]`, `{}`, `null`, `{"process":null,"mounts":[]}`, `{"process":{},"mounts":{}}`, `{"process":{"env":5},"mounts":[]}`} {
		if out, err := editSpec([]byte(bad), "/s", true); err == nil {
			t.Errorf("%s gives %s", bad, out)
		}
	}
}

func FuzzEditSpec(f *testing.F) {
	f.Add([]byte(testSpec))
	f.Add([]byte(`{"process":{"env":null},"mounts":null}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		out, err := editSpec(data, "/store/x", true)
		if err != nil {
			return
		}
		var spec struct {
			Process struct {
				Env []string `json:"env"`
			} `json:"process"`
			Mounts []json.RawMessage `json:"mounts"`
		}
		if err := json.Unmarshal(out, &spec); err != nil {
			t.Fatalf("the result is not a config.json: %v", err)
		}
		if len(spec.Process.Env) < len(caVars) || len(spec.Mounts) == 0 {
			t.Errorf("the result has no CA: %s", out)
		}
	})
}

func TestCheckDev(t *testing.T) {
	tmpfs := ociMount{Destination: "/dev", Type: "tmpfs", Source: "tmpfs"}
	if err := checkDev([]ociMount{tmpfs, {Destination: "/dev/shm", Type: "bind", Source: "/x"}}); err != nil {
		t.Error(err)
	}
	for name, ms := range map[string][]ociMount{
		"no /dev":        nil,
		"own /dev":       {tmpfs, {Destination: "/dev/", Type: "bind", Source: "/dev"}},
		"own CA folder":  {tmpfs, {Destination: MountDir, Type: "bind", Source: "/x"}},
		"/dev of a type": {{Destination: "/dev", Type: "devtmpfs"}},
	} {
		if checkDev(ms) == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestContainerFS(t *testing.T) {
	dir := t.TempDir()
	rootfs, vol := filepath.Join(dir, "rootfs"), filepath.Join(dir, "vol")
	write(t, filepath.Join(dir, "secret"), "secret")
	write(t, filepath.Join(rootfs, "etc/real.pem"), "real")
	symlink(t, "/etc/real.pem", filepath.Join(rootfs, "etc/abs.pem"))
	symlink(t, "../../../../etc/real.pem", filepath.Join(rootfs, "etc/up.pem"))
	symlink(t, "/pki", filepath.Join(rootfs, "etc/pki"))
	symlink(t, "../etc", filepath.Join(rootfs, "pki/etc"))
	symlink(t, "loop2", filepath.Join(rootfs, "etc/loop1"))
	symlink(t, "loop1", filepath.Join(rootfs, "etc/loop2"))
	symlink(t, filepath.Join(dir, "secret"), filepath.Join(rootfs, "etc/out.pem"))
	symlink(t, "../../secret", filepath.Join(rootfs, "etc/out2.pem"))
	write(t, filepath.Join(rootfs, "covered/a"), "old")
	write(t, filepath.Join(rootfs, "tmp/a"), "old")
	write(t, filepath.Join(vol, "a"), "volume")
	symlink(t, "/etc/real.pem", filepath.Join(vol, "back"))
	symlink(t, "../secret", filepath.Join(vol, "out"))
	if err := syscall.Mkfifo(filepath.Join(rootfs, "etc/fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := newContainerFS(rootfs, []ociMount{
		{Destination: "/covered", Type: "bind", Source: vol, Options: []string{"rbind"}},
		{Destination: "/tmp", Type: "tmpfs", Source: "tmpfs"},
		{Destination: "/etc/one.pem", Type: "bind", Source: filepath.Join(vol, "a")},
	})
	defer c.close()
	for p, want := range map[string]string{
		"/etc/real.pem":         "real",
		"/etc/abs.pem":          "real",
		"/etc/up.pem":           "real",
		"/etc/pki/etc/real.pem": "real",
		"/covered/a":            "volume",
		"/covered/back":         "real",
		"/etc/one.pem":          "volume",
		"/covered/out":          "", // below / in the container, not next to the source
		"/etc/out.pem":          "",
		"/etc/out2.pem":         "",
		"/etc/loop1":            "",
		"/etc/fifo":             "",
		"/etc":                  "",
		"/tmp/a":                "",
		"/none":                 "",
	} {
		data, where, err := c.readFile(p)
		if string(data) != want || (err == nil) != (want != "") {
			t.Errorf("%s = %q (%s), %v, want %q", p, data, where, err, want)
		}
	}
	if _, where, _ := c.readFile("/etc/abs.pem"); where != "/etc/real.pem" {
		t.Errorf("the path with no links is %s", where)
	}
}

// newWrapper returns a wrapper with a Sandpit CA and a CA bundle of the
// sandbox in dir.
func newWrapper(t *testing.T, dir string) *wrapper {
	t.Helper()
	write(t, filepath.Join(dir, "ca.pem"), cert("sandpit"))
	write(t, filepath.Join(dir, "sys/bundle"), cert("public")+cert("sandpit"))
	symlink(t, "sys/bundle", filepath.Join(dir, "sys.pem"))
	write(t, filepath.Join(dir, "config.json"), `{"docker_container_ca":true,"docker_announce":true}`)
	return &wrapper{
		config: filepath.Join(dir, "config.json"), ca: filepath.Join(dir, "ca.pem"), store: filepath.Join(dir, "lib/store"),
		sysBundles: []string{filepath.Join(dir, "none"), filepath.Join(dir, "sys.pem")},
		logPath:    filepath.Join(dir, "log"),
		announce:   func(int, string) error { return nil },
	}
}

func TestCAFiles(t *testing.T) {
	dir := t.TempDir()
	w := newWrapper(t, dir)
	rootfs := func(name string) string { return filepath.Join(dir, name) }
	// Alpine: two names for one bundle, and a certificate of the image
	// that is not in the bundle yet.
	write(t, rootfs("alpine")+"/etc/ssl/certs/ca-certificates.crt", "# text\n"+cert("image")+cert("image")+cert("two"))
	symlink(t, "certs/ca-certificates.crt", rootfs("alpine")+"/etc/ssl/cert.pem")
	write(t, rootfs("alpine")+"/usr/local/share/ca-certificates/corp.crt", cert("corp"))
	write(t, rootfs("alpine")+"/usr/local/share/ca-certificates/readme", cert("no"))
	write(t, rootfs("fedora")+"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", cert("image"))
	symlink(t, "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", rootfs("fedora")+"/etc/pki/tls/certs/ca-bundle.crt")
	write(t, rootfs("scratch")+"/app", "")
	for name, want := range map[string][]string{
		"alpine":  {"image", "two", "corp", "sandpit"},
		"fedora":  {"image", "sandpit"},
		"scratch": {"public", "sandpit"},
	} {
		src, hasBundle, err := w.caFiles(newContainerFS(rootfs(name), nil))
		if err != nil || !hasBundle {
			t.Errorf("%s: %v, bundle %v", name, err, hasBundle)
			continue
		}
		if got := certs(t, filepath.Join(src, bundleName)); !slices.Equal(got, want) {
			t.Errorf("%s: the bundle has %q, want %q", name, got, want)
		}
		if got := certs(t, filepath.Join(src, caName)); !slices.Equal(got, []string{"sandpit"}) {
			t.Errorf("%s: the CA file has %q", name, got)
		}
	}
	// With no public certificate at all, a bundle would break the
	// programs that have their own certificates.
	w.sysBundles = nil
	src, hasBundle, err := w.caFiles(newContainerFS(rootfs("scratch"), nil))
	if err != nil || hasBundle {
		t.Errorf("no certificates: %v, bundle %v", err, hasBundle)
	}
	if _, err := os.Lstat(filepath.Join(src, bundleName)); err == nil {
		t.Error("there is a bundle with only the Sandpit CA")
	}
}

// More than one container of the same image can start at the same time.
func TestStoreFiles(t *testing.T) {
	store := filepath.Join(t.TempDir(), "a/store")
	files := []caFile{{"one", []byte("1")}, {"two", []byte("2")}}
	var wg sync.WaitGroup
	dirs := make([]string, 16)
	for i := range dirs {
		wg.Go(func() {
			var err error
			if dirs[i], err = storeFiles(store, files); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(slices.Compact(dirs)) != 1 {
		t.Errorf("folders %q", dirs)
	}
	ents, err := os.ReadDir(store)
	if err != nil || len(ents) != 1 {
		t.Errorf("the store has %v, %v", ents, err)
	}
	for p, mode := range map[string]os.FileMode{"": 0o755 | os.ModeDir, "one": 0o644} {
		if fi, err := os.Stat(filepath.Join(dirs[0], p)); err != nil || fi.Mode() != mode {
			t.Errorf("mode of %q: %v, %v", p, fi.Mode(), err)
		}
	}
}

func TestPrepare(t *testing.T) {
	dir := t.TempDir()
	w := newWrapper(t, dir)
	var announced string
	w.announce = func(pid int, d string) error {
		announced = fmt.Sprintf("%d %s", pid, d)
		return nil
	}
	bundle, state := filepath.Join(dir, "bundle"), filepath.Join(dir, "docker/runtime-runc/moby")
	write(t, bundle+"/config.json", testSpec)
	write(t, bundle+"/rootfs/etc/ssl/cert.pem", cert("image"))

	run := func(args ...string) { w.prepare(append([]string{"--root", state}, args...)) }
	read := func(p string) string {
		data, _ := os.ReadFile(p)
		return string(data)
	}
	run("create", "--bundle", bundle, "c1")
	var spec struct {
		Process struct {
			Env []string `json:"env"`
		} `json:"process"`
		Mounts []ociMount `json:"mounts"`
	}
	if err := json.Unmarshal([]byte(read(bundle+"/config.json")), &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Mounts) != 3 || spec.Mounts[2].Destination != MountDir || len(spec.Process.Env) != 6 {
		t.Fatalf("config.json: %+v\nlog: %s", spec, read(w.logPath))
	}
	if got := certs(t, spec.Mounts[2].Source+"/"+bundleName); !slices.Equal(got, []string{"image", "sandpit"}) {
		t.Errorf("the bundle has %q", got)
	}

	// exec adds the variables only in a container with the mount.
	mounts, _ := json.Marshal(spec.Mounts)
	write(t, state+"/c1/state.json", `{"init_process_pid":7,"config":{"mounts":`+string(mounts)+`}}`)
	write(t, state+"/c2/state.json", `{"init_process_pid":8,"config":{}}`)
	const process = `{"args":["env"],"env":["SSL_CERT_FILE=/own"],"x":1}`
	p := filepath.Join(dir, "process")
	write(t, p, process)
	run("exec", "--process", p, "c2")
	if got := read(p); got != process {
		t.Errorf("the process of a container with no CA files changed: %s", got)
	}
	run("exec", "--process", p, "--detach", "c1")
	if got := read(p); !strings.Contains(got, `"SSL_CERT_FILE=/own","CURL_CA_BUNDLE=/dev/.sandpit/ca-certificates.crt"`) || !strings.Contains(got, `"x":1`) {
		t.Errorf("process %s", got)
	}

	run("start", "c1")
	if want := "7 " + filepath.Join(dir, "docker/netns"); announced != want {
		t.Errorf("announced %q, want %q", announced, want)
	}
	if got := read(w.logPath); got != "" {
		t.Errorf("log: %s", got)
	}

	// A problem goes to the log only.
	write(t, bundle+"/config.json", `{"root":{"path":"rootfs"},"mounts":[]}`)
	run("create", "--bundle", bundle, "bad\x1b[31m\nid")
	run("start", "c9")
	log := read(w.logPath)
	if strings.Count(log, "\n") != 2 || strings.ContainsAny(log, "\x1b\r") || !strings.Contains(log, "is not a tmpfs") ||
		!strings.Contains(log, `announce the network address of the container "c9"`) {
		t.Errorf("log: %q", log)
	}

	// With the settings off, nothing changes.
	write(t, w.config, `{}`)
	write(t, bundle+"/config.json", testSpec)
	announced = ""
	run("create", "--bundle", bundle, "c1")
	run("start", "c1")
	if read(bundle+"/config.json") != testSpec || announced != "" || read(w.logPath) != log {
		t.Error("the wrapper works with its settings off")
	}
}

func TestNeighbours(t *testing.T) {
	prefixes := func(s string) (out []netip.Prefix) {
		for f := range strings.FieldsSeq(s) {
			out = append(out, netip.MustParsePrefix(f))
		}
		return out
	}
	nets := prefixes("172.17.0.3/16 172.18.0.2/16 fd00:1::2/64")
	addrs := prefixes("192.168.127.2/30 172.17.0.1/16 172.18.0.1/16 172.17.0.3/16 172.17.0.4/16 172.17.0.4/16 172.19.0.2/16 fd00:1::1/64 fd00:2::1/64")
	var got []string
	for _, a := range neighbours(nets, addrs) {
		got = append(got, a.String())
	}
	if want := []string{"172.17.0.1", "172.18.0.1", "172.17.0.4", "fd00:1::1"}; !slices.Equal(got, want) {
		t.Errorf("neighbours = %q, want %q", got, want)
	}
}

// A container with the network of the sandbox announces nothing.
func TestAnnounceHostNetwork(t *testing.T) {
	if err := announce(os.Getpid(), filepath.Join(t.TempDir(), "none")); err != nil {
		t.Error(err)
	}
	if err := announce(1<<30, t.TempDir()); err == nil {
		t.Error("no error for a process that does not exist")
	}
	if err := sendEmpty([]netip.Addr{netip.MustParseAddr("127.0.0.1")}); err != nil {
		t.Error(err)
	}
}
