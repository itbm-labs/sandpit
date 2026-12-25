package history

import (
	"io"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

const claudeFile = `{"type":"file-history-snapshot","messageId":"m1"}
not JSON
{"type":"user","isMeta":true,"message":{"content":"<local-command-caveat>x</local-command-caveat>"}}
{"type":"user","entrypoint":"cli","cwd":"/src/app","timestamp":"2026-12-25T10:00:00.000Z","message":{"content":"<command-name>/model</command-name>\n<command-args>big</command-args>"}}
{"type":"user","entrypoint":"cli","cwd":"/src/app","timestamp":"2026-12-25T10:01:00Z","message":{"content":[{"type":"text","text":"fix\u001b[31m the test\nplease"},{"type":"image","source":{}}]}}
{"type":"assistant","timestamp":"2026-12-25T10:01:05Z","message":{"content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"I run it."},{"type":"tool_use","name":"Bash","input":{"command":"npm test","description":"d"}}]}}
{"type":"user","timestamp":"2026-12-25T10:01:09Z","message":{"content":[{"type":"tool_result","is_error":true,"content":"` + "```" + `\n1 failed\n` + "```" + `"}]}}
{"type":"assistant","timestamp":"2026-12-25T10:01:15Z","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/src/app/a.js"}}]}}
{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"subagent"}]}}
{"type":"assistant","timestamp":"2026-12-25T10:02:00Z","message":{"content":[{"type":"text","text":"Fixed."}]}}
{"type":"system","subtype":"compact_boundary","timestamp":"2026-12-25T10:03:00Z"}
{"type":"user","isCompactSummary":true,"message":{"content":"summary"}}
{"type":"assistant","message":{"content":[{"type":"text"
`

const claudeMarkdown = "# fix[31m the test\n\n- Agent: claude\n- Folder: /home/me/app\n- Sandbox: box\n- Started: 2026-12-25 10:00 UTC\n- Last change: 2026-12-25 12:00 UTC\n" +
	"\n## User (10:00)\n\n/model big\n" +
	"\n## User (10:01)\n\nfix[31m the test\nplease\n" +
	"\n[image]\n" +
	"\n## Agent (10:01)\n\nI run it.\n" +
	"\n**Tool: Bash**\n\n```\nnpm test\n```\n" +
	"\nError:\n\n````\n```\n1 failed\n```\n````\n" +
	"\n**Tool: Edit**\n\n```\n{\"file_path\":\"/src/app/a.js\"}\n```\n" +
	"\nFixed.\n" +
	"\n_The agent replaced the earlier messages with a summary._\n"

const codexFile = `{"timestamp":"2026-12-25T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/src/app"}}
{"timestamp":"2026-12-25T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}}
{"timestamp":"2026-12-25T10:00:02Z","type":"event_msg","payload":{"type":"user_message","message":"fix the test"}}
{"timestamp":"2026-12-25T10:00:03Z","type":"response_item","payload":{"type":"reasoning","summary":[]}}
{"timestamp":"2026-12-25T10:00:04Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"go test\"]}"}}
{"timestamp":"2026-12-25T10:00:05Z","type":"response_item","payload":{"type":"function_call_output","output":"{\"output\":\"FAIL\",\"metadata\":{\"exit_code\":1}}"}}
{"timestamp":"2026-12-25T10:00:06Z","type":"response_item","payload":{"type":"function_call_output","output":[{"type":"input_text","text":"ok"}]}}
{"timestamp":"2026-12-25T10:00:06Z","type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","input":"*** Begin Patch"}}
{"timestamp":"2026-12-25T10:00:07Z","type":"event_msg","payload":{"type":"token_count","info":null}}
{"timestamp":"2026-12-25T10:00:08Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}}
`

const codexMarkdown = "# fix the test\n\n- Agent: codex\n- Folder: /home/me/app\n- Sandbox: box\n- Started: 2026-12-25 10:00 UTC\n- Last change: 2026-12-25 12:00 UTC\n" +
	"\n## User (10:00)\n\nfix the test\n" +
	"\n## Agent (10:00)\n\n**Tool: shell**\n\n```\ngo test\n```\n" +
	"\nError:\n\n```\nFAIL\n```\n" +
	"\nResult:\n\n```\nok\n```\n" +
	"\n**Tool: apply_patch**\n\n```\n*** Begin Patch\n```\n" +
	"\nDone.\n"

func TestMarkdown(t *testing.T) {
	for _, tt := range []struct{ agent, file, want string }{
		{"claude", claudeFile, claudeMarkdown},
		{"codex", codexFile, codexMarkdown},
	} {
		info, err := Parse(tt.agent, strings.NewReader(tt.file), nil)
		if err != nil || info.Workdir != "/src/app" || info.Headless {
			t.Errorf("%s: Parse = %+v, %v", tt.agent, info, err)
		}
		e := Entry{ID: "0123", Agent: tt.agent, Workspace: "/home/me/app", Sandbox: "box", Updated: clockNow, Info: info}
		var b strings.Builder
		if err := Markdown(&b, e, strings.NewReader(tt.file)); err != nil {
			t.Fatal(err)
		}
		if b.String() != tt.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tt.agent, b.String(), tt.want)
		}
	}
	if err := Markdown(io.Discard, Entry{Agent: "gemini"}, strings.NewReader("")); err != ErrNoTranscript {
		t.Errorf("Markdown of Gemini CLI: %v", err)
	}
}

func TestParseLimits(t *testing.T) {
	line := func(s string) string {
		return `{"type":"user","entrypoint":"sdk-cli","message":{"content":"` + s + `"}}` + "\n"
	}
	in := line(strings.Repeat("a", maxLine)) + line(strings.Repeat("b", maxText+10)) + line("last")
	var items []Item
	info, err := Parse("claude", strings.NewReader(in), func(it Item) error { items = append(items, it); return nil })
	if err != nil || len(items) != 2 || items[0].Cut != 10 || len(items[0].Text) != maxText || items[1].Text != "last" {
		t.Errorf("%d items, %v", len(items), err)
	}
	if !info.Headless || info.Messages != 2 {
		t.Errorf("info = %+v", info)
	}
	if e := (Entry{Info: info}); e.CanContinue() || !e.CanContinuePrompt() {
		t.Error("a conversation with no terminal opens in a terminal, or not with a task")
	}
	info.Workdir = "/elsewhere"
	if (Entry{Workdir: "/src/app", Info: info}).CanContinuePrompt() {
		t.Error("the agent opens a conversation of another folder")
	}
	if _, err := Parse("claude", strings.NewReader(in), func(Item) error { return io.ErrShortWrite }); err != io.ErrShortWrite {
		t.Errorf("the error of emit = %v", err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("claude", claudeFile)
	f.Add("codex", codexFile)
	f.Add("codex", `{"type":"response_item","payload":{"type":"function_call","arguments":"[1]"}}`)
	f.Add("claude", `{"type":"user","cwd":"/a\n","message":{"content":[null,{"type":"tool_result","content":[{"text":1}]}]}}`)
	f.Fuzz(func(t *testing.T, agent, in string) {
		clean := func(s string) {
			for _, r := range s {
				if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
					t.Fatalf("control character %U in %q", r, s)
				}
			}
			if !utf8.ValidString(s) {
				t.Fatalf("bad UTF-8 in %q", s)
			}
		}
		info, err := Parse(agent, strings.NewReader(in), func(it Item) error {
			clean(it.Text)
			clean(it.Tool)
			return nil
		})
		if err != nil && HasTranscript(agent) {
			t.Fatalf("Parse: %v", err)
		}
		clean(info.Title + info.Workdir)
		if strings.ContainsAny(info.Title+info.Workdir, "\n\t") {
			t.Fatalf("a line break in %+v", info)
		}
		var b strings.Builder
		e := Entry{ID: "0123", Agent: agent, Info: info, Updated: time.Unix(0, 0)}
		if err := Markdown(&b, e, strings.NewReader(in)); err != nil && HasTranscript(agent) {
			t.Fatalf("Markdown: %v", err)
		}
		clean(b.String())
	})
}
