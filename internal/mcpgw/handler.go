package mcpgw

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The guest side of the broker.
//
// Each request of a guest passes these checks before the MCP server of
// the sandbox reads it:
//
//   - The Host header is mcp.sandpit.internal:8811 or 192.168.127.1:8811.
//   - The request has no Origin header (also not an empty one), so a web
//     page in the guest cannot use the gateway.
//   - The Authorization header is "Bearer <token>" with the token of the
//     sandbox. The broker compares the tokens in constant time.
//   - The path is /mcp or /mcp/<server>, and the broker serves the server.
//
// Then a request with an Mcp-Session-Id header goes to its guest session,
// and an initialize or server/discover request with no session ID starts
// a session when the sandbox has a place for it (see session.go). Each
// other request goes to the stateless MCP server of the route.

// route is the target of the path of a guest request.
type route struct {
	// server is the name of one server, or empty for all servers of the
	// sandbox.
	server string
}

// routePrefix is the path of the route of all servers.
const routePrefix = "/mcp"

// parseRoute returns the route of a request path. The path is /mcp, /mcp/
// or /mcp/<server> with a valid server name. rawPath is the escaped path
// of the URL; it must have no escaped characters, so that "%2F" cannot
// hide a "/".
func parseRoute(path, rawPath string) (route, bool) {
	if rawPath != "" && rawPath != path {
		return route{}, false
	}
	if path == routePrefix || path == routePrefix+"/" {
		return route{}, true
	}
	name, ok := strings.CutPrefix(path, routePrefix+"/")
	if !ok || !validServerName(name) {
		return route{}, false
	}
	return route{server: name}, true
}

// validServerName tells if s follows the rule of server names of
// mcpdef: 1 to 32 lower-case letters, digits and "-", starting with a
// letter or a digit.
func validServerName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// allowedHosts are the Host headers that the broker accepts.
var allowedHosts = []string{
	netconf.MCPName + ":" + strconv.Itoa(netconf.MCPPort),
	netconf.GatewayIP.String() + ":" + strconv.Itoa(netconf.MCPPort),
}

// allowedHost tells if host is an allowed Host header.
func allowedHost(host string) bool {
	host = strings.ToLower(host)
	for _, h := range allowedHosts {
		if host == h {
			return true
		}
	}
	return false
}

// routeKey is the context key of the route of a request.
type routeKey struct{}

// Handler returns the HTTP handler of the MCP gateway of a sandbox. The
// gateway of the sandbox sends each request to mcp.sandpit.internal:8811
// to it. The handler is cheap to make; the state of the sandbox stays in
// the broker until Forget.
func (b *Broker) Handler(sb Sandbox) http.Handler {
	return &sandboxHandler{b: b, sb: sb}
}

// sandboxHandler is the HTTP handler of one sandbox.
type sandboxHandler struct {
	b  *Broker
	sb Sandbox
}

// ServeHTTP implements http.Handler.
func (h *sandboxHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !allowedHost(r.Host) {
		http.Error(w, "The MCP gateway answers only at "+allowedHosts[0]+".", http.StatusForbidden)
		return
	}
	if _, ok := r.Header["Origin"]; ok {
		http.Error(w, "The MCP gateway does not accept requests from web pages.", http.StatusForbidden)
		return
	}
	if !h.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit"`)
		http.Error(w, "The MCP gateway needs the token of the sandbox in the Authorization header.", http.StatusUnauthorized)
		return
	}
	rt, ok := parseRoute(r.URL.Path, r.URL.RawPath)
	if !ok {
		http.Error(w, "Use the path /mcp or /mcp/<server>.", http.StatusNotFound)
		return
	}
	s := h.b.sandbox(h.sb)
	if s == nil {
		http.Error(w, "The MCP gateway is stopping.", http.StatusServiceUnavailable)
		return
	}
	if status, msg := s.checkRoute(rt); status != 0 {
		http.Error(w, msg, status)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), routeKey{}, rt))
	if s.serveSession(w, r, rt) {
		return
	}
	s.sdk.ServeHTTP(w, r)
}

// authorized tells if the request has the token of the sandbox.
func (h *sandboxHandler) authorized(r *http.Request) bool {
	if h.sb.Token == "" {
		return false
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(h.sb.Token)) == 1
}

// getServer returns the MCP server of the route of a request. The
// stateless handler of the go-sdk calls it for each request.
func (s *sandboxState) getServer(r *http.Request) *mcp.Server {
	rt, ok := r.Context().Value(routeKey{}).(route)
	if !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if srv := s.routes[rt.server]; srv != nil {
		return srv
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "sandpit-mcp-gateway", Version: version.Version}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Prompts:   &mcp.PromptCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
	})
	srv.AddReceivingMiddleware(s.middleware(rt))
	if !s.gone {
		s.routes[rt.server] = srv
	}
	return srv
}

// middleware returns the receiving middleware of the MCP server of a
// route. It forwards the requests for tools, prompts and resources to the
// servers of the route, and passes the other requests (initialize, ping,
// server/discover) to the go-sdk.
func (s *sandboxState) middleware(rt route) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "tools/list", "tools/call", "prompts/list", "prompts/get",
				"resources/list", "resources/templates/list", "resources/read":
			default:
				return next(ctx, method, req)
			}
			release, ok := s.acquire()
			if !ok {
				return nil, &jsonrpc.Error{Code: CodeBusy, Message: "The MCP gateway of the sandbox is busy. Try again later."}
			}
			defer release()
			switch r := req.(type) {
			case *mcp.ListToolsRequest:
				return s.list(ctx, rt, kindTools, cursorOf(r.Params))
			case *mcp.ListPromptsRequest:
				return s.list(ctx, rt, kindPrompts, cursorOf(r.Params))
			case *mcp.ListResourcesRequest:
				return s.list(ctx, rt, kindResources, cursorOf(r.Params))
			case *mcp.ListResourceTemplatesRequest:
				return s.list(ctx, rt, kindTemplates, cursorOf(r.Params))
			case *mcp.CallToolRequest:
				return s.callTool(ctx, rt, r)
			case *mcp.GetPromptRequest:
				return s.getPrompt(ctx, rt, r)
			case *mcp.ReadResourceRequest:
				return s.readResource(ctx, rt, r)
			}
			return next(ctx, method, req)
		}
	}
}

// cursorOf returns the cursor of list params, or "".
func cursorOf(p interface{ GetMeta() map[string]any }) string {
	switch v := p.(type) {
	case *mcp.ListToolsParams:
		if v != nil {
			return v.Cursor
		}
	case *mcp.ListPromptsParams:
		if v != nil {
			return v.Cursor
		}
	case *mcp.ListResourcesParams:
		if v != nil {
			return v.Cursor
		}
	case *mcp.ListResourceTemplatesParams:
		if v != nil {
			return v.Cursor
		}
	}
	return ""
}
