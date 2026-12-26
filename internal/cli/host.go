package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has "sandpit host": the saved remote daemons. The hosts file
// keeps the name and the URL of each host. The keychain keeps the token and
// the client bundle (package hostcreds).

// Limits of "sandpit host add".
const (
	// maxBootstrapOutput limits the stdout of "sandpit token create" on
	// the server.
	maxBootstrapOutput = 64 << 10
	// maxBootstrapStderr is the size of the end of the stderr of ssh that
	// the CLI keeps for an error.
	maxBootstrapStderr = 64 << 10
	// bootstrapTimeout limits the ssh command that makes the token.
	bootstrapTimeout = 2 * time.Minute
	// maxTokenInput limits the token that --token-stdin reads.
	maxTokenInput = 4 << 10
	// maxHeaderInput limits the values of the --header flags on stdin.
	maxHeaderInput = 32 << 10
	// maxRemoteLine limits a line of the stderr of the server in an error.
	maxRemoteLine = 300
	// defaultBootstrapScope is the scope of the token that host add makes
	// over ssh.
	defaultBootstrapScope = "run"
)

// localHostname returns the name of this computer. Tests replace it.
var localHostname = os.Hostname

func (a *app) hostCmd() *cobra.Command {
	cmd := groupCmd("host", "Save remote daemons and select the current daemon")
	cmd.Long = `Host saves remote daemons with a name, so that --host NAME selects them.
The CLI keeps the name and the URL of each host in the file hosts.yaml in
the configuration folder. It keeps the token, the client bundle and the
values of the extra headers of each host in the keychain, never in the file.

The CLI selects the daemon in this order: --host, then SANDPIT_HOST, then
the current host of "sandpit host use". With none of them, it uses the
local daemon. The name "local" always selects the local daemon.

SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and SANDPIT_HEADERS replace the saved
credentials of a host.`
	cmd.AddCommand(a.hostAddCmd(), a.hostLsCmd(), a.hostRmCmd(), a.hostUseCmd())
	return cmd
}

// hostView is a saved host in the output of the host commands. It never
// has a credential.
type hostView struct {
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Auth      string    `json:"auth"`
	Scope     string    `json:"scope,omitempty"`
	TokenID   string    `json:"token_id,omitempty"`
	TokenName string    `json:"token_name,omitempty"`
	Headers   []string  `json:"headers,omitempty"`
	AddedAt   time.Time `json:"added_at"`
	Current   bool      `json:"current"`
}

func newHostView(h hostcreds.Host, current string) hostView {
	auth := "token"
	if h.TLS != "" {
		auth = "tls"
	}
	return hostView{
		Name: h.Name, URL: h.URL, Auth: auth, Scope: h.Scope, TokenID: h.TokenID,
		TokenName: h.TokenName, Headers: h.HeaderNames, AddedAt: h.AddedAt, Current: h.Name == current && current != "",
	}
}

// hostAddFlags are the flags of "sandpit host add".
type hostAddFlags struct {
	bundle     string
	tokenStdin bool
	scope      string
	headers    []string
}

func (a *app) hostAddCmd() *cobra.Command {
	var f hostAddFlags
	cmd := &cobra.Command{
		Use:   "add NAME [URL] [--scope SCOPE | --token-stdin | --bundle FILE] [--header HEADER]...",
		Short: "Save a remote daemon with its credentials",
		Long: `Add saves a remote daemon with the name NAME. Then --host NAME selects it.
Add checks the connection to the daemon.

For an ssh:// URL, add makes a token on the server. It runs this command
on the server through ssh, with your SSH key:

  sandpit --host local token create TOKEN-NAME --scope SCOPE --format json

The token name is the name of this computer, "-" and NAME. Add keeps the
token in the keychain. It never shows the token. The default scope is run.
A run token with no roots makes only sandboxes with no workspace. To give
a token with roots, make it on the server with "sandpit token create NAME
--scope run --root PATH", and give it to add with --token-stdin.
--token-stdin reads the token from stdin. In a terminal, add asks for the
token with no echo.

For a tcp:// daemon, give the client bundle file of
"sandpit system tls client create" with --bundle FILE ("-" reads stdin).
The URL is optional: the bundle has it. On Unix, only you can have access
to the file (mode 0600). After add, delete the file.

For an https:// URL, the daemon is behind a tunnel or a reverse proxy, which
sends the requests to the HTTP listener of the daemon (remote.http.listen).
An http:// URL is only for this computer, for example for an SSH tunnel.
Make a token on the server with "sandpit token create NAME --scope run".
Add asks for the token with no echo. When the server in front of the daemon
needs extra headers, give the name of each one with --header. Add asks for
the values, and keeps them in the keychain. With no terminal, add reads
stdin: the token on the first line, then one value on each line, in the
order of the --header flags.

The server in front of an https:// daemon can read the token and all the
data. Use a run token there, or an admin token only when you trust that
server like the computer of the daemon.

The name has 1 to 64 characters: a to z, 0 to 9, ".", "_" and "-". It
starts with a letter or a digit, and it is not "local".`,
		Example: `  sandpit host add build ssh://me@build.example.com
  sandpit host add build ssh://me@build.example.com --scope admin
  ssh me@build.example.com sandpit token create laptop --scope run --root /srv/work -q | sandpit host add build ssh://me@build.example.com --token-stdin
  sandpit host add lab --bundle sandpit-tls-laptop.json
  sandpit host add home https://sandpit.example.com --header CF-Access-Client-Id --header CF-Access-Client-Secret
  sandpit host add tunnel http://127.0.0.1:7780`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return usagef(cmd, "%s takes NAME and URL", cmd.CommandPath())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			url := ""
			if len(args) == 2 {
				url = args[1]
			}
			return a.hostAdd(cmd, args[0], url, f)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&f.bundle, "bundle", "", "the client bundle file of a tcp:// daemon (\"-\" reads stdin)")
	fs.BoolVar(&f.tokenStdin, "token-stdin", false, "read the token from stdin; do not make a token on the server of an ssh:// daemon")
	fs.StringArrayVar(&f.headers, "header", nil, "the name of an extra header for the server in front of an https:// daemon; add asks for the value (repeat for more headers)")
	fs.StringVar(&f.scope, "scope", "", "the scope of the token that add makes over ssh: read, run or admin (default run)")
	return cmd
}

// hostAdd runs "sandpit host add".
func (a *app) hostAdd(cmd *cobra.Command, name, rawURL string, f hostAddFlags) error {
	if !hostcreds.ValidName(name) {
		return usagef(cmd, "the host name %q is not valid: use 1 to %d characters (a to z, 0 to 9, \".\", \"_\" and \"-\") that start with a letter or a digit, and not %q",
			name, hostcreds.MaxNameLength, hostcreds.Local)
	}
	scopeSet := flagChanged(cmd.Flags(), "scope")
	switch {
	case f.bundle != "" && f.tokenStdin:
		return usagef(cmd, "--bundle and --token-stdin cannot go together: the bundle has a token")
	case scopeSet && (f.bundle != "" || f.tokenStdin):
		return usagef(cmd, "--scope is only for the token that add makes over ssh; the scope of a given token or bundle cannot change")
	case f.bundle == "" && rawURL == "":
		return usagef(cmd, "%s takes NAME and URL (or --bundle FILE for a tcp:// daemon)", cmd.CommandPath())
	}
	headers, err := headerNames(cmd, f.headers)
	if err != nil {
		return err
	}
	if len(headers) > 0 && (f.bundle != "" || !isHTTPHost(strings.ToLower(rawURL))) {
		return usagef(cmd, "--header is only for an https:// or an http:// daemon")
	}
	hs, err := a.hostStore()
	if err != nil {
		return err
	}
	if _, err := hs.Get(name); err == nil {
		return &sandpitError{
			msg:  fmt.Sprintf("a saved host has the name %s", name),
			hint: "Use another name, or remove the host first: sandpit host rm " + name,
		}
	} else if !errors.Is(err, hostcreds.ErrNotFound) {
		return hostsFileError(err)
	}
	if f.bundle != "" {
		return a.hostAddBundle(cmd, hs, name, rawURL, f.bundle)
	}
	norm, err := hostcreds.NormalURL(rawURL)
	if err != nil {
		return usagef(cmd, "the URL of host %s: %v", name, err)
	}
	if strings.HasPrefix(norm, "tcp://") {
		return usagef(cmd, "a tcp:// daemon needs a client bundle: give it with --bundle FILE")
	}
	if isHTTPHost(norm) && scopeSet {
		return usagef(cmd, "--scope is only for the token that add makes over ssh; make a token for host %s on the server with: sandpit token create NAME --scope SCOPE", name)
	}
	if f.tokenStdin || isHTTPHost(norm) {
		return a.hostAddToken(cmd, hs, name, norm, headers)
	}
	scope := defaultBootstrapScope
	if scopeSet {
		s, err := tokens.ParseScope(f.scope)
		if err != nil {
			return usagef(cmd, "%v", err)
		}
		scope = string(s)
	}
	return a.hostAddSSH(cmd, hs, name, norm, scope)
}

// headerNames checks the --header flags, and returns the names in their
// normal form. A flag has no value, because other users can see a command
// line, and the shell keeps it. The errors never have a value.
func headerNames(cmd *cobra.Command, flags []string) ([]string, error) {
	var names []string
	for _, f := range flags {
		if strings.ContainsAny(f, ":= ") {
			return nil, usagef(cmd, "--header takes only the name of a header: add asks for the value, so that it does not stay in the history of the shell")
		}
		if err := client.CheckHeaderName(f); err != nil {
			return nil, usagef(cmd, "--header: %v", err)
		}
		name := http.CanonicalHeaderKey(f)
		if slices.Contains(names, name) {
			return nil, usagef(cmd, "--header has the name %s two times", name)
		}
		names = append(names, name)
	}
	if len(names) > hostcreds.MaxHeaders {
		return nil, usagef(cmd, "--header has %d names; the limit is %d", len(names), hostcreds.MaxHeaders)
	}
	return names, nil
}

// checkClient makes a client for a new host, with the ssh program of
// SANDPIT_SSH_COMMAND and the credentials opts. It does not read
// SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and SANDPIT_HEADERS: add checks the new
// credentials.
func (a *app) checkClient(url string, opts ...client.Option) (*client.Client, error) {
	var all []client.Option
	if v := a.d.Getenv(client.EnvSSHCommand); v != "" {
		all = append(all, client.WithSSHCommand(v))
	}
	all = append(all, opts...)
	c, err := a.d.NewClientOptions(url, all...)
	if errors.Is(err, client.ErrHeaders) {
		return nil, &cmdError{msg: err.Error(), hint: "Give the value of the header again. Copy only the value, and not its name."}
	}
	if err != nil {
		return nil, &sandpitError{msg: err.Error(), hint: remoteHostHint(url)}
	}
	return c, nil
}

// checkHost asks the daemon for its system information.
func checkHost(ctx context.Context, c *client.Client) (*api.SystemInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, bootstrapTimeout)
	defer cancel()
	return c.SystemInfo(ctx)
}

// hostAddSSH makes a token on the server through ssh, saves the host and
// checks it. It saves the host before the check, so that the token is not
// lost when the check fails.
func (a *app) hostAddSSH(cmd *cobra.Command, hs *hostcreds.Store, name, url, scope string) error {
	local, _ := localHostname()
	tokenName := bootstrapTokenName(local, name)
	created, err := a.bootstrapToken(cmd.Context(), url, tokenName, scope)
	if err != nil {
		return err
	}
	h, err := hs.Add(hostcreds.Host{
		Name: name, URL: url, TokenID: created.Token.Id, TokenName: created.Token.Name, Scope: string(created.Token.Scope),
	}, hostcreds.Credentials{Token: created.Value})
	if err != nil {
		return &sandpitError{
			msg:  fmt.Sprintf("save host %s: %v", name, err),
			hint: "The server made the token " + created.Token.Name + ". Remove it on the server: sandpit token rm " + created.Token.Name,
		}
	}
	c, err := a.checkClient(h.URL, client.WithToken(created.Value))
	if err != nil {
		return err
	}
	info, err := checkHost(cmd.Context(), c)
	if err != nil {
		return fmt.Errorf("host %s is saved, but the check of the connection failed (remove the host with: sandpit host rm %s): %w", name, name, err)
	}
	return a.hostAdded(h, info, "")
}

// hostAddToken reads a token and the values of the extra headers from
// stdin, checks them with the daemon and saves the host.
func (a *app) hostAddToken(cmd *cobra.Command, hs *hostcreds.Store, name, url string, headerNames []string) error {
	value, headers, err := a.readHostSecrets(cmd.Context(), name, headerNames)
	if err != nil {
		return err
	}
	id, _, err := tokens.Parse(value)
	if err != nil {
		return &cmdError{msg: "the token on stdin is not valid: a token has the form sandpit_ID_SECRET", hint: "Make a token on the server with: sandpit token create NAME --scope run"}
	}
	c, err := a.checkClient(url, client.WithToken(value), client.WithHeaders(headerValues(headers)))
	if err != nil {
		return err
	}
	info, err := checkHost(cmd.Context(), c)
	if err != nil {
		err = fmt.Errorf("host %s is not saved: %w", name, err)
		var ge *client.GatewayError
		if !errors.As(err, &ge) || !ge.SignIn() {
			return err
		}
		// add does not read SANDPIT_HEADERS, so the general hint is not
		// correct here.
		hint := "Give the name of each header that the server needs, for example those of a service token: sandpit host add NAME URL --header HEADER. The command asks for the values."
		if len(headerNames) > 0 {
			hint = "Check the values of the headers, and the policy of the server in front of the daemon."
		}
		return &hintError{err: err, hint: hint}
	}
	h := hostcreds.Host{Name: name, URL: url, TokenID: id}
	if ca := info.Client; ca != nil {
		h.Scope = string(ca.Scope)
		h.TokenName = str(ca.TokenName)
		if t := str(ca.TokenId); t != "" {
			h.TokenID = t
		}
	}
	h, err = hs.Add(h, hostcreds.Credentials{Token: value, Headers: headers})
	if err != nil {
		return &sandpitError{msg: fmt.Sprintf("save host %s: %v", name, err)}
	}
	if h.Scope == string(api.TokenScopeAdmin) && strings.HasPrefix(url, "https://") {
		a.warnf("the token has the admin scope, and the server in front of the daemon at %s can read and use it. If you do not need that scope, make a run token on the server.", clean(url))
	}
	return a.hostAdded(h, info, "")
}

// hostAddBundle reads a client bundle, checks it with the daemon and saves
// the host.
func (a *app) hostAddBundle(cmd *cobra.Command, hs *hostcreds.Store, name, rawURL, file string) error {
	data, path, err := a.readBundleFile(file)
	if err != nil {
		return err
	}
	defer wipe(data)
	b, err := client.ParseTLSBundle(data)
	if err != nil {
		return &cmdError{msg: fmt.Sprintf("the client bundle %s: %v", path, err), hint: "Make a bundle on the server with: sandpit system tls client create NAME --scope run"}
	}
	cfg, token, err := bundleConfig(data, time.Now())
	if err != nil {
		return &cmdError{msg: fmt.Sprintf("the client bundle %s: %v", path, err), hint: "Make a new bundle on the server with: sandpit system tls client create NAME --scope run"}
	}
	url := b.Host
	if rawURL != "" {
		url = rawURL
	}
	norm, err := hostcreds.NormalURL(url)
	if err != nil {
		return usagef(cmd, "the URL of host %s: %v", name, err)
	}
	if !strings.HasPrefix(norm, "tcp://") {
		return usagef(cmd, "a client bundle is only for a tcp:// daemon")
	}
	c, err := a.checkClient(norm, client.WithTLSConfig(cfg), client.WithToken(token))
	if err != nil {
		return err
	}
	info, err := checkHost(cmd.Context(), c)
	if err != nil {
		return fmt.Errorf("host %s is not saved: %w", name, err)
	}
	h, err := hs.Add(hostcreds.Host{
		Name: name, URL: norm, TokenID: b.Token.Token.Id, TokenName: b.Token.Token.Name, Scope: string(b.Token.Token.Scope),
	}, hostcreds.Credentials{Bundle: data})
	if err != nil {
		return &sandpitError{msg: fmt.Sprintf("save host %s: %v", name, err)}
	}
	if file == "-" {
		path = ""
	}
	return a.hostAdded(h, info, path)
}

// hostAdded prints the result of host add. bundle is the path of a bundle
// file to delete, or "".
func (a *app) hostAdded(h hostcreds.Host, info *api.SystemInfo, bundle string) error {
	if a.jsonOut() {
		cur, _ := a.currentHost()
		return a.printJSON(newHostView(h, cur))
	}
	if a.quiet {
		fmt.Fprintln(a.out, h.Name)
		return nil
	}
	access := h.Scope
	if info != nil && info.Client != nil {
		access = string(info.Client.Scope) + " over " + string(info.Client.Transport)
	}
	if access == "" {
		access = "unknown"
	}
	ver := ""
	if info != nil {
		ver = ", version " + info.Version
	}
	fmt.Fprintf(a.out, "Saved host %s: %s (access %s%s).\n", clean(h.Name), clean(h.URL), clean(access), clean(ver))
	if h.TokenName != "" {
		fmt.Fprintf(a.out, "The token %s on the server is in the keychain.\n", clean(h.TokenName))
	}
	if len(h.HeaderNames) > 0 {
		fmt.Fprintf(a.out, "The keychain also has the values of the headers %s.\n", clean(strings.Join(h.HeaderNames, ", ")))
	}
	if bundle != "" {
		fmt.Fprintf(a.out, "The keychain keeps the bundle now. Delete the file, because it holds a private key and a token: %s\n", clean(bundle))
	}
	fmt.Fprintf(a.out, "Use it with: sandpit --host %s ls. To make it the default, run: sandpit host use %s\n", h.Name, h.Name)
	return nil
}

// readHostSecrets reads the token of a new host, and the value of each
// header of names. In a terminal, it asks for each of them with no echo.
// Else it reads stdin: the token, then one value on each line. The errors
// never contain a part of the input.
func (a *app) readHostSecrets(ctx context.Context, name string, names []string) (token string, headers map[string]string, err error) {
	stdinHint := "Give the token on stdin: sandpit host add " + name + " URL --token-stdin < FILE"
	if len(names) > 0 {
		stdinHint = "Give the token on the first line of stdin, then the value of each header on its own line, in the order of the --header flags."
	}
	var values []string
	if a.term.StdinIsTerminal() {
		if a.noInput {
			return "", nil, &cmdError{msg: "host add needs a token, and --no-input does not let it ask", hint: stdinHint}
		}
		prompts := []string{fmt.Sprintf("Token for host %s (no echo): ", name)}
		for _, n := range names {
			prompts = append(prompts, fmt.Sprintf("Value of the header %s (no echo): ", n))
		}
		for _, p := range prompts {
			b, err := a.readKey(ctx, p)
			if err != nil {
				return "", nil, err
			}
			values = append(values, string(bytes.TrimSpace(b)))
			wipe(b)
		}
	} else {
		limit := int64(maxTokenInput)
		if len(names) > 0 {
			limit += maxHeaderInput
		}
		b, err := io.ReadAll(io.LimitReader(a.stdin, limit+1))
		defer wipe(b)
		if err != nil {
			return "", nil, &cmdError{msg: "read the token from stdin: " + err.Error()}
		}
		if int64(len(b)) > limit {
			return "", nil, &cmdError{msg: fmt.Sprintf("the input on stdin is longer than %d bytes; give only the token", limit)}
		}
		text := string(bytes.TrimSpace(b))
		values = []string{text}
		if len(names) > 0 {
			values = strings.Split(text, "\n")
		}
	}
	if values[0] == "" {
		return "", nil, &cmdError{msg: "no token on stdin", hint: stdinHint}
	}
	if len(values) != len(names)+1 {
		return "", nil, &cmdError{msg: fmt.Sprintf("stdin has %s; the token and the headers need %d", plural(len(values), "line"), len(names)+1), hint: stdinHint}
	}
	headers = map[string]string{}
	for i, n := range names {
		v := strings.TrimSpace(values[i+1])
		if v == "" {
			return "", nil, &cmdError{msg: "the value of the header " + n + " is empty", hint: stdinHint}
		}
		headers[n] = v
	}
	return strings.TrimSpace(values[0]), headers, nil
}

// readBundleFile reads a client bundle file, or stdin for "-". On Unix, it
// refuses a file that other users can read or change. It returns the data
// and the path for messages.
func (a *app) readBundleFile(file string) ([]byte, string, error) {
	if file == "-" {
		data, err := io.ReadAll(io.LimitReader(a.stdin, client.MaxTLSBundleSize+1))
		if err != nil {
			return nil, "", &cmdError{msg: "read the client bundle from stdin: " + err.Error()}
		}
		if len(data) > client.MaxTLSBundleSize {
			wipe(data)
			return nil, "", &cmdError{msg: fmt.Sprintf("the client bundle on stdin is larger than %d bytes", client.MaxTLSBundleSize)}
		}
		return data, "stdin", nil
	}
	path, err := a.absPath(file)
	if err != nil {
		return nil, "", &cmdError{msg: err.Error()}
	}
	// Check the type before the open, because the open of a FIFO waits
	// for a writer.
	before, err := os.Stat(path)
	if err != nil {
		return nil, "", &cmdError{msg: fmt.Sprintf("open the client bundle: %v", err)}
	}
	if !before.Mode().IsRegular() {
		return nil, "", &cmdError{msg: fmt.Sprintf("the client bundle %s is not a regular file", path)}
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, "", &cmdError{msg: fmt.Sprintf("open the client bundle: %v", err)}
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return nil, "", &cmdError{msg: fmt.Sprintf("open the client bundle: %v", err)}
	}
	if !fi.Mode().IsRegular() || !os.SameFile(before, fi) {
		return nil, "", &cmdError{msg: fmt.Sprintf("the client bundle %s changed while add opened it", path)}
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, "", &cmdError{
			msg:  fmt.Sprintf("other users can have access to the client bundle %s (mode %04o)", path, fi.Mode().Perm()),
			hint: "Run: chmod 600 " + path + ". If other users could read the file, make a new bundle on the server.",
		}
	}
	data, err := io.ReadAll(io.LimitReader(fh, client.MaxTLSBundleSize+1))
	if err != nil {
		return nil, "", &cmdError{msg: fmt.Sprintf("read the client bundle %s: %v", path, err)}
	}
	if len(data) > client.MaxTLSBundleSize {
		wipe(data)
		return nil, "", &cmdError{msg: fmt.Sprintf("the client bundle %s is larger than %d bytes", path, client.MaxTLSBundleSize)}
	}
	return data, path, nil
}

// bootstrapTokenName returns the name of the token that host add makes on
// the server: the short name of this computer, "-" and the name of the
// host, as a valid token name of at most 64 characters.
func bootstrapTokenName(hostname, name string) string {
	h := strings.ToLower(hostname)
	if i := strings.IndexByte(h, '.'); i >= 0 {
		h = h[:i]
	}
	var sb strings.Builder
	for i := 0; i < len(h); i++ {
		c := h[i]
		if 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_' || c == '-' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('-')
		}
	}
	h = strings.Trim(sb.String(), "-_")
	if h == "" {
		h = "sandpit"
	}
	if keep := tokens.MaxNameLength - 1 - len(name); keep < len(h) {
		if keep < 1 {
			return name[:min(len(name), tokens.MaxNameLength)]
		}
		h = strings.TrimRight(h[:keep], "-_")
		if h == "" {
			return name
		}
	}
	return h + "-" + name
}

// The errors of parseTokenCreateOutput. They never contain the output,
// because it has the token value.
var (
	errTokenOutputSize  = fmt.Errorf("the output is larger than %d bytes", maxBootstrapOutput)
	errTokenOutputEmpty = errors.New("the output is empty")
	errTokenOutputJSON  = errors.New("the output is not one JSON object of sandpit token create")
	errTokenOutputValue = errors.New("the output has no valid token value")
	errTokenOutputID    = errors.New("the token ID of the output is not the ID of the token value")
	errTokenOutputScope = errors.New("the token scope of the output is not read, run or admin")
	errTokenOutputName  = errors.New("the token name of the output is not valid")
)

// parseTokenCreateOutput reads the output of "sandpit token create
// --format json" on a server: one JSON object TokenCreated. It checks the
// token value, the ID, the scope and the name. The errors never contain
// the output.
func parseTokenCreateOutput(data []byte) (*api.TokenCreated, error) {
	if len(data) > maxBootstrapOutput {
		return nil, errTokenOutputSize
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, errTokenOutputEmpty
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var out api.TokenCreated
	if err := dec.Decode(&out); err != nil {
		return nil, errTokenOutputJSON
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errTokenOutputJSON
	}
	id, _, err := tokens.Parse(out.Value)
	if err != nil {
		return nil, errTokenOutputValue
	}
	if out.Token.Id != id {
		return nil, errTokenOutputID
	}
	if _, err := tokens.ParseScope(string(out.Token.Scope)); err != nil {
		return nil, errTokenOutputScope
	}
	if !validTokenName(out.Token.Name) {
		return nil, errTokenOutputName
	}
	return &out, nil
}

// validTokenName tells if s is a valid token name: 1 to 64 characters of a
// to z, 0 to 9, ".", "_" and "-", and not "." or "..".
func validTokenName(s string) bool {
	if len(s) == 0 || len(s) > tokens.MaxNameLength || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// limitBuffer keeps at most max bytes. A write past max calls over once and
// fails, so that the copy from the process stops.
type limitBuffer struct {
	buf  bytes.Buffer
	max  int
	full bool
	over func()
}

func (b *limitBuffer) Write(p []byte) (int, error) {
	if b.full || b.buf.Len()+len(p) > b.max {
		if !b.full {
			b.full = true
			if b.over != nil {
				b.over()
			}
		}
		return 0, errTokenOutputSize
	}
	return b.buf.Write(p)
}

// tailBuffer keeps the last max bytes that it gets.
type tailBuffer struct {
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return n, nil
	}
	if over := len(b.buf) + len(p) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

// bootstrapToken runs "sandpit token create" on the server of an ssh://
// URL through ssh, and returns the token. It reads at most 64 KiB of
// output. The token value never goes to the terminal or to an error.
func (a *app) bootstrapToken(ctx context.Context, url, tokenName, scope string) (*api.TokenCreated, error) {
	args, err := client.SSHCommandArgs(url, "sandpit", "--host", "local", "token", "create", tokenName, "--scope", scope, "--format", "json")
	if err != nil {
		return nil, &sandpitError{msg: fmt.Sprintf("make the ssh command: %v", err)}
	}
	sshPath := a.d.Getenv(client.EnvSSHCommand)
	if sshPath == "" {
		sshPath = "ssh"
	}
	if strings.ContainsFunc(sshPath, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return nil, &sandpitError{msg: client.EnvSSHCommand + " has a control character", hint: "Set " + client.EnvSSHCommand + " to the path of the ssh program."}
	}
	ctx, cancel := context.WithTimeout(ctx, bootstrapTimeout)
	defer cancel()
	stdout := &limitBuffer{max: maxBootstrapOutput, over: cancel}
	stderr := &tailBuffer{max: maxBootstrapStderr}
	cmd := exec.CommandContext(ctx, sshPath, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 2 * time.Second
	a.infof("Making the token %s (scope %s) on the server through ssh...", tokenName, scope)
	runErr := cmd.Run()
	defer wipe(stdout.buf.Bytes())
	removeHint := "If the server made the token, remove it there: sandpit token rm " + tokenName
	switch {
	case stdout.full:
		return nil, &sandpitError{
			msg:  fmt.Sprintf("sandpit token create on the server wrote more than %d bytes", maxBootstrapOutput),
			hint: "Make sure that the shell start-up files on the server print nothing for a non-interactive SSH session. " + removeHint,
		}
	case runErr != nil:
		return nil, bootstrapError(ctx, runErr, string(stderr.buf), removeHint)
	}
	created, err := parseTokenCreateOutput(stdout.buf.Bytes())
	if errors.Is(err, errTokenOutputEmpty) {
		// A key with a forced command runs system dial-stdio in the place of
		// token create, and that ends with no output.
		return nil, &sandpitError{
			msg: "sandpit token create on the server gave no output",
			hint: "When authorized_keys on the server limits your SSH key to sandpit system dial-stdio, make the token on the server: sandpit token create " + tokenName + " --scope " + scope + " -q. " +
				"Then give the value to sandpit host add on stdin, with --token-stdin.",
		}
	}
	if err != nil {
		return nil, &sandpitError{
			msg:  "the answer of sandpit token create on the server is not valid: " + err.Error(),
			hint: "Make sure that the shell start-up files on the server print nothing for a non-interactive SSH session, and that the server has the same Sandpit version. " + removeHint,
		}
	}
	return created, nil
}

// bootstrapError returns the error of a failed ssh command of host add.
// It shows the error line and the hint line of the sandpit command on the
// server, or the last line of the stderr of ssh.
func bootstrapError(ctx context.Context, err error, stderr, removeHint string) error {
	var ee *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &sandpitError{msg: fmt.Sprintf("ssh did not finish in %s", bootstrapTimeout), hint: "Check the connection to the server with: ssh -o BatchMode=yes SERVER true. " + removeHint}
	case errors.Is(ctx.Err(), context.Canceled):
		return context.Canceled
	case !errors.As(err, &ee):
		return &sandpitError{
			msg:  "cannot start the ssh program: " + err.Error(),
			hint: "Install OpenSSH, or set " + client.EnvSSHCommand + " to the path of the ssh program.",
		}
	}
	se := &client.SSHError{ExitCode: ee.ExitCode(), Stderr: cleanStderr(stderr)}
	msg := "make a token on the server through ssh: " + se.Error()
	remoteErr, remoteHint := remoteErrorLines(se.Stderr)
	if remoteErr != "" {
		msg = "sandpit token create on the server: " + remoteErr
	}
	hint := se.Hint()
	if hint == "" {
		hint = remoteHint
	}
	if hint == "" && remoteErr != "" {
		hint = removeHint
	}
	return &sandpitError{msg: msg, hint: hint}
}

// cleanStderr changes each control character other than newline and tab
// to a space, as the SDK does for SSHError.Stderr.
func cleanStderr(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// remoteErrorLines returns the text of the last "Error: " line and of the
// "Hint: " line after it in the stderr of the sandpit CLI on a server.
func remoteErrorLines(stderr string) (msg, hint string) {
	lines := strings.Split(stderr, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if rest, ok := strings.CutPrefix(l, "Error: "); ok {
			msg = truncate(rest, maxRemoteLine)
			if i+1 < len(lines) {
				if h, ok := strings.CutPrefix(strings.TrimSpace(lines[i+1]), "Hint: "); ok {
					hint = truncate(h, maxRemoteLine)
				}
			}
			return msg, hint
		}
	}
	return "", ""
}

func (a *app) hostLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the saved hosts",
		Long: `Ls lists the saved hosts. The column CURRENT marks the current host of
"sandpit host use". AUTH tells how the CLI logs in: with a token, with a
token and extra headers (token+headers), or with a client certificate and a
token (tls). TOKEN is the name of the token on the server. --format json
also has the names of the headers. Ls never shows a credential.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			hs, err := a.hostStore()
			if err != nil {
				return err
			}
			hosts, cur, err := hs.List()
			if err != nil {
				return hostsFileError(err)
			}
			if a.jsonOut() {
				views := make([]hostView, 0, len(hosts))
				for _, h := range hosts {
					views = append(views, newHostView(h, cur))
				}
				return a.printJSON(views)
			}
			if a.quiet {
				for _, h := range hosts {
					fmt.Fprintln(a.out, h.Name)
				}
				return nil
			}
			t := newTable(a.out, "NAME", "URL", "AUTH", "SCOPE", "TOKEN", "CURRENT")
			for _, h := range hosts {
				v := newHostView(h, cur)
				mark := ""
				if v.Current {
					mark = "*"
				}
				if len(v.Headers) > 0 {
					v.Auth += "+headers"
				}
				t.row(v.Name, v.URL, v.Auth, v.Scope, v.TokenName, mark)
			}
			return t.flush()
		},
	}
}

func (a *app) hostRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm NAME...",
		Aliases: []string{"remove"},
		Short:   "Remove saved hosts and their credentials",
		Long: `Rm removes saved hosts, and their credentials from the keychain. When the
current host goes, the local daemon becomes the current host.

Rm does not revoke the token on the server. To revoke it, run this command
on the server: sandpit token rm TOKEN (see the column TOKEN of
"sandpit host ls").`,
		Args: minArgs(1, "one or more host names"),
		RunE: func(cmd *cobra.Command, args []string) error {
			hs, err := a.hostStore()
			if err != nil {
				return err
			}
			return a.each(args, func(name string) error {
				h, err := hs.Remove(name)
				switch {
				case errors.Is(err, hostcreds.ErrNotFound):
					return &cmdError{msg: fmt.Sprintf("no saved host has the name %q", name), hint: "List the saved hosts with: sandpit host ls"}
				case err != nil && h.Name == "":
					return hostsFileError(err)
				}
				fmt.Fprintln(a.out, h.Name)
				if err != nil {
					return &sandpitError{msg: err.Error(), hint: "Unlock the keychain, and remove the items of the service " + hostcreds.KeychainService + " for this host."}
				}
				if h.TokenName != "" {
					a.infof("The token %s stays valid on the server. To revoke it, run on the server: sandpit token rm %s", clean(h.TokenName), clean(h.TokenName))
				}
				return nil
			})
		},
	}
}

func (a *app) hostUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "use NAME|local",
		Short: "Select the daemon of commands with no --host",
		Long: `Use makes a saved host the current host. Commands with no --host and no
SANDPIT_HOST then use it. "sandpit host use local" selects the local daemon
again.`,
		Args: exactArgs(1, "one host name, or local"),
		RunE: func(cmd *cobra.Command, args []string) error {
			hs, err := a.hostStore()
			if err != nil {
				return err
			}
			name := args[0]
			if err := hs.Use(name); err != nil {
				if errors.Is(err, hostcreds.ErrNotFound) {
					return &cmdError{msg: fmt.Sprintf("no saved host has the name %q", name), hint: "List the saved hosts with: sandpit host ls. Save a host with: sandpit host add NAME URL"}
				}
				return hostsFileError(err)
			}
			if name == hostcreds.Local {
				fmt.Fprintln(a.out, "The current host is the local daemon.")
			} else {
				fmt.Fprintf(a.out, "The current host is %s.\n", clean(name))
			}
			if v := a.d.Getenv(client.EnvHost); v != "" {
				a.warnf("%s is set, so it comes before the current host. Unset it to use the current host.", client.EnvHost)
			}
			return nil
		},
	}
}
