package editor

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// Limits of the files and of the values in them.
const (
	// MaxFile is the largest config or known_hosts file that the package
	// reads.
	MaxFile = 4 << 20
	// MaxEntries is the largest number of entries in the config file.
	MaxEntries = 4096
	// MaxPath is the longest path of a file or a program.
	MaxPath = 4096
	// MaxHostKey is the longest public host key, in the authorized_keys
	// form.
	MaxHostKey = 8 << 10
	// maxUser is the longest SSH user name.
	maxUser = 32
)

// Files are the SSH files of sandpit editor.
type Files struct {
	// Dir is the folder of the files.
	Dir string
	// Config is the SSH configuration file with one Host block for each
	// sandbox. The Include line in ~/.ssh/config names it.
	Config string
	// KnownHosts is the known_hosts file with the host keys of the
	// sandboxes.
	KnownHosts string
	// CLI is the absolute path of the sandpit program for RenderWildcards.
	// Empty: the program of an entry.
	CLI string
	// GOOS is the operating system of the ssh program. It selects the form
	// of the paths and of the ProxyCommand. Empty: runtime.GOOS.
	GOOS string
}

// DefaultFiles returns the SSH files in the folder p.EditorSSHDir().
func DefaultFiles(p paths.Paths) Files {
	dir := p.EditorSSHDir()
	return Files{Dir: dir, Config: filepath.Join(dir, "config"), KnownHosts: filepath.Join(dir, "known_hosts")}
}

func (f Files) goos() string {
	if f.GOOS != "" {
		return f.GOOS
	}
	return runtime.GOOS
}

// Entry is the SSH configuration of one sandbox.
type Entry struct {
	// Alias is the host alias of the sandbox (see Alias).
	Alias string
	// Sandbox is the name of the sandbox.
	Sandbox string
	// Host is the --host value of the daemon of the sandbox: "" for the
	// local daemon, else the name of a saved host or a host URL.
	Host string
	// User is the SSH user.
	User string
	// HostKey is the public host key of the sandbox, in the form
	// "ssh-ed25519 AAAA…".
	HostKey string
	// CLI is the absolute path of the sandpit program, for the
	// ProxyCommand.
	CLI string
}

// NewEntry makes the entry of a sandbox and checks it. host is "" or
// "local" for the local daemon. hostKey is the host key from the daemon
// (api.SSHEndpoint.HostKey); NewEntry keeps only the key type and the key,
// with no options and no comment.
func NewEntry(host, sandbox, user, hostKey, cli string) (Entry, error) {
	if host == LocalHost {
		host = ""
	}
	alias, err := Alias(host, sandbox)
	if err != nil {
		return Entry{}, err
	}
	key, err := normalHostKey(hostKey)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Alias: alias, Sandbox: sandbox, Host: host, User: user, HostKey: key, CLI: cli}
	if err := checkEntry(e, runtime.GOOS); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// same tells if e and o are the entries of the same sandbox of the same
// daemon.
func (e Entry) same(o Entry) bool { return e.Sandbox == o.Sandbox && e.Host == o.Host }

// normalHostKey parses a public key in the authorized_keys form and
// returns it again in that form, with no options and no comment. The error
// contains no part of the key.
func normalHostKey(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > MaxHostKey || strings.ContainsAny(s, "\r\n") {
		return "", errors.New("the host key of the sandbox is not valid")
	}
	k, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil || len(opts) > 0 || len(bytes.TrimSpace(rest)) > 0 {
		return "", errors.New("the host key of the sandbox is not valid")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), nil
}

// checkUser checks an SSH user name: 1 to 32 ASCII letters, digits, "_",
// "." and "-", and it does not start with "-" or ".".
func checkUser(u string) error {
	if u == "" || len(u) > maxUser || u[0] == '-' || u[0] == '.' {
		return errors.New("the SSH user of the sandbox is not valid: a user name has 1 to 32 letters, digits, \"_\", \".\" and \"-\"")
	}
	for i := 0; i < len(u); i++ {
		if c := u[i]; !isAlnum(c) && c != '_' && c != '.' && c != '-' {
			return errors.New("the SSH user of the sandbox is not valid: a user name has 1 to 32 letters, digits, \"_\", \".\" and \"-\"")
		}
	}
	return nil
}

// checkProgramPath checks the path of the sandpit program for the
// ProxyCommand. ssh gives the ProxyCommand to the shell of the user (sh,
// bash, zsh or fish), and to CreateProcess on Windows. In double quotes,
// these characters still have a meaning: " in all of them, and $ ` \ in a
// shell. The path must be absolute and must not have them or a control
// character.
func checkProgramPath(p, goos string) error {
	if p == "" || len(p) > MaxPath || !utf8.ValidString(p) || !isAbsPath(p, goos) {
		return errors.New("the path of the sandpit program must be an absolute path of at most 4096 bytes")
	}
	bad := "\""
	if goos != "windows" {
		bad = "\"$`\\"
	}
	if strings.ContainsFunc(p, isControl) || strings.ContainsAny(p, bad) {
		return fmt.Errorf("the path of the sandpit program %s has a character that the SSH configuration cannot hold (%s or a control character): install sandpit in another folder", quotePath(p), strings.Join(strings.Split(bad, ""), " "))
	}
	if goos == "windows" && strings.HasSuffix(p, `\`) {
		return errors.New("the path of the sandpit program must not end with \\")
	}
	return nil
}

// checkFilePath checks a path that goes into the SSH configuration as a
// file: UserKnownHostsFile or Include. ssh reads % tokens, ${ } variables
// and, for Include, the wildcards * ? [ in these paths, so the path must
// not have them, or " or a control character. On a system other than
// Windows, it must not have \ either.
func checkFilePath(p, goos string) error {
	if p == "" || len(p) > MaxPath || !utf8.ValidString(p) || !isAbsPath(p, goos) {
		return errors.New("the path of an SSH file of sandpit editor must be an absolute path of at most 4096 bytes")
	}
	bad := "\"%$*?["
	if goos != "windows" {
		bad += `\`
	}
	if strings.ContainsFunc(p, isControl) || strings.ContainsAny(p, bad) {
		return fmt.Errorf("the path %s has a character that the SSH configuration cannot hold (%s or a control character): set SANDPIT_CONFIG_DIR to another folder", quotePath(p), strings.Join(strings.Split(bad, ""), " "))
	}
	return nil
}

// isControl tells if r is a control character, a line or paragraph
// separator, or a bidi control.
func isControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '\u2028' || r == '\u2029' || r == utf8.RuneError ||
		(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') || r == '\u200e' || r == '\u200f' || r == '\u061c'
}

// quotePath quotes a path for an error text, with Go escapes for each
// character that is not printable.
func quotePath(p string) string {
	if len(p) > 200 {
		p = p[:200] + "…"
	}
	return fmt.Sprintf("%+q", p)
}

// sshPath returns the form of a file path in the SSH configuration: on
// Windows, with "/" in place of "\", because ssh reads "\\" as an escape.
func sshPath(p, goos string) string {
	if goos == "windows" {
		return strings.ReplaceAll(p, `\`, "/")
	}
	return p
}

// IncludePath returns the path of the config file in the form of the
// Include line, and checks it.
func (f Files) IncludePath() (string, error) {
	if err := checkFilePath(f.Config, f.goos()); err != nil {
		return "", err
	}
	return sshPath(f.Config, f.goos()), nil
}

// checkEntry checks each field of e for the SSH configuration of goos.
func checkEntry(e Entry, goos string) error {
	alias, err := Alias(e.Host, e.Sandbox)
	if err != nil {
		return err
	}
	if e.Host == LocalHost {
		return errors.New("an entry has the host \"\" for the local daemon, not \"local\"")
	}
	if e.Alias != alias {
		return errors.New("the alias of the entry does not match its sandbox and its host")
	}
	if err := checkUser(e.User); err != nil {
		return err
	}
	if key, err := normalHostKey(e.HostKey); err != nil {
		return err
	} else if key != e.HostKey {
		return errors.New("the host key of the entry is not in its normal form")
	}
	return checkProgramPath(e.CLI, goos)
}

// proxyQuote quotes a value of the ProxyCommand. ssh replaces "%%" with
// "%" in a ProxyCommand before it runs it, so each "%" is doubled.
func proxyQuote(s string) string {
	return `"` + strings.ReplaceAll(s, "%", "%%") + `"`
}

// ProxyCommand returns the ProxyCommand of e:
//
//	"CLI" --host "HOST" editor proxy SANDBOX
//
// HOST is "local" for the local daemon. The --host value is always there,
// so that the entry does not follow a later "sandpit host use".
func ProxyCommand(e Entry) string {
	host := e.Host
	if host == "" {
		host = LocalHost
	}
	return proxyQuote(e.CLI) + " --host " + proxyQuote(host) + " editor proxy " + e.Sandbox
}

// configHeader is the first part of the config file.
const configHeader = `# The SSH configuration of sandpit editor. It has one Host block for each
# sandbox. Sandpit replaces this file, so do not change it.
# To remove it, run: sandpit editor remove
`

// knownHostsHeader is the first part of the known_hosts file.
const knownHostsHeader = `# The host keys of the sandboxes for sandpit editor, from the daemon.
# Sandpit replaces this file, so do not change it.
`

// RenderConfig returns the config file for the entries, in the order of
// the entries. Each entry must be valid; the aliases must be different.
// The block of one sandbox is:
//
//	Host claude-my-app.sandpit
//	  User agent
//	  ProxyCommand "/usr/local/bin/sandpit" --host "local" editor proxy claude-my-app
//	  HostKeyAlias claude-my-app.sandpit
//	  UserKnownHostsFile "/home/me/.config/sandpit/ssh/known_hosts"
//	  StrictHostKeyChecking yes
//	  UpdateHostKeys no
//	  CheckHostIP no
//	  PubkeyAuthentication no
//	  PasswordAuthentication no
//	  KbdInteractiveAuthentication no
//	  GSSAPIAuthentication no
//	  IdentitiesOnly yes
//	  IdentityAgent none
//	  ForwardAgent no
//	  ForwardX11 no
//	  PermitLocalCommand no
//	  ServerAliveInterval 30
func RenderConfig(f Files, entries []Entry) ([]byte, error) {
	blocks, err := RenderBlocks(f, entries)
	if err != nil {
		return nil, err
	}
	return append([]byte(configHeader+"\n"), blocks...), nil
}

// RenderBlocks returns the Host blocks of RenderConfig with no header,
// with an empty line between two blocks. Use it to show the blocks for a
// manual set-up.
func RenderBlocks(f Files, entries []Entry) ([]byte, error) {
	goos := f.goos()
	if err := checkFilePath(f.KnownHosts, goos); err != nil {
		return nil, err
	}
	if len(entries) > MaxEntries {
		return nil, fmt.Errorf("more than %d sandboxes", MaxEntries)
	}
	known := sshPath(f.KnownHosts, goos)
	seen := map[string]bool{}
	var b bytes.Buffer
	for i, e := range entries {
		if err := checkEntry(e, goos); err != nil {
			return nil, err
		}
		if seen[e.Alias] {
			return nil, fmt.Errorf("two entries have the alias %s", e.Alias)
		}
		seen[e.Alias] = true
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "Host %s\n", e.Alias)
		fmt.Fprintf(&b, "  User %s\n", e.User)
		fmt.Fprintf(&b, "  ProxyCommand %s\n", ProxyCommand(e))
		fmt.Fprintf(&b, "  HostKeyAlias %s\n", e.Alias)
		fmt.Fprintf(&b, "  UserKnownHostsFile \"%s\"\n", known)
		for _, opt := range fixedOptions {
			fmt.Fprintf(&b, "  %s\n", opt)
		}
	}
	return b.Bytes(), nil
}

// wildcardUser is the SSH user of the blocks of RenderWildcards: the agent
// user of the templates. The block of a sandbox has the user of the sandbox.
const wildcardUser = "agent"

// RenderWildcards returns the Host blocks for the sandboxes that have no
// block of their own in entries: one block for each daemon of entries, and
// one for the local daemon. So ssh connects to a new sandbox before the user
// runs sandpit editor again. It returns nil on Windows, and when it knows no
// path of the sandpit program. The block of the local daemon is:
//
//	Host *.sandpit "!*'*"
//	  User agent
//	  ProxyCommand "/usr/local/bin/sandpit" --host "local" editor proxy --alias -- '%h'
//	  UserKnownHostsFile "/home/me/.config/sandpit/ssh/known_hosts"
//	  ...
//
// The other options are those of RenderBlocks. ssh takes the first value of
// each option, so these blocks must come after the blocks of the sandboxes.
// "sandpit editor proxy" writes the host key of the sandbox before ssh reads
// it.
//
// ssh gives the ProxyCommand to a shell, and puts the host name that it got
// in the place of %h. A host name can come from other people, for example
// from the URL of a Git submodule, and earlier versions of ssh take each
// character in it. In single quotes, only a single quote has a meaning for a
// shell, and the pattern !*'* excludes each name with one. The cmd.exe of
// Windows knows no single quotes.
func RenderWildcards(f Files, entries []Entry) ([]byte, error) {
	goos := f.goos()
	if goos == "windows" || len(entries) == 0 && f.CLI == "" {
		return nil, nil
	}
	if err := checkFilePath(f.KnownHosts, goos); err != nil {
		return nil, err
	}
	// The CLI of each daemon, and the daemons in the order of the blocks.
	// The local daemon is the last one, because its pattern takes all the
	// aliases.
	cli := map[string]string{}
	hosts := []string{}
	for _, e := range entries {
		if err := checkEntry(e, goos); err != nil {
			return nil, err
		}
		if cli[e.Host] == "" && e.Host != "" {
			hosts = append(hosts, e.Host)
		}
		cli[e.Host] = e.CLI
	}
	if f.CLI != "" {
		cli[""] = f.CLI
	} else if cli[""] == "" {
		cli[""] = entries[0].CLI
	}
	if err := checkProgramPath(cli[""], goos); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	for _, host := range append(hosts, "") {
		pattern, name := "*"+Suffix, host
		if host == "" {
			name = LocalHost
		} else {
			pattern = "*." + hostLabel(host) + "-" + shortHash("host", host) + Suffix
		}
		fmt.Fprintf(&b, "\nHost %s \"!*'*\"\n", pattern)
		fmt.Fprintf(&b, "  User %s\n", wildcardUser)
		fmt.Fprintf(&b, "  ProxyCommand %s --host %s editor proxy --alias -- '%%h'\n", proxyQuote(cli[host]), proxyQuote(name))
		fmt.Fprintf(&b, "  UserKnownHostsFile \"%s\"\n", f.KnownHosts)
		for _, opt := range fixedOptions {
			fmt.Fprintf(&b, "  %s\n", opt)
		}
	}
	return b.Bytes(), nil
}

// fixedOptions are the options of each Host block after
// UserKnownHostsFile. They make ssh check the pinned host key, offer no
// key or password, and forward no agent and no X11 display.
var fixedOptions = []string{
	"StrictHostKeyChecking yes",
	"UpdateHostKeys no",
	"CheckHostIP no",
	"PubkeyAuthentication no",
	"PasswordAuthentication no",
	"KbdInteractiveAuthentication no",
	"GSSAPIAuthentication no",
	"IdentitiesOnly yes",
	"IdentityAgent none",
	"ForwardAgent no",
	"ForwardX11 no",
	"PermitLocalCommand no",
	"ServerAliveInterval 30",
}

// ParseConfig reads the entries of a config file that RenderConfig wrote.
// The entries have no HostKey: the host keys are in the known_hosts file
// (see ParseKnownHosts). It skips a Host block that it cannot read, and a
// block whose alias does not match its sandbox and its host, so that the
// next write drops it. It fails for a file that is larger than MaxFile or
// that has more than MaxEntries blocks.
func ParseConfig(data []byte) ([]Entry, error) {
	if len(data) > MaxFile {
		return nil, fmt.Errorf("the SSH configuration of sandpit editor is larger than %d bytes", MaxFile)
	}
	var (
		out    []Entry
		cur    *Entry
		bad    bool
		blocks int
	)
	flush := func() {
		if cur != nil && !bad && cur.User != "" && cur.CLI != "" {
			if a, err := Alias(cur.Host, cur.Sandbox); err == nil && a == cur.Alias && checkUser(cur.User) == nil {
				out = append(out, *cur)
			}
		}
		cur, bad = nil, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || line[0] == '#' {
			continue
		}
		key, val, _ := strings.Cut(line, " ")
		val = strings.TrimSpace(val)
		switch strings.ToLower(key) {
		case "host":
			flush()
			if !strings.HasPrefix(val, "*") {
				blocks++ // not a block of RenderWildcards
			}
			if blocks > MaxEntries {
				return nil, fmt.Errorf("the SSH configuration of sandpit editor has more than %d sandboxes", MaxEntries)
			}
			cur = &Entry{Alias: val}
			bad = !ValidAlias(val)
		case "user":
			if cur != nil {
				cur.User = val
			}
		case "proxycommand":
			if cur == nil {
				continue
			}
			cli, host, sandbox, ok := parseProxyCommand(val)
			if !ok {
				bad = true
				continue
			}
			if host == LocalHost {
				host = ""
			}
			cur.CLI, cur.Host, cur.Sandbox = cli, host, sandbox
		case "hostkeyalias":
			if cur != nil && val != cur.Alias {
				bad = true
			}
		}
	}
	flush()
	return out, nil
}

// parseProxyCommand reads a ProxyCommand of ProxyCommand.
func parseProxyCommand(s string) (cli, host, sandbox string, ok bool) {
	var toks []string
	for s != "" {
		s = strings.TrimLeft(s, " ")
		if s == "" {
			break
		}
		if s[0] == '"' {
			end := strings.IndexByte(s[1:], '"')
			if end < 0 {
				return "", "", "", false
			}
			v := s[1 : end+1]
			if strings.Contains(strings.ReplaceAll(v, "%%", ""), "%") {
				return "", "", "", false
			}
			toks = append(toks, strings.ReplaceAll(v, "%%", "%"))
			s = s[end+2:]
			if s != "" && s[0] != ' ' {
				return "", "", "", false
			}
			continue
		}
		tok, rest, _ := strings.Cut(s, " ")
		if strings.ContainsAny(tok, `"%`) {
			return "", "", "", false
		}
		toks = append(toks, tok)
		s = rest
	}
	if len(toks) != 6 || toks[1] != "--host" || toks[3] != "editor" || toks[4] != "proxy" {
		return "", "", "", false
	}
	return toks[0], toks[2], toks[5], true
}

// RenderKnownHosts returns the known_hosts file of the entries: one line
// "ALIAS KEY" for each entry. ssh finds the key by the alias, because the
// config file sets HostKeyAlias.
func RenderKnownHosts(entries []Entry) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(knownHostsHeader)
	for _, e := range entries {
		if !ValidAlias(e.Alias) {
			return nil, errors.New("an entry has an alias that is not valid")
		}
		key, err := normalHostKey(e.HostKey)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "%s %s\n", e.Alias, key)
	}
	return b.Bytes(), nil
}

// ParseKnownHosts reads a known_hosts file of RenderKnownHosts and returns
// the host key of each alias. It skips the lines that it cannot read. It
// fails for a file that is larger than MaxFile.
func ParseKnownHosts(data []byte) (map[string]string, error) {
	if len(data) > MaxFile {
		return nil, fmt.Errorf("the known_hosts file of sandpit editor is larger than %d bytes", MaxFile)
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || line[0] == '#' {
			continue
		}
		alias, key, ok := strings.Cut(line, " ")
		if !ok || !ValidAlias(alias) {
			continue
		}
		if k, err := normalHostKey(key); err == nil && len(out) < MaxEntries {
			out[alias] = k
		}
	}
	return out, nil
}

// sortEntries sorts entries by alias.
func sortEntries(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Alias, b.Alias) })
}
