package credentials

import (
	"bytes"
	"errors"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/oauth"
)

// keyForms are the known starts of the keys of a service. A service that is
// not in the list has keys with no known start. The order matters: the first
// match tells the service of a value.
var keyForms = []struct {
	service  string
	prefixes []string
}{
	{"anthropic", []string{"sk-ant-"}},
	{"openrouter", []string{"sk-or-"}},
	{"github", []string{"ghp_", "github_pat_", "gho_", "ghu_", "ghs_"}},
	{"google", []string{"AIza", "AQ."}},
	{"groq", []string{"gsk_"}},
	{"kiro", []string{"ksk_"}},
	{"xai", []string{"xai-"}},
	{"openai", []string{"sk-"}},
}

// copilotForms are the starts of the tokens that Copilot CLI takes. They are
// GitHub tokens, but not the classic ones.
var copilotForms = []string{"github_pat_", "gho_", "ghu_"}

// Errors for a value that can never work. They have no part of the value.
var (
	errValueLines       = errors.New("the value has more than one line, or a control character. Give only the key, on one line")
	errValuePlaceholder = errors.New("the value is a placeholder from a sandbox, not a key. Give the real key")
)

// CheckValue checks the form of a new value for a built-in service. It
// returns an error for a value that can never work, and warnings for a value
// that does not look like a key of the service. A server can change the form
// of its keys, so a warning does not stop anything. The texts have no part
// of the value.
//
// An OAuth record, an AWS key and a secret that is not of a service get no
// check here.
func CheckValue(service string, val []byte) (warnings []string, err error) {
	cs, ok := compiled[service]
	if !ok || cs.svc.ValueFormat == ValueAWS || oauth.IsToken(val) {
		return nil, nil
	}
	v := string(bytes.TrimSpace(val))
	if v == "" {
		return nil, nil
	}
	if !httpguts.ValidHeaderFieldValue(v) || strings.Contains(v, "\t") {
		return nil, errValueLines
	}
	if isPlaceholder(v) {
		return nil, errValuePlaceholder
	}
	for _, name := range cs.svc.EnvVars {
		if strings.HasPrefix(v, name+"=") || strings.HasPrefix(v, "export "+name) {
			return []string{"The value starts with the name of the variable " + name + ". Give only the key, not the assignment."}, nil
		}
	}
	if c := v[0]; len(v) > 1 && (c == '"' || c == '\'') && v[len(v)-1] == c {
		return []string{"The value has quotes at its start and its end. The server gets the quotes too, so give the key with no quotes."}, nil
	}
	if strings.ContainsAny(v, " ") {
		return []string{"The value has a space in it. A key of " + service + " has no space."}, nil
	}
	forms := copilotForms
	if service != "copilot" {
		i := slices.IndexFunc(keyForms, func(f struct {
			service  string
			prefixes []string
		}) bool {
			return f.service == service
		})
		if i < 0 {
			return nil, nil
		}
		forms = keyForms[i].prefixes
	}
	other := keyService(v)
	if hasPrefixOf(v, forms) && (service != "openai" || other == "openai") || service == "github" && isClassicToken(v) {
		return nil, nil
	}
	w := "The value does not look like a key of " + service + ". Such a key starts with " + joinOr(forms) + "."
	switch {
	case service == "copilot" && strings.HasPrefix(v, "ghp_"):
		w = "Copilot CLI does not take a classic GitHub token (ghp_). Use a fine-grained token with the permission Copilot Requests."
	case other != "" && other != service:
		w += " It looks like a key of " + other + "."
	}
	return []string{w}, nil
}

// keyService returns the service whose keys start as v does, or "".
func keyService(v string) string {
	for _, f := range keyForms {
		if hasPrefixOf(v, f.prefixes) {
			return f.service
		}
	}
	return ""
}

func hasPrefixOf(v string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(v, p) })
}

// isClassicToken tells if v is a GitHub token of the oldest form: 40
// hexadecimal digits.
func isClassicToken(v string) bool {
	return len(v) == 40 && strings.Trim(v, "0123456789abcdef") == ""
}

// isPlaceholder tells if v is a placeholder of a built-in service: its start
// and 32 random characters.
func isPlaceholder(v string) bool {
	fits := func(format string) bool {
		pre, _, ok := strings.Cut(format, "%s")
		return ok && customPlaceholderFits(v, pre)
	}
	for _, cs := range compiled {
		if fits(cs.svc.PlaceholderFormat) {
			return true
		}
		for _, f := range cs.svc.VarFormats {
			if fits(f) {
				return true
			}
		}
	}
	return customPlaceholderFits(v, DefaultCustomPrefix)
}

// joinOr joins words with commas and "or".
func joinOr(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// serviceAliases are other names of the built-in services: the name of the
// agent or of the product.
var serviceAliases = map[string]string{
	"claude": "anthropic", "claude-code": "anthropic",
	"codex": "openai", "chatgpt": "openai", "gpt": "openai",
	"gemini": "google", "gh": "github", "git": "github",
	"grok": "xai", "x-ai": "xai", "bedrock": "aws", "amazon": "aws",
}

// NearService returns the built-in service that the user can have meant with
// name, or "".
func NearService(name string) string {
	if len(name) > maxCustomEnvName {
		return ""
	}
	name = strings.ToLower(name)
	if s := serviceAliases[name]; s != "" {
		return s
	}
	best, near := 3, ""
	for _, svc := range Services() {
		// A short name is near to many words: allow one change for each
		// three letters.
		if d := config.EditDistance(name, svc.Name); svc.Available() && d < best && d <= max(1, len(svc.Name)/3) {
			best, near = d, svc.Name
		}
	}
	return near
}
