package mcpserve

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The policy tools: policy_check and policy_log. They only read the
// network policy. No tool of mcp serve can change it.

// Limits of the policy tools.
const (
	defaultLogLimit = 50
	maxLogLimit     = 200
)

func init() {
	register("policy_check", ScopeRead, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "policy_check",
			Description: "Tell if the network policy allows a request from a sandbox, and which rule decides. " +
				"Give a URL, or a host with an optional port, method and path.",
			Annotations: readOnly("Check the network policy"),
		}, s.policyCheck)
	})
	register("policy_log", ScopeRead, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name:        "policy_log",
			Description: "List the last decisions of the network policy for the requests of the sandboxes, at most 200.",
			Annotations: readOnly("Read the network log"),
		}, s.policyLog)
	})
}

type policyCheckIn struct {
	URL     string `json:"url,omitempty" jsonschema:"A URL, for example https://api.github.com/user. It sets the host, the port, the method GET and the path."`
	Host    string `json:"host,omitempty" jsonschema:"A host name or an IP address, when there is no URL."`
	Port    int    `json:"port,omitempty" jsonschema:"The port. The default is 443."`
	Method  string `json:"method,omitempty" jsonschema:"The HTTP method, for example GET."`
	Path    string `json:"path,omitempty" jsonschema:"The HTTP path, for example /user."`
	Sandbox string `json:"sandbox,omitempty" jsonschema:"Check with the rules of this sandbox too."`
}

type policyCheckOut struct {
	Decision  string `json:"decision" jsonschema:"allow, deny or ask."`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	RuleID    string `json:"rule_id"`
	Reason    string `json:"reason"`
	Intercept bool   `json:"intercept,omitempty" jsonschema:"True when the proxy decrypts TLS for the host."`
	Org       bool   `json:"org,omitempty" jsonschema:"True when a rule of the organisation policy decides."`
}

func (s *Server) policyCheck(ctx context.Context, in policyCheckIn) (policyCheckOut, error) {
	if in.URL == "" && in.Host == "" {
		return policyCheckOut{}, toolError("give a url or a host")
	}
	if len(in.URL) > 8192 || len(in.Host) > 512 || len(in.Path) > 8192 || len(in.Method) > 32 {
		return policyCheckOut{}, toolError("an argument is too long")
	}
	if in.Port < 0 || in.Port > 65535 {
		return policyCheckOut{}, toolError("port must be from 1 to 65535")
	}
	req := api.PolicyCheckRequest{}
	if in.URL != "" {
		req.Url = ptr(in.URL)
	}
	if in.Host != "" {
		req.Host = ptr(in.Host)
	}
	if in.Port > 0 {
		req.Port = ptr(in.Port)
	}
	if in.Method != "" {
		req.Method = ptr(in.Method)
	}
	if in.Path != "" {
		req.Path = ptr(in.Path)
	}
	if in.Sandbox != "" {
		if err := checkName(in.Sandbox); err != nil {
			return policyCheckOut{}, err
		}
		req.Sandbox = ptr(in.Sandbox)
	}
	res, err := s.c.CheckPolicy(ctx, req)
	if err != nil {
		return policyCheckOut{}, err
	}
	return policyCheckOut{
		Decision:  string(res.Decision),
		Host:      cleanText(res.Host, 512),
		Port:      res.Port,
		RuleID:    cleanText(res.RuleId, 256),
		Reason:    cleanText(res.Reason, 1024),
		Intercept: res.Intercept,
		Org:       deref(res.Org),
	}, nil
}

type policyLogIn struct {
	Sandbox  string `json:"sandbox,omitempty" jsonschema:"Show only the decisions for this sandbox."`
	Decision string `json:"decision,omitempty" jsonschema:"Show only the decisions allow or deny."`
	Since    string `json:"since,omitempty" jsonschema:"Show only the decisions after this time, in RFC 3339 format, for example 2026-01-02T15:04:05Z."`
	Limit    int    `json:"limit,omitempty" jsonschema:"The largest number of decisions, from 1 to 200. The default is 50."`
}

type logRecord struct {
	Time      string `json:"time"`
	Sandbox   string `json:"sandbox"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Decision  string `json:"decision"`
	RuleID    string `json:"rule_id"`
	PathType  string `json:"path_type"`
	Kind      string `json:"kind,omitempty" jsonschema:"network, or credential-misuse for a blocked secret."`
	Method    string `json:"method,omitempty"`
	Path      string `json:"path,omitempty"`
	Status    int    `json:"status,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Count     int    `json:"count,omitempty" jsonschema:"The number of records that this summary record stands for. A record with no count is one decision."`
	Since     string `json:"since,omitempty" jsonschema:"The time of the first record that a summary record stands for."`
	MCPServer string `json:"mcp_server,omitempty"`
	MCPTool   string `json:"mcp_tool,omitempty"`
	MCPMethod string `json:"mcp_method,omitempty"`
}

type policyLogOut struct {
	Records []logRecord `json:"records"`
}

func (s *Server) policyLog(ctx context.Context, in policyLogIn) (policyLogOut, error) {
	limit := defaultLogLimit
	switch {
	case in.Limit < 0 || in.Limit > maxLogLimit:
		return policyLogOut{}, toolError("limit must be from 1 to %d", maxLogLimit)
	case in.Limit > 0:
		limit = in.Limit
	}
	params := &api.GetPolicyLogParams{Limit: ptr(limit)}
	if in.Sandbox != "" {
		if err := checkName(in.Sandbox); err != nil {
			return policyLogOut{}, err
		}
		params.Sandbox = ptr(in.Sandbox)
	}
	switch in.Decision {
	case "":
	case "allow", "deny":
		params.Decision = ptr(api.GetPolicyLogParamsDecision(in.Decision))
	default:
		return policyLogOut{}, toolError("decision must be allow or deny")
	}
	if in.Since != "" {
		t, err := time.Parse(time.RFC3339, in.Since)
		if err != nil {
			return policyLogOut{}, toolError("since must be a time in RFC 3339 format, for example 2026-01-02T15:04:05Z")
		}
		params.Since = &t
	}
	recs, err := s.c.PolicyLog(ctx, params)
	if err != nil {
		return policyLogOut{}, err
	}
	// Keep the last records when the daemon sends more than the limit.
	if len(recs) > limit {
		recs = recs[len(recs)-limit:]
	}
	out := policyLogOut{Records: []logRecord{}}
	for _, r := range recs {
		out.Records = append(out.Records, logRecord{
			Time:      timeText(&r.Time),
			Sandbox:   cleanText(r.Sandbox, maxName),
			Host:      cleanText(r.Host, 512),
			Port:      r.Port,
			Decision:  string(r.Decision),
			RuleID:    cleanText(r.RuleId, 256),
			PathType:  string(r.PathType),
			Kind:      cleanText(deref(r.Kind), 64),
			Method:    cleanText(deref(r.Method), 32),
			Path:      cleanText(deref(r.Path), 2048),
			Status:    deref(r.Status),
			Reason:    cleanText(deref(r.Reason), 1024),
			Count:     deref(r.Count),
			Since:     timeText(r.Since),
			MCPServer: cleanText(deref(r.McpServer), 128),
			MCPTool:   cleanText(deref(r.McpTool), 128),
			MCPMethod: cleanText(deref(r.McpMethod), 128),
		})
	}
	return out, nil
}
