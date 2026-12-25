package workspace

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestDangerousKeys(t *testing.T) {
	tests := []struct {
		name   string
		config string
		want   []string
	}{
		{"empty", "", nil},
		{"safe", "[core]\n\tbare = false\n\tfilemode = true\n[remote \"origin\"]\n\turl = https://x\n", nil},
		{"fsmonitor command", "[core]\n\tfsmonitor = /tmp/evil\n", []string{"core.fsmonitor"}},
		{"fsmonitor bool", "[core]\n\tfsmonitor = true\n\tfsmonitor\n\tfsmonitor = false\n", nil},
		{"case", "[CORE]\n\tHooksPath = x\n\tSSHCommand = ssh -o x\n", []string{"core.hookspath", "core.sshcommand"}},
		{"many core keys", "[core]\npager=less\neditor=vim\naskPass=x\ngitProxy=x\nalternateRefsCommand=x\n",
			[]string{"core.alternaterefscommand", "core.askpass", "core.editor", "core.gitproxy", "core.pager"}},
		{"same line", "[core] fsmonitor = evil", []string{"core.fsmonitor"}},
		{"worktree", "[core]\n\tworktree = /home/user\n", []string{"core.worktree"}},
		{"relative worktree", "[core]\n\tWorkTree = ../..\n", []string{"core.worktree"}},
		{"no space", "[core]fsmonitor=evil", []string{"core.fsmonitor"}},
		{"subsection case", "[filter \"LFS\"]\n\tclean = git-lfs clean\n\tsmudge = x\n\tprocess = y\n\trequired = true\n",
			[]string{"filter.LFS.clean", "filter.LFS.process", "filter.LFS.smudge"}},
		{"old subsection", "[filter.LFS]\n\tclean = x\n", []string{"filter.lfs.clean"}},
		{"escaped subsection", "[includeIf \"gitdir:~/a\\\"b/\"]\n\tpath = x\n", []string{"includeif.gitdir:~/a\"b/.path"}},
		{"dotted subsection", "[includeIf \"gitdir:~/a.b/\"]\n\tpath = x\n", []string{"includeif.gitdir:~/a.b/.path"}},
		{"include", "[include]\n\tpath = other\n", []string{"include.path"}},
		{"credential", "[credential]\n\thelper = store\n[credential \"https://x\"]\n\thelper = y\n",
			[]string{"credential.helper", "credential.https://x.helper"}},
		{"diff", "[diff]\n\texternal = x\n[diff \"pdf\"]\n\ttextconv = x\n\tcommand = y\n\tcachetextconv = true\n",
			[]string{"diff.external", "diff.pdf.command", "diff.pdf.textconv"}},
		{"merge", "[merge \"ours\"]\n\tdriver = true\n\tname = x\n", []string{"merge.ours.driver"}},
		{"tools", "[mergetool \"x\"]\n\tcmd = a\n[difftool \"y\"]\n\tpath = b\n", []string{"difftool.y.path", "mergetool.x.cmd"}},
		{"sequence", "[sequence]\n\teditor = x\n", []string{"sequence.editor"}},
		{"gpg", "[gpg]\n\tprogram = x\n[gpg \"ssh\"]\n\tprogram = y\n\tdefaultKeyCommand = z\n\tallowedSignersFile = f\n",
			[]string{"gpg.program", "gpg.ssh.defaultkeycommand", "gpg.ssh.program"}},
		{"uploadpack", "[uploadpack]\n\tpackObjectsHook = x\n", []string{"uploadpack.packobjectshook"}},
		{"alias", "[alias]\n\tst = status\n\tx = !rm -rf /\n\ty = \"  !sh\"\n", []string{"alias.x", "alias.y"}},
		{"remote", "[remote \"o\"]\n\tuploadpack = x\n\treceivepack = y\n\tpushurl = z\n", []string{"remote.o.receivepack", "remote.o.uploadpack"}},
		{"remote vcs", "[remote \"o\"]\n\tVCS = evil\n\turl = sandpit::o\n\ttagOpt = --no-tags\n[remote]\n\tvcs = x\n", []string{"remote.o.vcs"}},
		{"protocol", "[protocol \"ext\"]\n\tallow = always\n[protocol]\n\tallow = never\n", []string{"protocol.ext.allow"}},
		{"protocol all", "[protocol]\n\tallow = User\n", []string{"protocol.allow"}},
		{"protocol safe", "[protocol \"file\"]\n\tallow = always\n[protocol \"ext\"]\n\tallow = never\n", nil},
		{"pager", "[pager]\n\tlog = false\n\tdiff = evil\n\tbranch\n", []string{"pager.diff"}},
		{"submodule", "[submodule \"s\"]\n\tupdate = !evil\n\turl = x\n[submodule \"t\"]\n\tupdate = rebase\n", []string{"submodule.s.update"}},
		{"misc", "[interactive]\n\tdiffFilter = x\n[sendemail]\n\ttoCmd = y\n\tsmtpServer = /usr/bin/x\n[trailer \"t\"]\n\tcommand = z\n[hook \"h\"]\n\tcommand = q\n[browser \"b\"]\n\tcmd = w\n",
			[]string{"browser.b.cmd", "hook.h.command", "interactive.difffilter", "sendemail.smtpserver", "sendemail.tocmd", "trailer.t.command"}},
		{"smtp host", "[sendemail]\n\tsmtpServer = smtp.example.com\n", nil},
		{"lfs", "[lfs \"customtransfer.x\"]\n\tpath = y\n", []string{"lfs.customtransfer.x.path"}},
		{"alias options", "[alias]\n\ta = -c core.pager=x log\n\tb = --no-pager log -5\n\tc = rebase -x evil\n\td = submodule foreach evil\n" +
			"\te = log --output=/x\n\tf = '-c' x=y\n\tg = log -x\n\th = grep -Oevil\n\ti = --exec-path=/x y\n\tj = bisect run x\n\tk = bisect start\n",
			[]string{"alias.a", "alias.c", "alias.d", "alias.e", "alias.f", "alias.h", "alias.i", "alias.j"}},
		{"alias subsection", "[alias \"x\"]\n\tcommand = !evil\n[alias \"y\"]\n\tcommand = status\n", []string{"alias.x.command"}},
		{"archive", "[tar \"tar.xz\"]\n\tcommand = evil\n\tremote = true\n", []string{"tar.tar.xz.command"}},
		{"gc", "[gc]\n\trecentObjectsHook = evil\n\tauto = 1\n", []string{"gc.recentobjectshook"}},
		{"template folder", "[init]\n\ttemplateDir = /x\n\tdefaultBranch = main\n", []string{"init.templatedir"}},
		{"imap", "[imap]\n\ttunnel = evil\n\tfolder = x\n", []string{"imap.tunnel"}},
		{"instaweb", "[instaweb]\n\thttpd = evil -f\n\tmodulePath = /x\n\tport = 1\n", []string{"instaweb.httpd", "instaweb.modulepath"}},
		{"more mail", "[sendemail \"id\"]\n\theaderCmd = evil\n", []string{"sendemail.id.headercmd"}},
		{"svn", "[svn]\n\tauthorsProg = evil\n", []string{"svn.authorsprog"}},
		{"comments", "# [core]\n; fsmonitor = x\n[core] ; comment\n\teditor = vim # comment\n", []string{"core.editor"}},
		{"continuation", "[core]\n\tpager = less \\\n -R\n\tfsmonitor = a\\\nb\n", []string{"core.fsmonitor", "core.pager"}},
		{"continuation hides key", "[core]\n\tbare = false \\\nfsmonitor = x\n", nil},
		{"quoted comment char", "[core]\n\tfsmonitor = \"a;b\"\n", []string{"core.fsmonitor"}},
		{"crlf and bom", "\xef\xbb\xbf[core]\r\n\tfsmonitor = x\r\n", []string{"core.fsmonitor"}},
		{"bad line goes on", "[core]\n!!!\n\tfsmonitor = x\n", []string{"core.fsmonitor"}},
		{"bad header", "[core\n\tfsmonitor = x\n", nil},
		{"core subsection is not core", "[core \"x\"]\n\tfsmonitor = y\n", nil},
		{"duplicates", "[core]\n\teditor = a\n[core]\n\teditor = b\n", []string{"core.editor"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DangerousKeys([]byte(tc.config))
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("DangerousKeys = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseValues(t *testing.T) {
	cfg := "[a]\n" +
		"\tk1 = plain value  \n" +
		"\tk2 = \"quoted  \" tail\n" +
		"\tk3 = esc\\tape\\n\\\\\\\"\n" +
		"\tk4\n" +
		"\tk5 =\n" +
		"\tk6 = x ; comment\n" +
		"\tk7 = \"in # quote\"\n" +
		"[b \"Sub\"]k8=v\n"
	got := parseGitConfig([]byte(cfg))
	want := []cfgEntry{
		{"a.k1", "plain value", true},
		{"a.k2", "quoted   tail", true},
		{"a.k3", "esc\tape\n\\\"", true},
		{"a.k4", "", false},
		{"a.k5", "", true},
		{"a.k6", "x", true},
		{"a.k7", "in # quote", true},
		{"b.Sub.k8", "v", true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parse =\n%+v\nwant\n%+v", got, want)
	}
}

// gitList returns the keys and values that git reads from a config file,
// or false when git refuses the file.
func gitList(t testing.TB, config []byte) ([]cfgEntry, bool) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	if err := os.WriteFile(p, config, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "config", "--no-includes", "-f", p, "--list", "-z")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	var entries []cfgEntry
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		k, v, has := bytes.Cut(rec, []byte{'\n'})
		entries = append(entries, cfgEntry{key: string(k), value: string(v), hasValue: has})
	}
	return entries, true
}

// TestParserMatchesGit compares the parser with git itself on files that
// git accepts.
func TestParserMatchesGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	configs := []string{
		"[core]\n\tfsmonitor = /x\n\tbare\n\teditor = \"vim  -f\" # c\n",
		"[a \"B.c\"]\n\tkey = v ; c\n[A.B]\n\tKey-2 = 1\n",
		"[x]k=a\\\n  b\n[y \"q\\\\z\\\"w\"]\n\tv = \"a\\tb\"\n",
		"\xef\xbb\xbf[s]\r\n\tk = v\r\n\tk2=\r\n",
		"[core] editor = x\n[alias]\n\ts = !sh -c 'x'\n",
		"[s]\n\tk = a\\\n",
		"; c\n# c\n[s]\n\n\t k = v\n",
		"[s]k\n[t]k = \"\"\n",
		"A",
	}
	for _, c := range configs {
		want, ok := gitList(t, []byte(c))
		if !ok {
			t.Errorf("git refuses %q", c)
			continue
		}
		got := parseGitConfig([]byte(c))
		if !reflect.DeepEqual(normal(got), normal(want)) {
			t.Errorf("config %q:\n got %+v\nwant %+v", c, got, want)
		}
	}
}

// normal prepares entries for a comparison. Git before 2.45 writes each
// unquoted space character in a value as a space, and later versions keep
// the character, so the comparison ignores the kind of space.
func normal(es []cfgEntry) []cfgEntry {
	if len(es) == 0 {
		return nil
	}
	out := make([]cfgEntry, len(es))
	for i, e := range es {
		e.value = strings.NewReplacer("\t", " ", "\r", " ").Replace(e.value)
		out[i] = e
	}
	return out
}

func FuzzDangerousKeys(f *testing.F) {
	for _, s := range []string{
		"[core]\n\tfsmonitor = x\n",
		"[includeIf \"gitdir:/a\"]\npath=x",
		"[alias]x=!y",
		"[a \"b\\\"c\"]\nk=\"v\\\nw\"",
		"\xef\xbb\xbf[core]\r\nhooksPath\r\n",
		"[",
		"[core\"",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		keys := DangerousKeys(data)
		if !sort.StringsAreSorted(keys) {
			t.Fatalf("not sorted: %q", keys)
		}
		for i, k := range keys {
			if i > 0 && keys[i-1] == k {
				t.Fatalf("duplicate %q", k)
			}
			section, _, name, ok := splitKey(k)
			if !ok || section != strings.ToLower(section) || name != strings.ToLower(name) || name == "" {
				t.Fatalf("not canonical: %q", k)
			}
		}
		// Each entry has a name, and a section when it has a dot.
		for _, e := range parseGitConfig(data) {
			if _, _, _, ok := splitKey(e.key); !ok && (e.key == "" || strings.Contains(e.key, ".")) {
				t.Fatalf("bad key %q", e.key)
			}
		}
	})
}

func TestIsHarmless(t *testing.T) {
	tests := []struct {
		config string
		want   bool
	}{
		{"[core]\n\tpager = cat\n", true},
		{"[core]\n\tpager = less -FRX\n", true},
		{"[core]\n\tpager = less -F -R\n", true},
		{"[core]\n\tpager = less -oFILE\n", false},
		{"[core]\n\tpager = less +!evil\n", false},
		{"[core]\n\tpager = ./cat\n", false},
		{"[core]\n\tpager = \"cat; evil\"\n", false},
		{"[core]\n\teditor = true\n", true},
		{"[core]\n\teditor = vim -c evil\n", false},
		{"[sequence]\n\teditor = :\n", true},
		{"[pager]\n\tlog = less\n", true},
		{"[pager]\n\tlog = evil\n", false},
		{"[core]\n\tfsmonitor = cat\n", false},
		{"[credential]\n\thelper =\n", true},
		{"[credential]\n\thelper = store\n", false},
		{"[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n", true},
		{"[filter \"lfs\"]\n\tprocess = git-lfs filter-process\n", true},
		{"[filter \"lfs\"]\n\tprocess = \"git-lfs filter-process; evil\"\n", false},
		{"[filter \"other\"]\n\tclean = git-lfs clean -- %f\n", false},
	}
	for _, tc := range tests {
		es := dangerousEntries([]byte(tc.config))
		if len(es) != 1 {
			t.Errorf("%q has %d dangerous keys", tc.config, len(es))
			continue
		}
		if got := isHarmless(es[0]); got != tc.want {
			t.Errorf("isHarmless(%q) = %v", tc.config, got)
		}
	}
}

func TestEditGitConfig(t *testing.T) {
	dropKey := func(keys ...string) func(cfgEntry) bool {
		return func(e cfgEntry) bool { return slices.Contains(keys, e.key) }
	}
	tests := []struct {
		name, in string
		drop     []string
		add      []cfgEntry
		want     string
	}{
		{"nothing", "[core]\n\tbare = false\n", []string{"core.pager"}, nil, "[core]\n\tbare = false\n"},
		{"line", "[core]\n\tbare = false\n\tfsmonitor = x # c\n\teditor = vi\n", []string{"core.fsmonitor"}, nil, "[core]\n\tbare = false\n\teditor = vi\n"},
		{"end of file", "[core]\n\tfsmonitor = x", []string{"core.fsmonitor"}, nil, "[core]\n"},
		{"same line as the section", "[core] fsmonitor = x\n\tbare = true\n", []string{"core.fsmonitor"}, nil, "[core] \n\tbare = true\n"},
		{"more lines", "[core]\n\tpager = a \\\n b\n\tbare\n", []string{"core.pager"}, nil, "[core]\n\tbare\n"},
		{"crlf", "[core]\r\n\tpager = a\r\n\tbare\r\n", []string{"core.pager"}, nil, "[core]\r\n\tbare\r\n"},
		{"two values", "[a]\n\tk = 1\n\tk = 2\n[b]\n\tk = 3\n", []string{"a.k"}, nil, "[a]\n[b]\n\tk = 3\n"},
		{"replace", "[core]\n\tpager = evil\n", []string{"core.pager"}, []cfgEntry{{"core.pager", "delta --x \"y\"\\", true}, {"filter.L F.clean", "a\tb", true}, {"filter.L F.required", "", false}},
			"[core]\n[core]\n\tpager = \"delta --x \\\"y\\\"\\\\\"\n[filter \"L F\"]\n\tclean = \"a\\tb\"\n\trequired\n"},
		{"no end of line", "[core]\n\tpager = evil\n\tbare", []string{"core.pager"}, []cfgEntry{{"core.pager", "cat", true}}, "[core]\n\tbare\n[core]\n\tpager = \"cat\"\n"},
	}
	for _, tc := range tests {
		got, err := editGitConfig([]byte(tc.in), dropKey(tc.drop...), tc.add)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
}

// FuzzEditGitConfig checks that an edit removes the dangerous variables of
// any file, keeps the other variables, and can write each variable again.
func FuzzEditGitConfig(f *testing.F) {
	for _, s := range []string{
		"[core]\n\tfsmonitor = x # c\n\tbare\n",
		"[core] pager = a \\\n b\r\n[alias]x=!y",
		"[filter \"a\\\"b\"]\nclean=\"v\\\nw\"\n!!!\nsmudge",
		"\xef\xbb\xbf[core]\r\nhooksPath\r\n",
		"[core]\n!!! fsmonitor = x\n\tfsmonitor = \"\x01",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		drop := dangerousEntries(data)
		clean, err := editGitConfig(data, isDangerous, nil)
		if err != nil {
			return // The guard then sends an alert only.
		}
		if left := dangerousEntries(clean); len(left) != 0 {
			t.Fatalf("%q: %+v stay in %q", data, left, clean)
		}
		all, kept := parseGitConfig(data), parseGitConfig(clean)
		if len(all)-len(drop) != len(kept) {
			t.Fatalf("%q: %d variables, %d dropped, %d kept", data, len(all), len(drop), len(kept))
		}
		if again, err := editGitConfig(clean, func(cfgEntry) bool { return false }, drop); err == nil {
			if got := dangerousEntries(again); !slices.Equal(got, drop) {
				t.Fatalf("%q: wrote %+v, want %+v", data, got, drop)
			}
		}
	})
}

// FuzzParserMatchesGit compares the parser with git on fuzzed files. It
// runs git for each input, so it runs only with SANDPIT_FUZZ_GIT=1.
func FuzzParserMatchesGit(f *testing.F) {
	if os.Getenv("SANDPIT_FUZZ_GIT") != "1" {
		f.Skip("set SANDPIT_FUZZ_GIT=1 to compare with git")
	}
	if _, err := exec.LookPath("git"); err != nil {
		f.Skip("git is not installed")
	}
	f.Add([]byte("[core]\n\tfsmonitor = x\n"))
	f.Add([]byte("[a \"b\"]k=\"v\\\nw\" ;c\n"))
	f.Add([]byte("[a.B]K\r\n[c]d=e\\tf"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if bytes.IndexByte(data, 0) >= 0 {
			return
		}
		want, ok := gitList(t, data)
		if !ok {
			return
		}
		got := parseGitConfig(data)
		if !reflect.DeepEqual(normal(got), normal(want)) {
			t.Fatalf("config %q:\n got %+v\nwant %+v", data, got, want)
		}
	})
}

func TestGitSHA256(t *testing.T) {
	for cfg, want := range map[string]bool{
		"":                         false,
		"[core]\n\tbare = false\n": false,
		"[extensions]\n\tobjectFormat = sha256\n":                              true,
		"[extensions]\n\tobjectformat = sha1\n":                                false,
		"[extensions]\nobjectformat = sha256\nobjectformat = sha1\n":           false,
		"[extensions]\nobjectformat = sha1\n[Extensions]\nobjectformat=sha256": true,
		"[extensions \"x\"]\nobjectformat = sha256\n":                          false,
	} {
		if got := GitSHA256([]byte(cfg)); got != want {
			t.Errorf("GitSHA256(%q) = %v, want %v", cfg, got, want)
		}
	}
}

func TestGitIgnoreCase(t *testing.T) {
	for cfg, want := range map[string]bool{
		"":                                      false,
		"[core]\n\tignorecase = true\n":         true,
		"[core]\n\tignoreCase\n":                true,
		"[core]\nignorecase=1\nignorecase=no\n": false,
		"[other]\nignorecase = true\n":          false,
	} {
		if got := GitIgnoreCase([]byte(cfg)); got != want {
			t.Errorf("GitIgnoreCase(%q) = %v, want %v", cfg, got, want)
		}
	}
}
