// Command mcpclient is a small MCP client for the MCP tests of the e2e
// suite. The tests copy it into a sandbox and run it with sandpit exec.
// It acts as an agent in the guest: it reads the address of the MCP
// gateway from MCP_GATEWAY_URL and the token from MCP_SENTINEL_TOKEN_NAME,
// and uses the Streamable HTTP transport of the go-sdk.
//
// Usage:
//
//	mcpclient [-server NAME] [-want TOOL] [-wait D] list
//	mcpclient [-server NAME] call TOOL [ARGUMENTS]
//	mcpclient [-server NAME] [-bearer TOKEN | -no-token] status
//	mcpclient [-server NAME] session
//
// -server NAME uses the route of one server, MCP_GATEWAY_URL/NAME. The
// default is the route of all servers. The commands are:
//
//   - list: list the tools. With -want, list again until the list has
//     TOOL or until -wait is over.
//   - call: call the tool TOOL. ARGUMENTS is a JSON object.
//   - status: send one initialize request with no MCP client, and give
//     the HTTP status. -bearer sends another token, and -no-token sends
//     no Authorization header.
//   - session: keep one session with roots, sampling and the list-changed
//     notifications. Call the tools roots, sample and grow of the fake
//     server, add a root, and wait for the notification of the new tool.
//
// Each command writes one JSON line to stdout. The line has no token. The
// exit code is 0 when the command got an answer, 1 when it did not, and 2
// for a usage error.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The guest variables of the MCP gateway.
const (
	envURL   = "MCP_GATEWAY_URL"
	envToken = "MCP_SENTINEL_TOKEN_NAME"
)

// maxText is the longest text of a result in the output line.
const maxText = 4096

// output is the JSON line of a command.
type output struct {
	// Tools are the tool names of list and session, in order.
	Tools []string `json:"tools,omitempty"`
	// Text is the text of the result of call.
	Text string `json:"text,omitempty"`
	// IsError is true for a result of call with isError.
	IsError bool `json:"is_error,omitempty"`
	// Code is the JSON-RPC error code of a call that failed.
	Code int64 `json:"code,omitempty"`
	// Status is the HTTP status of status.
	Status int `json:"status,omitempty"`
	// Steps are the results of the steps of session, by name.
	Steps map[string]string `json:"steps,omitempty"`
	// Samples is the number of sampling requests that session got.
	Samples int `json:"samples,omitempty"`
	// ListChanged is true when session got tools/list_changed.
	ListChanged bool `json:"list_changed,omitempty"`
	// Error is the text of an error.
	Error string `json:"error,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcpclient", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", "", "the route of one server")
	want := fs.String("want", "", "list: list again until the list has this tool")
	wait := fs.Duration("wait", 0, "list: the longest time to wait for -want")
	bearer := fs.String("bearer", "", "status: send this token")
	noToken := fs.Bool("no-token", false, "status: send no Authorization header")
	timeout := fs.Duration("timeout", 2*time.Minute, "the longest time for the command")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(stderr, "mcpclient: give a command: list, call, status or session")
		return 2
	}
	base := os.Getenv(envURL)
	if base == "" {
		fmt.Fprintf(stderr, "mcpclient: %s is not set\n", envURL)
		return 2
	}
	endpoint := strings.TrimSuffix(base, "/")
	if *server != "" {
		endpoint += "/" + *server
	}
	token := os.Getenv(envToken)
	ctx, cancel := context.WithTimeout(context.Background(), *timeout+*wait)
	defer cancel()

	var out output
	var err error
	switch cmd := fs.Arg(0); cmd {
	case "list":
		out, err = list(ctx, endpoint, token, *want, *wait)
	case "call":
		if fs.NArg() < 2 || fs.NArg() > 3 {
			fmt.Fprintln(stderr, "mcpclient: call needs TOOL and an optional JSON object")
			return 2
		}
		var callArgs map[string]any
		if fs.NArg() == 3 {
			if err := json.Unmarshal([]byte(fs.Arg(2)), &callArgs); err != nil {
				fmt.Fprintln(stderr, "mcpclient: the arguments are not a JSON object")
				return 2
			}
		}
		out, err = call(ctx, endpoint, token, fs.Arg(1), callArgs)
	case "status":
		send := token
		switch {
		case *noToken:
			send = ""
		case *bearer != "":
			send = *bearer
		}
		out, err = status(ctx, endpoint, send)
	case "session":
		out, err = session(ctx, endpoint, token)
	default:
		fmt.Fprintf(stderr, "mcpclient: unknown command %q\n", cmd)
		return 2
	}
	code := 0
	if err != nil {
		out.Error = short(err.Error())
		var werr *jsonrpc.Error
		if errors.As(err, &werr) {
			out.Code = werr.Code
		}
		code = 1
	}
	line, _ := json.Marshal(out)
	fmt.Fprintln(stdout, string(line))
	return code
}

// short cuts a text to maxText bytes.
func short(s string) string {
	if len(s) > maxText {
		return s[:maxText]
	}
	return s
}

// tokenTransport adds the token of the gateway to each request.
type tokenTransport struct {
	token string
	base  http.RoundTripper
}

func (t *tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(req)
}

// httpClient returns the HTTP client of the MCP client. It takes the proxy
// variables of the guest, as an agent does: NO_PROXY has the name of the
// gateway.
func httpClient(token string) *http.Client {
	return &http.Client{Transport: &tokenTransport{token: token, base: http.DefaultTransport}}
}

// connect starts a session with the client c.
func connect(ctx context.Context, c *mcp.Client, endpoint, token string) (*mcp.ClientSession, error) {
	return c.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: httpClient(token),
		MaxRetries: -1,
	}, nil)
}

func newClient(opts *mcp.ClientOptions) *mcp.Client {
	return mcp.NewClient(&mcp.Implementation{Name: "e2e-mcpclient", Version: "1"}, opts)
}

// toolNames lists the tools of the session.
func toolNames(ctx context.Context, cs *mcp.ClientSession) ([]string, error) {
	var names []string
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return names, err
		}
		names = append(names, t.Name)
	}
	return names, nil
}

func list(ctx context.Context, endpoint, token, want string, wait time.Duration) (output, error) {
	deadline := time.Now().Add(wait)
	for {
		out, err := listOnce(ctx, endpoint, token)
		if want == "" || (err == nil && slices.Contains(out.Tools, want)) || time.Now().After(deadline) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func listOnce(ctx context.Context, endpoint, token string) (output, error) {
	cs, err := connect(ctx, newClient(nil), endpoint, token)
	if err != nil {
		return output{}, err
	}
	defer cs.Close()
	names, err := toolNames(ctx, cs)
	return output{Tools: names}, err
}

// resultText returns the text of the content of a tool result.
func resultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return short(strings.Join(parts, "\n"))
}

func call(ctx context.Context, endpoint, token, tool string, args map[string]any) (output, error) {
	cs, err := connect(ctx, newClient(nil), endpoint, token)
	if err != nil {
		return output{}, err
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return output{}, err
	}
	return output{Text: resultText(res), IsError: res.IsError}, nil
}

// status sends one initialize request and returns the HTTP status. An
// empty token sends no Authorization header.
func status(ctx context.Context, endpoint, token string) (output, error) {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"e2e-mcpclient","version":"1"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(body)))
	if err != nil {
		return output{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return output{}, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return output{Status: resp.StatusCode}, nil
}

// session keeps one session with roots, sampling and the list-changed
// notifications, and calls the tools of the fake server:
//
//   - roots: the roots that the server got from the client.
//   - sample: a sampling request of the server. The client answers
//     "hello", so the result is "model said hello" when the gateway passes
//     the request.
//   - roots-changed: the roots after the client adds a root.
//   - grow: the server adds a tool. The client waits for
//     tools/list_changed and lists the tools again.
func session(ctx context.Context, endpoint, token string) (output, error) {
	out := output{Steps: map[string]string{}}
	var samples atomic.Int32
	changed := make(chan struct{}, 16)
	c := newClient(&mcp.ClientOptions{
		CreateMessageHandler: func(context.Context, *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
			samples.Add(1)
			return &mcp.CreateMessageResult{Model: "e2e", Role: "assistant", Content: &mcp.TextContent{Text: "hello"}}, nil
		},
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	c.AddRoots(&mcp.Root{URI: "file:///workspace", Name: "ws"})
	cs, err := connect(ctx, c, endpoint, token)
	if err != nil {
		return out, err
	}
	defer cs.Close()

	step := func(name, tool string) error {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		out.Steps[name] = resultText(res)
		return nil
	}
	if err := step("roots", "roots"); err != nil {
		return out, err
	}
	if err := step("sample", "sample"); err != nil {
		return out, err
	}
	// A new root: the gateway passes roots/list_changed to the server, and
	// the server asks for the roots again. Wait until it has the new root.
	c.AddRoots(&mcp.Root{URI: "file:///other", Name: "other"})
	for deadline := time.Now().Add(20 * time.Second); ; {
		if err := step("roots-changed", "roots"); err != nil {
			return out, err
		}
		if strings.Contains(out.Steps["roots-changed"], "file:///other") || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	for len(changed) > 0 {
		<-changed
	}
	if err := step("grow", "grow"); err != nil {
		return out, err
	}
	select {
	case <-changed:
		out.ListChanged = true
	case <-time.After(20 * time.Second):
	case <-ctx.Done():
		return out, ctx.Err()
	}
	names, err := toolNames(ctx, cs)
	out.Tools = names
	out.Samples = int(samples.Load())
	return out, err
}
