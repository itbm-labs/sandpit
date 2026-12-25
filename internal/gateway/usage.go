package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/usage"
)

// UsageMeter counts the tokens of the requests to model APIs, and knows the
// budgets of the sandboxes. *usage.Store satisfies it. The methods must be
// safe for concurrent use.
type UsageMeter interface {
	// Add counts one request with the answer a.
	Add(sb usage.Sandbox, e usage.Endpoint, billing string, a usage.Answer)
	// AddUnread counts a connection to host that the gateway does not
	// decrypt. It ignores a host that is not a model API.
	AddUnread(sb usage.Sandbox, host string)
	// Check returns an error with a text for the user when the sandbox used
	// its budget and must send no more requests.
	Check(sb usage.Sandbox) error
}

// overBudgetStatus is the status of a request over the budget. Agents show
// the message of a 400 answer and do not send the request again. They try
// again after a 429 answer, and ask for a new login after a 401 or 403.
const overBudgetStatus = http.StatusBadRequest

func (f *flow) usageSandbox() usage.Sandbox {
	return usage.Sandbox{ID: f.sb.ID, Name: f.sb.Name, Agent: f.sb.Agent}
}

// modelAPI returns the model API of a request whose tokens the gateway
// counts, or nil.
func (f *flow) modelAPI(u *upstream, r *http.Request, path string) *usage.Endpoint {
	if f.g.opts.Usage == nil {
		return nil
	}
	if r.Method == http.MethodGet && !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil
	}
	e, ok := usage.Detect(u.label(), r.Method, path)
	if !ok {
		return nil
	}
	return &e
}

// checkBudget returns an error when the sandbox must send no more requests
// to model APIs. model is nil for another request.
func (f *flow) checkBudget(model *usage.Endpoint) error {
	if model == nil {
		return nil
	}
	return f.g.opts.Usage.Check(f.usageSandbox())
}

// countUnread counts a connection that the gateway does not decrypt.
func (f *flow) countUnread(u *upstream) {
	if f.g.opts.Usage != nil && !u.isHostService() {
		f.g.opts.Usage.AddUnread(f.usageSandbox(), u.label())
	}
}

// countUsage counts the tokens of an answer while the guest reads it. An
// answer with an error has no tokens. header is the header of the request
// with its credential, which tells who pays.
func (p *httpProxy) countUsage(ri *reqInfo, header http.Header, resp *http.Response) {
	if ri.model == nil {
		return
	}
	e, sb, billing := *ri.model, p.f.usageSandbox(), ri.model.Billing(header)
	done := func(a usage.Answer) { p.f.g.opts.Usage.Add(sb, e, billing, a) }
	switch {
	case resp.StatusCode == http.StatusSwitchingProtocols:
		if rwc, ok := resp.Body.(io.ReadWriteCloser); ok {
			resp.Body = usage.NewSocket(rwc, e, done, func() error { return p.f.g.opts.Usage.Check(sb) })
		}
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		coding := resp.Header.Get("Content-Encoding")
		resp.Body = usage.NewBody(resp.Body, e, coding == "" || strings.EqualFold(coding, "identity"), done)
	}
}

// writeOverBudget answers a request over the budget with the error object
// of the API, so that the agent shows the message.
func writeOverBudget(w http.ResponseWriter, format usage.Format, err error) {
	msg := cleanText(err.Error(), 1000)
	var body any
	switch format {
	case usage.FormatAnthropic:
		body = map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": msg}}
	case usage.FormatGemini:
		body = map[string]any{"error": map[string]any{"code": overBudgetStatus, "message": msg, "status": "FAILED_PRECONDITION"}}
	default:
		body = map[string]any{"error": map[string]any{"message": msg, "type": "invalid_request_error", "param": nil, "code": "sandpit_budget_used"}}
	}
	data, merr := json.Marshal(body)
	if merr != nil {
		data = []byte("{}")
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// The Anthropic and OpenAI libraries read this header.
	h.Set("X-Should-Retry", "false")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(overBudgetStatus)
	_, _ = w.Write(data)
}
