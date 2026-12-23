package editor

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// FuzzAlias checks Alias and FolderURI with any host, sandbox and folder:
// an alias has only a to z, 0 to 9, "." and "-", it is the same for the
// same input, two sandboxes of one daemon get different aliases, and the
// URI of FolderURI reads back with ParseFolderURI. ParseFolderURI also
// gets any text, and takes only a URI in the form of FolderURI.
func FuzzAlias(f *testing.F) {
	f.Add("", "claude-my-app", "Claude-My-App", "/home/agent/workspace")
	f.Add("prod", "box", "box2", "/a b/c")
	f.Add("ssh://me@build.example.com:2222/run/s.sock", "Box", "box", "/projets/été")
	f.Add("tcp://[fd00::1]:7443", "a.b-c", "a.b.c", "/")
	f.Add("unix:///run/user/1000/sandpit/sandpitd.sock", "x-1", "x-2", "/x/../y")
	f.Add("-o", "box", "BOX", "relative")
	f.Fuzz(func(t *testing.T, host, sandbox, other, folder string) {
		// ParseFolderURI takes any text: it takes only a URI that
		// FolderURI makes again in the same form.
		if a, p, err := ParseFolderURI(folder); err == nil {
			if again, err := FolderURI(a, p); err != nil || again != folder {
				t.Fatalf("ParseFolderURI(%q) = %q, %q, but FolderURI gives %q, %v", folder, a, p, again, err)
			}
		}
		alias, err := Alias(host, sandbox)
		if err != nil {
			return
		}
		if !ValidAlias(alias) {
			t.Fatalf("Alias(%q, %q) = %q: not a valid alias", host, sandbox, alias)
		}
		if again, _ := Alias(host, sandbox); again != alias {
			t.Fatalf("Alias is not the same: %q and %q", alias, again)
		}
		if IsLocal(host) && strings.ToLower(sandbox) == sandbox && alias != sandbox+Suffix {
			t.Fatalf("Alias(%q, %q) = %q", host, sandbox, alias)
		}
		if a2, err := Alias(host, other); err == nil && other != sandbox && a2 == alias {
			t.Fatalf("the sandboxes %q and %q of %q have the same alias %q", sandbox, other, host, alias)
		}
		uri, err := FolderURI(alias, folder)
		if err != nil {
			return
		}
		if strings.ContainsFunc(uri, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
			t.Fatalf("FolderURI = %q: it has a space, a control character or a character that is not ASCII", uri)
		}
		a, p, err := ParseFolderURI(uri)
		if err != nil || a != alias {
			t.Fatalf("ParseFolderURI(%q) = %q, %q, %v", uri, a, p, err)
		}
		if again, err := FolderURI(a, p); err != nil || again != uri {
			t.Fatalf("FolderURI(ParseFolderURI(%q)) = %q, %v", uri, again, err)
		}
	})
}

// FuzzIncludeEdit checks the edits of ~/.ssh/config: AddInclude only puts
// lines at the top, RemoveInclude only removes whole lines, and
// RemoveInclude undoes AddInclude, so the other bytes of the file stay.
func FuzzIncludeEdit(f *testing.F) {
	const p = "/home/me/.config/sandpit/ssh/config"
	f.Add([]byte("Host *\n  User me\n"), p)
	f.Add([]byte("Include \""+p+"\"\n"), p)
	f.Add([]byte("Host a\r\n  Include "+p+"\r\n"), p)
	f.Add([]byte(IncludeComment+"\nInclude "+p+"\n\nHost b\n"), p)
	f.Add([]byte("Include ~/.ssh/a '"+p+"' # x\n"), p)
	f.Add([]byte("\n\n"), "/home/o'brien/sandpit ssh/config")
	f.Add([]byte("include=\\\"x\\\" "), "/a#b")
	f.Fuzz(func(t *testing.T, data []byte, path string) {
		if checkFilePath(path, "linux") != nil || len(data) > 1<<16 {
			return
		}
		added := AddInclude(data, path)
		if !HasInclude(added, path) {
			t.Fatalf("HasInclude(AddInclude) = false:\n%q", added)
		}
		if !bytes.HasSuffix(added, data) {
			t.Fatalf("AddInclude changed the data:\n%q", added)
		}
		if HasInclude(data, path) && !bytes.Equal(added, data) {
			t.Fatal("AddInclude added a second line")
		}
		removed := RemoveInclude(data, path)
		// Each line of removed is a line of data, in the same order.
		in := strings.SplitAfter(string(data), "\n")
		j := 0
		for _, line := range strings.SplitAfter(string(removed), "\n") {
			if line == "" {
				continue
			}
			for j < len(in) && in[j] != line {
				j++
			}
			if j == len(in) {
				t.Fatalf("RemoveInclude changed a line: %q", line)
			}
			j++
		}
		for _, line := range strings.Split(string(removed), "\n") {
			if includeOnly(line, path) {
				t.Fatalf("RemoveInclude left the line %q", line)
			}
		}
		named := false
		for _, line := range strings.Split(string(data), "\n") {
			if kw, args := lineArgs(line); kw == "include" {
				for _, a := range args {
					named = named || namesPath(a, path)
				}
			}
		}
		if !named {
			if got := RemoveInclude(added, path); !bytes.Equal(got, data) {
				t.Fatalf("RemoveInclude(AddInclude(data)) = %q, want %q", got, data)
			}
		}
	})
}

// FuzzRenderConfig checks RenderConfig with any entry: the output reads
// back to exactly the entries, each line has no control character, the
// quotes of each line are complete for ssh, and the ProxyCommand runs
// sandpit with the sandbox as one argument. It also gives any data to
// ParseConfig and ParseKnownHosts, which must give only valid entries.
func FuzzRenderConfig(f *testing.F) {
	f.Add("", "claude-my-app", "agent", "/usr/local/bin/sandpit", []byte("k1"))
	f.Add("prod", "Box", "root", "/opt/My Tools/100%/sandpit", []byte("k2"))
	f.Add("ssh://me@host/x%2Fy.sock", "a.b", "a_b.c-d", "/a'b/#c/sandpit", []byte("k3"))
	f.Add("tcp://h:1", "box", "-x", "/a\"b", []byte("k4"))
	f.Add("local", "box", "agent", "/a\\b", []byte(""))
	f.Add("", "box", "agent", "/usr/bin/sandpit", []byte("Host box.sandpit\n  User agent\n  ProxyCommand \"/usr/bin/sandpit\" --host \"local\" editor proxy box\n  HostKeyAlias box.sandpit\nbox.sandpit ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMPehIaSXdQIBfnLCc7BUww0bhPbxUEWsn9KqMmkPpq7\n"))
	f.Fuzz(func(t *testing.T, host, sandbox, user, cli string, seed []byte) {
		// The parsers take any data: each entry that they give is valid.
		if got, err := ParseConfig(seed); err == nil {
			for _, e := range got {
				if a, err := Alias(e.Host, e.Sandbox); err != nil || a != e.Alias || !ValidAlias(e.Alias) || checkUser(e.User) != nil || e.CLI == "" || e.HostKey != "" {
					t.Fatalf("ParseConfig gave an entry that is not valid: %+v", e)
				}
			}
		}
		if keys, err := ParseKnownHosts(seed); err == nil {
			for a, k := range keys {
				if n, err := normalHostKey(k); !ValidAlias(a) || err != nil || n != k {
					t.Fatalf("ParseKnownHosts gave %q %q", a, k)
				}
			}
		}
		s := sha256.Sum256(seed)
		signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(s[:]))
		if err != nil {
			t.Fatal(err)
		}
		key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		if host == LocalHost {
			host = ""
		}
		alias, err := Alias(host, sandbox)
		if err != nil {
			return
		}
		e := Entry{Alias: alias, Sandbox: sandbox, Host: host, User: user, HostKey: key, CLI: cli}
		entries := []Entry{e}
		if alias != "zz-local.sandpit" {
			entries = append(entries, Entry{Alias: "zz-local.sandpit", Sandbox: "zz-local", User: "agent", HostKey: key, CLI: "/usr/bin/sandpit"})
		}
		files := testFiles()
		cfg, err := RenderConfig(files, entries)
		if err != nil {
			return
		}
		got, err := ParseConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(entries) {
			t.Fatalf("ParseConfig gave %d entries, want %d:\n%s", len(got), len(entries), cfg)
		}
		for i := range got {
			want := entries[i]
			want.HostKey = ""
			if got[i] != want {
				t.Fatalf("entry %d = %+v, want %+v", i, got[i], want)
			}
		}
		kh, err := RenderKnownHosts(entries)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := ParseKnownHosts(kh)
		if err != nil || keys[alias] != key {
			t.Fatalf("ParseKnownHosts = %v, %v", keys, err)
		}
		var block *Entry
		for _, line := range strings.Split(string(cfg), "\n") {
			if strings.ContainsFunc(line, isControl) {
				t.Fatalf("a line has a control character: %q", line)
			}
			if quotesOpen(line) {
				t.Fatalf("a line has a quote that does not end: %q", line)
			}
			kw, args := lineArgs(line)
			if kw == "host" {
				block = nil
				for i := range entries {
					if len(args) == 1 && entries[i].Alias == args[0] {
						block = &entries[i]
					}
				}
				if block == nil {
					t.Fatalf("Host line %q names no entry", line)
				}
			}
			if kw == "proxycommand" {
				if block == nil {
					t.Fatalf("ProxyCommand %q is not in a Host block", line)
				}
				wantHost := block.Host
				if wantHost == "" {
					wantHost = LocalHost
				}
				// ssh turns %% into % before it runs the command.
				unescape := func(s string) string { return strings.ReplaceAll(s, "%%", "%") }
				if len(args) != 6 || unescape(args[0]) != block.CLI || unescape(args[2]) != wantHost || args[5] != block.Sandbox || args[3] != "editor" || args[4] != "proxy" {
					t.Fatalf("ProxyCommand %q gives the arguments %q", line, args)
				}
				if strings.Contains(strings.ReplaceAll(line, "%%", ""), "%") {
					t.Fatalf("ProxyCommand %q has a %% token", line)
				}
			}
		}
	})
}

// quotesOpen tells if a line of an SSH configuration has a quote that does
// not end, which ssh refuses (argv_split).
func quotesOpen(s string) bool {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"' || s[i+1] == '\\' || (quote == 0 && s[i+1] == ' ')):
			i++
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote != 0 && c == quote:
			quote = 0
		}
	}
	return quote != 0
}
