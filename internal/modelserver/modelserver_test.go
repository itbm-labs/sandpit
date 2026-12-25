package modelserver

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		provider, url           string
		openAI, anthropic, text string
		local                   bool
	}{
		{
			provider: Ollama, local: true, text: "http://localhost:11434",
			openAI:    "http://host.sandpit.internal:11434/v1",
			anthropic: "http://host.sandpit.internal:11434",
		},
		{
			provider: LMStudio, url: "http://127.0.0.1:4000/v1/", local: true, text: "http://localhost:4000/v1",
			openAI:    "http://host.sandpit.internal:4000/v1",
			anthropic: "http://host.sandpit.internal:4000",
		},
		{
			provider: LlamaCPP, url: "HTTP://Host.Docker.Internal:8080", local: true, text: "http://localhost:8080",
			openAI:    "http://host.sandpit.internal:8080/v1",
			anthropic: "http://host.sandpit.internal:8080",
		},
		{
			provider: Ollama, url: "http://0.0.0.0:11434", local: true, text: "http://localhost:11434",
			openAI:    "http://host.sandpit.internal:11434/v1",
			anthropic: "http://host.sandpit.internal:11434",
		},
		{
			provider: VLLM, url: "http://[::1]", local: true, text: "http://localhost",
			openAI:    "http://host.sandpit.internal/v1",
			anthropic: "http://host.sandpit.internal",
		},
		{
			provider: VLLM, url: "http://192.168.1.20:8000", text: "http://192.168.1.20:8000",
			openAI:    "http://192.168.1.20:8000/v1",
			anthropic: "http://192.168.1.20:8000",
		},
		{
			provider: VLLM, url: "https://[fd00::20]:8000/acme", text: "https://[fd00::20]:8000/acme",
			openAI:    "https://[fd00::20]:8000/acme/v1",
			anthropic: "https://[fd00::20]:8000/acme",
		},
		{
			provider: OpenRouter, text: "https://openrouter.ai/api/v1",
			openAI:    "https://openrouter.ai/api/v1",
			anthropic: "https://openrouter.ai/api",
		},
		{
			// The path of an OpenAI-compatible server does not always end
			// with /v1.
			provider: OpenAICompatible, url: "https://generativelanguage.googleapis.com/v1beta/openai/",
			text:   "https://generativelanguage.googleapis.com/v1beta/openai",
			openAI: "https://generativelanguage.googleapis.com/v1beta/openai",
		},
		{
			provider: OpenAICompatible, url: "https://GW.example.com.", text: "https://gw.example.com",
			openAI: "https://gw.example.com/v1",
		},
		{
			provider: AnthropicCompatible, url: "https://gw.example.com/anthropic/v1", text: "https://gw.example.com/anthropic/v1",
			anthropic: "https://gw.example.com/anthropic",
		},
	} {
		e, err := Parse(tc.provider, tc.url)
		if err != nil {
			t.Errorf("Parse(%s, %q): %v", tc.provider, tc.url, err)
			continue
		}
		if e.OpenAIURL() != tc.openAI || e.AnthropicURL() != tc.anthropic || e.Local != tc.local || e.String() != tc.text {
			t.Errorf("Parse(%s, %q) = OpenAI %q, Anthropic %q, local %v, text %q; want %q, %q, %v, %q", tc.provider, tc.url,
				e.OpenAIURL(), e.AnthropicURL(), e.Local, e.String(), tc.openAI, tc.anthropic, tc.local, tc.text)
		}
		// The text is a base URL of the same server.
		if again, err := Parse(tc.provider, e.String()); err != nil || again.OpenAIURL() != tc.openAI || again.AnthropicURL() != tc.anthropic {
			t.Errorf("Parse(%s, %q) again: %+v, %v", tc.provider, e.String(), again, err)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, tc := range []struct{ provider, url, want string }{
		{"olama", "", "not known"},
		{None, "", "not known"},
		{OpenAICompatible, "", "needs a base URL"},
		{Ollama, "localhost:11434", "http://"},
		{Ollama, "ftp://localhost", "http://"},
		{Ollama, "http://", "no host"},
		{Ollama, "http://user:hunter2@localhost:11434", "password"},
		{Ollama, "http://localhost:11434/?a=b", "query"},
		{Ollama, "http://localhost:11434/#", "fragment"},
		{Ollama, "http://localhost:0", "port"},
		{Ollama, "http://localhost:", "port"},
		{Ollama, "http://localhost:70000", "port"},
		{Ollama, "http://localhost:11434/a b", "space"},
		{Ollama, "http://localhost:11434/a\n", "control"},
		{Ollama, "http://localhost:11434/**", "path"},
		{Ollama, "http://localhost:11434/a/../b", "path"},
		{Ollama, "http://localhost:11434/a//b", "path"},
		{Ollama, "http://localhost:11434/%2e%2e/b", "path"},
		{Ollama, "https://localhost:11434", "must start with http://"},
		{VLLM, "http://169.254.169.254/latest", "link-local"},
		{VLLM, "http://[fe80::1%25eth0]:80", "zone"},
		{VLLM, "http://224.0.0.1", "multicast"},
		{VLLM, "http://*.example.com", "host"},
		{VLLM, "http://**", "host"},
		{VLLM, "http://gateway.sandpit.internal:3128", "host"},
		{VLLM, "http://mcp.sandpit.internal", "sandpit.internal"},
		{VLLM, "http://a.localhost:80", "localhost"},
		{VLLM, "https://example.com/" + strings.Repeat("a", MaxURL), "bytes"},
	} {
		e, err := Parse(tc.provider, tc.url)
		if err == nil {
			t.Errorf("Parse(%s, %q) = %+v; want an error with %q", tc.provider, tc.url, e, tc.want)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%s, %q): %q; want %q", tc.provider, tc.url, err, tc.want)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Parse(%s): the error has the password: %q", tc.provider, err)
		}
	}
}

// The paths are valid path patterns of the policy, and they do not have the
// calls that change the models of a server.
func TestPaths(t *testing.T) {
	e, err := Parse(Ollama, "")
	if err != nil {
		t.Fatal(err)
	}
	get, post := e.Paths()
	if want := []string{"/v1/models", "/v1/models/**"}; !slices.Equal(get, want) {
		t.Errorf("GET paths = %q; want %q", get, want)
	}
	want := []string{"/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/responses", "/v1/responses/**", "/v1/messages", "/v1/messages/**"}
	if !slices.Equal(post, want) {
		t.Errorf("POST paths = %q; want %q", post, want)
	}
	if e, err = Parse(AnthropicCompatible, "https://gw.example.com/a~b"); err != nil {
		t.Fatal(err)
	}
	get, post = e.Paths()
	if !slices.Equal(get, []string{"/a~b/v1/models", "/a~b/v1/models/**"}) || !slices.Equal(post, []string{"/a~b/v1/messages", "/a~b/v1/messages/**"}) {
		t.Errorf("the paths of an Anthropic-compatible server = %q, %q", get, post)
	}
	for _, p := range append(get, post...) {
		if _, err := policy.ParseFile([]byte("default: balanced\nrules:\n  - allow: http\n    hosts: [\"a.example\"]\n    paths: [\"" + p + "\"]\n")); err != nil {
			t.Errorf("the path pattern %q: %v", p, err)
		}
	}
	for _, name := range Names() {
		p, ok := Lookup(name)
		if !ok || p.Title == "" || !p.OpenAI && !p.Anthropic {
			t.Errorf("the provider %s = %+v", name, p)
		}
		for _, u := range p.URLs {
			if _, err := Parse(name, u); err != nil {
				t.Errorf("the base URL %s of %s: %v", u, name, err)
			}
		}
	}
}

func TestCheckName(t *testing.T) {
	for _, s := range []string{"coder:30b", "acme/coder-20b", "../models/a.gguf", "hub.example/a/b:Q4_K_M", "a"} {
		if err := CheckName(s); err != nil {
			t.Errorf("CheckName(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "a b", "a\nb", "a\x1b[1m", "-m", "modèle", strings.Repeat("a", MaxName+1), "\xff"} {
		if CheckName(s) == nil {
			t.Errorf("CheckName(%q) accepts the name", s)
		}
	}
	for n, ok := range map[int]bool{0: true, -1: false, 1: false, MinContext: true, MaxContext: true, MaxContext + 1: false} {
		if (CheckContext(n) == nil) != ok {
			t.Errorf("CheckContext(%d) = %v", n, CheckContext(n))
		}
	}
}

func TestSame(t *testing.T) {
	parse := func(provider, u string) Endpoint {
		t.Helper()
		e, err := Parse(provider, u)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	a := parse(Ollama, "http://localhost:11434")
	for u, want := range map[string]bool{
		"http://127.0.0.1:11434/v1": true,
		"http://localhost:11434/":   true,
		"http://localhost:11435":    false,
		"http://192.0.2.1:11434":    false,
	} {
		if got := a.Same(parse(Ollama, u)); got != want {
			t.Errorf("Same(%s) = %v", u, got)
		}
	}
	// The same URL with other APIs is another endpoint.
	if u := "http://192.0.2.1:8000"; parse(OpenAICompatible, u).Same(parse(AnthropicCompatible, u)) {
		t.Error("two APIs are the same endpoint")
	}
}
