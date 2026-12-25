// Package scrub removes secrets and private data from texts that leave this
// computer, for example the files of "sandpit doctor --bundle".
//
// It works on two levels. A Scrubber replaces the values that the caller
// knows: the secrets, the user, the host and the folders. It also replaces
// each text that looks like a secret: the known forms of API keys and
// tokens, private keys, the headers and the fields that hold credentials,
// and the private parts of a URL. No list of forms is complete, so tell the
// user to look at the result before they share it.
package scrub

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Hidden replaces a secret, and a part of a text that can hold one.
const Hidden = "[hidden]"

// minSecret is the shortest secret value that a Scrubber looks for. A
// shorter value would match normal words.
const minSecret = 6

// minWord is the shortest name of a user, a host or a sandbox that a
// Scrubber replaces.
const minWord = 3

// Options are the private values that the caller knows. A folder can be a path
// of Windows or of Unix on each system, because the daemon can run on another
// computer than the CLI.
type Options struct {
	// Secrets are secret values. The Scrubber also looks for their JSON, URL
	// and base64 forms.
	Secrets []string
	// User, UserName and Host are the login name and the full name of the
	// user, and the name of the computer.
	User     string
	UserName string
	Host     string
	// Home is the home folder. A path below it keeps only the names of
	// hidden folders, for example ~/.config.
	Home string
	// Folders are other folders, with the text that replaces each one, for
	// example the data folder and "<data>". What comes after the folder in a
	// path stays.
	Folders map[string]string
	// Private are folders with a private name, for example a workspace. The
	// text of the map replaces the path and all that comes after it.
	Private map[string]string
	// Names are private names, for example of sandboxes, with the text that
	// replaces each one.
	Names map[string]string
}

// Scrubber removes private data from texts. It is safe for concurrent use.
type Scrubber struct {
	secrets *strings.Replacer
	private []folder
	folders []folder
	home    []folder
	names   []word
}

type folder struct {
	path, text string
	// re finds the forms of a path of Windows. It is nil for other paths.
	re *regexp.Regexp
}

type word struct{ old, text string }

// New makes a Scrubber.
func New(o Options) *Scrubber {
	s := &Scrubber{private: sortFolders(o.Private), folders: sortFolders(o.Folders), home: sortFolders(map[string]string{o.Home: "~"})}
	var pairs []string
	seen := map[string]bool{}
	for _, v := range o.Secrets {
		v = strings.TrimSpace(v)
		if len(v) < minSecret {
			continue
		}
		for _, f := range forms(v) {
			if !seen[f] {
				seen[f] = true
				pairs = append(pairs, f)
			}
		}
	}
	// The longest form first: a secret can hold another one.
	slices.SortFunc(pairs, func(a, b string) int { return len(b) - len(a) })
	var args []string
	for _, p := range pairs {
		args = append(args, p, Hidden)
	}
	s.secrets = strings.NewReplacer(args...)
	for old, text := range o.Names {
		s.names = append(s.names, word{old, text})
	}
	s.names = append(s.names, word{o.UserName, "[user]"}, word{o.User, "[user]"}, word{o.Host, "[host]"})
	for i := range s.names {
		s.names[i].old = asciiLower(s.names[i].old)
	}
	s.names = slices.DeleteFunc(s.names, func(w word) bool { return len(w.old) < minWord || commonWords[w.old] })
	slices.SortStableFunc(s.names, func(a, b word) int { return len(b.old) - len(a.old) })
	return s
}

// commonWords are names that say nothing about a person or a project, and
// that are normal words in the logs.
var commonWords = map[string]bool{
	"root": true, "localhost": true, "sandpit": true, "sandpitd": true, "sandbox": true, "daemon": true,
	"shell": true, "claude": true, "codex": true, "gemini": true, "copilot": true, "opencode": true, "test": true,
	"api": true, "app": true, "web": true, "dev": true, "demo": true, "main": true, "work": true, "home": true,
	"agent": true, "server": true, "network": true, "policy": true, "proxy": true, "remote": true, "host": true,
	"mirror": true, "secret": true, "secrets": true, "error": true, "info": true, "user": true, "workspace": true,
	"src": true, "lib": true, "tmp": true, "bin": true, "usr": true, "run": true, "var": true, "data": true, "config": true,
	"state": true, "code": true, "repo": true, "project": true, "projects": true, "gvisor": true, "libkrun": true,
}

func sortFolders(m map[string]string) []folder {
	var out []folder
	for p, t := range m {
		if winPath.MatchString(p) {
			if f, ok := windowsFolder(p, t); ok {
				out = append(out, f)
			}
			continue
		}
		// Not filepath.Clean: on Windows, it changes the separators of a path
		// of a remote daemon, and the scrubber does not find the path then.
		if p = path.Clean(p); p == "." || p == "/" {
			continue
		}
		out = append(out, folder{path: p, text: t})
		if j := strings.ReplaceAll(p, `\`, `\\`); j != p {
			// The path in a JSON text.
			out = append(out, folder{path: j, text: t})
		}
	}
	slices.SortFunc(out, func(a, b folder) int {
		if d := len(b.path) - len(a.path); d != 0 {
			return d
		}
		return strings.Compare(a.path, b.path)
	})
	return out
}

// winPath is the start of an absolute path of Windows: a drive, or \\ and the
// name of a server.
var winPath = regexp.MustCompile(`^(?:[A-Za-z]:|\\\\[^\\/])`)

// winSep is a separator of a path of Windows. In a JSON text, a backslash has
// one or more other backslashes before it.
const winSep = `(?:\\+|/+)`

// windowsFolder returns the folder for the path p of Windows. Windows ignores
// the case of the names and takes both separators, and a sandbox sees
// C:\Users\me at /c/Users/me. ok is false for the top folder of a drive.
func windowsFolder(p, text string) (f folder, ok bool) {
	p = path.Clean(strings.ReplaceAll(p, `\`, "/"))
	elems := strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
	if len(elems) < 2 {
		return folder{}, false
	}
	re := `(?i)`
	if drive := elems[0]; len(drive) == 2 && drive[1] == ':' {
		re += `(?:\b` + drive + `|/` + drive[:1] + `)`
	} else {
		re += winSep + regexp.QuoteMeta(drive)
	}
	for _, e := range elems[1:] {
		re += winSep + regexp.QuoteMeta(e)
	}
	c, err := regexp.Compile(re)
	if err != nil {
		// The path is not valid UTF-8.
		return folder{path: strings.ReplaceAll(p, "/", `\`), text: text}, true
	}
	return folder{path: p, text: text, re: c}, true
}

// forms returns v and its forms in other encodings.
func forms(v string) []string {
	out := []string{v}
	if b, err := json.Marshal(v); err == nil {
		out = append(out, strings.Trim(string(b), `"`))
	}
	out = append(out, url.QueryEscape(v), url.PathEscape(v))
	for _, e := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		out = append(out, e.EncodeToString([]byte(v)))
	}
	return out
}

// Text returns text with no private data.
func (s *Scrubber) Text(text string) string {
	text = s.secrets.Replace(text)
	text = Secrets(text)
	if strings.Contains(text, "@") {
		text = email.ReplaceAllString(text, "[email]")
	}
	for _, f := range s.private {
		text = f.replace(text, func(string) string { return f.text })
	}
	for _, f := range s.folders {
		text = f.replace(text, func(rest string) string { return f.text + rest })
	}
	for _, f := range s.home {
		text = f.replace(text, func(rest string) string { return f.text + homeRest(rest) })
	}
	text = hideWindows(text)
	text = userFolders.ReplaceAllStringFunc(text, func(m string) string {
		p := userFolders.FindStringSubmatch(m)
		if p[2] == "/home" && guestHome.MatchString(p[3]) {
			return m
		}
		return p[1] + p[2] + "/" + Hidden
	})
	for _, w := range s.names {
		text = replaceWord(text, w.old, w.text)
	}
	return text
}

var (
	// userFolders are the paths in the folders where people keep their data:
	// the homes of other users, and other disks.
	userFolders = regexp.MustCompile("(^|[^\\w.~>/-])(/home|/Users|/srv|/mnt|/media|/Volumes)/([^\\s\"'`,;:<>|()\\[\\]{}=]+)")
	// guestHome is a path in the home folder of the user in each sandbox.
	guestHome = regexp.MustCompile(`^agent(?:/|$)`)
	// winFolders are the same folders of Windows, up to the first private
	// name: C:\Users, another drive, and a network share. Group 1 is the part
	// that stays. A sandbox sees C:\Users at /c/Users.
	winFolders = regexp.MustCompile("(?i)((?:\\b[a-z]:" + winSep + "users|\\b[abd-z]:|(?:^|[^\\w.~>/-])/[a-z]/users)" + winSep + ")[^\\s\\\\/\"'`,;:<>|()\\[\\]{}=]" +
		"|((?:^|[\\s\"'`(=,])\\\\\\\\(?:\\\\\\\\)?)[a-z0-9][\\w.$-]*\\\\+[^\\s\\\\\"'`,;:<>|()\\[\\]{}=]")
	// sid is the ID of an account of Windows, for example in the name of the
	// pipe of the daemon. It names the computer or the company of the user.
	sid = regexp.MustCompile(`\b(S-1-(?:5-21|12-1))(?:-\d+){1,4}`)
)

// homeRest returns the part of a path below the home folder that is not
// private: the path of a program or of a setting, which starts with a hidden
// folder, Library or AppData.
func homeRest(rest string) string {
	name := strings.TrimLeft(rest, `/\`)
	if name == "" || strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "..") || strings.HasPrefix(name, "Library/") || appData.MatchString(name) {
		return rest
	}
	return rest[:len(rest)-len(name)] + Hidden
}

// appData is the folder for the programs and the settings of a user of
// Windows.
var appData = regexp.MustCompile(`(?i)^AppData(?:[\\/]|$)`)

// hideWindows hides the private folders of Windows that the caller does not
// know, as userFolders for Unix, and the IDs of the accounts.
func hideWindows(text string) string {
	text = sid.ReplaceAllString(text, "$1-"+Hidden)
	var out strings.Builder
	for {
		m := winFolders.FindStringSubmatchIndex(text)
		if m == nil {
			out.WriteString(text)
			return out.String()
		}
		keep := max(m[3], m[5])
		out.WriteString(text[:keep])
		out.WriteString(Hidden)
		text = text[winPathEnd(text, m[0], m[1]):]
	}
}

// replace replaces each path in text that is the folder f or is below it. fn
// gets the part after the folder.
func (f *folder) replace(text string, fn func(rest string) string) string {
	if f.re == nil {
		return replacePath(text, f.path, fn)
	}
	var out strings.Builder
	for {
		m := f.re.FindStringIndex(text)
		if m == nil {
			out.WriteString(text)
			return out.String()
		}
		end := m[1]
		if end < len(text) && !isPathEnd(text[end]) && text[end] != '/' && text[end] != '\\' {
			// Another folder with a longer name.
			out.WriteString(text[:end])
			text = text[end:]
			continue
		}
		stop := winPathEnd(text, m[0], end)
		out.WriteString(text[:m[0]])
		out.WriteString(fn(text[end:stop]))
		text = text[stop:]
	}
}

// winPathEnd returns the end of the path of Windows in text that has the part
// text[start:end]. Names with a space are frequent on Windows, for example
// "OneDrive - Example Ltd". So the path goes on after a space when a separator
// comes directly after a later name.
func winPathEnd(text string, start, end int) int {
	// The path goes on with the last separator before end. In a JSON text, one
	// backslash starts a character such as \n, and a separator has more.
	sep := "/"
	if i := strings.LastIndexAny(text[start:end], `/\`); i >= 0 && text[start+i] == '\\' {
		sep = `\`
		if i > 0 && text[start+i-1] == '\\' {
			sep = `\\`
		}
	}
	for {
		for end < len(text) && !isPathEnd(text[end]) {
			end++
		}
		next := end
		for next < len(text) && (text[next] == ' ' || !isPathEnd(text[next])) && !strings.HasPrefix(text[next:], sep) {
			next++
		}
		if next == end || next == len(text) || !strings.HasPrefix(text[next:], sep) || text[next-1] == ' ' {
			return end
		}
		end = next
	}
}

// replacePath replaces each path in text that is path or is below it. fn
// gets the part after path.
func replacePath(text, path string, fn func(rest string) string) string {
	var out strings.Builder
	for {
		i := strings.Index(text, path)
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		end := i + len(path)
		if end < len(text) && !isPathEnd(text[end]) && text[end] != '/' && text[end] != '\\' {
			// Another folder with a longer name.
			out.WriteString(text[:end])
			text = text[end:]
			continue
		}
		stop := end
		for stop < len(text) && !isPathEnd(text[stop]) {
			stop++
		}
		out.WriteString(text[:i])
		out.WriteString(fn(text[end:stop]))
		text = text[stop:]
	}
}

// isPathEnd tells if a path in a text ends before c. A path with a space
// ends too early: the rest of its name stays, so a caller gives the known
// private paths in Options.Private.
func isPathEnd(c byte) bool {
	return c <= ' ' || strings.IndexByte("\"'`,;:<>|()[]{}=", c) >= 0 || c == 0x7f
}

// replaceWord replaces old in text where no letter or digit is next to it. The
// case of the ASCII letters does not matter. old is in lower case.
func replaceWord(text, old, repl string) string {
	var out strings.Builder
	last := byte(0)
	lower := asciiLower(text)
	for {
		i := strings.Index(lower, old)
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		if i > 0 {
			last = text[i-1]
		}
		end := i + len(old)
		out.WriteString(text[:i])
		if isWord(last) || end < len(text) && isWord(text[end]) {
			out.WriteString(text[i:end])
		} else {
			out.WriteString(repl)
		}
		last = old[len(old)-1]
		text, lower = text[end:], lower[end:]
	}
}

// asciiLower returns s with its ASCII letters in lower case. The result has
// the same length as s.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// secretNames are the ends of the names of fields, variables and flags that
// hold a credential.
const secretNames = `token|passw(?:or)?d|passphrase|secret|credential|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie`

var (
	email = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	// urls has the URLs with a host. A unix:// or a file:// URL has only a
	// path. The part before the @ can have a ' and, in a JSON text, a
	// character such as \u0026.
	urls = regexp.MustCompile("(?i)\\b[a-z][a-z0-9+.-]*://(?:(?:[^\\s\"`<>\\\\/?#]|\\\\u[0-9a-f]{4})*@)?[^\\s\"'`<>\\\\]+")
	// pemKey is a private key, also in a JSON text and with no end.
	pemKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	// pemEnd is the end of a private key whose start is not in the text, for
	// example at the start of the last part of a log.
	pemEnd = regexp.MustCompile(`(?:[A-Za-z0-9+/=]+(?:\\r|\\n|\s)+)*-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	// known are the forms of the keys and tokens of common services.
	known = regexp.MustCompile(`\b(?:` + strings.Join([]string{
		`sk-[A-Za-z0-9_-]{8,}`,                         // Anthropic, OpenAI, OpenRouter
		`(?:gh[opusr]_|github_pat_)\w{8,}`,             // GitHub
		`glpat-[\w-]{8,}`,                              // GitLab
		`xox[a-z]-[\w-]{8,}`,                           // Slack
		`(?:AKIA|ASIA)[A-Z0-9]{12,}`,                   // AWS
		`AIza[\w-]{16,}`,                               // Google
		`ya29\.[\w.-]{8,}`,                             // Google OAuth
		`(?:gsk|ksk|xai|npm|hf|dckr_pat)[_-][\w-]{8,}`, // Groq, Kiro, xAI, npm, Hugging Face, Docker
		`pypi-[\w-]{16,}`,                              // PyPI
		`sandpit_[A-Za-z0-9]{6,}_\w{8,}`,               // API tokens of Sandpit
		`eyJ[\w-]{8,}\.[\w-]{8,}(?:\.[\w-]*)?`,         // JSON Web Tokens
	}, "|") + `)`)
	// scheme is a credential after the name of its HTTP scheme.
	scheme = regexp.MustCompile(`(?i)\b(bearer|basic|digest|negotiate)(\s+)[A-Za-z0-9+/=._~-]{6,}`)
	// field is the name of a field or of a variable that holds a credential,
	// up to its value: token=x, "api_key": "x", X-Api-Key: x.
	field = regexp.MustCompile(`(?i)\b[\w.-]*(?:` + secretNames + `)\\?["']?\s*[:=]\s*`)
	// flag is a flag that holds a credential, up to its value in the next
	// word: --token x, "--token", "x".
	flag = regexp.MustCompile(`(?i)(?:^|[^\w-])--?[\w-]*(?:` + secretNames + `)(?:[ \t]+|\\?["']\s*,\s*)`)
	// lineField is a field whose value goes to the end of the line, because
	// the value can have more words: Cookie: a=x; b=y.
	lineField = regexp.MustCompile(`(?i)(?:authorization|cookie)\\?["']?\s*[:=]\s*$`)
	// secretField is a field whose value is a secret also when it is a
	// number.
	secretField = regexp.MustCompile(`(?i)passw|passphrase|authorization|cookie`)
	// nextField is the start of a field.
	nextField = regexp.MustCompile(`^[\w.-]+\s*[:=]\s*\S`)
)

// Secrets returns text with no value that looks like a secret. It also hides
// the private parts of each URL.
func Secrets(text string) string {
	// The search for a fixed text is much faster than an expression.
	if strings.Contains(text, "PRIVATE KEY-----") {
		text = pemKey.ReplaceAllString(text, Hidden)
		text = pemEnd.ReplaceAllString(text, Hidden)
	}
	if strings.Contains(text, "://") {
		text = urls.ReplaceAllStringFunc(text, URL)
	}
	text = known.ReplaceAllString(text, Hidden)
	text = scheme.ReplaceAllString(text, "$1$2"+Hidden)
	text = hideValues(text, field)
	return hideValues(text, flag)
}

// hideValues hides the value after each match of name in text.
func hideValues(text string, name *regexp.Regexp) string {
	var out strings.Builder
	done := 0
	// pos and quoted tell if a text in double quotes is open at pos, for
	// example a text of a JSON line.
	pos, quoted := 0, false
	for _, m := range name.FindAllStringIndex(text, -1) {
		if m[0] < done {
			continue // It is a part of a hidden value.
		}
		quoted = openQuote(text[pos:m[1]], quoted)
		pos = m[1]
		start, end := valueAt(text, m, quoted)
		if v := text[start:end]; plainValue(v, secretField.MatchString(text[m[0]:m[1]])) {
			continue
		}
		out.WriteString(text[done:start])
		out.WriteString(Hidden)
		done = end
	}
	out.WriteString(text[done:])
	return out.String()
}

// openQuote tells if a text in double quotes is open at the end of s. open
// is the state at the start of s. Each line starts with no open text.
func openQuote(s string, open bool) bool {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s, open = s[i+1:], false
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			open = !open
		}
	}
	return open
}

// valueAt returns the start and the end of the value after the name m in
// text, with no quotes. quoted tells if a text in double quotes is open at
// the start of the value. A value whose end is not in the text, for example in a line that
// is cut, goes to the end of the line.
func valueAt(text string, m []int, quoted bool) (start, end int) {
	start = m[1]
	rest := text[start:]
	line := len(text)
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		line = start + i
	}
	in := func(open int, n int) (int, int) {
		if n < 0 {
			return min(start+open, line), line
		}
		return start + open, start + open + n
	}
	switch {
	case strings.HasPrefix(rest, `\"`):
		return in(2, stringEnd(rest[2:], true))
	case strings.HasPrefix(rest, `"`) && (!quoted || !endsWord(rest[1:])):
		return in(1, stringEnd(rest[1:], false))
	case strings.HasPrefix(rest, `'`):
		return in(1, singleEnd(rest[1:]))
	case strings.HasPrefix(rest, `[`) && !strings.HasPrefix(rest, Hidden):
		return in(1, listEnd(rest[1:]))
	case !lineField.MatchString(text[m[0]:m[1]]):
		return start, start + wordEnd(rest, quoted)
	case quoted:
		return start, start + lineEnd(text[start:line], '"')
	case m[0] > 0 && text[m[0]-1] == '\'':
		return start, start + lineEnd(text[start:line], '\'')
	}
	return start, start + len(strings.TrimRight(text[start:line], "\r"))
}

// stringEnd returns the length of a JSON text up to its last quote, or -1.
// With escaped, the text is a part of another JSON text, so each quote has a
// backslash before it.
func stringEnd(s string, escaped bool) int {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			return i
		case s[i] != '\\':
		case !escaped:
			i++
		case strings.HasPrefix(s[i:], `\"`):
			return i
		case strings.HasPrefix(s[i:], `\\\\`), strings.HasPrefix(s[i:], `\\\"`):
			i += 3
		default:
			i++
		}
	}
	return -1
}

// singleEnd returns the length of a text up to its last single quote, or
// -1. As in YAML, two quotes are one quote of the text.
func singleEnd(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] != '\'' {
			continue
		}
		if i+1 == len(s) || s[i+1] != '\'' {
			return i
		}
		i++
	}
	return -1
}

// listEnd returns the length of a list up to its last bracket, or -1.
func listEnd(s string) int {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == ']':
			return i
		case strings.HasPrefix(s[i:], Hidden):
			i += len(Hidden) - 1
		case s[i] == '"' || strings.HasPrefix(s[i:], `\"`):
			escaped := s[i] != '"'
			if escaped {
				i++
			}
			n := stringEnd(s[i+1:], escaped)
			if n < 0 {
				return -1
			}
			if i += 1 + n; escaped && s[i] == '\\' {
				i++
			}
		}
	}
	return -1
}

// lineEnd returns the length of the value of a header in a text that ends
// with quote. s has no end of line. In a JSON text, \r and \n are the end of
// the header.
func lineEnd(s string, quote byte) int {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == quote:
			return i
		case s[i] == '\\' && quote == '"':
			if i+1 < len(s) && (s[i+1] == 'n' || s[i+1] == 'r') {
				return i
			}
			i++
		}
	}
	return len(s)
}

// wordEnd returns the length of a value with no quotes. A quote, a comma or
// another separator is a part of the value, except when a new field or the
// end of a word comes after it.
func wordEnd(s string, quoted bool) int {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c <= ' ':
			return i
		case strings.HasPrefix(s[i:], Hidden):
			i += len(Hidden) - 1
		case c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\''):
			if endsWord(s[i+2:]) {
				return i
			}
			i++
		case c == '\\' && quoted && i+1 < len(s) && strings.IndexByte("nrt", s[i+1]) >= 0:
			return i
		case strings.IndexByte("\"',;&)}]", c) >= 0 && endsWord(s[i+1:]):
			return i
		}
	}
	return len(s)
}

// endsWord tells if a value ends before the character before rest: rest
// starts with no letter or digit, or with a new field.
func endsWord(rest string) bool {
	if rest == "" || nextField.MatchString(rest) {
		return true
	}
	return !isWord(rest[0]) && !strings.HasPrefix(rest, Hidden)
}

// plainValue tells if v is the value of a field that holds no credential,
// for example a switch, or a value that is hidden already. With secret, a
// number can be a credential.
func plainValue(v string, secret bool) bool {
	switch strings.ToLower(v) {
	case "", "true", "false", "null", "none", "yes", "no", "on", "off", Hidden:
		return true
	}
	return !secret && strings.Trim(v, "0123456789.") == ""
}

// URL returns the URL raw with its scheme and its host only. It hides the
// user, the path, the query and the fragment: each one can hold a token, for
// example in the URL of a webhook. It returns a text that is not a URL, and
// a URL with no host, as it is.
func URL(raw string) string {
	name, rest, ok := strings.Cut(raw, "://")
	if !ok || rest == "" || strings.HasPrefix(rest, "/") {
		return raw
	}
	host, tail := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host, tail = rest[:i], rest[i:]
	}
	out := name + "://"
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		out, host = out+Hidden+"@", host[i+1:]
	}
	out += host
	if after, ok := strings.CutPrefix(tail, "/"+Hidden); ok && strings.Trim(after, ".,:;)]}") == "" {
		return out + tail // It is hidden already.
	}
	switch end := strings.TrimRight(tail, ".,:;)]}"); end {
	case "", "/":
		return out + tail
	default:
		return out + "/" + Hidden + tail[len(end):]
	}
}

// Endpoint is URL for a value that is a URL, or a host with a port, and
// nothing else, for example the URL of a proxy. It hides a value that it
// cannot read completely, so that no part of a password stays.
func Endpoint(raw string) string {
	if raw == "" {
		return ""
	}
	full, scheme := raw, strings.Contains(raw, "://")
	if !scheme {
		full = "http://" + raw
	}
	u, err := url.Parse(full)
	// An @ after the host can come from a password with a character that ends
	// the host, such as a slash.
	if err != nil || u.Host == "" || strings.Contains(u.Path+u.RawQuery+u.Fragment, "@") {
		return Hidden
	}
	out := ""
	if scheme {
		out = u.Scheme + "://"
	}
	if u.User != nil {
		out += Hidden + "@"
	}
	out += u.Host
	if u.Path == "/" && u.RawQuery == "" && u.Fragment == "" {
		return out + "/"
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		out += "/" + Hidden
	}
	return out
}

// secretWords are the parts of a key name that tell that its value is a
// credential.
var secretWords = regexp.MustCompile(`(?i)(?:tokens?|password|passwd|passphrase|secrets?|authorization|apikey|(?:^|[_.-])(?:api|access|private|secret)[_-]?key)$`)

// SecretName tells if name is the name of a value that is a credential, for
// example the environment variable GH_TOKEN.
func SecretName(name string) bool { return secretWords.MatchString(name) }

// secretFlag tells if arg is a flag whose value is a credential, and is the
// next argument, for example --api-token.
func secretFlag(arg string) bool {
	return strings.HasPrefix(arg, "-") && !strings.Contains(arg, "=") && SecretName(arg)
}

// Value returns a copy of v, a value from JSON or YAML, with no value that
// looks like a secret. The value of a key with a name such as "token" is
// hidden, and also the item of a list after a flag such as "--token". Each
// URL has only its host.
func Value(v any) any {
	switch t := v.(type) {
	case string:
		return Secrets(t)
	case []string:
		out := make([]string, len(t))
		for i, x := range t {
			if out[i] = Secrets(x); i > 0 && secretFlag(t[i-1]) {
				out[i] = Hidden
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = Value(x)
			if i == 0 {
				continue
			}
			if prev, ok := t[i-1].(string); ok && secretFlag(prev) {
				out[i] = Hidden
			}
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if secretWords.MatchString(k) {
				out[k] = hideTexts(x)
				continue
			}
			out[k] = Value(x)
		}
		return out
	}
	return v
}

// hideTexts hides v, the value of a key that holds a credential: a text, or
// each item of a list.
func hideTexts(v any) any {
	switch t := v.(type) {
	case string:
		if t == "" {
			return t
		}
		return Hidden
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = hideTexts(x)
		}
		return out
	}
	return Value(v)
}
