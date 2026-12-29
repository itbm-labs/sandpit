package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpserve"
	"github.com/itbm-labs/sandpit/internal/nearest"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has "sandpit mcp". Most commands manage the MCP servers of the
// MCP gateway: the definitions (add, ls, inspect, rm, approve, enable,
// disable), the OAuth logins of remote servers (login, logout) and the MCP
// state of a sandbox (status, tools). "sandpit mcp serve" is the MCP
// server of Sandpit: it gives sandbox tools to an MCP client, for example
// an orchestrator agent (package mcpserve).

// mcpRevokeTimeout limits the revocation of the temporary token when the
// server stops.
const mcpRevokeTimeout = 10 * time.Second

func (a *app) mcpCmd() *cobra.Command {
	cmd := groupCmd("mcp", "Manage the MCP servers of agents, and serve sandbox tools over MCP")
	cmd.Long = `MCP manages the MCP servers that the agents in sandboxes can use. The
daemon has an MCP gateway. The agent of each sandbox gets one MCP server
entry: the gateway at ` + netconf.MCPURL + `. The gateway
sends the requests of the agent to the MCP servers that you add with
"sandpit mcp add".

A remote MCP server has a URL. The gateway connects to it from the host,
and the network policy of the sandbox applies. The gateway adds the
credentials of the server on the host, so the sandbox never gets them. A
local MCP server is a command. It runs in a helper sandbox, never on the
host.

A definition is global, or it is for one sandbox (--sandbox). In a
sandbox, a definition of the sandbox replaces the global definition that
has the same name. The gateway uses only the definitions that are
approved and enabled. A definition that you add is approved at once. A
definition from an environment file (sandpit env up) waits for
"sandpit mcp approve".

The MCP servers give the tool names, the tool descriptions and the error
texts. These texts are untrusted, so the commands show them as escaped
text.

"sandpit mcp serve" is different: it runs the MCP server of Sandpit. An
MCP client on the host, for example an orchestrator agent, uses its tools
to make sandboxes and to give work to the agents in them.`
	cmd.AddCommand(a.mcpLsCmd(), a.mcpAddCmd(), a.mcpInspectCmd(), a.mcpRmCmd(), a.mcpApproveCmd(),
		a.mcpEnableCmd(true), a.mcpEnableCmd(false), a.mcpLoginCmd(), a.mcpLogoutCmd(),
		a.mcpStatusCmd(), a.mcpToolsCmd(), a.mcpServeCmd())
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
		Logger:         warn,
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

// Limits of the MCP text that the CLI shows, in runes. The tool names, the
// tool descriptions and the error texts come from the MCP servers, and a
// definition can come from an environment file, so all this text is
// untrusted. Each such text goes through termtext with one of these limits.
const (
	// maxMCPCell is the longest text in a table cell.
	maxMCPCell = 80
	// maxMCPLine is the longest text on one line of a summary.
	maxMCPLine = 1000
	// maxMCPDescription is the longest tool description in a table.
	maxMCPDescription = 100
	// maxMCPError is the longest error text of a server in a table.
	maxMCPError = 160
	// maxMCPReason is the longest error text of a server on its own line.
	// The end of the text has the error output of a local server.
	maxMCPReason = 1000
	// maxMCPRowServers is the largest number of servers that the MCP row
	// of sandpit inspect names.
	maxMCPRowServers = 8
)

// mcpNameRE is the form of the name of an MCP server definition, as in the
// API (McpName).
var mcpNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// mcpCell makes MCP text safe for one table cell.
func mcpCell(s string) string { return termtext.OneLine(s, maxMCPCell) }

// mcpLine makes MCP text safe for one line of a summary.
func mcpLine(s string) string { return termtext.OneLine(s, maxMCPLine) }

// checkMCPName checks the name of an MCP server definition.
func checkMCPName(cmd *cobra.Command, name string) error {
	if !mcpNameRE.MatchString(name) {
		return usagef(cmd, "bad MCP server name %q: use 1 to 32 lower-case letters, digits and -, and start with a letter or a digit", name)
	}
	return nil
}

// mcpScopeFlag returns the --sandbox flag for a command line in a hint, or
// "" for the global scope.
func mcpScopeFlag(sandbox string) string {
	if sandbox == "" || sandbox == "global" {
		return ""
	}
	return " --sandbox " + clean(sandbox)
}

// mcpScopeText describes a scope for a message: "global" or "sandbox S".
func mcpScopeText(scope string) string {
	if scope == "" || scope == "global" {
		return "global"
	}
	return "sandbox " + clean(scope)
}

// mcpDefError adds a hint to an error of a call about one definition.
func mcpDefError(err error, sandbox string) error {
	if client.IsNotFound(err) {
		return &sandpitError{msg: apiMessage(err), hint: "See the MCP server definitions with: sandpit mcp ls" + mcpScopeFlag(sandbox)}
	}
	return err
}

// mcpOn tells if a definition is enabled. A definition with no value is
// enabled, as in the daemon.
func mcpOn(srv *api.McpServer) bool { return srv.Enabled == nil || *srv.Enabled }

// mcpTarget returns the URL of a remote server, or the command of a local
// server.
func mcpTarget(srv *api.McpServer) string {
	if srv.Transport == api.McpTransportStdio {
		return quoteArgs(deref(srv.Command))
	}
	return str(srv.Url)
}

// quoteArgs joins the arguments of a command for a display. It quotes an
// argument that is empty or that has white space or a quote.
func quoteArgs(argv []string) string {
	out := make([]string, 0, len(argv))
	for _, s := range argv {
		if s == "" || strings.ContainsAny(s, " \t\n\"'\\") {
			s = strconv.Quote(s)
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// mcpAuthText tells how the gateway authenticates to a server, and if the
// secret or the login is ready.
func mcpAuthText(srv *api.McpServer) string {
	state := ""
	if srv.AuthState != nil {
		state = string(*srv.AuthState)
	}
	a := srv.Auth
	switch {
	case a != nil && a.Oauth != nil && *a.Oauth:
		switch state {
		case string(api.McpServerAuthStateLoginNeeded):
			return "oauth (login needed)"
		case string(api.McpServerAuthStateLoginExpired):
			return "oauth (login expired)"
		}
		return "oauth"
	case a != nil && str(a.Secret) != "":
		s := "secret " + str(a.Secret)
		if state == string(api.McpServerAuthStateMissing) {
			s += " (missing)"
		}
		return s
	}
	return "none"
}

// mcpSpecOf returns the spec of a definition: the definition without the
// fields that the daemon sets. It also leaves out the source, so a put of
// the spec gives the source user.
func mcpSpecOf(srv *api.McpServer) (api.McpServerSpec, error) {
	var spec api.McpServerSpec
	err := remarshal(srv, &spec)
	spec.Source = nil
	return spec, err
}

// sameMCPSpec tells if two definitions have the same spec, apart from the
// enabled field.
func sameMCPSpec(x, y *api.McpServer) bool {
	sx, err1 := mcpSpecOf(x)
	sy, err2 := mcpSpecOf(y)
	if err1 != nil || err2 != nil {
		return false
	}
	sx.Enabled, sy.Enabled = nil, nil
	bx, err1 := json.Marshal(sx)
	by, err2 := json.Marshal(sy)
	return err1 == nil && err2 == nil && string(bx) == string(by)
}

// onOff returns "on" or "off".
func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// mcpHasLogin tells if a definition has OAuth tokens on the host.
func mcpHasLogin(srv *api.McpServer) bool {
	return srv.AuthState != nil && (*srv.AuthState == api.McpServerAuthStateOauth || *srv.AuthState == api.McpServerAuthStateLoginExpired)
}

func (a *app) mcpLsCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:     "ls [--sandbox NAME]",
		Aliases: []string{"list"},
		Short:   "List the MCP server definitions",
		Long: `Ls lists the MCP server definitions of all scopes. With --sandbox, ls lists
the definitions that the sandbox can use: the global definitions, and the
definitions of the sandbox in their place.

TARGET is the URL of a remote server, or the command of a local server.
AUTH tells how the gateway authenticates to the server: none, a secret, or
an OAuth login on the host. "(missing)" tells that the secret does not
exist. "(login needed)" tells that you must log in with "sandpit mcp
login".`,
		Example: `  sandpit mcp ls
  sandpit mcp ls --sandbox claude-my-app`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			params := &api.ListMcpServersParams{}
			if sandbox != "" {
				params.Sandbox = &sandbox
			}
			list, err := c.ListMCPServers(cmd.Context(), params)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.McpServer{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, srv := range list {
					fmt.Fprintln(a.out, mcpCell(str(srv.Name)))
				}
				return nil
			}
			t := newTable(a.out, "NAME", "SCOPE", "TRANSPORT", "TARGET", "AUTH", "APPROVED", "ENABLED", "SOURCE")
			for i := range list {
				srv := &list[i]
				source := ""
				if srv.Source != nil {
					source = string(*srv.Source)
				}
				t.row(mcpCell(str(srv.Name)), mcpCell(str(srv.Scope)), mcpCell(string(srv.Transport)), mcpCell(mcpTarget(srv)),
					mcpCell(mcpAuthText(srv)), yesNo(srv.Approved != nil && *srv.Approved), yesNo(mcpOn(srv)), mcpCell(source))
			}
			return t.flush()
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "list the definitions that this sandbox can use")
	return cmd
}

// mcpAddFlags are the flags of "sandpit mcp add".
type mcpAddFlags struct {
	sandbox string
	replace bool
	stdio   bool
	sse     bool
	// The flags of a remote server.
	authSecret  string
	authKind    string
	authHeader  string
	oauth       bool
	clientID    string
	oauthScopes []string
	headers     []string
	// The flags of a local server.
	image      string
	env        []string
	secrets    []string
	allowHosts []string
	cpus       cpuCount
	memory     string
	disk       string
	// The flags of all servers.
	allowTools []string
	denyTools  []string
	prefix     string
	timeout    time.Duration
	agents     []string
	forward    []string
	disabled   bool
}

// mcpRemoteFlags are the flags of "sandpit mcp add" for a remote server
// only.
var mcpRemoteFlags = []string{"sse", "auth-secret", "auth-kind", "auth-header", "oauth", "oauth-client-id", "oauth-scope", "header"}

// mcpLocalFlags are the flags of "sandpit mcp add" for a local server
// only.
var mcpLocalFlags = []string{"image", "env", "secret", "allow-host", "cpus", "memory", "disk"}

func (a *app) mcpAddCmd() *cobra.Command {
	var f mcpAddFlags
	cmd := &cobra.Command{
		Use:   "add NAME URL [flags] | add NAME [flags] -- COMMAND [ARG...]",
		Short: "Add an MCP server definition",
		Long: `Add adds the definition of an MCP server. The definition is approved at
once. NAME has 1 to 32 lower-case letters, digits and -.

A remote server has a URL: https, or http to an IP address. The default
transport is Streamable HTTP. Use --sse for a server with the old HTTP
transport with server-sent events. The gateway connects to the server from
the host, and the network policy of the sandbox applies.

A local server is a command after --. The daemon runs the command in a
helper sandbox, never on the host, and never with a shell. The helper
sandbox has the image of --image, or the base image of the settings. The
image must have the program of the command.

The gateway adds the credentials on the host, so the sandbox never gets
them:

  - --auth-secret NAME: the value of the secret NAME (a service or a custom
    secret) goes to the remote server. The default is the header
    "Authorization: Bearer VALUE". --auth-kind header --auth-header H
    sends the value in the header H. --auth-kind basic-password sends it as
    the password of basic authentication.
  - --oauth: the gateway uses an OAuth login on the host. Log in with
    "sandpit mcp login NAME" after the add.
  - --secret VAR=NAME: the local server gets the placeholder of the secret
    NAME in the variable VAR. The gateway of the helper sandbox puts the
    value into the requests to the hosts of the secret.

--header and --env take values that are not secret. The daemon refuses
names that look like credentials. Put a credential into a secret, and use
--auth-secret or --secret.

--allow-tool and --deny-tool take glob patterns of tool names. A deny wins
over an allow. --forward lets the server send requests to the agent:
sampling (the server uses the model of the agent) or elicitation (the
server asks the user a question).

The scope is global, or one sandbox with --sandbox. When the definition
exists, add stops. Give --replace to replace it.`,
		Example: `  sandpit mcp add linear https://mcp.linear.app/mcp --oauth
  sandpit mcp add github https://api.githubcopilot.com/mcp/ --auth-secret github --deny-tool 'delete_*'
  sandpit mcp add search https://mcp.example.com/mcp --auth-secret search-key --auth-kind header --auth-header X-Api-Key --sandbox claude-my-app
  sandpit mcp add fetch --image ghcr.io/example/mcp-fetch:1 -- mcp-server-fetch
  sandpit mcp add gh --secret GITHUB_PERSONAL_ACCESS_TOKEN=github --allow-host api.github.com -- github-mcp-server stdio`,
		Args: minArgs(1, "NAME and a URL, or NAME and a command after --"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, spec, err := mcpAddSpec(cmd, &f, args)
			if err != nil {
				return err
			}
			return a.mcpAdd(cmd, name, spec, &f)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&f.sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	fs.BoolVar(&f.replace, "replace", false, "replace the definition when it exists")
	fs.BoolVar(&f.stdio, "stdio", false, "a local server: the command after -- runs in a helper sandbox (the default when a command follows --)")
	fs.BoolVar(&f.sse, "sse", false, "a remote server with the old HTTP transport with server-sent events")
	fs.StringVar(&f.authSecret, "auth-secret", "", "the secret (a service or a custom secret) whose value the gateway sends to the remote server")
	fs.StringVar(&f.authKind, "auth-kind", "", "how the gateway sends the secret: bearer, header or basic-password (default: bearer)")
	fs.StringVar(&f.authHeader, "auth-header", "", "the header of --auth-kind header, for example X-Api-Key")
	fs.BoolVar(&f.oauth, "oauth", false, "use an OAuth login on the host (see: sandpit mcp login)")
	fs.StringVar(&f.clientID, "oauth-client-id", "", "the OAuth client ID, when the server does not register clients")
	fs.StringArrayVar(&f.oauthScopes, "oauth-scope", nil, "an OAuth scope to ask for (repeatable)")
	fs.StringArrayVar(&f.headers, "header", nil, "a header NAME=VALUE that is not secret (repeatable)")
	fs.StringVar(&f.image, "image", "", "the template of the helper sandbox of a local server (default: the setting templates.base_image)")
	fs.StringArrayVar(&f.env, "env", nil, "an environment variable NAME=VALUE of a local server that is not secret (repeatable)")
	fs.StringArrayVar(&f.secrets, "secret", nil, "an environment variable VAR=SECRET of a local server that gets the placeholder of the secret (repeatable)")
	fs.StringArrayVar(&f.allowHosts, "allow-host", nil, "a host that the helper sandbox of a local server can connect to (repeatable)")
	fs.Var(&f.cpus, "cpus", "the number of CPUs of the helper sandbox (default: the setting mcp.helper.resources)")
	fs.StringVar(&f.memory, "memory", "", "the memory limit of the helper sandbox, for example 1GiB (default: the setting mcp.helper.resources)")
	fs.StringVar(&f.disk, "disk", "", "the disk limit of the helper sandbox, for example 16GiB (default: the setting mcp.helper.resources)")
	fs.StringArrayVar(&f.allowTools, "allow-tool", nil, "a glob pattern of the tools that agents can use (repeatable; default: all tools)")
	fs.StringArrayVar(&f.denyTools, "deny-tool", nil, "a glob pattern of the tools that agents cannot use (repeatable)")
	fs.StringVar(&f.prefix, "prefix", "", "a prefix that the gateway adds to each tool name")
	fs.DurationVar(&f.timeout, "timeout", 0, "the time limit of a tool call, at most 1h (default: the setting mcp.call_timeout)")
	fs.StringArrayVar(&f.agents, "agent", nil, "an agent that gets the server (repeatable; default: all agents)")
	fs.StringSliceVar(&f.forward, "forward", nil, "server requests that the gateway passes to the agent: sampling, elicitation (a list with commas)")
	fs.BoolVar(&f.disabled, "disabled", false, "add the definition turned off (see: sandpit mcp enable)")
	return cmd
}

// mcpAddSpec checks the arguments and the flags of "sandpit mcp add", and
// returns the name and the spec. No error has the value of a header or of
// an environment variable.
func mcpAddSpec(cmd *cobra.Command, f *mcpAddFlags, args []string) (string, api.McpServerSpec, error) {
	var spec api.McpServerSpec
	pre, command := splitDash(cmd, args)
	if len(pre) == 0 {
		return "", spec, usagef(cmd, "add takes NAME URL for a remote server, or NAME -- COMMAND [ARG...] for a local server")
	}
	name := pre[0]
	if err := checkMCPName(cmd, name); err != nil {
		return "", spec, err
	}
	fs := cmd.Flags()
	if len(command) > 0 || f.stdio {
		if len(pre) != 1 {
			return "", spec, usagef(cmd, "a local server takes no URL: give NAME, then the command after --, for example: sandpit mcp add fetch -- mcp-server-fetch")
		}
		if len(command) == 0 {
			return "", spec, usagef(cmd, "--stdio needs a command after --, for example: sandpit mcp add fetch --stdio -- mcp-server-fetch")
		}
		for _, n := range mcpRemoteFlags {
			if flagChanged(fs, n) {
				return "", spec, usagef(cmd, "--%s is for a remote server (a URL), not for a command", n)
			}
		}
		spec.Transport = api.McpTransportStdio
		spec.Command = &command
		if err := mcpLocalSpec(cmd, f, &spec); err != nil {
			return "", spec, err
		}
	} else {
		if len(pre) != 2 {
			return "", spec, usagef(cmd, "add takes NAME URL for a remote server, or NAME -- COMMAND [ARG...] for a local server")
		}
		for _, n := range mcpLocalFlags {
			if flagChanged(fs, n) {
				return "", spec, usagef(cmd, "--%s is for a local server (a command after --), not for a URL", n)
			}
		}
		spec.Transport = api.McpTransportHTTP
		if f.sse {
			spec.Transport = api.McpTransportSSE
		}
		u := pre[1]
		if strings.TrimSpace(u) == "" {
			return "", spec, usagef(cmd, "the URL is empty")
		}
		spec.Url = &u
		if err := mcpRemoteSpec(cmd, f, &spec); err != nil {
			return "", spec, err
		}
	}
	if err := mcpCommonSpec(cmd, f, &spec); err != nil {
		return "", spec, err
	}
	return name, spec, nil
}

// mcpRemoteSpec adds the flags of a remote server to spec: the headers
// and the authentication.
func mcpRemoteSpec(cmd *cobra.Command, f *mcpAddFlags, spec *api.McpServerSpec) error {
	fs := cmd.Flags()
	if len(f.headers) > 0 {
		h, err := mcpPairs(cmd, "header", f.headers)
		if err != nil {
			return err
		}
		spec.Headers = &h
	}
	switch {
	case f.oauth:
		if f.authSecret != "" || flagChanged(fs, "auth-kind") || flagChanged(fs, "auth-header") {
			return usagef(cmd, "--oauth uses a login, not a secret: do not give --auth-secret, --auth-kind or --auth-header with it")
		}
		auth := api.McpAuth{Oauth: ptr(true)}
		if f.clientID != "" {
			auth.ClientId = &f.clientID
		}
		if len(f.oauthScopes) > 0 {
			scopes := slices.Clone(f.oauthScopes)
			auth.Scopes = &scopes
		}
		spec.Auth = &auth
	case f.authSecret != "":
		if flagChanged(fs, "oauth-client-id") || flagChanged(fs, "oauth-scope") {
			return usagef(cmd, "--oauth-client-id and --oauth-scope need --oauth")
		}
		auth := api.McpAuth{Secret: &f.authSecret}
		kind := f.authKind
		if kind == "" && f.authHeader != "" {
			kind = string(api.McpAuthKindHeader)
		}
		switch api.McpAuthKind(kind) {
		case "":
		case api.McpAuthKindBearer, api.McpAuthKindBasicPassword:
			if f.authHeader != "" {
				return usagef(cmd, "--auth-header is for --auth-kind header only")
			}
			k := api.McpAuthKind(kind)
			auth.Kind = &k
		case api.McpAuthKindHeader:
			if f.authHeader == "" {
				return usagef(cmd, "--auth-kind header needs the name of the header: give --auth-header NAME")
			}
			k := api.McpAuthKindHeader
			auth.Kind, auth.Header = &k, &f.authHeader
		default:
			return usagef(cmd, "unknown --auth-kind %q: use bearer, header or basic-password", kind)
		}
		spec.Auth = &auth
	default:
		for _, n := range []string{"auth-kind", "auth-header"} {
			if flagChanged(fs, n) {
				return usagef(cmd, "--%s needs --auth-secret", n)
			}
		}
		for _, n := range []string{"oauth-client-id", "oauth-scope"} {
			if flagChanged(fs, n) {
				return usagef(cmd, "--%s needs --oauth", n)
			}
		}
	}
	return nil
}

// mcpLocalSpec adds the flags of a local server to spec: the image, the
// variables, the secrets, the network and the resources of the helper
// sandbox.
func mcpLocalSpec(cmd *cobra.Command, f *mcpAddFlags, spec *api.McpServerSpec) error {
	if f.image != "" {
		spec.Image = &f.image
	}
	if len(f.env) > 0 {
		env, err := mcpPairs(cmd, "env", f.env)
		if err != nil {
			return err
		}
		spec.Env = &env
	}
	if len(f.secrets) > 0 {
		sec, err := mcpPairs(cmd, "secret", f.secrets)
		if err != nil {
			return err
		}
		spec.Secrets = &sec
	}
	if len(f.allowHosts) > 0 {
		hosts := slices.Clone(f.allowHosts)
		spec.NetworkAllow = &hosts
	}
	var res api.Resources
	set := false
	if f.cpus > 0 {
		res.Cpus, set = ptr(int(f.cpus)), true
	}
	for _, sz := range []struct {
		flag, val string
		dst       **int64
	}{{"memory", f.memory, &res.MemoryBytes}, {"disk", f.disk, &res.DiskBytes}} {
		if sz.val == "" {
			continue
		}
		n, err := config.ParseByteSize(sz.val)
		if err != nil || n <= 0 {
			return usagef(cmd, "bad --%s %q: use a size such as 1GiB", sz.flag, sz.val)
		}
		*sz.dst, set = &n, true
	}
	if set {
		spec.Resources = &res
	}
	return nil
}

// mcpCommonSpec adds the flags of all servers to spec.
func mcpCommonSpec(cmd *cobra.Command, f *mcpAddFlags, spec *api.McpServerSpec) error {
	if len(f.allowTools) > 0 {
		v := slices.Clone(f.allowTools)
		spec.ToolsAllow = &v
	}
	if len(f.denyTools) > 0 {
		v := slices.Clone(f.denyTools)
		spec.ToolsDeny = &v
	}
	if f.prefix != "" {
		spec.ToolPrefix = &f.prefix
	}
	switch {
	case f.timeout < 0:
		return usagef(cmd, "--timeout must not be negative")
	case f.timeout > time.Hour:
		return usagef(cmd, "--timeout must be at most 1h")
	case f.timeout%time.Second != 0:
		return usagef(cmd, "--timeout must be a whole number of seconds")
	case f.timeout > 0:
		secs := int(f.timeout / time.Second)
		spec.TimeoutSeconds = &secs
	}
	if len(f.agents) > 0 {
		v := slices.Clone(f.agents)
		spec.Agents = &v
	}
	if len(f.forward) > 0 {
		var fw []api.McpForward
		for _, v := range f.forward {
			v = strings.TrimSpace(v)
			switch api.McpForward(v) {
			case api.McpForwardSampling, api.McpForwardElicitation:
				if !slices.Contains(fw, api.McpForward(v)) {
					fw = append(fw, api.McpForward(v))
				}
			default:
				return usagef(cmd, "unknown --forward value %q: use sampling or elicitation", v)
			}
		}
		spec.Forward = &fw
	}
	if f.disabled {
		spec.Enabled = ptr(false)
	}
	return nil
}

// mcpPairs parses the NAME=VALUE values of a flag. The errors name the
// flag and the position of the value, never the value: a value can be
// sensitive although the daemon refuses names of credentials.
func mcpPairs(cmd *cobra.Command, flag string, list []string) (map[string]string, error) {
	out := make(map[string]string, len(list))
	for i, kv := range list {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, usagef(cmd, "bad --%s value %d: use NAME=VALUE", flag, i+1)
		}
		if _, dup := out[k]; dup {
			return nil, usagef(cmd, "--%s %s is given more than one time", flag, k)
		}
		out[k] = v
	}
	return out, nil
}

// mcpAdd puts a new definition, or replaces one with --replace.
func (a *app) mcpAdd(cmd *cobra.Command, name string, spec api.McpServerSpec, f *mcpAddFlags) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	scope := secretScope(f.sandbox)
	verb := "added"
	old, err := c.MCPServer(ctx, scope, name)
	switch {
	case err == nil && !f.replace:
		return &cmdError{
			msg:  fmt.Sprintf("the MCP server %s exists in the %s scope", name, mcpScopeText(scope)),
			hint: fmt.Sprintf("Give --replace to replace it. See it with: sandpit mcp inspect %s%s", name, mcpScopeFlag(f.sandbox)),
		}
	case err == nil:
		verb = "replaced"
	case !client.IsNotFound(err):
		return err
	}
	srv, err := c.PutMCPServer(ctx, scope, name, spec)
	if err != nil {
		return err
	}
	switch {
	case a.jsonOut():
		if err := a.printJSON(srv); err != nil {
			return err
		}
	case a.quiet:
		fmt.Fprintln(a.out, name)
	default:
		fmt.Fprintf(a.out, "MCP server %s is %s for %s.\n", name, verb, mcpScopeText(scope))
	}
	if old != nil && old.Source != nil && *old.Source == api.McpServerSourceEnv {
		a.warnf("the definition came from an environment file. It now has the source user, so sandpit env down does not remove it.")
	}
	a.mcpNoSandbox(ctx, c, name, f.sandbox)
	a.mcpPrivateAddress(ctx, c, str(spec.Url), f.sandbox)
	a.mcpNextSteps(srv, f.sandbox)
	return nil
}

// mcpNoSandbox warns when no sandbox has the name of the scope: the
// definition then applies to nothing. This is not an error, because a
// definition can come before its sandbox.
func (a *app) mcpNoSandbox(ctx context.Context, c *client.Client, name, sandbox string) {
	if sandbox == "" {
		return
	}
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return
	}
	near := ""
	for _, sb := range list {
		if sb.Name == sandbox {
			return
		}
		if len(sandbox) > 3 && nearest.Distance(sb.Name, sandbox) <= 2 {
			near = " Did you mean " + clean(sb.Name) + "?"
		}
	}
	a.warnf("no sandbox %s exists.%s The definition applies when you make a sandbox with this name. To remove the definition, run: sandpit mcp rm %s%s",
		clean(sandbox), near, name, mcpScopeFlag(sandbox))
}

// mcpPrivateAddress warns when the URL of a remote server has a private,
// loopback or unspecified address that no rule allows. The gateway needs no rule for the
// other servers. A check that fails gives no warning.
func (a *app) mcpPrivateAddress(ctx context.Context, c *client.Client, u, sandbox string) {
	p, err := url.Parse(u)
	if err != nil {
		return
	}
	ip, err := netip.ParseAddr(p.Hostname())
	if err != nil || !ip.IsPrivate() && !ip.IsLoopback() && !ip.Unmap().IsUnspecified() {
		return
	}
	req := api.PolicyCheckRequest{Url: &u}
	if sandbox != "" {
		req.Sandbox = &sandbox
	}
	res, err := c.CheckPolicy(ctx, req)
	if err != nil || res.Decision != api.PolicyCheckResultDecisionDeny || res.RuleId != policy.RulePrivateAddress {
		return
	}
	h := a.allowHint(api.NetworkRecord{Host: res.Host, Port: res.Port, RuleId: res.RuleId, PathType: api.PathTypeMcp, Sandbox: sandbox})
	addr := clean(net.JoinHostPort(res.Host, strconv.Itoa(res.Port)))
	if !h.isCommand {
		a.warnf("the gateway cannot connect to %s. %s", addr, h.text)
		return
	}
	a.warnf("the network policy blocks private addresses, so the gateway cannot connect to %s. To allow it, run: %s", addr, h.text)
}

// mcpNextSteps tells the user what a definition needs before the gateway
// can use it: an approval, a login or a secret.
func (a *app) mcpNextSteps(srv *api.McpServer, sandbox string) {
	name := mcpCell(str(srv.Name))
	if srv.Approved != nil && !*srv.Approved {
		a.infof("The definition waits for an approval. Approve it with: sandpit mcp approve %s%s", name, mcpScopeFlag(sandbox))
	}
	if !mcpOn(srv) {
		a.infof("The definition is off. Turn it on with: sandpit mcp enable %s%s", name, mcpScopeFlag(sandbox))
	}
	if srv.AuthState == nil {
		return
	}
	switch *srv.AuthState {
	case api.McpServerAuthStateLoginNeeded, api.McpServerAuthStateLoginExpired:
		a.infof("Log in to the server on the host with: sandpit mcp login %s%s", name, mcpScopeFlag(sandbox))
	case api.McpServerAuthStateMissing:
		secret := ""
		if srv.Auth != nil {
			secret = mcpCell(str(srv.Auth.Secret))
		}
		a.warnf("the secret %s does not exist. Set it with: sandpit secret set %s (or sandpit secret set-custom for a custom secret)", secret, secret)
	}
}

func (a *app) mcpInspectCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:   "inspect NAME [--sandbox NAME]",
		Short: "Show an MCP server definition",
		Long: `Inspect shows an MCP server definition. The table shows the names of the
headers and of the environment variables, but not their values. Use
--format json to see all the fields.`,
		Args: exactArgs(1, "one MCP server NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkMCPName(cmd, args[0]); err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			srv, err := c.MCPServer(cmd.Context(), secretScope(sandbox), args[0])
			if err != nil {
				return mcpDefError(err, sandbox)
			}
			if a.jsonOut() {
				return a.printJSON(srv)
			}
			printMCPServer(a.out, srv, maxMCPLine)
			return nil
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

// printMCPServer writes the details of a definition. It writes the names
// of the headers and of the environment variables, but not their values.
// All text goes through termtext, with at most limit runes on each line.
// With limit 0, it cuts no text: approve shows all of a definition, so that
// the end of a long command cannot hide behind the ellipsis. The daemon
// limits the size of each field.
func printMCPServer(w io.Writer, srv *api.McpServer, limit int) {
	line := func(s string) string { return termtext.OneLine(s, limit) }
	t := newTable(w)
	t.row("Name:", line(str(srv.Name)))
	t.row("Scope:", line(str(srv.Scope)))
	if srv.Source != nil {
		t.row("Source:", line(string(*srv.Source)))
	}
	t.row("Approved:", yesNo(srv.Approved != nil && *srv.Approved))
	t.row("Enabled:", yesNo(mcpOn(srv)))
	t.row("Transport:", line(string(srv.Transport)))
	if srv.Transport == api.McpTransportStdio {
		t.row("Command:", line(mcpTarget(srv)))
		image := str(srv.Image)
		if image == "" {
			image = "(default: the setting templates.base_image)"
		}
		t.row("Image:", line(image))
		t.row("Environment:", line(strings.Join(sortedKeys(deref2(srv.Env)), ", ")))
		var sec []string
		for _, k := range sortedKeys(deref2(srv.Secrets)) {
			sec = append(sec, k+"="+deref2(srv.Secrets)[k])
		}
		t.row("Secrets:", line(strings.Join(sec, ", ")))
		t.row("Network:", line(strings.Join(deref(srv.NetworkAllow), ", ")))
		if r := srv.Resources; r != nil {
			var res []string
			if r.Cpus != nil {
				res = append(res, plural(*r.Cpus, "CPU"))
			}
			if r.MemoryBytes != nil {
				res = append(res, humanSize(*r.MemoryBytes)+" memory")
			}
			if r.DiskBytes != nil {
				res = append(res, humanSize(*r.DiskBytes)+" disk")
			}
			t.row("Resources:", strings.Join(res, ", "))
		}
	} else {
		t.row("URL:", line(str(srv.Url)))
		t.row("Headers:", line(strings.Join(sortedKeys(deref2(srv.Headers)), ", ")))
		auth := mcpAuthText(srv)
		if a := srv.Auth; a != nil {
			if k := a.Kind; k != nil && str(a.Secret) != "" {
				auth += ", " + string(*k)
				if h := str(a.Header); h != "" {
					auth += " " + h
				}
			}
			if id := str(a.ClientId); id != "" {
				auth += ", client ID " + id
			}
			if s := deref(a.Scopes); len(s) > 0 {
				auth += ", scopes " + strings.Join(s, " ")
			}
		}
		t.row("Auth:", line(auth))
	}
	t.row("Tools allowed:", line(strings.Join(deref(srv.ToolsAllow), ", ")))
	t.row("Tools denied:", line(strings.Join(deref(srv.ToolsDeny), ", ")))
	t.row("Tool prefix:", line(str(srv.ToolPrefix)))
	timeout := "(default: the setting mcp.call_timeout)"
	if srv.TimeoutSeconds != nil && *srv.TimeoutSeconds > 0 {
		timeout = (time.Duration(*srv.TimeoutSeconds) * time.Second).String()
	}
	t.row("Timeout:", timeout)
	agents := "all"
	if a := deref(srv.Agents); len(a) > 0 {
		agents = strings.Join(a, ", ")
	}
	t.row("Agents:", line(agents))
	forward := "none"
	if fw := deref(srv.Forward); len(fw) > 0 {
		var s []string
		for _, v := range fw {
			s = append(s, string(v))
		}
		forward = strings.Join(s, ", ")
	}
	t.row("Forward:", line(forward))
	if srv.CreatedAt != nil {
		t.row("Created:", srv.CreatedAt.Local().Format(time.DateTime))
	}
	_ = t.flush()
}

// deref2 returns the map of p, or nil.
func deref2(p *map[string]string) map[string]string {
	if p == nil {
		return nil
	}
	return *p
}

// sortedKeys returns the keys of m, sorted.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (a *app) mcpRmCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:     "rm NAME... [--sandbox NAME]",
		Aliases: []string{"remove"},
		Short:   "Remove MCP server definitions",
		Long: `Rm removes MCP server definitions. The daemon also removes the helper
sandboxes of a local server, and the OAuth tokens of a remote server. The
sandboxes that run lose the server at their next request to the gateway.`,
		Example: `  sandpit mcp rm github
  sandpit mcp rm fetch --sandbox claude-my-app`,
		Args: minArgs(1, "one or more MCP server NAMEs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, n := range args {
				if err := checkMCPName(cmd, n); err != nil {
					return err
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			scope := secretScope(sandbox)
			return a.each(args, func(name string) error {
				if err := c.DeleteMCPServer(cmd.Context(), scope, name); err != nil {
					return mcpDefError(err, sandbox)
				}
				_, err := fmt.Fprintln(a.out, name)
				return err
			})
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

func (a *app) mcpApproveCmd() *cobra.Command {
	var (
		sandbox string
		yes     bool
	)
	cmd := &cobra.Command{
		Use:   "approve NAME [--sandbox NAME] [--yes]",
		Short: "Approve an MCP server definition",
		Long: `Approve approves an MCP server definition, so that the gateway can use it.
A definition from an environment file (sandpit env up) waits for an
approval. A definition that you add is approved at once. A change of
--forward needs a new approval.

Approve shows the definition and asks first. The definition can come from
a file of a project that you do not control: check the URL, the command
and the secrets before you approve. With --yes, approve does not ask. With
--no-input, or when stdin is not a terminal, approve needs --yes.`,
		Example: `  sandpit mcp approve linear --sandbox claude-my-app
  sandpit mcp approve linear --sandbox claude-my-app --yes`,
		Args: exactArgs(1, "one MCP server NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := checkMCPName(cmd, name); err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			scope := secretScope(sandbox)
			srv, err := c.MCPServer(ctx, scope, name)
			if err != nil {
				return mcpDefError(err, sandbox)
			}
			if srv.Approved != nil && *srv.Approved {
				if a.jsonOut() {
					return a.printJSON(srv)
				}
				_, err := fmt.Fprintf(a.out, "MCP server %s is approved for %s.\n", name, mcpScopeText(scope))
				return err
			}
			if !yes {
				if a.canAsk() {
					fmt.Fprintln(a.errOut, "The definition:")
					printMCPServer(a.errOut, srv, 0)
				}
				if err := a.confirm(fmt.Sprintf("Approve the MCP server %s for %s?", name, mcpScopeText(scope)),
					"sandpit mcp approve "+name+mcpScopeFlag(sandbox)+" --yes"); err != nil {
					return err
				}
			}
			out, err := c.ApproveMCPServer(ctx, scope, name)
			if err != nil {
				return mcpDefError(err, sandbox)
			}
			if a.jsonOut() {
				return a.printJSON(out)
			}
			if _, err := fmt.Fprintf(a.out, "MCP server %s is approved for %s.\n", name, mcpScopeText(scope)); err != nil {
				return err
			}
			out.Approved = nil
			a.mcpNextSteps(out, sandbox)
			return nil
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "approve and do not ask")
	return cmd
}

func (a *app) mcpEnableCmd(on bool) *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:   "enable NAME [--sandbox NAME]",
		Short: "Turn an MCP server definition on",
		Long: `Enable turns an MCP server definition on. The gateway uses only the
definitions that are on.

With --sandbox, enable turns the server on for one sandbox. When the
sandbox has a definition that "sandpit mcp disable --sandbox" made from the
global definition, enable removes it, so that the sandbox uses the global
definition again.

Enable does not change a definition from an environment file that waits
for an approval. Approve it first with "sandpit mcp approve".

The gateway applies the change at the next request of a sandbox. An agent
can keep its old list of tools until it asks for the list again.`,
		Example: `  sandpit mcp enable github
  sandpit mcp enable github --sandbox claude-my-app`,
		Args: exactArgs(1, "one MCP server NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkMCPName(cmd, args[0]); err != nil {
				return err
			}
			return a.mcpSetEnabled(cmd, args[0], sandbox, on)
		},
	}
	if !on {
		cmd.Use = "disable NAME [--sandbox NAME]"
		cmd.Short = "Turn an MCP server definition off"
		cmd.Long = `Disable turns an MCP server definition off. The gateway does not use a
definition that is off, and stops the helper sandbox of a local server.

With --sandbox, disable turns the server off for one sandbox. When the
sandbox has no definition with the name NAME, disable adds a copy of the
global definition to the scope of the sandbox, turned off. This copy hides
the global definition in that sandbox only. "sandpit mcp enable NAME
--sandbox" removes the copy again.

Disable does not change a definition from an environment file that waits
for an approval. The gateway does not use such a definition. Approve it
first with "sandpit mcp approve", or remove it with "sandpit mcp rm".

The gateway applies the change at the next request of a sandbox. An agent
can keep its old list of tools until it asks for the list again.`
		cmd.Example = `  sandpit mcp disable github
  sandpit mcp disable github --sandbox claude-my-app`
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

// mcpSetEnabled turns a definition on or off. With a sandbox that has no
// definition with the name, it turns the global definition on or off for
// that sandbox only (mcpSandboxEnabled).
func (a *app) mcpSetEnabled(cmd *cobra.Command, name, sandbox string, on bool) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	scope := secretScope(sandbox)
	srv, err := c.MCPServer(ctx, scope, name)
	switch {
	case client.IsNotFound(err) && scope != "global":
		return a.mcpSandboxEnabled(ctx, c, name, sandbox, on)
	case err != nil:
		return mcpDefError(err, sandbox)
	}
	fromEnv := srv.Source != nil && *srv.Source == api.McpServerSourceEnv
	if fromEnv && (srv.Approved == nil || !*srv.Approved) {
		// The daemon approves a definition from an environment file when
		// the user puts it. Enable and disable must not approve it with
		// no check by the user.
		return &cmdError{
			msg:  fmt.Sprintf("the MCP server %s comes from an environment file and waits for an approval", name),
			hint: fmt.Sprintf("Check and approve it first with: sandpit mcp approve %s%s", name, mcpScopeFlag(sandbox)),
		}
	}
	if on && scope != "global" && !fromEnv && !mcpOn(srv) && !mcpHasLogin(srv) {
		// A copy of the global definition that disable made: remove
		// it, so that the sandbox uses the global definition again.
		g, gerr := c.MCPServer(ctx, "global", name)
		if gerr == nil && sameMCPSpec(srv, g) {
			if err := c.DeleteMCPServer(ctx, scope, name); err != nil {
				return mcpDefError(err, sandbox)
			}
			if a.jsonOut() {
				if err := a.printJSON(g); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(a.out, "Sandbox %s uses the global definition of the MCP server %s again.\n", clean(sandbox), name)
			}
			if !mcpOn(g) {
				a.warnf("the global definition of %s is off. Turn it on with: sandpit mcp enable %s", name, name)
			}
			return nil
		}
	}
	state := onOff(on)
	if mcpOn(srv) == on {
		if a.jsonOut() {
			return a.printJSON(srv)
		}
		_, err := fmt.Fprintf(a.out, "MCP server %s is %s for %s.\n", name, state, mcpScopeText(scope))
		return err
	}
	spec, err := mcpSpecOf(srv)
	if err != nil {
		return err
	}
	spec.Enabled = &on
	out, err := c.PutMCPServer(ctx, scope, name, spec)
	if err != nil {
		return mcpDefError(err, sandbox)
	}
	if a.jsonOut() {
		if err := a.printJSON(out); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(a.out, "MCP server %s is %s for %s.\n", name, state, mcpScopeText(scope))
	}
	if fromEnv {
		a.warnf("the definition came from an environment file. It now has the source user, so sandpit env down does not remove it.")
	}
	if out.Approved != nil && !*out.Approved {
		a.infof("The definition waits for an approval. Approve it with: sandpit mcp approve %s%s", name, mcpScopeFlag(sandbox))
	}
	return nil
}

// mcpSandboxEnabled turns the global definition name on or off for one
// sandbox that has no definition with that name. To turn it off, it adds a
// copy of the global definition to the scope of the sandbox, turned off.
// It cannot turn on a global definition that is off for one sandbox only.
func (a *app) mcpSandboxEnabled(ctx context.Context, c *client.Client, name, sandbox string, on bool) error {
	g, err := c.MCPServer(ctx, "global", name)
	if err != nil {
		if client.IsNotFound(err) {
			return &sandpitError{
				msg:  fmt.Sprintf("the MCP server %s does not exist in the scope of sandbox %s or in the global scope", name, clean(sandbox)),
				hint: "See the definitions that the sandbox can use with: sandpit mcp ls --sandbox " + sandbox,
			}
		}
		return err
	}
	switch {
	case on && mcpOn(g), !on && !mcpOn(g):
		if a.jsonOut() {
			return a.printJSON(g)
		}
		_, err := fmt.Fprintf(a.out, "MCP server %s is %s for sandbox %s (the global definition).\n", name, onOff(on), clean(sandbox))
		return err
	case on:
		return &cmdError{
			msg:  fmt.Sprintf("the global definition of the MCP server %s is off", name),
			hint: "Turn it on for all sandboxes with: sandpit mcp enable " + name,
		}
	}
	spec, err := mcpSpecOf(g)
	if err != nil {
		return err
	}
	spec.Enabled = ptr(false)
	out, err := c.PutMCPServer(ctx, sandbox, name, spec)
	if err != nil {
		return err
	}
	if a.jsonOut() {
		return a.printJSON(out)
	}
	fmt.Fprintf(a.out, "MCP server %s is off for sandbox %s.\n", name, clean(sandbox))
	a.infof("Sandpit added a copy of the global definition to the scope of the sandbox, turned off. To use the global definition again, run: sandpit mcp enable %s --sandbox %s", name, clean(sandbox))
	return nil
}

func (a *app) mcpLoginCmd() *cobra.Command {
	o := loginOpts{timeout: defaultLoginTimeout}
	cmd := &cobra.Command{
		Use:   "login NAME [--sandbox NAME] [--method browser|manual] [--no-browser] [--timeout 10m]",
		Short: "Log in to a remote MCP server with OAuth on the host",
		Long: `Login runs the OAuth login of a remote MCP server on the host. The server
needs a definition with --oauth. The daemon keeps the tokens on the host,
and refreshes them there. A sandbox never gets the tokens: the gateway
adds them to the requests to the server.

The methods are:

  - browser: login opens the sign-in page in a browser on this computer.
    After the sign-in, the page sends the browser to a loopback address of
    the daemon.
  - manual: you open the sign-in page, and after the sign-in you copy the
    full address from the address bar of the browser. Login asks for the
    address with no echo, and never shows it. When stdin is not a
    terminal, login reads the address from the first line of stdin.

The default method is browser. In an SSH session, on Linux with no DISPLAY
and no WAYLAND_DISPLAY, and on a remote host (--host), the default is
manual. The browser method does not work on a remote host. With
--no-browser, login shows the URL and does not open it.

Login waits until the login is complete, at most for the time of
--timeout. With --timeout 0, only the time limit of the daemon applies.
Ctrl-C cancels the login. With --format json, login writes the operation
of the login as one JSON line when the login starts, and again when the
login is complete.`,
		Example: `  sandpit mcp login linear
  sandpit mcp login linear --method manual
  sandpit mcp login linear --sandbox claude-my-app`,
		Args: exactArgs(1, "one MCP server NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.mcpLogin(cmd, args[0], o)
		},
	}
	cmd.Flags().StringVar(&o.sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	cmd.Flags().StringVar(&o.method, "method", "", "the method: browser or manual (default: browser, or manual when this computer has no browser)")
	cmd.Flags().BoolVar(&o.noBrowser, "no-browser", false, "show the URL, and do not open a browser")
	cmd.Flags().DurationVar(&o.timeout, "timeout", o.timeout, "the longest time to wait for the login; 0 means the time limit of the daemon")
	return cmd
}

// mcpLogin runs the OAuth login of a remote MCP server on the host, as
// oauthLogin does for a service: it starts the login operation, tells the
// user what to do, gives the code of a manual login to the daemon, and
// waits for the end of the login. Ctrl-C and the timeout cancel the login
// on the daemon. No output and no error has the code.
func (a *app) mcpLogin(cmd *cobra.Command, name string, o loginOpts) error {
	if err := checkMCPName(cmd, name); err != nil {
		return err
	}
	switch api.McpLoginRequestMethod(o.method) {
	case "", api.McpLoginRequestMethodBrowser, api.McpLoginRequestMethodManual:
	default:
		return usagef(cmd, "unknown --method %q: use browser or manual", o.method)
	}
	if o.timeout < 0 {
		return usagef(cmd, "--timeout must be 0 or more")
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, stop := a.signalContext(cmd.Context())
	defer stop()
	noDisplay := headless(a.d.Getenv, runtime.GOOS)
	method := api.McpLoginRequestMethod(o.method)
	if method == "" {
		method = api.McpLoginRequestMethodBrowser
		if noDisplay || c.Remote() {
			method = api.McpLoginRequestMethodManual
		}
	}
	if method == api.McpLoginRequestMethodBrowser && c.Remote() {
		return &usageError{
			msg: "a browser login does not work with a remote host: after the sign-in, the browser must open a loopback address of the daemon on the server. Use --method manual.",
			cmd: cmd.CommandPath(),
		}
	}
	if method == api.McpLoginRequestMethodManual && a.noInput && a.term.StdinIsTerminal() {
		return &cmdError{
			msg:  "a manual login needs the address from the browser, and --no-input does not let the CLI ask for it",
			hint: "Run the command without --no-input, or write the address to stdin.",
		}
	}

	scope := secretScope(o.sandbox)
	srv, err := c.MCPServer(ctx, scope, name)
	if err != nil {
		return mcpDefError(err, o.sandbox)
	}
	if srv.Auth == nil || srv.Auth.Oauth == nil || !*srv.Auth.Oauth {
		return &cmdError{
			msg:  fmt.Sprintf("the MCP server %s does not use an OAuth login", name),
			hint: fmt.Sprintf("Add the server again with --oauth: sandpit mcp add %s URL --oauth --replace%s", name, mcpScopeFlag(o.sandbox)),
		}
	}

	// The start is short, and Ctrl-C does not stop it: the CLI needs the
	// ID of the operation to cancel the login on the daemon.
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), loginStartTimeout)
	op, err := c.StartMCPLogin(sctx, scope, name, api.McpLoginRequest{Method: method})
	scancel()
	if err != nil {
		return mcpDefError(err, o.sandbox)
	}
	if ctx.Err() != nil {
		a.cancelLogin(ctx, c, op.Id)
		return errLoginCancelled
	}
	if op.Login == nil {
		a.cancelLogin(ctx, c, op.Id)
		return &sandpitError{msg: "the daemon did not return the data of the login"}
	}
	if a.jsonOut() {
		if err := a.printJSONLine(op); err != nil {
			a.cancelLogin(ctx, c, op.Id)
			return err
		}
	}

	wctx := ctx
	var deadline time.Time
	if o.timeout > 0 {
		var cancel context.CancelFunc
		wctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
		deadline, _ = wctx.Deadline()
	}
	if e := op.Login.ExpiresAt; e != nil && (deadline.IsZero() || e.Before(deadline)) {
		deadline = *e
	}
	final, err := a.runLogin(wctx, c, op, "the MCP server "+name, deadline, !o.noBrowser && !noDisplay)
	if err != nil {
		if final == nil || final.FinishedAt == nil {
			a.cancelLogin(ctx, c, op.Id)
		}
		switch {
		case ctx.Err() != nil:
			return errLoginCancelled
		case wctx.Err() != nil:
			return &cmdError{
				msg:  fmt.Sprintf("the login did not complete in %s", o.timeout),
				hint: fmt.Sprintf("Start the login again: sandpit mcp login %s%s. To wait longer, give --timeout, for example --timeout 15m.", name, mcpScopeFlag(o.sandbox)),
			}
		}
		return err
	}
	if a.jsonOut() {
		if err := a.printJSONLine(final); err != nil {
			return err
		}
		a.loginStoreWarning(ctx, c)
		return nil
	}
	msg := fmt.Sprintf("Logged in to the MCP server %s for %s", name, mcpScopeText(scope))
	if l := final.Login; l != nil && str(l.AccountEmail) != "" {
		msg += " (account " + str(l.AccountEmail) + ")"
	}
	if _, err := fmt.Fprintln(a.out, oneLine(msg)+"."); err != nil {
		return err
	}
	a.infof("The tokens stay on the host. The gateway uses them from the next request of a sandbox.")
	a.loginStoreWarning(ctx, c)
	return nil
}

func (a *app) mcpLogoutCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:   "logout NAME [--sandbox NAME]",
		Short: "Remove the OAuth tokens of a remote MCP server",
		Long: `Logout removes the OAuth tokens of a remote MCP server from the host. The
definition stays. The gateway cannot use the server until you log in again
with "sandpit mcp login".`,
		Args: exactArgs(1, "one MCP server NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := checkMCPName(cmd, name); err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			scope := secretScope(sandbox)
			if err := c.DeleteMCPLogin(cmd.Context(), scope, name); err != nil {
				return mcpDefError(err, sandbox)
			}
			_, err = fmt.Fprintf(a.out, "Logged out of the MCP server %s for %s.\n", name, mcpScopeText(scope))
			return err
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox (default: global)")
	return cmd
}

func (a *app) mcpStatusCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "status SANDBOX [--check]",
		Short: "Show the MCP servers of a sandbox and their state",
		Long: `Status shows the MCP gateway of a sandbox, and the MCP servers that the
sandbox can use, with their state:

  - ready: the gateway is connected to the server.
  - starting: the gateway connects to the server, or starts its helper
    sandbox.
  - stopped: the gateway has no connection yet. It connects at the first
    request of the agent.
  - failed: the server stopped with an error. ERROR tells why.
  - needs_approval: the definition waits for "sandpit mcp approve".
  - needs_login: the server needs "sandpit mcp login".
  - denied: the network policy denies the server.
  - disabled: the definition is off.

TOOLS is the number of tools that agents can use. HELPER is the helper
sandbox of a local server. The error texts come from the servers, so
status shows them as escaped text.

For a stopped server, LAST RESULT is the last known state and its time,
for example from "sandpit mcp tools". TOOLS and ERROR are then of that
time. With --check, the gateway connects to each server now, which can
take up to 30 seconds. The sandbox must run.`,
		Example: `  sandpit mcp status claude-my-app
  sandpit mcp status claude-my-app --check`,
		Args:              exactArgs(1, "one SANDBOX name"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var m *api.SandboxMcp
			if check {
				if _, m, err = runningMCP(cmd.Context(), c, args[0]); m != nil {
					m.Tools = nil
				}
			} else {
				m, err = c.SandboxMCP(cmd.Context(), args[0], false)
			}
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(m)
			}
			gw := "off (the sandbox was made with --no-mcp, it is a helper sandbox, or the setting mcp.gateway is off)"
			if m.Enabled {
				gw = "on at " + m.GatewayUrl
			}
			fmt.Fprintf(a.out, "MCP gateway: %s\n", mcpLine(gw))
			if len(m.Servers) == 0 {
				a.infof("The sandbox has no MCP servers. Add one with: sandpit mcp add NAME URL")
				return nil
			}
			fmt.Fprintln(a.out)
			t := newTable(a.out, "NAME", "SCOPE", "TRANSPORT", "STATE", "TOOLS", "HELPER", "LAST CALL", "LAST RESULT", "ERROR")
			for _, s := range m.Servers {
				last := ""
				if s.LastCallAt != nil {
					last = ago(*s.LastCallAt)
				}
				tools, text := s.Tools, str(s.Error)
				if r := s.LastResult; r != nil {
					tools, text = r.Tools, cmp.Or(str(r.Error), text)
				}
				t.row(mcpCell(s.Name), mcpCell(s.Scope), mcpCell(string(s.Transport)), mcpCell(string(s.State)), strconv.Itoa(tools),
					mcpCell(str(s.Helper)), last, mcpResultCell(s.LastResult), termtext.OneLine(text, maxMCPError))
			}
			if err := t.flush(); err != nil {
				return err
			}
			for _, s := range m.Servers {
				if h := mcpStateHint(s, args[0]); h != "" {
					a.infof("%s", h)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "connect to each server now")
	return cmd
}

func (a *app) mcpToolsCmd() *cobra.Command {
	var server string
	cmd := &cobra.Command{
		Use:   "tools SANDBOX [--server NAME]",
		Short: "List the MCP tools of a sandbox",
		Long: `Tools lists the tools of the MCP servers of a sandbox that runs. The
gateway connects to each server to list its tools, which can take up to
30 seconds. TOOL is the name that the agent sees, with the prefix of the
server. ALLOWED is no for a tool that --allow-tool or --deny-tool of the
definition blocks.

When a server gives no tools, the command tells why on standard error.

The tool names and descriptions come from the MCP servers, so they are
untrusted. Tools shows them as escaped text, and cuts long descriptions.
Use --format json to see the full descriptions.`,
		Example: `  sandpit mcp tools claude-my-app
  sandpit mcp tools claude-my-app --server github`,
		Args:              exactArgs(1, "one SANDBOX name"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			sb, m, err := runningMCP(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			if !m.Enabled {
				return &cmdError{msg: fmt.Sprintf("sandbox %s has no MCP gateway", clean(sb.Name)),
					hint: "See: sandpit mcp status " + sb.Name}
			}
			defer func() {
				for _, s := range m.Servers {
					if server == "" || s.Name == server || s.Scope+"/"+s.Name == server {
						a.mcpNoTools(s, args[0])
					}
				}
			}()
			var tools []api.McpTool
			for _, t := range deref(m.Tools) {
				if server == "" || t.Server == server || strings.HasSuffix(t.Server, "/"+server) {
					tools = append(tools, t)
				}
			}
			sort.SliceStable(tools, func(i, j int) bool {
				if tools[i].Server != tools[j].Server {
					return tools[i].Server < tools[j].Server
				}
				return tools[i].Name < tools[j].Name
			})
			switch {
			case a.jsonOut():
				if tools == nil {
					tools = []api.McpTool{}
				}
				return a.printJSON(tools)
			case a.quiet:
				for _, t := range tools {
					fmt.Fprintln(a.out, termtext.OneLine(t.Name, maxMCPLine))
				}
				return nil
			}
			tb := newTable(a.out, "SERVER", "TOOL", "ALLOWED", "DESCRIPTION")
			for _, t := range tools {
				tb.row(mcpCell(t.Server), mcpCell(t.Name), yesNo(t.Allowed), termtext.OneLine(str(t.Description), maxMCPDescription))
			}
			return tb.flush()
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "list only the tools of this MCP server")
	return cmd
}

// mcpRow adds the MCP row of "sandpit inspect" to t: the helper of a
// helper sandbox, or the MCP gateway of a sandbox with the state of its
// servers. m is nil when the daemon did not give the MCP state.
func mcpRow(t *table, sb *api.Sandbox, m *api.SandboxMcp) {
	if h := sb.Helper; h != nil {
		t.row("MCP helper:", mcpLine(fmt.Sprintf("runs the MCP server %s for sandbox %s", h.Server, h.Parent)))
		return
	}
	if m == nil {
		return
	}
	if !m.Enabled {
		t.row("MCP gateway:", "off")
		return
	}
	if len(m.Servers) == 0 {
		t.row("MCP gateway:", "on, no MCP servers")
		return
	}
	var parts []string
	for i, s := range m.Servers {
		if i == maxMCPRowServers {
			parts = append(parts, fmt.Sprintf("and %d more", len(m.Servers)-i))
			break
		}
		parts = append(parts, mcpCell(s.Name)+" "+mcpCell(string(s.State)))
	}
	t.row("MCP gateway:", fmt.Sprintf("on, %s: %s", plural(len(m.Servers), "server"), strings.Join(parts, ", ")))
}

// mcpSystemText describes the MCP gateway of the daemon for sandpit system
// info. m is nil when the daemon has no MCP gateway.
func mcpSystemText(m *api.SystemMcpInfo) string {
	if m == nil {
		return "not available"
	}
	s := "off for new sandboxes"
	if m.Gateway {
		s = "on for new sandboxes"
	}
	return s + "; " + plural(m.Servers, "server definition")
}

// mcpRecordTool returns the MCP server and the tool of a policy log
// record, as SCOPE/NAME:TOOL, or "" for a record that is not of the MCP
// gateway.
func mcpRecordTool(r api.NetworkRecord) string {
	s := str(r.McpServer)
	if s == "" {
		return ""
	}
	if t := str(r.McpTool); t != "" {
		s += ":" + t
	}
	return termtext.OneLine(s, maxMCPCell+mcpdef.MaxToolName)
}
