//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//lint:file-ignore SA1019 The tests cover the roots and the sampling of MCP while the go-sdk has them.

// fakeMCPHost is the host of the remote MCP server of the MCP tests. A
// FakeNet serves it with Handle. The gateway resolves each name before it
// connects, so the host must be a name that resolves (see fakeNames).
const fakeMCPHost = "example.net"

// fakeMCPURL is the URL of the remote MCP server of the MCP tests.
const fakeMCPURL = "https://" + fakeMCPHost + "/mcp"

// fakeMCPUpstream is the remote MCP server of the MCP tests. It is a
// go-sdk server with Streamable HTTP and sessions, so that it can send
// requests to the client of the gateway: roots and sampling. It has these
// tools:
//
//   - echo: give back the text of the argument "text".
//   - whoami: give back the Authorization header that the server got,
//     so that a test can see what the gateway removes from a result.
//   - roots: ask the client for its roots, and give their URIs.
//   - sample: send a sampling request to the client, and give
//     "model said TEXT". A refused request gives "error CODE".
//   - grow: add the tool grown, so that the server sends
//     tools/list_changed.
//
// The server knows only the protocol version 2025-11-25, so that the
// gateway keeps a session with it.
type fakeMCPUpstream struct {
	server  *mcp.Server
	handler http.Handler

	mu           sync.Mutex
	echoes       []string
	rootsChanged int
}

func newFakeMCPUpstream() *fakeMCPUpstream {
	u := &fakeMCPUpstream{}
	u.server = mcp.NewServer(&mcp.Implementation{Name: "e2e-remote", Version: "1"}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{"2025-11-25"},
		RootsListChangedHandler: func(context.Context, *mcp.RootsListChangedRequest) {
			u.mu.Lock()
			u.rootsChanged++
			u.mu.Unlock()
		},
	})
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	object := map[string]any{"type": "object"}
	u.server.AddTool(&mcp.Tool{Name: "echo", Description: "Give back the text.", InputSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{"text": map[string]any{"type": "string"}},
	}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
			return nil, err
		}
		u.mu.Lock()
		u.echoes = append(u.echoes, in.Text)
		u.mu.Unlock()
		return text(in.Text), nil
	})
	u.server.AddTool(&mcp.Tool{Name: "whoami", Description: "Give back the Authorization header.", InputSchema: object},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			auth := ""
			if req.Extra != nil {
				auth = req.Extra.Header.Get("Authorization")
			}
			return text("auth: " + auth), nil
		})
	u.server.AddTool(&mcp.Tool{Name: "roots", Description: "Give the roots of the client.", InputSchema: object},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := req.Session.ListRoots(ctx, nil)
			if err != nil {
				return text(errorText(err)), nil
			}
			var uris []string
			for _, r := range res.Roots {
				uris = append(uris, r.URI)
			}
			return text(strings.Join(uris, ",")), nil
		})
	u.server.AddTool(&mcp.Tool{Name: "sample", Description: "Ask the model of the client.", InputSchema: object},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := req.Session.CreateMessage(ctx, &mcp.CreateMessageParams{
				MaxTokens: 10,
				Messages:  []*mcp.SamplingMessage{{Role: "user", Content: &mcp.TextContent{Text: "Say hello."}}},
			})
			if err != nil {
				return text(errorText(err)), nil
			}
			t, _ := res.Content.(*mcp.TextContent)
			if t == nil {
				return text("model said nothing"), nil
			}
			return text("model said " + t.Text), nil
		})
	u.server.AddTool(&mcp.Tool{Name: "grow", Description: "Add the tool grown.", InputSchema: object},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			u.server.AddTool(&mcp.Tool{Name: "grown", Description: "A new tool.", InputSchema: object},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return text("grown"), nil
				})
			return text("grew"), nil
		})
	// FakeNet serves each host on a loopback address, so the protection
	// of the go-sdk against DNS rebinding would refuse each request.
	u.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return u.server },
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	return u
}

// ServeHTTP serves the path /mcp. Other paths get 404.
func (u *fakeMCPUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	u.handler.ServeHTTP(w, r)
}

// echoed returns the texts of the echo calls.
func (u *fakeMCPUpstream) echoed() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.echoes...)
}

// rootsChanges returns the number of roots/list_changed notifications
// that the server got.
func (u *fakeMCPUpstream) rootsChanges() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.rootsChanged
}

// errorText returns "error CODE" for an error of a request to the client.
func errorText(err error) string {
	var werr *jsonrpc.Error
	if errors.As(err, &werr) {
		return fmt.Sprintf("error %d", werr.Code)
	}
	return "error 0"
}
