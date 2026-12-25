// Package modelserver knows the model servers that a sandbox can use in the
// place of the model service of its agent: the local servers Ollama, LM
// Studio, llama.cpp and vLLM, OpenRouter, and each other server with an
// OpenAI or an Anthropic API.
//
// Parse makes an Endpoint from the name of a provider and a base URL. The
// Endpoint gives the URLs of the server as the sandbox sees them. A server
// on this computer listens on a loopback address, which the guest cannot
// reach, so the guest uses the name host.sandpit.internal (see package
// netconf). Client asks a server for its models, so that a create can tell
// that the server does not run or does not have the model.
//
// This package opens no network access for a sandbox. The sandbox manager
// makes the policy rules from the Endpoint.
package modelserver

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The providers.
const (
	Ollama              = "ollama"
	LMStudio            = "lmstudio"
	LlamaCPP            = "llamacpp"
	VLLM                = "vllm"
	OpenAICompatible    = "openai-compatible"
	AnthropicCompatible = "anthropic-compatible"
	OpenRouter          = "openrouter"
	// None is not a provider. It turns off the model server that the
	// settings give an agent.
	None = "none"
)

// Limits of the text of a request.
const (
	// MaxName is the largest size of a model name, in bytes.
	MaxName = 256
	// MaxURL is the largest size of a base URL, in bytes.
	MaxURL = 1024
	// MinContext and MaxContext are the limits of a context window, in
	// tokens.
	MinContext = 1024
	MaxContext = 100_000_000
)

// Provider is one kind of model server.
type Provider struct {
	// Name is the name in the command line, the API and the settings.
	Name string
	// Title is the name for a message.
	Title string
	// URLs are the default base URLs. The check tries them in this order.
	// Empty means that the user must give a base URL.
	URLs []string
	// OpenAI and Anthropic tell which APIs the server has.
	OpenAI, Anthropic bool
	// Complete tells that the model list of the server has all models, so a
	// model that is not in the list does not exist.
	Complete bool
	// Start tells how to start the server, for a hint.
	Start string
	// Get tells how to get the model %s, for a hint.
	Get string
}

// providers are the known providers. The ports are the default ports in the
// documentation of each server. llama-server had the port 8080 before the
// port 9931.
var providers = []Provider{
	{
		Name: Ollama, Title: "Ollama", URLs: []string{"http://localhost:11434"},
		OpenAI: true, Anthropic: true, Complete: true,
		Start: "ollama serve", Get: "ollama pull %s",
	},
	{
		Name: LMStudio, Title: "LM Studio", URLs: []string{"http://localhost:1234"},
		OpenAI: true, Anthropic: true, Complete: true,
		Start: "lms server start", Get: "lms get %s",
	},
	{
		Name: LlamaCPP, Title: "llama.cpp", URLs: []string{"http://localhost:9931", "http://localhost:8080"},
		OpenAI: true, Anthropic: true, Complete: true,
		Start: "llama-server -m MODEL.gguf --alias NAME",
	},
	{
		Name: VLLM, Title: "vLLM", URLs: []string{"http://localhost:8000"},
		OpenAI: true, Anthropic: true, Complete: true,
		Start: "vllm serve MODEL --served-model-name NAME",
	},
	{Name: OpenAICompatible, Title: "the OpenAI-compatible server", OpenAI: true},
	{Name: AnthropicCompatible, Title: "the Anthropic-compatible server", Anthropic: true},
	{
		Name: OpenRouter, Title: "OpenRouter", URLs: []string{"https://openrouter.ai/api/v1"},
		OpenAI: true, Anthropic: true, Complete: true,
	},
}

// Names returns the names of the providers, in the sequence of the
// documentation.
func Names() []string {
	out := make([]string, len(providers))
	for i, p := range providers {
		out[i] = p.Name
	}
	return out
}

// Lookup returns a provider.
func Lookup(name string) (Provider, bool) {
	for _, p := range providers {
		if p.Name == name {
			p.URLs = slices.Clone(p.URLs)
			return p, true
		}
	}
	return Provider{}, false
}

// Endpoint is the place of a model server.
type Endpoint struct {
	Provider Provider
	// Local tells that the server is on this computer. Host is then
	// netconf.HostName.
	Local bool
	// TLS tells that the server uses https.
	TLS bool
	// Host is the host name or the IP address, as the sandbox uses it.
	Host string
	Port uint16
	// path is the path of the base URL with no slash at its end, for
	// example "/v1" or "".
	path string
}

// ErrNoURL tells that the provider needs a base URL.
var ErrNoURL = errors.New("the provider needs a base URL")

// localNames are the names of this computer in a base URL. The last three
// are its names in a container or in a sandbox.
var localNames = []string{"localhost", "host.docker.internal", "gateway.docker.internal", netconf.HostName}

// Parse checks a base URL and returns its Endpoint. The error is a text for
// the user, and it never holds a password of the URL.
func Parse(provider, baseURL string) (Endpoint, error) {
	p, ok := Lookup(provider)
	if !ok {
		return Endpoint{}, fmt.Errorf("the model provider %q is not known", clip(provider, 40))
	}
	if baseURL == "" {
		if len(p.URLs) == 0 {
			return Endpoint{}, ErrNoURL
		}
		baseURL = p.URLs[0]
	}
	switch {
	case len(baseURL) > MaxURL:
		return Endpoint{}, fmt.Errorf("the base URL has more than %d bytes", MaxURL)
	case !utf8.ValidString(baseURL) || strings.ContainsFunc(baseURL, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return Endpoint{}, errors.New("the base URL has a space or a control character")
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		// The error of package url quotes the URL, which can have a
		// password.
		return Endpoint{}, errors.New("the base URL is not a valid URL")
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return Endpoint{}, errors.New("the base URL must start with http:// or https://")
	case u.User != nil:
		return Endpoint{}, errors.New("the base URL must not have a user name or a password")
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(baseURL, "#"):
		return Endpoint{}, errors.New("the base URL must not have a query or a fragment")
	case u.Hostname() == "":
		return Endpoint{}, errors.New("the base URL has no host")
	}
	e := Endpoint{Provider: p, TLS: u.Scheme == "https", Port: 80}
	if e.TLS {
		e.Port = 443
	}
	if s := u.Port(); s != "" || strings.HasSuffix(u.Host, ":") {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil || n == 0 {
			return Endpoint{}, errors.New("the port of the base URL is not valid")
		}
		e.Port = uint16(n)
	}
	if e.path, err = cleanPath(u); err != nil {
		return Endpoint{}, err
	}
	if err := e.setHost(u.Hostname()); err != nil {
		return Endpoint{}, err
	}
	if e.Local && e.TLS {
		return Endpoint{}, errors.New("the base URL of a server on this computer must start with http://, " +
			"because the sandbox uses another name for this computer, and a certificate does not have that name")
	}
	return e, nil
}

// cleanPath returns the path of a base URL with no slash at its end. It
// accepts only characters that have no meaning in a path pattern of the
// policy.
func cleanPath(u *url.URL) (string, error) {
	path := strings.TrimRight(u.EscapedPath(), "/")
	if path == "" {
		return "", nil
	}
	for _, name := range strings.Split(path[1:], "/") {
		if name == "" || name == "." || name == ".." || strings.ContainsFunc(name, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._~-", r))
		}) {
			return "", errors.New("the path of the base URL can have only letters, digits and the characters / . _ ~ -")
		}
	}
	return path, nil
}

// setHost checks the host of a base URL.
func (e *Endpoint) setHost(host string) error {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if slices.Contains(localNames, host) {
		e.Local, e.Host = true, netconf.HostName
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return errors.New("the address of the base URL must not have a zone")
		}
		ip = ip.Unmap()
		switch {
		case ip.IsLoopback() || ip.IsUnspecified():
			// A server that listens on all addresses shows 0.0.0.0.
			e.Local, e.Host = true, netconf.HostName
			return nil
		case ip.IsLinkLocalUnicast() || ip.IsMulticast():
			// The metadata service of a cloud has a link-local address.
			return errors.New("the base URL has a link-local or a multicast address")
		}
		e.Host = ip.String()
		return nil
	}
	p, err := policy.ParsePattern(host)
	if err != nil || p.Wildcard != "" || p.IsIP() || p.Port != 0 {
		return errors.New("the host of the base URL is not a valid host name")
	}
	if strings.HasSuffix(p.Host, ".localhost") || p.Host == "sandpit.internal" || strings.HasSuffix(p.Host, ".sandpit.internal") {
		return fmt.Errorf("the base URL cannot use the host name %s. For a server on this computer, use localhost", p.Host)
	}
	e.Host = p.Host
	return nil
}

// IP returns the IP address of the server when the base URL has one.
func (e Endpoint) IP() (netip.Addr, bool) {
	ip, err := netip.ParseAddr(e.Host)
	return ip, err == nil
}

// HostPort returns the host and the port, as the sandbox uses them. It is
// also a host pattern of the policy.
func (e Endpoint) HostPort() string { return net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port))) }

// scheme returns the scheme of the URLs.
func (e Endpoint) scheme() string {
	if e.TLS {
		return "https"
	}
	return "http"
}

// origin returns the scheme and the host with host in the place of e.Host.
// The port is there when it is not the default port of the scheme.
func (e Endpoint) origin(host string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if e.TLS && e.Port != 443 || !e.TLS && e.Port != 80 {
		host += ":" + strconv.Itoa(int(e.Port))
	}
	return e.scheme() + "://" + host
}

// openAIPath returns the path of the OpenAI API. An OpenAI-compatible server
// can have another path than /v1, so a path that the user gives stays.
func (e Endpoint) openAIPath() string {
	if strings.HasSuffix(e.path, "/v1") || e.path != "" && !e.Provider.Anthropic {
		return e.path
	}
	return e.path + "/v1"
}

// anthropicPath returns the path in front of /v1/messages.
func (e Endpoint) anthropicPath() string { return strings.TrimSuffix(e.path, "/v1") }

// OpenAIURL returns the base URL of the OpenAI API in the sandbox, for
// example "http://host.sandpit.internal:11434/v1". It returns "" when the
// server does not have the API.
func (e Endpoint) OpenAIURL() string {
	if !e.Provider.OpenAI {
		return ""
	}
	return e.origin(e.Host) + e.openAIPath()
}

// AnthropicURL returns the base URL of the Anthropic API in the sandbox,
// with no /v1, for example "http://host.sandpit.internal:11434". It returns
// "" when the server does not have the API.
func (e Endpoint) AnthropicURL() string {
	if !e.Provider.Anthropic {
		return ""
	}
	return e.origin(e.Host) + e.anthropicPath()
}

// Same tells if both Endpoints are the same server and the same APIs. Two
// texts of a base URL can be the same Endpoint, for example with and without
// /v1.
func (e Endpoint) Same(o Endpoint) bool {
	return e.OpenAIURL() == o.OpenAIURL() && e.AnthropicURL() == o.AnthropicURL()
}

// String returns the base URL for a message and for the settings: the URL
// as a program on this computer uses it.
func (e Endpoint) String() string {
	host := e.Host
	if e.Local {
		host = "localhost"
	}
	return e.origin(host) + e.path
}

// apiPath returns the path of the API that has the model list.
func (e Endpoint) apiPath() string {
	if e.Provider.OpenAI {
		return e.openAIPath()
	}
	return e.anthropicPath() + "/v1"
}

// Paths returns the path patterns that an agent needs on the server: the
// model list for GET, and the calls of the model for POST. The API of a
// local server has more calls, for example to remove or to load a model.
// They are not in the patterns.
func (e Endpoint) Paths() (get, post []string) {
	if e.Provider.OpenAI {
		p := e.openAIPath()
		get = append(get, p+"/models", p+"/models/**")
		post = append(post, p+"/chat/completions", p+"/completions", p+"/embeddings", p+"/responses", p+"/responses/**")
	}
	if e.Provider.Anthropic {
		p := e.anthropicPath() + "/v1"
		if !slices.Contains(get, p+"/models") {
			get = append(get, p+"/models", p+"/models/**")
		}
		post = append(post, p+"/messages", p+"/messages/**")
	}
	return get, post
}

// CheckName checks the name of a model. The name goes into the environment
// and the configuration files of the agent.
func CheckName(name string) error {
	switch {
	case name == "":
		return errors.New("the model name is empty")
	case len(name) > MaxName:
		return fmt.Errorf("the model name has more than %d bytes", MaxName)
	case !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r >= 0x7f }):
		return errors.New("the model name can have only printable ASCII characters and no space")
	case strings.HasPrefix(name, "-"):
		return errors.New("the model name must not start with a hyphen")
	}
	return nil
}

// CheckContext checks a context window. Zero means that it is not known.
func CheckContext(n int) error {
	if n != 0 && (n < MinContext || n > MaxContext) {
		return fmt.Errorf("the context window must have %d to %d tokens", MinContext, MaxContext)
	}
	return nil
}

// clip limits the length of a text for a message.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + "..."
}
