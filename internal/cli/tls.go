package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has "sandpit system tls": the TLS listener of the daemon and
// its client bundles.

func (a *app) tlsCmd() *cobra.Command {
	cmd := groupCmd("tls", "Show the TLS listener and make client bundles")
	cmd.Long = `TLS shows the TLS listener of the daemon, and makes client bundles for it.
A client on another computer connects to the listener with
--host tcp://HOST:PORT, a client certificate and a token. The settings
remote.tls.listen and remote.tls.names turn the listener on.`
	clientCmd := groupCmd("client", "Make client bundles for the TLS listener")
	clientCmd.AddCommand(a.tlsClientCreateCmd())
	cmd.AddCommand(clientCmd, a.tlsInfoCmd())
	return cmd
}

// bundleSummary is the JSON output of tls client create. It has no key and
// no token value: they are only in the file.
type bundleSummary struct {
	File     string    `json:"file"`
	Name     string    `json:"name"`
	Host     string    `json:"host"`
	NotAfter time.Time `json:"not_after"`
	Token    api.Token `json:"token"`
}

func (a *app) tlsClientCreateCmd() *cobra.Command {
	var (
		f   tokenFlags
		out string
	)
	cmd := &cobra.Command{
		Use:   "create NAME --scope SCOPE [--expires TIME] [--root PATH]... [-o FILE]",
		Short: "Make a client certificate and a token in a bundle file",
		Long: `Create makes a token and a client certificate for the TLS listener of the
daemon. It writes them, with the private key and the CA certificate of the
daemon, to a bundle file with the mode 0600. The daemon does not keep the
key or the token value.

The default file is sandpit-tls-NAME.json in the current folder. Create
never writes over a file. "-o -" writes the bundle to stdout.

Copy the file to the client computer over a safe channel. On the client,
run "sandpit host add HOST --bundle FILE", then delete the file on both
computers. When the settings give your own client CA, the daemon cannot
sign a certificate.`,
		Example: `  sandpit system tls client create laptop --scope run --root /srv/work
  sandpit system tls client create ci --scope read -o ci.json`,
		Args: exactArgs(1, "one client name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !validTokenName(name) {
				return usagef(cmd, "the client name %q is not valid: use 1 to 64 characters (a to z, 0 to 9, \".\", \"_\" and \"-\"), and not \".\" or \"..\"", name)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			scope, expires, roots, err := a.tokenOptions(cmd, &f, c)
			if err != nil {
				return err
			}
			file := out
			if file == "" {
				file = "sandpit-tls-" + name + ".json"
			}
			if file == "-" && a.term.StdoutIsTerminal() {
				return &cmdError{
					msg:  "the bundle holds a private key, so create does not write it to a terminal",
					hint: "Send stdout to a file or a pipe, or give a file with -o FILE.",
				}
			}
			var fh *os.File
			if file != "-" {
				if file, err = a.absPath(file); err != nil {
					return &cmdError{msg: err.Error()}
				}
				// Make the file first, so that a file that exists stops
				// the command before the daemon makes a token.
				fh, err = os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if errors.Is(err, os.ErrExist) {
					return &cmdError{msg: fmt.Sprintf("the file %s exists", file), hint: "Give another file with -o FILE, or remove the file."}
				}
				if err != nil {
					return &cmdError{msg: fmt.Sprintf("make the bundle file: %v", err)}
				}
			}
			b, err := c.CreateTLSClient(cmd.Context(), api.TLSClientCreate{Name: name, Scope: scope, ExpiresIn: expires, Roots: roots})
			if err != nil {
				if fh != nil {
					_ = fh.Close()
					_ = os.Remove(file)
				}
				return err
			}
			data, err := json.MarshalIndent(b, "", "  ")
			if err != nil {
				if fh != nil {
					_ = fh.Close()
					_ = os.Remove(file)
				}
				return err
			}
			data = append(data, '\n')
			defer wipe(data)
			if fh == nil {
				_, err := a.out.Write(data)
				return err
			}
			if err := writeBundle(fh, data); err != nil {
				_ = os.Remove(file)
				return &cmdError{
					msg:  fmt.Sprintf("write the bundle file %s: %v", file, err),
					hint: "The daemon made the token " + b.Token.Token.Name + ". Remove it with: sandpit token rm " + b.Token.Token.Name,
				}
			}
			if a.jsonOut() {
				return a.printJSON(bundleSummary{File: file, Name: b.Name, Host: b.Host, NotAfter: b.NotAfter, Token: b.Token.Token})
			}
			fmt.Fprintf(a.out, "Wrote the client bundle %s (mode 0600) for %s, scope %s, until %s.\n",
				clean(file), clean(b.Host), clean(string(b.Token.Token.Scope)), b.NotAfter.Local().Format("2006-01-02 15:04"))
			a.infof("The file holds a private key and a token: keep it secret. Copy it to the client over a safe channel, and run there:")
			a.infof("  sandpit host add HOST --bundle %s", clean(fileBase(file)))
			a.infof("Then delete the file on both computers.")
			return nil
		},
	}
	f.register(cmd.Flags())
	cmd.Flags().StringVarP(&out, "output", "o", "", "the bundle file (default sandpit-tls-NAME.json; \"-\" writes to stdout)")
	return cmd
}

// writeBundle writes data to the bundle file and closes it.
func writeBundle(fh *os.File, data []byte) error {
	if _, err := fh.Write(data); err != nil {
		_ = fh.Close()
		return err
	}
	if err := fh.Sync(); err != nil {
		_ = fh.Close()
		return err
	}
	return fh.Close()
}

// fileBase returns the last element of a path, for a hint.
func fileBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func (a *app) tlsInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show the remote access of the daemon: the remote socket, the TLS listener and the HTTP listener",
		Long: `Info shows the remote access of the daemon: the remote socket for clients
over SSH, the HTTP listener, the TLS listener, its names, the SHA-256 fingerprint of the CA
certificate, the SHA-256 fingerprint of the server certificate and the
expiry of the server certificate. Compare the CA fingerprint with the one
in the client bundle. Compare the server fingerprint with the certificate
that the listener shows to a client.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ra, err := c.RemoteAccess(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(ra)
			}
			t := newTable(a.out)
			sshState := "off (remote.ssh)"
			if ra.Ssh.Enabled {
				sshState = "on"
				if s := str(ra.Ssh.Socket); s != "" {
					sshState += " at " + s
				}
			}
			t.row("Remote socket (SSH):", sshState)
			if h := ra.Http; h != nil {
				httpState := "off (set remote.http.listen; if it is set, sandpit doctor tells more)"
				if h.Enabled {
					httpState = "on at " + str(h.Listen)
				}
				t.row("HTTP listener:", httpState)
			}
			tlsState := "off (set remote.tls.listen)"
			if ra.Tls.Enabled {
				tlsState = "on"
				if l := str(ra.Tls.Listen); l != "" {
					tlsState += " at " + l
				}
			}
			t.row("TLS listener:", tlsState)
			if n := strs(ra.Tls.Names); len(n) > 0 {
				t.row("TLS names:", strings.Join(n, ", "))
			}
			if ca := str(ra.Tls.CaSha256); ca != "" {
				t.row("CA SHA-256:", ca)
			}
			if fp := str(ra.Tls.ServerFingerprint); fp != "" {
				t.row("Server SHA-256:", fp)
			}
			if ra.Tls.ServerNotAfter != nil {
				t.row("Server certificate until:", ra.Tls.ServerNotAfter.Local().Format("2006-01-02 15:04"))
			}
			certs := "made by the daemon"
			if ra.Tls.Custom {
				certs = "your own (remote.tls settings)"
			}
			t.row("Certificates:", certs)
			return t.flush()
		},
	}
}
