package modelserver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/neterr"
)

const (
	// listTimeout limits one request for the models. A local server answers
	// at once, also while it loads a model.
	listTimeout = 10 * time.Second
	// maxList is the largest model list that the client reads. The list of
	// OpenRouter has some hundred kilobytes.
	maxList = 8 << 20
	// maxModels is the largest number of models that the client keeps.
	maxModels = 10000
	// maxNamed is the largest number of models in a message.
	maxNamed = 8
)

// Model is one model of a server.
type Model struct {
	Name string
	// Context is the context window in tokens, or 0 when the server does
	// not tell it.
	Context int
}

// Client asks model servers for their models. The zero value uses no proxy.
type Client struct {
	// Proxy returns the proxy for a request to a server that is not on this
	// computer, as http.Transport.Proxy does. It can be nil.
	Proxy func(*http.Request) (*url.URL, error)
	// Timeout limits one request. Zero means listTimeout.
	Timeout time.Duration
	// RootCAs are the roots for the certificate of a server. Nil means the
	// roots of the system.
	RootCAs *x509.CertPool
}

// The errors of Models. A caller can use errors.Is and errors.As.
var (
	// ErrNoList tells that the server answers, but does not give its
	// models: it wants a key, or it does not have the call.
	ErrNoList = errors.New("the server does not give a model list")
	// ErrNotServer tells that the answer does not come from a server of
	// models.
	ErrNotServer = errors.New("the answer is not a model list")
)

// StatusError is an answer with an HTTP error status. It matches ErrNoList
// when the status tells that the server is there.
type StatusError struct{ Status int }

func (e *StatusError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("HTTP status %d %s", e.Status, http.StatusText(e.Status)))
}

// Is implements the check of errors.Is.
func (e *StatusError) Is(target error) bool {
	if target != ErrNoList {
		return false
	}
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	}
	return false
}

// Models returns the models of the server. It sends no key, and it follows
// no redirect.
func (c *Client) Models(ctx context.Context, e Endpoint) ([]Model, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = listTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	host := e.Host
	if e.Local {
		host = "localhost"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.origin(host)+e.apiPath()+"/models", nil)
	if err != nil {
		return nil, errors.New("the base URL is not a valid URL")
	}
	req.Header.Set("Accept", "application/json")
	if !e.Provider.OpenAI {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	tr := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: c.RootCAs, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	if e.Local {
		// The address that the gateway uses for a host service, so that the
		// check gives the same result as a request of the sandbox.
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(e.Port)))
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, addr)
		}
	} else {
		tr.Proxy = c.Proxy
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, connectError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{Status: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxList+1))
	if err != nil {
		return nil, connectError(err)
	}
	if len(data) > maxList {
		return nil, ErrNotServer
	}
	return parseModels(data)
}

// connectError makes a short error from an error of package net/http. The
// text of that package has the URL and the names of the calls.
func connectError(err error) error {
	var (
		ne  net.Error
		dns *net.DNSError
		op  *net.OpError
		cv  *tls.CertificateVerificationError
	)
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case neterr.Is(err, syscall.ECONNREFUSED):
		return errors.New("the connection was refused")
	case errors.As(err, &dns) && dns.IsNotFound:
		return errors.New("the host name does not exist")
	case errors.As(err, &cv):
		return errors.New("the certificate of the server is not valid")
	case errors.As(err, &ne) && ne.Timeout():
		return errors.New("no answer in time")
	case errors.As(err, &op) && op.Err != nil:
		return errors.New(op.Err.Error())
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return errors.New(ue.Err.Error())
	}
	return err
}

// parseModels reads a model list in the format of OpenAI or of Anthropic.
// Some servers also tell the context window of a model, each with its own
// key. A model whose name is not valid is not in the result.
func parseModels(data []byte) ([]Model, error) {
	var list struct {
		Data *[]struct {
			ID string `json:"id"`
			// vLLM.
			MaxModelLen float64 `json:"max_model_len"`
			// OpenRouter.
			ContextLength float64 `json:"context_length"`
			// llama.cpp: the window of the server. The window of the
			// training (n_ctx_train) can be larger, so it does not count.
			Meta *struct {
				Ctx float64 `json:"n_ctx"`
			} `json:"meta"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil || list.Data == nil {
		return nil, ErrNotServer
	}
	out := []Model{}
	for _, m := range *list.Data {
		if len(out) == maxModels {
			break
		}
		if CheckName(m.ID) != nil {
			continue
		}
		window := max(m.MaxModelLen, m.ContextLength)
		if m.Meta != nil {
			window = max(window, m.Meta.Ctx)
		}
		if !(window >= MinContext && window <= MaxContext) {
			window = 0
		}
		out = append(out, Model{Name: m.ID, Context: int(window)})
	}
	return out, nil
}

// Find returns the model with the name. Ollama gives a model with no tag
// the tag "latest".
func (p Provider) Find(models []Model, name string) (Model, bool) {
	same := func(a, b string) bool { return a == b }
	if p.Name == Ollama {
		tag := func(s string) string {
			if !strings.Contains(s[strings.LastIndexByte(s, '/')+1:], ":") {
				s += ":latest"
			}
			return s
		}
		same = func(a, b string) bool { return tag(a) == tag(b) }
	}
	for _, m := range models {
		if same(m.Name, name) {
			return m, true
		}
	}
	return Model{}, false
}

// NameList returns the names of some models for a message: first the names
// that are like name, then the others.
func NameList(models []Model, name string) string {
	names := make([]string, len(models))
	for i, m := range models {
		names[i] = m.Name
	}
	slices.SortStableFunc(names, func(a, b string) int { return likeness(b, name) - likeness(a, name) })
	text := strings.Join(names[:min(len(names), maxNamed)], ", ")
	if n := len(names) - maxNamed; n > 0 {
		text += fmt.Sprintf(" and %d more", n)
	}
	return text
}

// likeness returns the length of the longest start of a word of name that
// is in s, with no difference between upper case and lower case.
func likeness(s, name string) int {
	s, best := strings.ToLower(s), 0
	for _, w := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return strings.ContainsRune("/:_-", r) }) {
		for n := len(w); n > best; n-- {
			if strings.Contains(s, w[:n]) {
				best = n
			}
		}
	}
	return best
}
