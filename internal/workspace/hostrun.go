package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Programs of the host run commands from some files of a folder when the user
// opens the folder or uses a tool in it: an editor, a coding agent, a package
// manager or a hook manager. An agent in a sandbox can write these files. The
// Git guard cannot protect them, because they are files of the project that the
// agent can have a reason to change. So Sandpit compares them with the start
// of the session and tells the user.
//
// The list is short, so that an alert has a meaning. It has the files that a
// program reads without a question, or that a user runs with no look into them,
// and that an agent changes seldom. It does not have:
//
//   - files that are the work of the agent, and that a developer reads before
//     a build: Makefile, justfile, Dockerfile, the build scripts of Gradle, CI
//     files, and the scripts of package.json that no install runs;
//   - files that run nothing: .git-blame-ignore-revs, .gitattributes and
//     .gitmodules. They need a value in the Git config, which the Git guard
//     protects;
//   - instructions for coding agents, for example CLAUDE.md and AGENTS.md.
//
// For JSON files and .npmrc, only the parts that run a program count.

const (
	// maxHostFile limits the content of one file that ScanHostFiles keeps and
	// parses. Of a larger file, it keeps only a hash.
	maxHostFile = 256 << 10
	// maxHostHash limits the bytes that it hashes.
	maxHostHash = 4 << 20
	// maxHostContent limits the content of all files of one scan.
	maxHostContent = 8 << 20
	// maxHostFiles limits the files of one scan, and maxHostDir the names of
	// a folder that it reads.
	maxHostFiles = 512
	maxHostDir   = 4096
	// maxHostDetails limits the parts that a HostChange names.
	maxHostDetails = 10
	// maxJSONDepth limits the depth of a JSON file.
	maxJSONDepth = 64
)

// hostRule is one kind of file that runs programs on the host.
type hostRule struct {
	// glob is the path from the workspace. A "*" is a part of one name.
	glob string
	// use tells how the host runs it.
	use string
	// parts returns the parts of the content that run a program, by name. Nil
	// means that the whole file counts.
	parts func([]byte) (map[string]string, error)
	// removed also tells about a part that is gone, for files with settings
	// that protect the user.
	removed bool
}

const (
	useVSCode    = "VS Code and editors that are made from it run programs from this file."
	useMCP       = "A coding agent on the host starts the servers of this file."
	useAgent     = "A coding agent on the host runs programs from this file."
	useJetBrains = "The JetBrains IDEs run programs from this file."
	useHooks     = "A Git hook manager on the host runs commands from this file."
	useInstall   = "An install of the packages on the host reads this file and can run programs from it."
	useShell     = "The shell on the host runs this file when you enter the folder."
	useEditor    = "An editor on the host runs this file when you open the folder."
	useBuild     = "A build on the host runs programs from this file."
)

// hostRules has the most specific rule of a path first.
var hostRules = []hostRule{
	{glob: ".vscode/tasks.json", use: useVSCode, parts: jsonParts(taskParts)},
	{glob: ".vscode/settings.json", use: useVSCode, parts: jsonParts(settingParts)},
	{glob: ".vscode/launch.json", use: useVSCode, parts: jsonParts(launchParts)},
	{glob: ".vscode/mcp.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: "*.code-workspace", use: useVSCode, parts: jsonParts(workspaceParts)},
	{glob: ".devcontainer/devcontainer.json", use: useVSCode, parts: jsonParts(devcontainerParts)},
	{glob: ".devcontainer/*/devcontainer.json", use: useVSCode, parts: jsonParts(devcontainerParts)},
	{glob: ".devcontainer.json", use: useVSCode, parts: jsonParts(devcontainerParts)},

	{glob: ".idea/runConfigurations/*.xml", use: useJetBrains},
	{glob: ".idea/watcherTasks.xml", use: useJetBrains},
	{glob: ".idea/startup.xml", use: useJetBrains},
	{glob: ".idea/tools/*.xml", use: useJetBrains},
	{glob: ".run/*.run.xml", use: useJetBrains},

	{glob: ".claude/settings.json", use: useAgent, parts: jsonParts(agentParts), removed: true},
	{glob: ".claude/settings.local.json", use: useAgent, parts: jsonParts(agentParts), removed: true},
	{glob: ".mcp.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: ".cursor/mcp.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: ".cursor/hooks.json", use: useAgent},
	{glob: ".cursor/environment.json", use: useAgent},
	{glob: ".codex/config.toml", use: useAgent},
	{glob: ".codex/hooks.json", use: useAgent},
	{glob: ".gemini/settings.json", use: useAgent, parts: jsonParts(agentParts), removed: true},
	{glob: ".qwen/settings.json", use: useAgent, parts: jsonParts(agentParts), removed: true},
	{glob: ".copilot/mcp-config.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: ".github/hooks/*.json", use: useAgent},
	{glob: ".amazonq/mcp.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: ".kiro/settings/mcp.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: ".roo/mcp.json", use: useMCP, parts: jsonParts(mcpParts)},
	{glob: ".windsurf/hooks.json", use: useAgent},
	{glob: "opencode.json", use: useAgent, parts: jsonParts(agentParts), removed: true},
	{glob: "opencode.jsonc", use: useAgent, parts: jsonParts(agentParts), removed: true},
	{glob: ".opencode/plugin/*", use: useAgent},
	{glob: ".opencode/plugins/*", use: useAgent},
	{glob: ".zed/tasks.json", use: useEditor},
	{glob: ".zed/debug.json", use: useEditor},
	{glob: ".zed/settings.json", use: useEditor, parts: jsonParts(settingParts)},

	{glob: ".envrc", use: useShell},
	{glob: "mise.toml", use: useShell},
	{glob: ".mise.toml", use: useShell},
	{glob: "mise.local.toml", use: useShell},
	{glob: ".mise.local.toml", use: useShell},
	{glob: ".mise/config.toml", use: useShell},
	{glob: ".config/mise.toml", use: useShell},
	{glob: ".config/mise/config.toml", use: useShell},

	{glob: ".husky/[a-zA-Z0-9]*", use: useHooks},
	{glob: ".pre-commit-config.yaml", use: useHooks},
	{glob: ".pre-commit-config.yml", use: useHooks},
	{glob: "lefthook.yml", use: useHooks},
	{glob: "lefthook.yaml", use: useHooks},
	{glob: "lefthook.toml", use: useHooks},
	{glob: "lefthook.json", use: useHooks},
	{glob: ".lefthook.yml", use: useHooks},
	{glob: ".lefthook.yaml", use: useHooks},
	{glob: "lefthook-local.yml", use: useHooks},
	{glob: ".lefthook-local.yml", use: useHooks},
	{glob: ".hg/hgrc", use: "Mercurial on the host runs programs from this file."},

	{glob: "package.json", use: "An install of the packages on the host, for example with npm install, runs these scripts.", parts: jsonParts(packageParts)},
	{glob: ".npmrc", use: useInstall, parts: iniParts, removed: true},
	{glob: ".yarnrc", use: useInstall},
	{glob: ".yarnrc.yml", use: useInstall},
	{glob: ".pnpmfile.cjs", use: useInstall},
	{glob: ".pnpmfile.mjs", use: useInstall},
	{glob: ".cargo/config.toml", use: useBuild},
	{glob: ".cargo/config", use: useBuild},
	{glob: "gradle/wrapper/gradle-wrapper.properties", use: useBuild},
	{glob: "gradle/wrapper/gradle-wrapper.jar", use: useBuild},
	{glob: ".mvn/extensions.xml", use: useBuild},
	{glob: ".mvn/jvm.config", use: useBuild},
	{glob: ".mvn/maven.config", use: useBuild},
	{glob: ".mvn/wrapper/maven-wrapper.properties", use: useBuild},
	{glob: ".mvn/wrapper/maven-wrapper.jar", use: useBuild},

	{glob: ".exrc", use: useEditor},
	{glob: ".nvimrc", use: useEditor},
	{glob: ".nvim.lua", use: useEditor},
	{glob: ".vimrc", use: useEditor},
	{glob: ".dir-locals.el", use: useEditor},
}

// HostFile is a file of a workspace that a program of the host can run
// commands from. Its content is untrusted.
type HostFile struct {
	Mode fs.FileMode `json:"mode"`
	Size int64       `json:"size"`
	// SHA256 is the hash of the first 4 MiB. For a symbolic link, it is the
	// hash of the target and of the first 4 MiB of the file at the target.
	SHA256 string `json:"sha256"`
	// Target is the target of a symbolic link (Mode has fs.ModeSymlink).
	Target string `json:"target,omitempty"`
	// Content is the content of a file of at most 256 KiB. Partial is set when
	// it is not there.
	Content []byte `json:"content,omitempty"`
	Partial bool   `json:"partial,omitempty"`
	// UID is the owner of the file, or -1.
	UID int `json:"uid"`
}

func (f *HostFile) same(o *HostFile) bool {
	if f == nil || o == nil {
		return f == o
	}
	return f.SHA256 == o.SHA256 && f.Size == o.Size && f.Mode&fs.ModeSymlink == o.Mode&fs.ModeSymlink
}

// ScanHostFiles reads the files in the folder root that programs of the host
// run commands from, by their path in root with "/". skip are paths in root
// that it leaves out. hookDirs are more folders in root whose files count, for
// example the folder of core.hooksPath. A symbolic link counts with its target.
// It never follows one out of root. The cost has a limit: it reads only the
// names of its list, and at most 512 files.
func ScanHostFiles(root string, skip, hookDirs []string) (map[string]*HostFile, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := map[string]*HostFile{}
	budget := int64(maxHostContent)
	add := func(p string) {
		if out[p] != nil || len(out) >= maxHostFiles || slices.ContainsFunc(skip, func(s string) bool { return p == s || strings.HasPrefix(p, s+"/") }) {
			return
		}
		if f := readHostFile(r, p, budget); f != nil {
			out[p] = f
			budget -= int64(len(f.Content))
		}
	}
	links := map[string]bool{}
	// addLinks adds each folder of the path p that is a symbolic link: an
	// agent can replace .vscode with a link to a folder that r does not open.
	addLinks := func(p string) {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if strings.Contains(d, "*") || links[d] {
				continue
			}
			links[d] = true
			if fi, err := r.Lstat(d); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				add(d)
			}
		}
	}
	dirs := map[string][]string{}
	for _, h := range hostRules {
		addLinks(h.glob)
		for _, p := range globRoot(r, h.glob, dirs) {
			add(p)
		}
	}
	for _, d := range hookDirs {
		addLinks(path.Join(d, "x"))
		for _, n := range readNames(r, d) {
			add(path.Join(d, n))
		}
	}
	return out, nil
}

// globRoot returns the paths of the pattern g in r. dirs keeps the names of the
// folders that it read.
func globRoot(r *os.Root, g string, dirs map[string][]string) []string {
	if !strings.Contains(g, "*") {
		return []string{g}
	}
	found := []string{"."}
	for seg := range strings.SplitSeq(g, "/") {
		var next []string
		for _, dir := range found {
			if !strings.Contains(seg, "*") {
				next = append(next, path.Join(dir, seg))
				continue
			}
			names, ok := dirs[dir]
			if !ok {
				names = readNames(r, dir)
				dirs[dir] = names
			}
			for _, n := range names {
				if match, _ := path.Match(seg, n); match {
					next = append(next, path.Join(dir, n))
				}
			}
			if len(next) >= maxHostFiles {
				break
			}
		}
		found = next
	}
	return found
}

func readNames(r *os.Root, dir string) []string {
	f, err := r.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, err := f.Readdirnames(maxHostDir)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	sort.Strings(names)
	return names
}

// readHostFile reads one file, or returns nil when there is no file or link.
func readHostFile(r *os.Root, p string, budget int64) *HostFile {
	fi, err := r.Lstat(p)
	if err != nil {
		return nil
	}
	f := &HostFile{Mode: fi.Mode() & (fs.ModePerm | fs.ModeSymlink), Size: fi.Size(), UID: -1}
	if uid, _, ok := fileOwner(fi); ok {
		f.UID = uid
	}
	sum := sha256.New()
	link := fi.Mode()&fs.ModeSymlink != 0
	if link {
		target, err := r.Readlink(p)
		if err != nil {
			return nil
		}
		f.Target = target
		sum.Write([]byte("symlink\x00" + target + "\x00"))
		// The content of the target also counts, when it is in the folder.
		if fi, err = r.Stat(p); err != nil || !fi.Mode().IsRegular() {
			f.Size, f.SHA256 = 0, hex.EncodeToString(sum.Sum(nil))
			return f
		}
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	f.Size = fi.Size()
	h, err := r.Open(p)
	if err != nil {
		// The tools of the user cannot read the file now, but it can change.
		f.SHA256, f.Partial = "unreadable", true
		return f
	}
	defer h.Close()
	if st, err := h.Stat(); err != nil || !os.SameFile(fi, st) {
		return nil
	}
	var b bytes.Buffer
	n, err := io.Copy(io.MultiWriter(sum, &headWriter{b: &b, n: maxHostFile + 1}), io.LimitReader(h, maxHostHash))
	if err != nil {
		return nil
	}
	f.SHA256 = hex.EncodeToString(sum.Sum(nil))
	f.Size = max(f.Size, n)
	if n <= maxHostFile && n <= budget {
		f.Content = b.Bytes()
	} else {
		f.Partial = true
	}
	return f
}

// headWriter keeps the first n bytes.
type headWriter struct {
	b *bytes.Buffer
	n int
}

func (w *headWriter) Write(p []byte) (int, error) {
	if room := w.n - w.b.Len(); room > 0 {
		w.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// HostChange is a change of a file that programs of the host run commands
// from.
type HostChange struct {
	// Use is a sentence that tells how the host runs it.
	Use string
	// Parts are the parts of the file that changed, for example
	// "scripts.postinstall", at most 10. It is empty when the whole file
	// counts. The names are untrusted. They never have a value of the file.
	Parts []string
}

// CompareHostFile compares the file p of two scans. Nil means that there is no
// file. It returns nil when no part changed that runs a program. A file that
// is gone runs nothing.
func CompareHostFile(p string, old, now *HostFile) *HostChange {
	if now == nil || old.same(now) {
		return nil
	}
	rule := hostRule{use: "Git on the host runs this file as a hook."}
	if i := slices.IndexFunc(hostRules, func(h hostRule) bool {
		ok, _ := path.Match(h.glob, p)
		// Or a folder of the rule that is a symbolic link.
		return ok || strings.HasPrefix(h.glob, p+"/")
	}); i >= 0 {
		rule = hostRules[i]
	}
	whole := &HostChange{Use: rule.use}
	if rule.parts == nil || now.Partial || now.Mode&fs.ModeSymlink != 0 {
		return whole
	}
	n, err := rule.parts(now.Content)
	if err != nil {
		return whole
	}
	o := map[string]string{}
	if old != nil {
		if old.Partial || old.Mode&fs.ModeSymlink != 0 {
			return whole
		}
		if o, err = rule.parts(old.Content); err != nil {
			return whole
		}
	}
	var parts []string
	for k, v := range n {
		if ov, ok := o[k]; !ok || ov != v {
			parts = append(parts, k)
		}
	}
	if rule.removed {
		for k := range o {
			if _, ok := n[k]; !ok {
				parts = append(parts, k)
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	sort.Strings(parts)
	if len(parts) > maxHostDetails {
		parts = append(parts[:maxHostDetails-1], fmt.Sprintf("%d more", len(parts)-maxHostDetails+1))
	}
	whole.Parts = parts
	return whole
}

// jsonParts makes a parts function for a JSON file, with comments and commas
// at the end of a list as VS Code allows them.
func jsonParts(f func(v any, add func(name string, v any))) func([]byte) (map[string]string, error) {
	return func(b []byte) (map[string]string, error) {
		out := map[string]string{}
		if len(bytes.TrimSpace(b)) == 0 {
			return out, nil
		}
		v, err := parseJSONC(b)
		if err != nil {
			return nil, err
		}
		f(v, func(name string, v any) {
			data, _ := json.Marshal(v)
			for i, base := 2, name; ; i++ {
				if _, dup := out[name]; !dup {
					break
				}
				name = fmt.Sprintf("%s (%d)", base, i)
			}
			out[name] = string(data)
		})
		return out, nil
	}
}

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }

// member returns a member of the object v, or nil.
func member(v any, name string) any { return obj(v)[name] }

// list adds each object of a list, with the first name that it has.
func addList(prefix string, v any, add func(string, any), names ...string) {
	l, ok := v.([]any)
	if !ok {
		if v != nil {
			add(prefix, v)
		}
		return
	}
	for i, e := range l {
		name := ""
		for _, n := range names {
			if s, ok := member(e, n).(string); ok && s != "" {
				name = s
				break
			}
		}
		if name == "" {
			name = fmt.Sprint(i + 1)
		}
		add(prefix+" "+fmt.Sprintf("%q", clip(name, 80)), e)
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}

func addMembers(prefix string, v any, add func(string, any)) {
	m, ok := v.(map[string]any)
	if !ok {
		if v != nil {
			add(prefix, v)
		}
		return
	}
	for k, e := range m {
		add(prefix+"."+clip(k, 120), e)
	}
}

func taskParts(v any, add func(string, any)) {
	addList("task", member(v, "tasks"), add, "label", "taskName")
	// The settings of the file are for each task.
	for k, e := range obj(v) {
		switch k {
		case "tasks", "version", "inputs", "problemMatcher", "presentation", "$schema":
		default:
			add(clip(k, 120), e)
		}
	}
	// An input of the type "command" runs an extension command.
	addList("input", member(v, "inputs"), add, "id")
}

func launchParts(v any, add func(string, any)) {
	addList("configuration", member(v, "configurations"), add, "name")
}

// settingWords are parts of a VS Code setting that names or starts a program.
var settingWords = []string{"path", "command", "cmd", "exec", "interpreter", "shell", "args", "env", "profile", "automatictask",
	"binary", "script", "hook", "tool", "runtime", "server", "sdk", "trust", "mcp", "autoapprove", "plugin"}

// settingParts adds each setting whose name has one of settingWords.
func settingParts(v any, add func(string, any)) {
	var walk func(prefix string, v any, depth int)
	walk = func(prefix string, v any, depth int) {
		for k, e := range obj(v) {
			name := k
			if prefix != "" {
				name = prefix + "." + k
			}
			low := strings.ToLower(k)
			if slices.ContainsFunc(settingWords, func(w string) bool { return strings.Contains(low, w) }) {
				add(clip(name, 200), e)
				continue
			}
			if depth < 8 {
				walk(name, e, depth+1)
			}
		}
	}
	walk("", v, 0)
}

func workspaceParts(v any, add func(string, any)) {
	settingParts(member(v, "settings"), add)
	taskParts(member(v, "tasks"), add)
	launchParts(member(v, "launch"), add)
}

func devcontainerParts(v any, add func(string, any)) {
	// initializeCommand runs on the host. The others give the container
	// access to the host.
	for _, k := range []string{"initializeCommand", "runArgs", "mounts", "workspaceMount", "privileged", "capAdd", "securityOpt", "dockerComposeFile"} {
		if e := member(v, k); e != nil {
			add(k, e)
		}
	}
}

func mcpParts(v any, add func(string, any)) {
	for _, k := range []string{"mcpServers", "servers"} {
		addMembers(k, member(v, k), add)
	}
	addList("input", member(v, "inputs"), add, "id")
}

// agentHarmless are the settings of coding agents that run nothing and that
// give no rights.
var agentHarmless = []string{"$schema", "model", "theme", "language", "outputStyle", "includeCoAuthoredBy", "cleanupPeriodDays", "spinnerTipsEnabled",
	"alwaysThinkingEnabled", "vimMode", "editorMode", "small_model", "username", "ui", "general", "effortLevel"}

func agentParts(v any, add func(string, any)) {
	for k, e := range obj(v) {
		switch {
		case slices.Contains(agentHarmless, k):
		case k == "hooks" || k == "mcpServers" || k == "mcp" || k == "permissions" || k == "env" || k == "plugin":
			addMembers(k, e, add)
		default:
			add(clip(k, 120), e)
		}
	}
}

// installScripts are the scripts of package.json that an install runs.
var installScripts = []string{"preinstall", "install", "postinstall", "preprepare", "prepare", "postprepare", "prepublish", "prerebuild", "rebuild", "postrebuild",
	"dependencies", "pnpm:devPreinstall"}

func packageParts(v any, add func(string, any)) {
	scripts := obj(member(v, "scripts"))
	for _, k := range installScripts {
		if e, ok := scripts[k]; ok {
			add("scripts."+k, e)
		}
	}
	// The packages whose own install scripts can run.
	if e := member(v, "trustedDependencies"); e != nil {
		add("trustedDependencies", e)
	}
	if e := member(member(v, "pnpm"), "onlyBuiltDependencies"); e != nil {
		add("pnpm.onlyBuiltDependencies", e)
	}
	// Husky before version 5.
	if e := member(member(v, "husky"), "hooks"); e != nil {
		add("husky.hooks", e)
	}
}

// iniParts returns each key of an .npmrc file.
func iniParts(b []byte) (map[string]string, error) {
	out := map[string]string{}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		k = clip(strings.TrimSpace(k), 200)
		// npm uses the last value of a key, and all values of "key[]".
		out[k] += "\x00" + strings.TrimSpace(v)
	}
	return out, nil
}

var errJSON = errors.New("the file is not valid JSON")

// parseJSONC reads JSON with comments, and with a comma after the last item. It
// refuses a name that an object has two times: programs do not agree about the
// value that counts.
func parseJSONC(b []byte) (any, error) {
	if !json.Valid(b) {
		b = stripJSONC(b)
	}
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))))
	d.UseNumber()
	v, err := jsonValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errJSON
	}
	return v, nil
}

func jsonValue(d *json.Decoder, depth int) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	if depth >= maxJSONDepth {
		return nil, errJSON
	}
	switch delim {
	case '{':
		m := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := k.(string)
			if _, dup := m[name]; !ok || dup {
				return nil, errJSON
			}
			if m[name], err = jsonValue(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return m, err
	case '[':
		l := []any{}
		for d.More() {
			v, err := jsonValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		_, err := d.Token()
		return l, err
	}
	return nil, errJSON
}

// stripJSONC replaces the comments, and each comma before "}" or "]", with
// spaces.
func stripJSONC(b []byte) []byte {
	out := bytes.Clone(b)
	comma := -1
	for i := 0; i < len(out); {
		switch c := out[i]; {
		case c == '"':
			comma = -1
			for i++; i < len(out) && out[i] != '"'; i++ {
				if out[i] == '\\' {
					i++
				}
			}
			i++
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			for ; i < len(out) && out[i] != '\n' && out[i] != '\r'; i++ {
				out[i] = ' '
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			end := bytes.Index(out[i+2:], []byte("*/"))
			stop := len(out)
			if end >= 0 {
				stop = i + 2 + end + 2
			}
			for ; i < stop; i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		case c == ',':
			comma = i
			i++
		case c == '}' || c == ']':
			if comma >= 0 {
				out[comma] = ' '
			}
			comma = -1
			i++
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		default:
			comma = -1
			i++
		}
	}
	return out
}

// HookDirs returns the folders in root that core.hooksPath names in the config
// files of the Git directories gitDirs, as paths in root with "/". Git runs the
// files in them as hooks. A relative value is a path from root.
func HookDirs(root string, gitDirs []string) []string {
	var out []string
	for _, d := range gitDirs {
		gd, err := os.OpenRoot(d)
		if err != nil {
			continue
		}
		for _, name := range configFiles {
			data, _, _ := readConfig(gd, name)
			for _, e := range dangerousEntries(data) {
				if e.key != "core.hookspath" || e.value == "" {
					continue
				}
				p := filepath.FromSlash(e.value)
				if !filepath.IsAbs(p) {
					p = filepath.Join(root, p)
				}
				rel, err := filepath.Rel(root, p)
				if err != nil || !filepath.IsLocal(rel) || rel == "." {
					continue
				}
				if rel = filepath.ToSlash(rel); !slices.Contains(out, rel) && len(out) < 16 {
					out = append(out, rel)
				}
			}
		}
		gd.Close()
	}
	return out
}

// PutBackHostFile writes the file p in the folder root as old has it. Nil means
// that there was no file: it then removes p. It gives the file or the link that
// is at p now to keep before it replaces it.
func PutBackHostFile(root, p string, old *HostFile, keep func(*HostFile) error) error {
	if p = path.Clean(p); p == "." || !filepath.IsLocal(filepath.FromSlash(p)) {
		return fmt.Errorf("bad path %q", p)
	}
	if old != nil && old.Partial {
		return errTooLarge
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	switch fi, err := r.Lstat(p); {
	case errors.Is(err, fs.ErrNotExist):
		if old == nil {
			return nil
		}
	case err != nil:
		return err
	case fi.IsDir():
		return &fs.PathError{Op: "restore", Path: p, Err: fs.ErrExist}
	default:
		now := readHostFile(r, p, maxHostContent)
		if now == nil {
			return errors.New("the file cannot be read")
		}
		if now.Partial {
			return errTooLarge
		}
		if err := keep(now); err != nil {
			return err
		}
	}
	if old == nil {
		return r.Remove(p)
	}
	if err := r.MkdirAll(path.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(p), asideName(path.Base(p)))
	if old.Mode&fs.ModeSymlink != 0 {
		err = r.Symlink(old.Target, tmp)
	} else {
		err = restoreEntry(r, tmp, &hookEntry{kind: kindFile, mode: old.Mode.Perm(), size: int64(len(old.Content)), content: old.Content})
	}
	if err == nil {
		err = r.Rename(tmp, p)
	}
	if err != nil {
		_ = r.Remove(tmp)
	}
	return err
}
