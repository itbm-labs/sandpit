// Command fakemcp is a small local (stdio) MCP server for the MCP tests of
// the e2e suite. The tests put it into an image, and the daemon runs it in
// a helper sandbox for a stdio server definition. It reads JSON-RPC
// messages from stdin and writes them to stdout, with the stdio transport
// of the go-sdk.
//
// It has these tools:
//
//   - echo: give back the text of the argument "text".
//   - hostname: give the host name of the helper sandbox.
//   - env: tell if the variable of the argument "name" is set, and give
//     its length. It never gives the value.
//
// The server stops when stdin closes.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// echoIn is the input of the tool echo.
type echoIn struct {
	Text string `json:"text" jsonschema:"the text to give back"`
}

// envIn is the input of the tool env.
type envIn struct {
	Name string `json:"name" jsonschema:"the name of a variable"`
}

// textOut is the output of the tools.
type textOut struct {
	Text string `json:"text"`
}

func text(s string) (*mcp.CallToolResult, textOut, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}, textOut{Text: s}, nil
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("fakemcp: ")
	s := mcp.NewServer(&mcp.Implementation{Name: "e2e-fakemcp", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Give back the text."},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, textOut, error) {
			return text(in.Text)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "hostname", Description: "Give the host name of the sandbox."},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, textOut, error) {
			h, err := os.Hostname()
			if err != nil {
				return nil, textOut{}, err
			}
			return text(h)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "env", Description: "Tell if a variable is set. The value stays secret."},
		func(_ context.Context, _ *mcp.CallToolRequest, in envIn) (*mcp.CallToolResult, textOut, error) {
			v, ok := os.LookupEnv(in.Name)
			if !ok {
				return text("unset")
			}
			return text(fmt.Sprintf("set, %d bytes", len(v)))
		})
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
