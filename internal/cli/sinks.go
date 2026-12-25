package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// defaultSinkHeader is the credential header when the command names none.
const defaultSinkHeader = "Authorization"

// maxSinkHeaders is the largest number of --header flags, as the daemon
// allows.
const maxSinkHeaders = 16

func (a *app) systemSinksCmd() *cobra.Command {
	cmd := groupCmd("sinks", "List the event sinks and set their credentials")
	cmd.Long = `Sinks shows the event sinks: the places outside the daemon that get a copy
of the daemon events. The setting event_sinks gives your sinks. The
organisation policy can add sinks. You cannot change or remove a sink of
the organisation policy.

An otlp or http sink can send credential headers, for example an
Authorization header. Set them with "sandpit system sinks credential".`
	cmd.AddCommand(a.systemSinksLsCmd(), a.systemSinksCredentialCmd())
	return cmd
}

func (a *app) systemSinksLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the event sinks and their state",
		Long: `Ls lists the event sinks with their state. The sinks of the organisation
policy come first. SOURCE is org for a sink of the organisation policy, and
settings for a sink of the setting event_sinks.

The state is ok, failing or disabled. ERROR tells why the last send failed,
or why the sink is disabled. DELIVERED counts the records that the sink
sent. DROPPED counts the events that the sink lost because its queue was
full. FAILED counts the sends that failed. QUEUED is the number of events
that wait.

-q writes only the names. --format json writes the full list. No output
holds a credential value.`,
		Example: `  sandpit system sinks ls
  sandpit --format json system sinks ls`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			items, err := c.EventSinks(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				if items == nil {
					items = []api.EventSink{}
				}
				return a.printJSON(api.EventSinkList{Items: items})
			}
			if a.quiet {
				for _, e := range items {
					fmt.Fprintln(a.out, clean(e.Name))
				}
				return nil
			}
			if len(items) == 0 {
				fmt.Fprintln(a.out, "No event sinks. Add them to the setting event_sinks with: sandpit settings edit")
				return nil
			}
			t := newTable(a.out, "NAME", "SOURCE", "TYPE", "FORMAT", "STATE", "DELIVERED", "DROPPED", "FAILED", "QUEUED", "LAST SUCCESS", "ERROR")
			for _, e := range items {
				source := "settings"
				if e.Locked {
					source = "org"
				}
				typ := string(e.Type)
				if e.Protocol != nil {
					typ += " (" + string(*e.Protocol) + ")"
				}
				last := ""
				if e.LastSuccess != nil {
					last = ago(*e.LastSuccess)
				}
				// The daemon keeps the last error of a sink that works again.
				why := ""
				if e.State != api.EventSinkStateOk {
					why = oneLine(str(e.LastError))
				}
				t.row(e.Name, source, typ, string(e.Format), string(e.State),
					count(e.Delivered), count(e.Dropped), count(e.Failed), count(e.Queued),
					last, why)
			}
			return t.flush()
		},
	}
}

// count writes a counter of the list, or "" when it is not set.
func count[T int | int64](p *T) string {
	if p == nil {
		return ""
	}
	return strconv.FormatInt(int64(*p), 10)
}

func (a *app) systemSinksCredentialCmd() *cobra.Command {
	var (
		headers   []string
		fromStdin bool
		remove    bool
	)
	cmd := &cobra.Command{
		Use:   "credential NAME [--header HEADER]... [--value-stdin | --remove]",
		Short: "Set the credential headers of an event sink",
		Long: `Credential sets the credential headers that the event sink NAME sends with
each request, for example an Authorization header or the API key of a
collector. Only sinks of type otlp and http send headers. The daemon keeps
the values in its secret store. No command shows a value.

Give the name of each header with --header. With no --header, the command
sets the header Authorization. In a terminal, the command asks for the
value of each header with no echo. Else, or with --value-stdin, it reads
one line for each header from stdin, in the order of the --header flags.
The command line never holds a value, so the value is not in the shell
history or the process list.

A new credential replaces all headers of the old credential. The sink uses
it at its next send. --remove removes the credential.

The credential belongs to the sink that "sandpit system sinks ls" shows
with the name. A sink of the organisation policy can also get a
credential: the organisation policy holds no secrets. An organisation sink
and a sink of the settings with the same name have separate credentials,
so a credential never goes to the endpoint of the other sink.`,
		Example: `  sandpit system sinks credential siem
  sandpit system sinks credential siem --header Authorization --header X-Scope-OrgID
  printf 'Bearer %s\n' "$TOKEN" | sandpit system sinks credential siem --value-stdin
  sandpit system sinks credential siem --remove`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usagef(cmd, "system sinks credential takes only the sink NAME; give the values at the prompt or on stdin (--value-stdin), never as arguments")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if remove && (len(headers) > 0 || fromStdin) {
				return usagef(cmd, "--remove takes no --header and no --value-stdin")
			}
			names, err := sinkHeaderNames(cmd, headers)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if remove {
				if err := c.PutEventSinkCredential(ctx, name, api.EventSinkCredential{Headers: map[string]string{}}); err != nil {
					return err
				}
				a.infof("Removed the credential of the event sink %s.", clean(name))
				return nil
			}
			// Check the sink before the values are typed.
			if err := a.checkCredentialSink(ctx, name); err != nil {
				return err
			}
			values, err := a.readSinkHeaderValues(ctx, name, names, fromStdin)
			if err != nil {
				return err
			}
			cred := make(map[string]string, len(names))
			for i, n := range names {
				cred[n] = string(values[i])
				wipe(values[i])
			}
			if err := c.PutEventSinkCredential(ctx, name, api.EventSinkCredential{Headers: cred}); err != nil {
				return err
			}
			a.infof("Set the credential of the event sink %s: %s.", clean(name), clean(strings.Join(names, ", ")))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&headers, "header", nil, "the name of a credential header, for example Authorization (repeat it for more headers)")
	f.BoolVar(&fromStdin, "value-stdin", false, "read the values from stdin, one line for each header")
	f.BoolVar(&remove, "remove", false, "remove the credential of the sink")
	return cmd
}

// sinkHeaderNames checks the --header flags. With none, it returns
// Authorization. The daemon checks the characters of each name.
func sinkHeaderNames(cmd *cobra.Command, headers []string) ([]string, error) {
	if len(headers) == 0 {
		return []string{defaultSinkHeader}, nil
	}
	if len(headers) > maxSinkHeaders {
		return nil, usagef(cmd, "a credential has at most %d headers", maxSinkHeaders)
	}
	seen := make(map[string]bool, len(headers))
	for _, h := range headers {
		if h == "" {
			return nil, usagef(cmd, "--header needs a header name, for example --header Authorization")
		}
		l := strings.ToLower(h)
		if seen[l] {
			return nil, usagef(cmd, "the header %s is there more than once; header names do not use case", clean(h))
		}
		seen[l] = true
	}
	return headers, nil
}

// checkCredentialSink checks that the daemon has the sink and that the
// sink can send headers, so that the user does not type a value for
// nothing. The daemon checks again.
func (a *app) checkCredentialSink(ctx context.Context, name string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	items, err := c.EventSinks(ctx)
	if err != nil {
		return err
	}
	for _, e := range items {
		if e.Name != name {
			continue
		}
		if e.Type != api.EventSinkTypeOtlp && e.Type != api.EventSinkTypeHTTP {
			return &cmdError{msg: fmt.Sprintf("the sink %s has the type %s; only sinks of type otlp and http send credential headers", clean(name), clean(string(e.Type)))}
		}
		return nil
	}
	return &cmdError{
		msg:  fmt.Sprintf("no event sink has the name %s", clean(name)),
		hint: "List the sinks with: sandpit system sinks ls",
	}
}

// readSinkHeaderValues reads the value of each header: one line for each
// header from stdin, or a prompt with no echo for each header in a
// terminal. The caller wipes the values.
func (a *app) readSinkHeaderValues(ctx context.Context, sink string, names []string, fromStdin bool) ([][]byte, error) {
	if fromStdin || !a.term.StdinIsTerminal() {
		b, err := io.ReadAll(io.LimitReader(a.stdin, maxSecret+1))
		defer wipe(b)
		if err != nil {
			return nil, &cmdError{msg: "read the header values from stdin: " + err.Error()}
		}
		if len(b) > maxSecret {
			return nil, &cmdError{msg: fmt.Sprintf("stdin has more than %d bytes", maxSecret)}
		}
		return sinkHeaderLines(b, names)
	}
	if a.noInput {
		return nil, &cmdError{
			msg:  "system sinks credential needs the header values, and --no-input does not let it ask",
			hint: "Give one value on each line of stdin: sandpit system sinks credential " + clean(sink) + " --value-stdin < FILE",
		}
	}
	out := make([][]byte, 0, len(names))
	for _, n := range names {
		v, err := a.readNoEcho(ctx, fmt.Sprintf("Value of the header %s for the sink %s (no echo): ", n, sink))
		if err != nil {
			wipeAll(out)
			return nil, err
		}
		t := bytes.Clone(bytes.TrimSpace(v))
		wipe(v)
		if len(t) == 0 {
			wipeAll(out)
			return nil, &cmdError{msg: fmt.Sprintf("the value of the header %s is empty", clean(n))}
		}
		out = append(out, t)
	}
	return out, nil
}

// sinkHeaderLines splits the stdin of "system sinks credential" into one
// value for each header name. Each line is one value; the line end is \n
// or \r\n, and the last line can have no line end. A value with a control
// character is an error. It returns copies, so the caller can wipe b. The
// errors never hold a value.
func sinkHeaderLines(b []byte, names []string) ([][]byte, error) {
	text := bytes.TrimSuffix(b, []byte("\n"))
	var lines [][]byte
	if len(b) > 0 {
		lines = bytes.Split(text, []byte("\n"))
	}
	if len(lines) != len(names) {
		return nil, &cmdError{
			msg:  fmt.Sprintf("stdin has %d lines, but the command sets %d headers (%s)", len(lines), len(names), clean(strings.Join(names, ", "))),
			hint: "Give one value on each line, in the order of the --header flags.",
		}
	}
	out := make([][]byte, 0, len(lines))
	for i, l := range lines {
		l = bytes.TrimSuffix(l, []byte("\r"))
		if len(l) == 0 {
			wipeAll(out)
			return nil, &cmdError{msg: fmt.Sprintf("the value of the header %s is empty", clean(names[i]))}
		}
		if bytes.ContainsFunc(l, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			wipeAll(out)
			return nil, &cmdError{msg: fmt.Sprintf("the value of the header %s has a control character", clean(names[i]))}
		}
		out = append(out, bytes.Clone(l))
	}
	return out, nil
}

// wipeAll overwrites each buffer.
func wipeAll(bs [][]byte) {
	for _, b := range bs {
		wipe(b)
	}
}
