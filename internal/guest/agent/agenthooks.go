//go:build linux

package agent

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The hook files of the agent programs.
//
// Before each start of the agent session, writeAgentHooks looks for the
// agent programs that Sandpit knows in the PATH of the session. For each
// one, it writes the hooks that run guestproto.AgentStateCommand. The files
// are for the system or for a drop-in folder, so that they add to the
// hooks of the user and of the project:
//
//   - Claude Code: a file in /etc/claude-code/managed-settings.d.
//   - Codex: /etc/codex/hooks.json.
//   - Gemini CLI: "hooks" in /etc/gemini-cli/settings.json.
//   - GitHub Copilot CLI: a file in /etc/github-copilot/policy.d.
//   - OpenCode: a plug-in of its terminal interface, and a configuration
//     with its path. The variable OPENCODE_TUI_CONFIG of the session names
//     the configuration, except when the user has this variable.
//   - Kiro: a file in ~/.kiro/hooks.
//   - Docker Agent: a file in ~/.config/cagent/hooks.d.
//
// A file of Sandpit is written again when its content is not the content
// of this version. In a file that the image can have too, Sandpit changes
// only its own entries: an entry with the path of the command. A file that
// Sandpit cannot read as JSON stays as it is. When Config.AgentHooks is
// off, the entries and the files go away.
//
// An image can go to a place with no Sandpit, for example with "sandpit
// template save". Each hook thus first checks that the command exists.

// hookFileName is the name of a hook file of Sandpit, with no extension.
const hookFileName = "sandpit-agent-state"

// openCodePlugin is the plug-in of OpenCode.
//
//go:embed opencode-plugin.js
var openCodePlugin []byte

// openCodePluginPath and openCodeConfigPath are the guest paths of the
// plug-in and of the configuration with its path.
const (
	openCodePluginPath = "/etc/opencode/" + hookFileName + ".js"
	openCodeConfigPath = "/etc/opencode/" + hookFileName + ".json"
)

// maxHookFile is the largest file that Sandpit changes.
const maxHookFile = 1 << 20

// hookAgent is one agent program with hooks.
type hookAgent struct {
	// programs are the names of the program.
	programs []string
	// files are the files of the hooks.
	files []hookFile
	// envName and envValue are a variable for the agent session, so that
	// the program finds the files. A variable of the user stays.
	envName, envValue string
}

// hookFile is one file with hooks.
type hookFile struct {
	// path is the path of the file. A relative path is in the home folder
	// of the agent user.
	path string
	// data is the content of a file that belongs to Sandpit. Nil means
	// that the image can have the file too, and merge changes it.
	data []byte
	// merge returns the new content of the file from the old content, or
	// nil when the file has nothing but the entries of Sandpit. on tells
	// if the entries are there after it.
	merge func(old []byte, on bool) ([]byte, error)
}

// hookCommand is the shell command of a hook. It writes nothing and exits
// with 0, also when the command does not exist.
func hookCommand(event string) string {
	return fmt.Sprintf("if [ -x %s ]; then %[1]s hook %s; fi; exit 0", guestproto.AgentStateCommand, event)
}

// waitingHookCommand is hookCommand for a hook that an agent program runs
// very often. It does something only while the agent waits for the user.
func waitingHookCommand(event string) string {
	return fmt.Sprintf("if [ -e %s ]; then %s hook %s; fi; exit 0", guestproto.AgentStateWaiting, guestproto.AgentStateCommand, event)
}

// hookTimeout is the time in seconds after which an agent program stops a
// hook. The agent program then shows an error to the user, so the time is
// long: on a host with much load, the start of the command needs some
// seconds. The command itself does not wait longer than stateCmdWait.
const hookTimeout = 30

type jsonObject = map[string]any

// claudeHooks returns the hooks in the format of Claude Code, which Codex
// uses too. matchers has the events with a matcher.
func claudeHooks(events []string, matchers map[string]string, extra jsonObject) jsonObject {
	out := jsonObject{}
	for _, e := range events {
		cmd := hookCommand(e)
		if strings.HasPrefix(e, "PostToolUse") {
			cmd = waitingHookCommand(e)
		}
		h := jsonObject{"type": "command", "command": cmd, "timeout": hookTimeout}
		for k, v := range extra {
			if strings.HasPrefix(e, "PostToolUse") {
				h[k] = v
			}
		}
		g := jsonObject{"hooks": []any{h}}
		if m := matchers[e]; m != "" {
			g["matcher"] = m
		}
		out[e] = []any{g}
	}
	return out
}

// hookAgents returns the agent programs with hooks.
func hookAgents() []hookAgent {
	claude := claudeHooks([]string{
		"SessionStart", "UserPromptSubmit", "PreToolUse", "PermissionRequest", "PostToolUse", "PostToolUseFailure",
		"Notification", "Elicitation", "ElicitationResult", "Stop", "StopFailure", "SessionEnd",
	}, map[string]string{
		"PreToolUse":   "AskUserQuestion|ExitPlanMode",
		"Notification": "permission_prompt|idle_prompt|elicitation_dialog|elicitation_url_dialog|elicitation_complete|elicitation_response|agent_needs_input|quota_auto_resume_fired|quota_auto_resume_stale|quota_auto_resume_disabled",
	}, jsonObject{"async": true})

	codex := claudeHooks([]string{
		"SessionStart", "UserPromptSubmit", "PermissionRequest", "PostToolUse", "Stop", "Interrupt", "SessionEnd",
	}, nil, nil)
	codex["Interrupt"] = []any{jsonObject{"hooks": []any{jsonObject{"type": "command", "command": hookCommand("Interrupt"), "timeout": 2}}}}

	gemini := jsonObject{}
	for _, e := range []string{"SessionStart", "BeforeAgent", "AfterTool", "Notification", "AfterAgent", "SessionEnd"} {
		cmd := hookCommand(e)
		if e == "AfterTool" {
			cmd = waitingHookCommand(e)
		}
		gemini[e] = []any{jsonObject{"hooks": []any{jsonObject{"name": hookFileName, "type": "command", "command": cmd, "timeout": hookTimeout * 1000}}}}
	}

	copilot := jsonObject{}
	for _, e := range []string{"SessionStart", "UserPromptSubmit", "Notification", "PostToolUse", "Stop", "ErrorOccurred", "SessionEnd"} {
		cmd := hookCommand(e)
		if e == "PostToolUse" {
			cmd = waitingHookCommand(e)
		}
		copilot[e] = []any{jsonObject{"type": "command", "bash": cmd, "timeoutSec": hookTimeout}}
	}

	var kiro []any
	for _, e := range []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "PostToolUse", "Stop", "SessionEnd"} {
		cmd := hookCommand(e)
		if e == "PostToolUse" {
			cmd = waitingHookCommand(e)
		}
		kiro = append(kiro, jsonObject{
			"name": hookFileName + "-" + strings.ToLower(e), "trigger": e, "timeout": hookTimeout,
			"action": jsonObject{"type": "command", "command": cmd},
		})
	}

	dockerAgent := jsonObject{}
	for _, e := range []string{"session_start", "user_prompt_submit", "on_user_input", "stop", "on_error", "session_end"} {
		dockerAgent[e] = []any{jsonObject{"type": "command", "command": hookCommand(e)}}
	}
	for _, e := range []string{"permission_request", "post_tool_use"} {
		cmd := hookCommand(e)
		if e == "post_tool_use" {
			cmd = waitingHookCommand(e)
		}
		dockerAgent[e] = []any{jsonObject{"matcher": "*", "hooks": []any{jsonObject{"type": "command", "command": cmd}}}}
	}

	return []hookAgent{
		{programs: []string{"claude"}, files: []hookFile{
			{path: "/etc/claude-code/managed-settings.d/" + hookFileName + ".json", data: hookJSON(jsonObject{"hooks": claude})},
		}},
		{programs: []string{"codex"}, files: []hookFile{{path: "/etc/codex/hooks.json", merge: mergeHookFile(codex)}}},
		{programs: []string{"gemini"}, files: []hookFile{{path: "/etc/gemini-cli/settings.json", merge: mergeHookFile(gemini)}}},
		{programs: []string{"copilot"}, files: []hookFile{
			{path: "/etc/github-copilot/policy.d/" + hookFileName + ".json", data: hookJSON(jsonObject{"version": 1, "hooks": copilot})},
		}},
		{programs: []string{"opencode"}, files: []hookFile{
			{path: openCodePluginPath, data: openCodePlugin},
			{path: openCodeConfigPath, data: hookJSON(jsonObject{"$schema": "https://opencode.ai/tui.json", "plugin": []string{openCodePluginPath}})},
		}, envName: "OPENCODE_TUI_CONFIG", envValue: openCodeConfigPath},
		{programs: []string{"kiro-cli", "kiro"}, files: []hookFile{
			{path: ".kiro/hooks/" + hookFileName + ".json", data: hookJSON(jsonObject{"version": "v1", "hooks": kiro})},
		}},
		// JSON is also YAML.
		{programs: []string{"docker-agent", "cagent"}, files: []hookFile{
			{path: ".config/cagent/hooks.d/50-" + hookFileName + ".yaml", data: hookJSON(dockerAgent)},
		}},
	}
}

// hookJSON encodes v with an indent and with no HTML escapes.
func hookJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		panic("agent: encode the hooks: " + err.Error()) // the hooks are constant
	}
	return b.Bytes()
}

// writeAgentHooks writes or removes the hook files for a run of the agent
// session, and adds the variables of the hooks to its environment. An error
// goes to the log: the agent starts also with no hooks.
func (a *agent) writeAgentHooks(spec *execSpec) {
	defer recoverLog(a.log, "write the hooks of the agent")
	on := a.cfg.AgentHooks
	pathEnv := envValue(spec.env, "PATH")
	for _, h := range hookAgents() {
		found := on && slices.ContainsFunc(h.programs, func(name string) bool {
			if filepath.Base(spec.argv[0]) == name {
				return true
			}
			_, err := lookPath(name, pathEnv, spec.dir)
			return err == nil
		})
		if on && !found {
			continue
		}
		written := on
		for _, f := range h.files {
			changed, err := a.writeHookFile(f, on)
			switch {
			case err != nil:
				a.log.printf("write the hooks of %s to %s: %v", h.programs[0], f.path, err)
			case changed && on:
				a.log.printf("wrote the hooks of %s to %s", h.programs[0], f.path)
			case changed:
				a.log.printf("removed the hooks of %s from %s", h.programs[0], f.path)
			}
			if err != nil {
				written = false
				break // the next file can need this one
			}
		}
		if written && h.envName != "" && envValue(spec.env, h.envName) == "" {
			spec.env = append(spec.env, h.envName+"="+h.envValue)
		}
	}
}

// writeHookFile writes f, or removes the hooks of Sandpit from it when on
// is false. It tells if the file changed.
func (a *agent) writeHookFile(f hookFile, on bool) (bool, error) {
	uid, gid, dirMode := os.Geteuid(), os.Getegid(), uint32(0o755)
	base, rel := a.sys.path("/"), strings.TrimPrefix(f.path, "/")
	if !path.IsAbs(f.path) {
		u, err := a.sys.lookupUser(a.cfg.AgentUser)
		if err != nil {
			return false, err
		}
		if !path.IsAbs(u.Home) || path.Clean(u.Home) == "/" {
			return false, fmt.Errorf("the agent user %s has no home folder", u.Name)
		}
		uid, gid, dirMode, base = u.UID, u.GID, 0o700, a.sys.path(path.Clean(u.Home))
	}
	dirfd, err := openHookDir(base, path.Dir(rel), uid, gid, dirMode, on)
	if err != nil {
		if !on && errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer unix.Close(dirfd)
	name := path.Base(rel)
	old, perm, exists, err := readAgentFile(dirfd, name, uid)
	if err != nil {
		return false, err
	}
	data := f.data
	switch {
	case f.merge != nil:
		if !exists && !on {
			return false, nil
		}
		if data, err = f.merge(old, on); err != nil {
			return false, err
		}
	case !on:
		data = nil
	}
	if data == nil {
		if !exists {
			return false, nil
		}
		return true, unix.Unlinkat(dirfd, name, 0)
	}
	if exists && bytes.Equal(old, data) {
		return false, nil
	}
	if len(data) > maxHookFile {
		return false, errAgentFileTooLarge
	}
	if !exists {
		perm = 0o644
	}
	return true, replaceAgentFile(dirfd, name, data, perm, uid, gid, false)
}

// openHookDir opens the folder rel in the folder base. With create, it
// makes the folders that do not exist. It refuses a symbolic link in rel,
// and a folder of another user than uid or root.
func openHookDir(base, rel string, uid, gid int, mode uint32, create bool) (int, error) {
	fd, err := openAgentHome(base, uid)
	if err != nil {
		return -1, err
	}
	for name := range strings.SplitSeq(rel, "/") {
		if create {
			switch err := unix.Mkdirat(fd, name, 0o700); {
			case err == nil:
				// The umask can remove bits of the mode of Mkdirat.
				if os.Geteuid() == 0 {
					err = unix.Fchownat(fd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
				}
				if err == nil {
					err = unix.Fchmodat(fd, name, mode, 0)
				}
				if err != nil {
					unix.Close(fd)
					return -1, fmt.Errorf("make the folder %s: %w", name, err)
				}
			case !errors.Is(err, unix.EEXIST):
				unix.Close(fd)
				return -1, fmt.Errorf("make the folder %s: %w", name, err)
			}
		}
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
				return -1, fmt.Errorf("%s is a symbolic link or not a folder", name)
			}
			return -1, fmt.Errorf("open the folder %s: %w", name, err)
		}
		fd = next
		if err := checkAgentDirOwner(fd, uid); err != nil {
			unix.Close(fd)
			return -1, fmt.Errorf("%s: %w", name, err)
		}
	}
	return fd, nil
}

// mergeHookFile returns a merge function for a JSON file with the key
// "hooks" in the format of Claude Code: each event has a list of groups. A
// group with the path of the command is an old group of Sandpit.
func mergeHookFile(hooks jsonObject) func([]byte, bool) ([]byte, error) {
	return func(old []byte, on bool) ([]byte, error) {
		return editJSONKey(old, "hooks", func(v json.RawMessage) (json.RawMessage, error) {
			events, err := decodeJSONObject(v)
			if err != nil {
				return nil, errors.New("the value of hooks is not a JSON object")
			}
			names := make([]string, 0, len(hooks))
			for name := range hooks {
				names = append(names, name)
			}
			slices.Sort(names)
			if on {
				for _, name := range names {
					if !slices.ContainsFunc(events, func(m jsonMember) bool { return m.key == name }) {
						events = append(events, jsonMember{key: name, value: json.RawMessage("[]")})
					}
				}
			}
			for i := range events {
				var mine []any
				if g, ok := hooks[events[i].key]; ok && on {
					mine = g.([]any)
				}
				if mine == nil && !bytes.Contains(events[i].value, []byte(guestproto.AgentStateDir+"/")) {
					continue // Gemini CLI had other values here too
				}
				v, err := editJSONList(events[i].value, guestproto.AgentStateDir+"/", mine)
				if err != nil {
					return nil, fmt.Errorf("the value of hooks.%s is not a list", events[i].key)
				}
				events[i].value = v
			}
			events = slices.DeleteFunc(events, func(m jsonMember) bool { return m.value == nil })
			if len(events) == 0 {
				return nil, nil
			}
			return compactJSONObject(events)
		})
	}
}

// editJSONKey changes the value of one key of a JSON object. The other
// keys stay. edit gets nil when the key does not exist, and returns nil to
// remove it. The result is nil when the object is empty after the change,
// and it is old when nothing changed.
func editJSONKey(old []byte, key string, edit func(json.RawMessage) (json.RawMessage, error)) ([]byte, error) {
	members, err := decodeJSONObject(old)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(members, func(m jsonMember) bool { return m.key == key })
	var was json.RawMessage
	if i >= 0 {
		was = members[i].value
	}
	now, err := edit(was)
	if err != nil {
		return nil, err
	}
	switch {
	case i < 0 && now == nil, i >= 0 && now != nil && jsonEqual(was, now):
		return old, nil
	case i < 0:
		members = append(members, jsonMember{key: key, value: now})
	case now == nil:
		members = slices.Delete(members, i, i+1)
	default:
		members[i].value = now
	}
	if len(members) == 0 {
		return nil, nil
	}
	return encodeJSONObject(members)
}

// editJSONList removes the items of a JSON list that have the text marker,
// and adds the items mine. The result is nil when the list is empty after
// it.
func editJSONList(list json.RawMessage, marker string, mine []any) (json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(list, &items); err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(v json.RawMessage) bool { return bytes.Contains(v, []byte(marker)) })
	for _, m := range mine {
		var b bytes.Buffer
		if err := json.Compact(&b, hookJSON(m)); err != nil {
			return nil, err
		}
		items = append(items, b.Bytes())
	}
	if len(items) == 0 {
		return nil, nil
	}
	var b bytes.Buffer
	b.WriteByte('[')
	for i, v := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(v)
	}
	b.WriteByte(']')
	return b.Bytes(), nil
}
