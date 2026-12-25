package officialtemplates

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// layersOf calls fn with each layer of each template.
func layersOf(t *testing.T, fn func(t *testing.T, tp Template, p Platform, fl map[string][]byte, l *Layer)) {
	t.Helper()
	for _, tp := range All() {
		fl, err := tp.Files()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range Platforms() {
			name := tp.Name + "/" + p.Arch
			if p.AVX2 {
				name += "-avx2"
			}
			t.Run(name, func(t *testing.T) {
				l, err := tp.Layer(p)
				if err != nil {
					t.Fatal(err)
				}
				fn(t, tp, p, fl, l)
			})
		}
	}
}

var (
	npmInstall = regexp.MustCompile(`npm install --global --prefix /usr/local "([^"$]+)@\$\{([A-Z0-9_]+)\}"`)
	curlURL    = regexp.MustCompile(`"(https://[^"]+)"`)
)

// The layer has the same package or release file as the Dockerfile, with
// the version of the Dockerfile, from the hosts of the table.
func TestLayerDownloads(t *testing.T) {
	layersOf(t, func(t *testing.T, tp Template, p Platform, fl map[string][]byte, l *Layer) {
		df := string(fl[tp.Dockerfile()])
		d, err := parseDockerfile(df, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Downloads) == 0 {
			t.Fatal("no downloads")
		}
		first := l.Downloads[0]
		// sums has the integrity values of the lock file.
		sums := map[string]bool{}
		if m := npmInstall.FindStringSubmatch(df); m != nil {
			version := d.args[m[2]]
			if first.Name != m[1]+" "+version || first.URL != NPMTarball(m[1], version) || first.Dir != path.Join(globalDir, m[1]) {
				t.Errorf("the Dockerfile installs %s@%s, the layer has %+v", m[1], version, first)
			}
		} else if lock, ok := fl[strings.TrimSuffix(tp.Dockerfile(), "Dockerfile")+lockName]; ok {
			// npm ci installs the packages of the lock file.
			var lf lockFile
			if err := json.Unmarshal(lock, &lf); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(df, "npm ci ") || len(l.Downloads) != len(lf.Packages)-1 {
				t.Errorf("%d downloads, and %d packages in the lock file", len(l.Downloads), len(lf.Packages)-1)
			}
			for _, k := range lf.Packages {
				sums[k.Integrity] = true
			}
		} else {
			m := curlURL.FindStringSubmatch(df)
			if m == nil {
				t.Fatal("no npm install and no download in the Dockerfile")
			}
			// The values of the shell variables of the Dockerfiles.
			long := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[p.Arch]
			short := map[string]string{"amd64": "x64", "arm64": "arm64"}[p.Arch]
			file := map[string]string{"kiro": "kirocli-" + long + "-linux.tar.gz", "docker-agent": "docker-agent-linux-" + p.Arch}[tp.Name]
			url := strings.ReplaceAll(m[1], "${file}", file)
			url = strings.ReplaceAll(url, "${arch}", map[string]string{"grok": long, "cursor": short}[tp.Name])
			url = strings.ReplaceAll(url, "${pkg}", map[string]string{"droid": "cli-linux-" + short, "goose": "goose-binary-linux-" + short}[tp.Name])
			url = strings.ReplaceAll(url, "${path}", map[string]string{"amd64": "linux-x64/cli_linux_x64", "arm64": "linux-arm/cli_linux_arm64"}[p.Arch])
			for k, v := range d.args {
				url = strings.ReplaceAll(url, "${"+k+"}", v)
			}
			if first.URL != url {
				t.Errorf("the Dockerfile downloads %s, the layer %s", url, first.URL)
			}
		}

		hosts := map[string]bool{}
		names := map[string]bool{}
		for _, dl := range l.Downloads {
			for _, h := range dl.Hosts {
				hosts[h] = true
			}
			if names[dl.Name] {
				t.Errorf("two downloads of %s", dl.Name)
			}
			names[dl.Name] = true
			if want := map[string]int{"sha256": 64, "sha512": 128}[dl.Algorithm]; want == 0 || len(dl.Digest) != want {
				t.Errorf("%s: checksum %s:%s", dl.Name, dl.Algorithm, dl.Digest)
			}
			raw, _ := hex.DecodeString(dl.Digest)
			sri := "sha512-" + base64.StdEncoding.EncodeToString(raw)
			if !strings.Contains(df, "="+dl.Digest+"\n") && !strings.Contains(df, "="+sri+"\n") && !sums[sri] {
				t.Errorf("%s: the Dockerfile does not have the checksum %s", dl.Name, dl.Digest)
			}
			if (dl.Dir == "") == (len(dl.Pick) == 0) {
				t.Errorf("%s: folder %q and picks %+v", dl.Name, dl.Dir, dl.Pick)
			}
			if dl.Format == FormatFile && (len(dl.Pick) != 1 || dl.Pick[0].Name != "") {
				t.Errorf("%s: a file needs one pick with no name: %+v", dl.Name, dl.Pick)
			}
		}
		if got := slices.Sorted(maps.Keys(hosts)); !slices.Equal(got, tp.Hosts) {
			t.Errorf("the layer downloads from %q, the table has %q", got, tp.Hosts)
		}
	})
}

// Each checksum of a Dockerfile is in use, so that no value is stale.
func TestLayerUsesEachPin(t *testing.T) {
	for _, tp := range All() {
		fl, err := tp.Files()
		if err != nil {
			t.Fatal(err)
		}
		d, err := parseDockerfile(string(fl[tp.Dockerfile()]), nil)
		if err != nil {
			t.Fatal(err)
		}
		used := map[string]bool{}
		for _, p := range Platforms() {
			l, err := tp.Layer(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, dl := range l.Downloads {
				used[dl.Digest] = true
				raw, _ := hex.DecodeString(dl.Digest)
				used["sha512-"+base64.StdEncoding.EncodeToString(raw)] = true
			}
		}
		for k, v := range d.args {
			if (strings.Contains(k, "_INTEGRITY") || strings.Contains(k, "_SHA256") || strings.Contains(k, "_SHA512")) && !used[v] {
				t.Errorf("%s: no layer uses ARG %s", tp.Name, k)
			}
		}
	}
}

// The layer has each file of the template folder, and each JSON file is
// valid.
func TestLayerFiles(t *testing.T) {
	layersOf(t, func(t *testing.T, tp Template, p Platform, fl map[string][]byte, l *Layer) {
		var want []string
		for f := range fl {
			if f != BakeFile && f != tp.Dockerfile() {
				want = append(want, string(fl[f]))
			}
		}
		var got []string
		for _, f := range l.Files {
			got = append(got, string(f.Data))
			mode := fs.FileMode(0o644)
			if strings.HasPrefix(f.Path, "/usr/local/bin/") {
				mode = 0o755
			}
			if !strings.HasPrefix(f.Path, "/etc/") && !strings.HasPrefix(f.Path, "/usr/local/") || fs.FileMode(f.Mode) != mode {
				t.Errorf("file %s with mode %o", f.Path, f.Mode)
			}
			if strings.HasSuffix(f.Path, ".json") && !json.Valid(f.Data) {
				t.Errorf("%s is not valid JSON", f.Path)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("the layer has %d files, the folder has %d", len(got), len(want))
		}
	})
}

func TestLayerConfig(t *testing.T) {
	layersOf(t, func(t *testing.T, tp Template, p Platform, fl map[string][]byte, l *Layer) {
		c := l.Config
		if c.User != "agent" || c.Workdir != "/home/agent/workspace" || !slices.Equal(c.Shell, []string{"/bin/bash", "-o", "pipefail", "-c"}) {
			t.Errorf("config %+v", c)
		}
		if c.Labels["io.sandpit.agent.name"] != tp.Agent {
			t.Errorf("agent label %q, want %q", c.Labels["io.sandpit.agent.name"], tp.Agent)
		}
		var cmd []string
		if err := json.Unmarshal([]byte(c.Labels["io.sandpit.agent.command"]), &cmd); err != nil || len(cmd) == 0 {
			t.Fatalf("command label %q: %v", c.Labels["io.sandpit.agent.command"], err)
		}
		// The layer has the command of the label.
		bin := "/usr/local/bin/" + cmd[0]
		found := slices.ContainsFunc(l.Links, func(k Link) bool { return k.Path == bin }) ||
			slices.ContainsFunc(l.Files, func(f File) bool { return f.Path == bin && f.Mode == 0o755 })
		for _, d := range l.Downloads {
			found = found || slices.ContainsFunc(d.Pick, func(k Pick) bool { return k.Target == bin && k.Mode == 0o755 })
		}
		if !found {
			t.Errorf("the layer has no %s", bin)
		}
	})
}

// The complete layer of Claude Code, as an example of all fields.
func TestLayerClaude(t *testing.T) {
	tp, _ := Lookup("claude-code")
	fl, err := tp.Files()
	if err != nil {
		t.Fatal(err)
	}
	d, err := parseDockerfile(string(fl[tp.Dockerfile()]), nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := func(arg string) string {
		s, err := decodeIntegrity(d.args[arg])
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	v := d.args["CLAUDE_CODE_VERSION"]
	const mods = "/usr/local/lib/node_modules/@anthropic-ai/claude-code"
	l, err := tp.Layer(Platform{Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	want := &Layer{
		Downloads: []Download{{
			Name: "@anthropic-ai/claude-code " + v, URL: "https://registry.npmjs.org/@anthropic-ai/claude-code/-/claude-code-" + v + ".tgz",
			Hosts: []string{"registry.npmjs.org:443"}, Algorithm: "sha512", Digest: sum("CLAUDE_CODE_INTEGRITY"), Format: FormatTarGzip,
			Dir: mods, Skip: []string{"bin/claude.exe"}, Need: []string{"LICENSE.md"},
		}, {
			Name: "@anthropic-ai/claude-code-linux-arm64 " + v, URL: "https://registry.npmjs.org/@anthropic-ai/claude-code-linux-arm64/-/claude-code-linux-arm64-" + v + ".tgz",
			Hosts: []string{"registry.npmjs.org:443"}, Algorithm: "sha512", Digest: sum("CLAUDE_CODE_INTEGRITY_ARM64"), Format: FormatTarGzip,
			Dir:  mods + "/node_modules/@anthropic-ai/claude-code-linux-arm64",
			Exec: []string{"claude"}, Need: []string{"claude", "LICENSE.md"},
		}},
		Links: []Link{
			{Path: mods + "/bin/claude.exe", Target: mods + "/node_modules/@anthropic-ai/claude-code-linux-arm64/claude", Hard: true},
			{Path: "/usr/local/bin/claude", Target: "../lib/node_modules/@anthropic-ai/claude-code/bin/claude.exe"},
		},
		Config: Config{User: "agent", Workdir: "/home/agent/workspace", Shell: []string{"/bin/bash", "-o", "pipefail", "-c"}, Labels: d.labels},
	}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("got  %+v\nwant %+v", l, want)
	}
}

// OpenCode has another binary for an amd64 CPU with no AVX2. No other
// template depends on the CPU.
func TestLayerAVX2(t *testing.T) {
	for _, tp := range All() {
		a, err := tp.Layer(Platform{Arch: "amd64"})
		if err != nil {
			t.Fatal(err)
		}
		b, err := tp.Layer(Platform{Arch: "amd64", AVX2: true})
		if err != nil {
			t.Fatal(err)
		}
		if same := a.Key() == b.Key(); same == (tp.Name == "opencode") {
			t.Errorf("%s: the layers with and without AVX2 are equal: %v", tp.Name, same)
		}
	}
}

func TestLayerErrors(t *testing.T) {
	tp, _ := Lookup("claude-code")
	if _, err := tp.Layer(Platform{Arch: "riscv64"}); err == nil {
		t.Error("riscv64: no error")
	}
	if _, err := (Template{Name: "nope"}).Layer(Platform{Arch: "amd64"}); err == nil {
		t.Error("an unknown template: no error")
	}
	fl, err := tp.Files()
	if err != nil {
		t.Fatal(err)
	}
	df := string(fl[tp.Dockerfile()])
	for name, change := range map[string]string{
		"no version":        strings.Replace(df, "ARG CLAUDE_CODE_VERSION=", "ARG CLAUDE_CODE_VERSIO=", 1),
		"bad checksum":      strings.Replace(df, "_INTEGRITY=sha512-", "_INTEGRITY=sha512-x", 1),
		"another algorithm": strings.Replace(df, "_INTEGRITY=sha512-", "_INTEGRITY=sha384-", 1),
		"missing file":      df + "\nCOPY --chmod=0644 nope.json /etc/nope.json\n",
		"new instruction":   df + "\nENV A=b\n",
	} {
		m := maps.Clone(fl)
		m[tp.Dockerfile()] = []byte(change)
		if change == df {
			t.Fatalf("%s: no change", name)
		}
		if l, err := makeLayer(tp, Platform{Arch: "amd64"}, m); err == nil {
			t.Errorf("%s: %+v, no error", name, l.Downloads)
		}
	}
}
