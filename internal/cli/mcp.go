package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/internal/mcpserve"
	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/internal/tokens"
	"github.com/itbm/sandpit/internal/version"
	"github.com/itbm/sandpit/pkg/client"
)

// This file has "sandpit mcp": the MCP server of Sandpit. "sandpit mcp
// serve" gives sandbox tools to an MCP client, for example an orchestrator
// agent (package mcpserve).

// mcpRevokeTimeout limits the revocation of the temporary token when the
// server stops.
const mcpRevokeTimeout = 10 * time.Second

func (a *app) mcpCmd() *cobra.Command {
	cmd := groupCmd("mcp", "MCP server for orchestrator agents")
	cmd.Long = `MCP runs the MCP server of Sandpit. An MCP client, for example an
orchestrator agent, uses the tools of the server to make sandboxes and to
give work to the agents in them.`
	cmd.AddCommand(a.mcpServeCmd())
	return cmd
}

// mcpServeFlags are the flags of "sandpit mcp serve".
type mcpServeFlags struct {
	http      string
	readOnly  bool
	roots     []string
	tools     []string
	tokenFile string
}

func (a *app) mcpServeCmd() *cobra.Command {
	var f mcpServeFlags
	cmd := &cobra.Command{
		Use:   "serve [--http ADDR] [--read-only] [--root PATH]... [--tools LIST] [--token-file FILE]",
		Short: "Serve sandbox tools to an MCP client",
		Long: `Serve runs an MCP server. Its tools list, make, start, stop and remove
sandboxes. They also run commands and agents in sandboxes, read and write
files, review changes and check the network policy. An MCP client, for
example an orchestrator agent, uses the tools to give work to agents in
sandboxes.

By default, the server uses stdin and stdout. The MCP client starts
"sandpit mcp serve" as a local (stdio) server. The server stops when the
client closes stdin, or at SIGINT or SIGTERM.

With --http ADDR, the server listens for Streamable HTTP at
http://ADDR/mcp until you stop it. ADDR must be a loopback address, for
example 127.0.0.1:8765. Each request needs the header
"Authorization: Bearer TOKEN". With --token-file, TOKEN is the token in the
file. Without --token-file, the server makes a random token and writes it
to stderr one time. The server refuses requests from a web page of another
origin and requests with a Host header that is not a loopback address.

When you give no API token, the server makes a temporary token with the
run scope, or with the read scope for --read-only. The daemon keeps this
token in memory only. The token expires after 24 hours, and the server
makes a new token before then. When the daemon refuses the token, for
example after the daemon restarts, the server makes a new token at once.
The server revokes its tokens when it stops. The server uses a token from --token-file, SANDPIT_TOKEN or a saved
host as it is, and makes no token with it.

The scope of the token selects the tools. A read token gives only the
tools that read. --read-only gives only these tools with all tokens. --tools
limits the tools more. The daemon checks the scope again for each request.
No tool can change the policy or the secrets.

` + mcpToolsHelp() + `

A sandbox that the server makes can use a host folder as its workspace
only when the folder is in a --root folder. With no --root, the server
makes only sandboxes with no workspace. A temporary token gets the same
roots, so the daemon also checks them. With a remote daemon, each root is
an absolute folder on the server.

Command output, file content and other data from a sandbox are untrusted.
An agent in a sandbox can write text that tries to give instructions to
the MCP client.`,
		Example: `  claude mcp add sandpit -- sandpit mcp serve --root ~/src/my-app
  sandpit mcp serve --read-only
  sandpit mcp serve --http 127.0.0.1:8765 --tools sandbox_list,sandbox_exec,exec_output`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.mcpServe(cmd, &f)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&f.http, "http", "", "serve Streamable HTTP on this loopback address (HOST:PORT), not on stdin and stdout")
	fs.BoolVar(&f.readOnly, "read-only", false, "give only the tools that read")
	fs.StringArrayVar(&f.roots, "root", nil, "a host folder that sandboxes can use as a workspace (repeat for more)")
	fs.StringSliceVar(&f.tools, "tools", nil, "give only these tools (a list with commas)")
	fs.StringVar(&f.tokenFile, "token-file", "", "read the API token from this file, and use it as the bearer token of --http")
	return cmd
}

// mcpToolsHelp lists the tools for the help of "sandpit mcp serve".
func mcpToolsHelp() string {
	read := mcpserve.ToolNames(mcpserve.ScopeRead)
	var run []string
	for _, name := range mcpserve.ToolNames(mcpserve.ScopeRun) {
		if !slices.Contains(read, name) {
			run = append(run, name)
		}
	}
	return wrapWords("The tools with the read scope: "+strings.Join(read, ", ")+".", "", 76) + "\n\n" +
		wrapWords("The tools that need the run scope: "+strings.Join(run, ", ")+".", "", 76)
}

// mcpServe runs "sandpit mcp serve".
func (a *app) mcpServe(cmd *cobra.Command, f *mcpServeFlags) error {
	// Check the arguments before the server makes a token.
	tools, err := mcpToolList(cmd, f.tools)
	if err != nil {
		return err
	}
	if flagChanged(cmd.Flags(), "tools") && len(tools) == 0 {
		return usagef(cmd, "--tools needs one or more tool names")
	}
	if len(f.roots) > tokens.MaxRoots {
		return usagef(cmd, "give at most %d --root folders", tokens.MaxRoots)
	}
	var ln net.Listener
	if flagChanged(cmd.Flags(), "http") {
		if ln, err = mcpserve.ListenLoopback(f.http); err != nil {
			if isAddrError(err) {
				return usagef(cmd, "--http: %s", strings.TrimPrefix(err.Error(), "mcpserve: "))
			}
			return &cmdError{msg: "cannot listen on " + clean(f.http) + ": " + err.Error()}
		}
		defer ln.Close()
	}
	c, token, err := a.mcpClient(f.tokenFile)
	if err != nil {
		return err
	}
	roots, err := a.mcpRoots(cmd, c, f.roots)
	if err != nil {
		return err
	}

	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	warn := slog.New(slog.NewTextHandler(a.errOut, &slog.HandlerOptions{Level: slog.LevelWarn}))
	acc, err := mcpserve.Acquire(ctx, c, mcpserve.AccessOptions{
		ReadOnly:      f.readOnly,
		Roots:         roots,
		ClientOptions: []client.Option{client.WithUserAgent("sandpit-cli/" + version.Version)},
		Logger:        warn,
	})
	if err != nil {
		return mcpAccessError(err)
	}
	defer func() {
		// The context of the command can be over: use a new one.
		rctx, rcancel := context.WithTimeout(context.Background(), mcpRevokeTimeout)
		defer rcancel()
		if err := acc.Close(rctx); err != nil {
			a.warnf("%s", clean(err.Error()))
		}
	}()
	srv, err := mcpserve.New(mcpserve.Options{
		Client:         acc.Client,
		Scope:          acc.Scope,
		Tools:          tools,
		WorkspaceRoots: roots,
	})
	if err != nil {
		return &sandpitError{msg: strings.TrimPrefix(err.Error(), "mcpserve: "), hint: mcpServeHint(err, f.readOnly)}
	}
	defer srv.Close()

	how := "a temporary token"
	if !acc.Ephemeral {
		how = "your token"
		if acc.TokenName != "" {
			how = "the token " + clean(acc.TokenName)
		}
	}
	if ln == nil {
		a.infof("Serving %d MCP tools on stdin and stdout, with the %s scope of %s.", len(srv.Tools()), acc.Scope, how)
		err = srv.ServeIO(ctx, a.stdin, a.out)
	} else {
		bearer := token
		if bearer == "" {
			if bearer, err = mcpserve.NewBearerToken(); err != nil {
				return &sandpitError{msg: "cannot make the bearer token: " + err.Error()}
			}
		}
		// The client needs the address and the token, so write them also
		// with --quiet.
		fmt.Fprintf(a.errOut, "Serving %d MCP tools at http://%s%s, with the %s scope of %s. Push Ctrl-C to stop.\n",
			len(srv.Tools()), ln.Addr(), mcpserve.HTTPPath, acc.Scope, how)
		if token == "" {
			fmt.Fprintf(a.errOut, "Bearer token (send \"Authorization: Bearer TOKEN\" with each request): %s\n", bearer)
		} else {
			fmt.Fprintln(a.errOut, "Each request needs the header \"Authorization: Bearer TOKEN\" with the token of --token-file.")
		}
		err = srv.ServeHTTPListener(ctx, ln, bearer)
	}
	if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)) {
		// A signal stopped the server: this is the normal end.
		return nil
	}
	return err
}

// mcpToolList checks the names of --tools. The server checks the scope of
// each tool when it starts.
func mcpToolList(cmd *cobra.Command, in []string) ([]string, error) {
	all := mcpserve.ToolNames(mcpserve.ScopeAdmin)
	var out []string
	for _, name := range in {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.Contains(all, name) {
			return nil, usagef(cmd, "--tools: unknown tool %q: use one of %s", name, strings.Join(all, ", "))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// isAddrError tells if an error of ListenLoopback is about the address,
// not about the listener.
func isAddrError(err error) bool {
	var oe *net.OpError
	return !errors.As(err, &oe)
}

// mcpClient returns the client of the server. With a token file, the
// client uses the token of the file in place of the other credentials of
// the host. It also returns that token: the bearer token of --http.
func (a *app) mcpClient(tokenFile string) (*client.Client, string, error) {
	if tokenFile == "" {
		c, err := a.client()
		return c, "", err
	}
	p, err := a.absPath(tokenFile)
	if err != nil {
		return nil, "", &cmdError{msg: err.Error()}
	}
	token, err := mcpserve.ReadTokenFile(p)
	if err != nil {
		hint := "Put one API token in the file, for example the value of: sandpit token create NAME --scope run"
		if errors.Is(err, fs.ErrNotExist) {
			hint = "Check the path of --token-file."
		}
		return nil, "", &sandpitError{msg: err.Error(), hint: hint}
	}
	t, err := a.target()
	if err != nil {
		return nil, "", err
	}
	opts := append(slices.Clone(t.opts), client.WithToken(token))
	c, err := a.d.NewClientOptions(t.host, opts...)
	if err != nil {
		var ud *paths.UnsafeDirError
		if errors.As(err, &ud) {
			return nil, "", &sandpitError{msg: err.Error(), hint: ud.Hint()}
		}
		return nil, "", &sandpitError{msg: err.Error(), hint: remoteHostHint(t.host)}
	}
	a.c, a.tgt = c, t
	return c, token, nil
}

// mcpRoots checks the --root folders. A relative folder is relative to the
// current folder for the local daemon. A remote daemon needs absolute
// folders on the server.
func (a *app) mcpRoots(cmd *cobra.Command, c *client.Client, in []string) ([]string, error) {
	var out []string
	for _, r := range in {
		if strings.TrimSpace(r) == "" {
			return nil, usagef(cmd, "--root needs a folder")
		}
		if c.Remote() {
			if !path.IsAbs(r) {
				return nil, usagef(cmd, "--root %q: give an absolute folder on the server", r)
			}
			r = path.Clean(r)
		} else {
			p, err := a.absPath(r)
			if err != nil {
				return nil, &cmdError{msg: err.Error()}
			}
			r = filepath.Clean(p)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// mcpAccessError adds a hint to an error of mcpserve.Acquire.
func mcpAccessError(err error) error {
	switch {
	case errors.Is(err, context.Canceled), client.IsUnauthenticated(err):
		return err
	case client.IsForbidden(err):
		return &sandpitError{msg: apiMessage(err), hint: "The server makes a temporary token only on the local daemon with no token. Give a token with --token-file or SANDPIT_TOKEN."}
	}
	var ce *client.Error
	var un *client.UnreachableError
	if errors.As(err, &ce) || errors.As(err, &un) {
		return err
	}
	return &sandpitError{msg: strings.TrimPrefix(err.Error(), "mcpserve: ")}
}

// mcpServeHint returns the hint for an error of mcpserve.New.
func mcpServeHint(err error, readOnly bool) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "scope") && readOnly:
		return "--read-only gives only the tools that read. Remove --read-only, or remove the other tools from --tools."
	case strings.Contains(msg, "scope"):
		return "Give only the tools of the scope of the token with --tools, or use a token with a higher scope."
	case strings.Contains(msg, "workspace root"):
		return "Give an existing absolute folder with --root."
	}
	return ""
}
