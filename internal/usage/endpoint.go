package usage

import (
	"net/http"
	"net/url"
	"strings"
)

// Format is the format of the answers of a model API.
type Format uint8

const (
	// FormatNone is an API whose answers Sandpit cannot read.
	FormatNone Format = iota
	FormatAnthropic
	// FormatOpenAI is the Responses API and the Chat Completions API. Other
	// providers use it too.
	FormatOpenAI
	FormatGemini
)

// Who pays for the tokens of a request.
const (
	// BillingAPI is a request with an API key: each token has a price.
	BillingAPI = "api"
	// BillingSubscription is a request with the login of a subscription: a
	// token has no price of its own.
	BillingSubscription = "subscription"
)

// Endpoint is one operation of a model API that gives tokens.
type Endpoint struct {
	// Provider is a name of the table providers, or ProviderOther.
	Provider string
	Format   Format
	// Model is the model in the path, or empty.
	Model string
	// known tells that the host is in the table providers.
	known bool
	// subscription tells that the host serves only subscriptions.
	subscription bool
}

// ProviderOther is the provider of a host that Sandpit does not know, for
// example the model gateway of a company.
const ProviderOther = "other"

// provider is a model API that Sandpit knows. One "*" in a host stands for
// any text.
type provider struct {
	name         string
	hosts        []string
	subscription bool
	// opaque tells that the answers have no numbers that Sandpit can read.
	opaque bool
}

var providers = []provider{
	{name: "anthropic", hosts: []string{"api.anthropic.com"}},
	{name: "openai", hosts: []string{"api.openai.com"}},
	{name: "openai", hosts: []string{"chatgpt.com"}, subscription: true},
	{name: "google", hosts: []string{"generativelanguage.googleapis.com", "aiplatform.googleapis.com", "*-aiplatform.googleapis.com"}},
	{name: "google", hosts: []string{"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com"}, subscription: true},
	{name: "copilot", hosts: []string{"*.githubcopilot.com"}, subscription: true},
	{name: "groq", hosts: []string{"api.groq.com"}},
	{name: "mistral", hosts: []string{"api.mistral.ai"}},
	{name: "openrouter", hosts: []string{"openrouter.ai"}},
	{name: "xai", hosts: []string{"api.x.ai"}},
	{name: "aws", hosts: []string{"bedrock-runtime*.amazonaws.com"}, opaque: true},
	{name: "kiro", hosts: []string{"runtime.*.kiro.dev", "q.*.amazonaws.com"}, subscription: true, opaque: true},
}

// providerOf returns the provider of a host.
func providerOf(host string) (provider, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, p := range providers {
		for _, h := range p.hosts {
			start, end, glob := strings.Cut(h, "*")
			if host == h || glob && len(host) > len(h) && strings.HasPrefix(host, start) && strings.HasSuffix(host, end) {
				return p, true
			}
		}
	}
	return provider{}, false
}

// ProviderOf returns the name of the provider of a model API with the host,
// or "" for a host that is not one.
func ProviderOf(host string) string {
	p, _ := providerOf(host)
	return p.name
}

// Detect tells if a request gives tokens of a model, and in which format.
// path is the escaped path of the request with no query. A request to count
// tokens or to list models gives none.
func Detect(host, method, path string) (Endpoint, bool) {
	p, known := providerOf(host)
	e := Endpoint{Provider: p.name, known: known, subscription: p.subscription}
	if !known {
		e.Provider = ProviderOther
	}
	path = strings.TrimSuffix(path, "/")
	if p.opaque {
		// These APIs answer with a binary stream.
		return e, method == http.MethodPost
	}
	switch {
	case strings.HasSuffix(path, "/responses") && (method == http.MethodPost || method == http.MethodGet):
		// A GET is the WebSocket of the Responses API.
		e.Format = FormatOpenAI
	case method != http.MethodPost:
		return Endpoint{}, false
	case strings.HasSuffix(path, "/v1/messages"):
		e.Format = FormatAnthropic
	case strings.HasSuffix(path, "/chat/completions"), strings.HasSuffix(path, "/responses/compact"):
		e.Format = FormatOpenAI
	default:
		// "/v1beta/models/NAME:generateContent"
		i := strings.LastIndexByte(path, ':')
		if i < 0 {
			return Endpoint{}, false
		}
		switch path[i+1:] {
		case "generateContent", "streamGenerateContent":
			e.Format = FormatGemini
		case "rawPredict", "streamRawPredict":
			e.Format = FormatAnthropic
		default:
			return Endpoint{}, false
		}
		if _, name, ok := strings.Cut(path[:i], "/models/"); ok {
			e.Model = pathModel(name)
		}
	}
	return e, true
}

func pathModel(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		s = u
	}
	return cleanModel(s)
}

// Billing tells who pays for a request, from its host and the kind of its
// credential. It reads the header and keeps nothing of it.
func (e Endpoint) Billing(h http.Header) string {
	if e.subscription {
		return BillingSubscription
	}
	if e.Provider == "anthropic" && h.Get("X-Api-Key") == "" {
		// Claude Code sends the token of a Claude.ai login as a bearer
		// token, and each API key in X-Api-Key.
		scheme, token, _ := strings.Cut(h.Get("Authorization"), " ")
		if strings.EqualFold(scheme, "Bearer") && !strings.HasPrefix(token, "sk-ant-api") {
			return BillingSubscription
		}
	}
	return BillingAPI
}
