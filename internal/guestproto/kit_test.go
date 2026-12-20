package guestproto

import (
	"encoding/json"
	"strings"
	"testing"
)

// validKitConfig returns a KitConfig that uses each field.
func validKitConfig() *KitConfig {
	return &KitConfig{
		ImageUser:  true,
		Shell:      "/bin/bash",
		RuntimeEnv: map[string]string{"KIT_HOME": "/opt/kit"},
		Install: []KitHook{{
			Kit:        "registry.example/kits/node:1",
			Name:       "install node",
			Argv:       []string{"/bin/sh", "-c", "apk add nodejs"},
			User:       KitUserRoot,
			Env:        []string{"KIT_TOKEN=top-secret-value"},
			Cwd:        "/opt",
			TimeoutSec: 600,
		}},
		Startup: []KitHook{{
			Kit:        "registry.example/kits/node:1",
			Argv:       []string{"/usr/bin/node", "server.js"},
			User:       KitUserAgent,
			Background: true,
		}},
		Files: []KitFile{{
			Path:      "/home/agent/.config/kit/config.json",
			Content:   []byte(`{"key":"top-secret-value"}`),
			Mode:      0o600,
			Overwrite: true,
		}},
		Launch:      []string{"/usr/bin/agent"},
		Interactive: []string{"--tty"},
		Confine: KitConfine{
			Caps:    []string{"CAP_SYS_ADMIN"},
			Seccomp: KitSeccompOff,
			PIDNS:   KitPIDNSChild,
			Devices: []string{"/dev/fuse"},
		},
		Context: []AgentFile{{
			Path:   ".codex/config.toml",
			Merge:  map[string]json.RawMessage{"sandpit": json.RawMessage(`{"url":"http://mcp.sandpit.internal:8811/mcp"}`)},
			Format: AgentFileFormatTOMLTable,
			Under:  "mcp_servers",
		}},
		Skills: []KitSkillMount{{
			Name:     "review",
			Source:   "/opt/kit/skills/review",
			Target:   "/home/agent/.claude/skills/review",
			ReadOnly: true,
		}},
		OpenURL:             &KitOpenURL{Isolated: true, Budget: 5},
		GitIdentity:         &KitGitIdentity{Name: `Kit TCK "Author"; $(false)`, Email: "kit-tck@example.invalid"},
		SSHAgentInstallOnly: true,
	}
}

// The kit types go on the wire with the JSON names of the protocol, and
// come back with no change.
func TestKitJSONRoundTrip(t *testing.T) {
	roundTrip(t, KitHook{Kit: "k", Name: "n", Argv: []string{"a", "b"}, User: KitUserRoot, Env: []string{"A=1"}, Cwd: "/w", Background: true, TimeoutSec: 9},
		`{"kit":"k","name":"n","argv":["a","b"],"user":"root","env":["A=1"],"cwd":"/w","background":true,"timeout_sec":9}`)
	roundTrip(t, KitHook{Kit: "k", Argv: []string{"a"}}, `{"kit":"k","argv":["a"]}`)
	roundTrip(t, KitFile{Path: "/etc/kit", Content: []byte("hi"), Mode: 0o644, Overwrite: true},
		`{"path":"/etc/kit","content":"aGk=","mode":420,"overwrite":true}`)
	roundTrip(t, KitFile{Path: "/etc/kit", Content: []byte("x")}, `{"path":"/etc/kit","content":"eA=="}`)
	roundTrip(t, KitConfine{Caps: []string{"CAP_NET_ADMIN"}, Seccomp: KitSeccompOff, PIDNS: KitPIDNSChild, Devices: []string{"/dev/fuse"}},
		`{"caps":["CAP_NET_ADMIN"],"seccomp":"off","pidns":"child","devices":["/dev/fuse"]}`)
	roundTrip(t, KitConfine{}, `{}`)
	roundTrip(t, KitSkillMount{Name: "s", Source: "/a", Target: "/b", ReadOnly: true},
		`{"name":"s","source":"/a","target":"/b","read_only":true}`)
	roundTrip(t, KitOpenURL{Isolated: true, Budget: 3}, `{"isolated":true,"budget":3}`)
	roundTrip(t, KitOpenURL{}, `{}`)
	roundTrip(t, KitHookResult{Name: "n", Exit: 2, Output: []byte("err")}, `{"name":"n","exit":2,"output":"ZXJy"}`)
	roundTrip(t, KitHookResult{Name: "n"}, `{"name":"n","exit":0}`)
	roundTrip(t, PortReverse{Proto: ReverseUDP, GuestPort: 5353}, `{"proto":"udp","guest_port":5353}`)
	roundTrip(t, KitDockerd{AutoStart: true, WaitSec: 120}, `{"auto_start":true,"wait_sec":120}`)
	roundTrip(t, KitDockerd{}, `{}`)
	roundTrip(t, KitConfig{Dockerd: &KitDockerd{}}, `{"dockerd":{}}`)
	roundTrip(t, KitConfig{GitIdentity: &KitGitIdentity{Name: "Ann", Email: "ann@example.com"}, SSHAgentInstallOnly: true},
		`{"git_identity":{"name":"Ann","email":"ann@example.com"},"ssh_agent_install_only":true}`)
	roundTrip(t, KitConfig{}, `{}`)
	roundTrip(t, KitConfig{Launch: []string{"agent"}, Confine: KitConfine{PIDNS: KitPIDNSChild}},
		`{"launch":["agent"],"confine":{"pidns":"child"}}`)

	k := validKitConfig()
	roundTrip(t, *k, mustJSON(t, k))
	roundTrip(t, Config{Kit: k}, mustJSON(t, Config{Kit: k}))
	if !strings.Contains(mustJSON(t, Config{Kit: k}), `"kit":{"image_user":true,`) {
		t.Errorf("Config.Kit is not under the name kit: %s", mustJSON(t, Config{Kit: k}))
	}
	if strings.Contains(mustJSON(t, Config{}), `"kit"`) {
		t.Error("a Config with no kit has a kit field")
	}

	roundTrip(t, Request{Op: OpPortReverse, Reverse: &PortReverse{Proto: ReverseTCP, GuestPort: 3000}},
		`{"op":"port.reverse","reverse":{"proto":"tcp","guest_port":3000}}`)
	roundTrip(t, Response{OK: true, Kit: []KitHookResult{{Name: "a", Exit: 1}}},
		`{"ok":true,"kit":[{"name":"a","exit":1}]}`)
}

// mustJSON returns v as JSON text.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// KitConfig.Validate takes a good config and refuses each bad form. The
// errors never quote a file content, an environment value or an argument.
func TestKitConfigValidate(t *testing.T) {
	if err := validKitConfig().Validate(); err != nil {
		t.Fatalf("a good config: %v", err)
	}
	if err := (&KitConfig{}).Validate(); err != nil {
		t.Fatalf("an empty config: %v", err)
	}
	var nilKit *KitConfig
	if err := nilKit.Validate(); err == nil {
		t.Error("Validate took a nil config")
	}

	hook := func() KitHook {
		return KitHook{Kit: "k", Argv: []string{"/bin/true", "top-secret-value"}, Env: []string{"A=top-secret-value"}}
	}
	file := func(p string) KitFile {
		return KitFile{Path: p, Content: []byte("top-secret-value")}
	}
	hooks := func(n int) []KitHook {
		var h []KitHook
		for range n {
			h = append(h, hook())
		}
		return h
	}
	files := func(n int) []KitFile {
		var f []KitFile
		for i := range n {
			f = append(f, file("/opt/kit/f"+strings.Repeat("x", i)))
		}
		return f
	}

	// The limits themselves are good.
	for _, tc := range []struct {
		name string
		mod  func(k *KitConfig)
	}{
		{"most hooks", func(k *KitConfig) { k.Install = hooks(MaxKitHooks / 2); k.Startup = hooks(MaxKitHooks / 2) }},
		{"most files", func(k *KitConfig) { k.Files = files(MaxKitFiles) }},
		{"largest file", func(k *KitConfig) { k.Files = []KitFile{{Path: "/opt/f", Content: make([]byte, MaxKitFileBytes)}} }},
		{"longest time limit", func(k *KitConfig) { k.Startup[0].TimeoutSec = 24 * 60 * 60 }},
		{"image user", func(k *KitConfig) { k.Install[0].User = KitUserImage }},
		{"default seccomp", func(k *KitConfig) { k.Confine.Seccomp = KitSeccompDefault }},
		{"initial PID namespace", func(k *KitConfig) { k.Confine.PIDNS = KitPIDNSInitial }},
		{"empty confine", func(k *KitConfig) { k.Confine = KitConfine{} }},
		{"file next to the kit folder", func(k *KitConfig) { k.Files = []KitFile{file("/run/sandpit-kitten")} }},
		{"empty env value", func(k *KitConfig) { k.Install[0].Env = []string{"A="} }},
		{"no open-url", func(k *KitConfig) { k.OpenURL = nil }},
		{"engine with autoStart", func(k *KitConfig) { k.Dockerd = &KitDockerd{AutoStart: true, WaitSec: 1} }},
		{"longest engine time limit", func(k *KitConfig) { k.Dockerd = &KitDockerd{AutoStart: true, WaitSec: MaxKitDockerdWait} }},
		{"engine without autoStart", func(k *KitConfig) { k.Dockerd = &KitDockerd{} }},
		{"no engine", func(k *KitConfig) { k.Dockerd = nil }},
		{"JSON context file", func(k *KitConfig) {
			k.Context[0].Path = ".claude.json"
			k.Context[0].Format = AgentFileFormatJSON
			k.Context[0].Under = "mcpServers"
		}},
	} {
		k := validKitConfig()
		tc.mod(k)
		if err := k.Validate(); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	for _, tc := range []struct {
		name string
		mod  func(k *KitConfig)
		want string
	}{
		{"relative shell", func(k *KitConfig) { k.Shell = "bash" }, "shell"},
		{"bad runtime env name", func(k *KitConfig) { k.RuntimeEnv = map[string]string{"1A": "v"} }, "runtime_env"},
		{"runtime env name with =", func(k *KitConfig) { k.RuntimeEnv = map[string]string{"A=B": "v"} }, "runtime_env"},
		{"runtime env value with NUL", func(k *KitConfig) { k.RuntimeEnv = map[string]string{"A": "top-secret-value\x00"} }, "runtime_env"},
		{"long runtime env value", func(k *KitConfig) { k.RuntimeEnv = map[string]string{"A": strings.Repeat("v", maxKitArg)} }, "runtime_env"},
		{"too many hooks", func(k *KitConfig) { k.Install = hooks(MaxKitHooks); k.Startup = hooks(1) }, "hooks"},
		{"hook with no kit", func(k *KitConfig) { k.Install[0].Kit = "" }, "no kit"},
		{"hook kit with control character", func(k *KitConfig) { k.Install[0].Kit = "a\nb" }, "kit"},
		{"long hook name", func(k *KitConfig) { k.Install[0].Name = strings.Repeat("n", maxKitText+1) }, "name"},
		{"hook with no command", func(k *KitConfig) { k.Install[0].Argv = nil }, "command"},
		{"hook with an empty program", func(k *KitConfig) { k.Startup[0].Argv = []string{"", "top-secret-value"} }, "command"},
		{"argument with NUL", func(k *KitConfig) { k.Install[0].Argv = []string{"/bin/sh", "top-secret-value\x00"} }, "argument 1"},
		{"too many arguments", func(k *KitConfig) { k.Install[0].Argv = make([]string, maxKitArgs+1); k.Install[0].Argv[0] = "a" }, "arguments"},
		{"hook user", func(k *KitConfig) { k.Install[0].User = "daemon" }, "user"},
		{"hook user root upper case", func(k *KitConfig) { k.Install[0].User = "Root" }, "user"},
		{"env item with no =", func(k *KitConfig) { k.Install[0].Env = []string{"top-secret-value"} }, "environment item 0"},
		{"env item with an empty name", func(k *KitConfig) { k.Install[0].Env = []string{"=top-secret-value"} }, "environment item 0"},
		{"env item with NUL", func(k *KitConfig) { k.Install[0].Env = []string{"A=top-secret-value\x00"} }, "environment item 0"},
		{"too many env items", func(k *KitConfig) { k.Install[0].Env = make([]string, maxKitEnv+1) }, "environment"},
		{"relative hook folder", func(k *KitConfig) { k.Install[0].Cwd = "opt" }, "folder"},
		{"unclean hook folder", func(k *KitConfig) { k.Install[0].Cwd = "/opt/../etc" }, "folder"},
		{"negative time limit", func(k *KitConfig) { k.Install[0].TimeoutSec = -1 }, "time limit"},
		{"long time limit", func(k *KitConfig) { k.Install[0].TimeoutSec = 24*60*60 + 1 }, "time limit"},
		{"background install hook", func(k *KitConfig) { k.Install[0].Background = true }, "background"},
		{"too many files", func(k *KitConfig) { k.Files = files(MaxKitFiles + 1) }, "files"},
		{"relative file", func(k *KitConfig) { k.Files[0].Path = "home/agent/x" }, "path"},
		{"unclean file", func(k *KitConfig) { k.Files[0].Path = "/home/agent/../x" }, "path"},
		{"root file", func(k *KitConfig) { k.Files[0].Path = "/" }, "path"},
		{"file with a control character", func(k *KitConfig) { k.Files[0].Path = "/opt/a\nb" }, "path"},
		{"file in the kit folder", func(k *KitConfig) { k.Files = []KitFile{file(KitDir + "/cred")} }, KitDir},
		{"file on the kit folder", func(k *KitConfig) { k.Files = []KitFile{file(KitDir)} }, KitDir},
		{"file in the guest folder", func(k *KitConfig) { k.Files = []KitFile{file(GuestDir + "/agent")} }, GuestDir},
		{"file in proc", func(k *KitConfig) { k.Files = []KitFile{file("/proc/self/mem")} }, "/proc"},
		{"file on resolv.conf", func(k *KitConfig) { k.Files = []KitFile{file("/etc/resolv.conf")} }, "/etc/resolv.conf"},
		{"file in the SSH agent folder", func(k *KitConfig) { k.Files = []KitFile{file(SSHAgentSocketDir + "/x")} }, SSHAgentSocketDir},
		{"file in the review folder", func(k *KitConfig) { k.Files = []KitFile{file(ReviewDir + "/x")} }, ReviewDir},
		{"file over /run", func(k *KitConfig) { k.Files = []KitFile{file("/run")} }, "/run/sandpit"},
		{"file over /etc", func(k *KitConfig) { k.Files = []KitFile{file("/etc")} }, "/etc/resolv.conf"},
		{"large file", func(k *KitConfig) { k.Files[0].Content = make([]byte, MaxKitFileBytes+1) }, "content"},
		{"setuid file", func(k *KitConfig) { k.Files[0].Mode = 0o4755 }, "mode"},
		{"same file twice", func(k *KitConfig) { k.Files = []KitFile{file("/opt/a"), file("/opt/a")} }, "same path"},
		{"launch argument with NUL", func(k *KitConfig) { k.Launch = []string{"agent", "top-secret-value\x00"} }, "launch"},
		{"interactive argument with NUL", func(k *KitConfig) { k.Interactive = []string{"\x00"} }, "interactive"},
		{"launch with an empty command", func(k *KitConfig) { k.Launch = []string{"", "top-secret-value"} }, "launch"},
		{"seccomp", func(k *KitConfig) { k.Confine.Seccomp = "unconfined" }, "seccomp"},
		{"pidns", func(k *KitConfig) { k.Confine.PIDNS = "host" }, "pidns"},
		{"lower-case capability", func(k *KitConfig) { k.Confine.Caps = []string{"cap_sys_admin"} }, "caps[0]"},
		{"capability with no prefix", func(k *KitConfig) { k.Confine.Caps = []string{"SYS_ADMIN"} }, "caps[0]"},
		{"bare capability prefix", func(k *KitConfig) { k.Confine.Caps = []string{"CAP_"} }, "caps[0]"},
		{"long capability", func(k *KitConfig) { k.Confine.Caps = []string{"CAP_" + strings.Repeat("A", maxKitCap)} }, "caps[0]"},
		{"too many capabilities", func(k *KitConfig) {
			k.Confine.Caps = make([]string, maxKitConfineItems+1)
		}, "caps"},
		{"device out of /dev", func(k *KitConfig) { k.Confine.Devices = []string{"/etc/passwd"} }, "devices[0]"},
		{"relative device", func(k *KitConfig) { k.Confine.Devices = []string{"dev/fuse"} }, "devices[0]"},
		{"device /dev/../etc", func(k *KitConfig) { k.Confine.Devices = []string{"/dev/../etc/passwd"} }, "devices[0]"},
		{"too many devices", func(k *KitConfig) { k.Confine.Devices = make([]string, maxKitConfineItems+1) }, "devices"},
		{"bad context file", func(k *KitConfig) { k.Context[0].Path = "/etc/passwd" }, "context file 0"},
		{"context TOML with no table", func(k *KitConfig) { k.Context[0].Under = "" }, "context file 0"},
		{"same context file twice", func(k *KitConfig) { k.Context = append(k.Context, k.Context[0]) }, "same path"},
		{"too many context files", func(k *KitConfig) { k.Context = make([]AgentFile, MaxKitFiles+1) }, "context files"},
		{"skill with no name", func(k *KitConfig) { k.Skills[0].Name = "" }, "skill 0"},
		{"skill name with a slash", func(k *KitConfig) { k.Skills[0].Name = "a/b" }, "skill 0"},
		{"skill name dot dot", func(k *KitConfig) { k.Skills[0].Name = ".." }, "skill 0"},
		{"relative skill source", func(k *KitConfig) { k.Skills[0].Source = "skills" }, "source"},
		{"relative skill target", func(k *KitConfig) { k.Skills[0].Target = "skills" }, "target"},
		{"skill target in the guest folder", func(k *KitConfig) { k.Skills[0].Target = GuestDir + "/skills" }, GuestDir},
		{"skill target over /run", func(k *KitConfig) { k.Skills[0].Target = "/run" }, "/run/sandpit"},
		{"skill source in the kit folder", func(k *KitConfig) { k.Skills[0].Source = KitDir + "/cred" }, KitDir},
		{"same skill target twice", func(k *KitConfig) { k.Skills = append(k.Skills, k.Skills[0]) }, "same target"},
		{"too many skills", func(k *KitConfig) { k.Skills = make([]KitSkillMount, MaxKitFiles+1) }, "skill folders"},
		{"negative open-url budget", func(k *KitConfig) { k.OpenURL.Budget = -1 }, "budget"},
		{"engine with no time limit", func(k *KitConfig) { k.Dockerd = &KitDockerd{AutoStart: true} }, "dockerd.wait_sec"},
		{"negative engine time limit", func(k *KitConfig) { k.Dockerd = &KitDockerd{AutoStart: true, WaitSec: -1} }, "dockerd.wait_sec"},
		{"long engine time limit", func(k *KitConfig) { k.Dockerd = &KitDockerd{AutoStart: true, WaitSec: MaxKitDockerdWait + 1} }, "dockerd.wait_sec"},
		{"engine time limit without autoStart", func(k *KitConfig) { k.Dockerd = &KitDockerd{WaitSec: 5} }, "dockerd.auto_start"},
		{"Git identity with no name", func(k *KitConfig) { k.GitIdentity = &KitGitIdentity{Email: "top-secret-value"} }, "Git identity name"},
		{"Git identity with no email", func(k *KitConfig) { k.GitIdentity = &KitGitIdentity{Name: "top-secret-value"} }, "Git identity email"},
		{"Git identity with a new line", func(k *KitConfig) {
			k.GitIdentity = &KitGitIdentity{Name: "top-secret-value\n[core]", Email: "a@b"}
		}, "Git identity name"},
		{"Git identity with a C1 control", func(k *KitConfig) { k.GitIdentity = &KitGitIdentity{Name: "A", Email: "a\u0085top-secret-value"} }, "Git identity email"},
		{"Git identity not UTF-8", func(k *KitConfig) { k.GitIdentity = &KitGitIdentity{Name: "top-secret-value\xff", Email: "a@b"} }, "Git identity name"},
		{"long Git identity", func(k *KitConfig) {
			k.GitIdentity = &KitGitIdentity{Name: "A", Email: "top-secret-value" + strings.Repeat("x", MaxKitGitText)}
		}, "Git identity email"},
		{"large JSON", func(k *KitConfig) {
			for i := range 9 {
				k.Files = append(k.Files, KitFile{Path: "/opt/big" + strings.Repeat("x", i), Content: make([]byte, MaxKitFileBytes)})
			}
		}, "as JSON"},
	} {
		k := validKitConfig()
		tc.mod(k)
		err := k.Validate()
		if err == nil {
			t.Errorf("%s: Validate took the config", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: the error does not tell %q: %v", tc.name, tc.want, err)
		}
		if strings.Contains(err.Error(), "top-secret-value") {
			t.Errorf("%s: the error quotes a secret value: %v", tc.name, err)
		}
	}
}

// PortReverse.Validate takes TCP and UDP ports and refuses a bad protocol
// or port 0.
func TestPortReverseValidate(t *testing.T) {
	for _, p := range []PortReverse{{ReverseTCP, 1}, {ReverseUDP, 65535}, {ReverseTCP, 3000}} {
		if err := p.Validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	for _, p := range []*PortReverse{nil, {"", 80}, {"TCP", 80}, {"sctp", 80}, {ReverseTCP, 0}} {
		if err := p.Validate(); err == nil {
			t.Errorf("Validate took %+v", p)
		}
	}
}

// CheckKitHookResults takes results that fit the request and refuses
// extra results, bad names and long output, with no guest data in the
// error.
func TestCheckKitHookResults(t *testing.T) {
	good := []KitHookResult{{Name: "a", Exit: 0}, {Name: "b", Exit: 1, Output: make([]byte, MaxKitHookOutput)}}
	if err := CheckKitHookResults(good, 2); err != nil {
		t.Errorf("good results: %v", err)
	}
	if err := CheckKitHookResults(nil, 0); err != nil {
		t.Errorf("no results: %v", err)
	}
	for _, tc := range []struct {
		name    string
		results []KitHookResult
		hooks   int
	}{
		{"extra result", good, 1},
		{"name with a control character", []KitHookResult{{Name: "top-secret-value\x1b[2J"}}, 1},
		{"name with bad UTF-8", []KitHookResult{{Name: "top-secret-value\xff"}}, 1},
		{"long name", []KitHookResult{{Name: strings.Repeat("n", maxKitText+1)}}, 1},
		{"long output", []KitHookResult{{Name: "a", Output: make([]byte, MaxKitHookOutput+1)}}, 1},
	} {
		err := CheckKitHookResults(tc.results, tc.hooks)
		if err == nil {
			t.Errorf("%s: CheckKitHookResults took the results", tc.name)
			continue
		}
		if strings.Contains(err.Error(), "top-secret-value") {
			t.Errorf("%s: the error quotes guest data: %v", tc.name, err)
		}
	}
}

// The new AgentFile fields go on the wire with their JSON names, and
// Validate checks them.
func TestAgentFileFormat(t *testing.T) {
	f := AgentFile{
		Path:        ".codex/config.toml",
		Merge:       map[string]json.RawMessage{"sandpit": json.RawMessage(`{"url":"u"}`)},
		Format:      AgentFileFormatTOMLTable,
		Under:       "mcp_servers",
		OwnedPrefix: "sandpit-",
	}
	roundTrip(t, f, `{"path":".codex/config.toml","merge":{"sandpit":{"url":"u"}},"format":"toml-table","under":"mcp_servers","owned_prefix":"sandpit-"}`)
	if err := f.Validate(); err != nil {
		t.Fatalf("a good TOML file: %v", err)
	}
	old := validAgentFile()
	if b := mustJSON(t, old); strings.Contains(b, "format") || strings.Contains(b, "under") || strings.Contains(b, "owned_prefix") {
		t.Errorf("an agent file with no new fields has them in JSON: %s", b)
	}
	for _, tc := range []struct {
		name string
		mod  func(f *AgentFile)
	}{
		{"JSON with under", func(f *AgentFile) { f.Format = AgentFileFormatJSON; f.Under = "mcpServers" }},
		{"JSON with no under", func(f *AgentFile) { f.Format = AgentFileFormatJSON; f.Under = "" }},
		{"no format and no under", func(f *AgentFile) { f.Format = ""; f.Under = "" }},
		{"longest under", func(f *AgentFile) { f.Under = strings.Repeat("u", maxAgentFileUnder) }},
		{"longest owned prefix", func(f *AgentFile) { f.OwnedPrefix = strings.Repeat("p", maxAgentFileOwnedPrefix) }},
	} {
		g := f
		tc.mod(&g)
		if err := g.Validate(); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	for _, tc := range []struct {
		name string
		mod  func(f *AgentFile)
	}{
		{"unknown format", func(f *AgentFile) { f.Format = "yaml" }},
		{"under with no format", func(f *AgentFile) { f.Format = "" }},
		{"TOML with no under", func(f *AgentFile) { f.Under = "" }},
		{"long under", func(f *AgentFile) { f.Under = strings.Repeat("u", maxAgentFileUnder+1) }},
		{"under with a control character", func(f *AgentFile) { f.Under = "a\nb" }},
		{"under with bad UTF-8", func(f *AgentFile) { f.Under = "a\xff" }},
		{"long owned prefix", func(f *AgentFile) { f.OwnedPrefix = strings.Repeat("p", maxAgentFileOwnedPrefix+1) }},
		{"owned prefix with a control character", func(f *AgentFile) { f.OwnedPrefix = "a\tb" }},
	} {
		g := f
		tc.mod(&g)
		if err := g.Validate(); err == nil {
			t.Errorf("%s: Validate took the file", tc.name)
		}
	}
}
