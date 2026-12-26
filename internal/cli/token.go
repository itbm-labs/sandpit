package cli

import (
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has "sandpit token": the API tokens of the daemon. A token
// gives a remote client the scope read, run or admin.

// tokenFlags are the flags of a new token: of token create and of system
// tls client create.
type tokenFlags struct {
	scope   string
	expires string
	roots   []string
}

func (f *tokenFlags) register(fs *pflag.FlagSet) {
	fs.StringVar(&f.scope, "scope", "", "the scope of the token: read, run or admin (required)")
	fs.StringVar(&f.expires, "expires", "", "the time until the token stops, for example 12h, 30d or never (default 90d)")
	fs.StringArrayVar(&f.roots, "root", nil, "a host folder that a run token can use as a workspace or a mount (repeat for more)")
}

// tokenOptions checks the flags of a new token. It returns the scope, the
// expiry in seconds (nil for the default) and the roots. A relative root
// is relative to the current folder for the local daemon. A remote daemon
// needs absolute roots.
func (a *app) tokenOptions(cmd *cobra.Command, f *tokenFlags, c *client.Client) (api.TokenScope, *int64, *[]string, error) {
	if !flagChanged(cmd.Flags(), "scope") {
		return "", nil, nil, usagef(cmd, "%s needs --scope: read, run or admin", cmd.CommandPath())
	}
	scope, err := tokens.ParseScope(f.scope)
	if err != nil {
		return "", nil, nil, usagef(cmd, "%v", err)
	}
	var expires *int64
	if f.expires != "" {
		s, err := parseExpiry(f.expires)
		if err != nil {
			return "", nil, nil, usagef(cmd, "--expires: %v", err)
		}
		expires = &s
	}
	if len(f.roots) == 0 {
		return api.TokenScope(scope), expires, nil, nil
	}
	if scope != tokens.ScopeRun {
		return "", nil, nil, usagef(cmd, "only a run token can have --root")
	}
	if len(f.roots) > tokens.MaxRoots {
		return "", nil, nil, usagef(cmd, "a token can have at most %d roots", tokens.MaxRoots)
	}
	roots := make([]string, 0, len(f.roots))
	for _, r := range f.roots {
		if r == "" {
			return "", nil, nil, usagef(cmd, "--root needs a folder")
		}
		if c.Remote() {
			if !path.IsAbs(r) && !filepath.IsAbs(r) {
				return "", nil, nil, usagef(cmd, "--root %q: give an absolute folder on the server", r)
			}
		} else {
			if r, err = a.absPath(r); err != nil {
				return "", nil, nil, &cmdError{msg: err.Error()}
			}
		}
		roots = append(roots, r)
	}
	return api.TokenScope(scope), expires, &roots, nil
}

// parseExpiry reads the value of --expires: "never" (or 0), a number with
// the unit d (days), or a Go duration such as 12h or 90m. It returns the
// seconds for the API, where 0 means never.
func parseExpiry(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "never" || s == "0" {
		return 0, nil
	}
	var d time.Duration
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.ParseInt(n, 10, 64)
		if err != nil || days < 1 || days > int64(tokens.MaxExpiry/(24*time.Hour)) {
			return 0, fmt.Errorf("use a number of days from 1 to %d, for example 30d", int64(tokens.MaxExpiry/(24*time.Hour)))
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		v, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("use a time such as 12h, 30d or never")
		}
		d = v
	}
	if d < time.Second || d > tokens.MaxExpiry {
		return 0, fmt.Errorf("the time must be from 1 second to %d days", int64(tokens.MaxExpiry/(24*time.Hour)))
	}
	return int64(d / time.Second), nil
}

func (a *app) tokenCmd() *cobra.Command {
	cmd := groupCmd("token", "Make, list and revoke the API tokens of the daemon")
	cmd.Long = `Token manages the API tokens of the daemon. A remote client (ssh://, tcp://,
https:// or http://) needs a token for each request. The scope of a token sets what the
client can do: read (list and inspect), run (also make and use sandboxes)
or admin (also change the policy, the secrets and the tokens). A run token
can use only the host folders of its roots as a workspace or a mount.

The daemon keeps only a hash of each token. It shows the value only once,
when it makes the token. All token commands need the scope admin: on the
server, use the local daemon.`
	cmd.AddCommand(a.tokenCreateCmd(), a.tokenLsCmd(), a.tokenRmCmd())
	return cmd
}

func (a *app) tokenCreateCmd() *cobra.Command {
	var (
		f           tokenFlags
		description string
	)
	cmd := &cobra.Command{
		Use:   "create NAME --scope SCOPE [--expires TIME] [--root PATH]...",
		Short: "Make an API token and show its value once",
		Long: `Create makes an API token and writes its value to stdout. This is the only
time that the daemon gives the value, so keep it now. Keep it secret: do
not write it to a log or a shared file. A client gives it with
SANDPIT_TOKEN, or "sandpit host add NAME URL --token-stdin" saves it in
the keychain of the client.

The name has 1 to 64 characters: a to z, 0 to 9, ".", "_" and "-". The
default expiry is 90 days. --format json writes the token and the value as
JSON.

For a client that connects through a tunnel or a reverse proxy (https://),
use the scope run: the server in front of the daemon can read the token.`,
		Example: `  sandpit token create ci --scope read --expires 30d
  sandpit token create laptop --scope run --root /srv/work`,
		Args: exactArgs(1, "one token name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !validTokenName(name) {
				return usagef(cmd, "the token name %q is not valid: use 1 to %d characters (a to z, 0 to 9, \".\", \"_\" and \"-\"), and not \".\" or \"..\"", name, tokens.MaxNameLength)
			}
			if len(description) > tokens.MaxDescription {
				return usagef(cmd, "--description has more than %d bytes", tokens.MaxDescription)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			scope, expires, roots, err := a.tokenOptions(cmd, &f, c)
			if err != nil {
				return err
			}
			req := api.TokenCreate{Name: name, Scope: scope, ExpiresIn: expires, Roots: roots}
			if description != "" {
				req.Description = &description
			}
			created, err := c.CreateToken(cmd.Context(), req)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(created)
			}
			a.infof("Made the token %s (ID %s, scope %s, %s). This is the only time that the daemon shows the value:",
				clean(created.Token.Name), clean(created.Token.Id), clean(string(created.Token.Scope)), expiryText(created.Token.ExpiresAt))
			fmt.Fprintln(a.out, clean(created.Value))
			return nil
		},
	}
	f.register(cmd.Flags())
	cmd.Flags().StringVar(&description, "description", "", "a text about the token, for you")
	return cmd
}

// expiryText tells when a token stops.
func expiryText(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "never expires"
	}
	return "expires " + t.Local().Format("2006-01-02 15:04")
}

func (a *app) tokenLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the API tokens",
		Long:    `Ls lists the API tokens of the daemon. It never shows a token value.`,
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			items, err := c.ListTokens(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				if items == nil {
					items = []api.Token{}
				}
				return a.printJSON(api.TokenList{Items: items})
			}
			if a.quiet {
				for _, t := range items {
					fmt.Fprintln(a.out, clean(t.Name))
				}
				return nil
			}
			t := newTable(a.out, "NAME", "ID", "SCOPE", "EXPIRES", "LAST USED", "ROOTS")
			for _, tk := range items {
				exp := "never"
				if tk.ExpiresAt != nil && !tk.ExpiresAt.IsZero() {
					exp = tk.ExpiresAt.Local().Format("2006-01-02 15:04")
				}
				if tk.Ephemeral != nil && *tk.Ephemeral {
					exp += " (ephemeral)"
				}
				used := "never"
				if tk.LastUsedAt != nil {
					used = ago(*tk.LastUsedAt)
				}
				t.row(tk.Name, tk.Id, string(tk.Scope), exp, used, join(tk.Roots))
			}
			return t.flush()
		},
	}
}

func (a *app) tokenRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm NAME|ID...",
		Aliases: []string{"remove", "revoke"},
		Short:   "Revoke API tokens",
		Long: `Rm revokes API tokens. A token stops at once, also for the requests that
use it now.`,
		Args: minArgs(1, "one or more token names or IDs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(name string) error {
				if err := c.DeleteToken(cmd.Context(), name); err != nil {
					return err
				}
				fmt.Fprintln(a.out, clean(name))
				return nil
			})
		},
	}
}
