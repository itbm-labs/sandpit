package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func (a *app) execCmd() *cobra.Command {
	var (
		interactive, tty, detachFlag bool
		env                          []string
		workdir, user                string
	)
	cmd := &cobra.Command{
		Use:   "exec [-i] [-t] [-d] [-e K=V] [-w DIR] [-u USER] NAME [--] CMD [ARGS...]",
		Short: "Run a command in a sandbox",
		Long: `Exec runs a command in a running sandbox and returns its exit code. Put the
options before NAME.

With -t, the command gets a terminal. Press Ctrl-P Ctrl-Q to detach. Without
-t, the CLI sends signals (for example Ctrl-C) to the command.`,
		Example: `  sandpit exec -it claude-my-app -- bash
  sandpit exec claude-my-app -- git status
  echo data | sandpit exec -i claude-my-app -- wc -c`,
		Args:              minArgs(2, "a sandbox NAME and a command"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			name, command := args[0], args[1:]
			if len(command) > 0 && command[0] == "--" {
				command = command[1:]
			}
			if len(command) == 0 {
				return usagef(cmd, "exec needs a command after the sandbox name")
			}
			if tty && interactive && !a.term.StdinIsTerminal() {
				return usagef(cmd, "the input is not a terminal: remove -t, or run the command in a terminal")
			}
			req := api.ExecCreate{Cmd: &command}
			if len(env) > 0 {
				m := map[string]string{}
				for _, kv := range env {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						return usagef(cmd, "bad --env %q: use K=V", kv)
					}
					m[k] = v
				}
				req.Env = &m
			}
			if workdir != "" {
				req.Workdir = &workdir
			}
			if user != "" {
				req.User = &user
			}
			if tty {
				req.Tty = ptr(true)
				if cols, rows, err := a.term.Size(); err == nil {
					req.Cols, req.Rows = &cols, &rows
				}
			}
			if interactive {
				req.Stdin = ptr(true)
			}
			if detachFlag {
				req.Detach = ptr(true)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			x, err := c.CreateExec(ctx, name, req)
			if err != nil {
				// With -d, the guest starts the command now.
				return startErr(err)
			}
			if detachFlag {
				switch {
				case a.jsonOut():
					return a.printJSON(x)
				default:
					_, err := fmt.Fprintln(a.out, clean(x.Id))
					return err
				}
			}
			// The guest starts the command at the first attach.
			return startErr(a.attachExec(ctx, c, x, attachOpts{name: name, tty: tty, stdin: interactive, detachKeys: tty, closeStdin: interactive}))
		},
	}
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().BoolVarP(&interactive, "interactive", "i", false, "send stdin to the command")
	cmd.Flags().BoolVarP(&tty, "tty", "t", false, "give the command a terminal")
	cmd.Flags().BoolVarP(&detachFlag, "detach", "d", false, "start the command and do not attach; print the exec ID")
	cmd.Flags().StringArrayVarP(&env, "env", "e", nil, "environment variable K=V (repeatable)")
	cmd.Flags().StringVarP(&workdir, "workdir", "w", "", "working folder in the sandbox")
	cmd.Flags().StringVarP(&user, "user", "u", "", "user name or UID in the sandbox (default: the agent user)")
	return cmd
}

// cpArg is one side of sandpit cp.
type cpArg struct {
	sandbox string // empty for a host path
	path    string
}

// parseCpArg reads NAME:PATH or a host path. A host path that has a colon
// must start with "/" or ".", as in docker cp.
func parseCpArg(s string) cpArg {
	if s == "-" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
		return cpArg{path: s}
	}
	name, p, ok := strings.Cut(s, ":")
	if !ok || name == "" || strings.ContainsAny(name, `/\`) || (len(name) == 1 && filepath.Separator == '\\') {
		return cpArg{path: s}
	}
	return cpArg{sandbox: name, path: p}
}

func (a *app) cpCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "cp [-L] SRC DST",
		Short: "Copy files between a sandbox and the host",
		Long: `Cp copies files and folders between a sandbox and the host, as docker cp
does. One side is NAME:PATH. A relative PATH in the sandbox starts at the
workdir of the sandbox.

  - SRC is a folder and DST is a folder that exists: cp copies SRC into DST.
  - SRC ends with "/.": cp copies the contents of SRC.
  - DST does not exist: cp makes DST with the contents of SRC.
  - "-" as SRC reads a tar stream from stdin. "-" as DST writes a tar
    stream to stdout.

A tar stream from a sandbox is untrusted. Cp refuses entries that go out of
the target folder, links that point out of it, device files and setuid
bits.`,
		Example: `  sandpit cp claude-my-app:/home/agent/workspace/out ./out
  sandpit cp ./fixtures claude-my-app:/tmp/
  sandpit cp claude-my-app:/var/log - > logs.tar`,
		Args: exactArgs(2, "SRC and DST"),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, dst := parseCpArg(args[0]), parseCpArg(args[1])
			switch {
			case src.sandbox != "" && dst.sandbox != "":
				return usagef(cmd, "cp copies between a sandbox and the host, not between two sandboxes")
			case src.sandbox == "" && dst.sandbox == "":
				return usagef(cmd, "one side of cp must be NAME:PATH")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if src.sandbox != "" {
				if src.path, err = a.guestPath(ctx, c, src); err != nil {
					return err
				}
				return a.copyOut(ctx, c, src, dst.path, follow)
			}
			if dst.path, err = a.guestPath(ctx, c, dst); err != nil {
				return err
			}
			return a.copyIn(ctx, c, src.path, dst, follow)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow-link", "L", false, "follow a symbolic link at SRC")
	return cmd
}

// guestPath makes a sandbox path absolute: a relative path starts at the
// workdir of the sandbox.
func (a *app) guestPath(ctx context.Context, c *client.Client, arg cpArg) (string, error) {
	p := arg.path
	if p == "" {
		p = "."
	}
	if strings.HasPrefix(p, "/") {
		return keepSlash(p), nil
	}
	sb, err := c.GetSandbox(ctx, arg.sandbox)
	if err != nil {
		return "", err
	}
	base := str(sb.Workdir)
	if base == "" {
		base = str(sb.Workspace)
	}
	if base == "" {
		base = "/"
	}
	return keepSlash(path.Join(base, p) + suffixOf(p)), nil
}

// suffixOf returns the "/" or "/." suffix of p, which path.Join removes.
func suffixOf(p string) string {
	switch {
	case strings.HasSuffix(p, "/."), p == ".":
		return "/."
	case strings.HasSuffix(p, "/"):
		return "/"
	}
	return ""
}

func keepSlash(p string) string {
	s := suffixOf(p)
	c := path.Clean(p)
	if s == "" || c == "/" {
		return c
	}
	return c + s
}

func (a *app) copyOut(ctx context.Context, c *client.Client, src cpArg, dst string, follow bool) error {
	contents := strings.HasSuffix(src.path, "/.")
	srcPath := path.Clean(src.path)
	if dst == "-" {
		rc, err := c.CopyFrom(ctx, src.sandbox, srcPath, follow)
		if err != nil {
			return err
		}
		defer rc.Close()
		_, err = io.Copy(a.out, rc)
		return err
	}
	hostDst, err := a.hostPath(dst)
	if err != nil {
		return err
	}
	into, rename := hostDst, ""
	fi, err := os.Stat(hostDst)
	switch {
	case err == nil && fi.IsDir():
		if contents {
			rename = "."
		}
	case err == nil:
		if contents {
			return &cmdError{msg: fmt.Sprintf("cannot copy the contents of a folder to the file %s", hostDst)}
		}
		into, rename = filepath.Dir(hostDst), filepath.Base(hostDst)
	case errors.Is(err, os.ErrNotExist):
		if strings.HasSuffix(dst, "/") {
			return &cmdError{msg: fmt.Sprintf("folder %s does not exist", hostDst)}
		}
		into, rename = filepath.Dir(hostDst), filepath.Base(hostDst)
		if pfi, perr := os.Stat(into); perr != nil || !pfi.IsDir() {
			return &cmdError{msg: fmt.Sprintf("folder %s does not exist", into)}
		}
	default:
		return &cmdError{msg: err.Error()}
	}
	rc, err := c.CopyFrom(ctx, src.sandbox, srcPath, follow)
	if err != nil {
		return err
	}
	defer rc.Close()
	err = client.ExtractTar(rc, into, client.ExtractOptions{Rename: rename})
	if err != nil {
		return fmt.Errorf("copy %s:%s: %w", src.sandbox, srcPath, err)
	}
	a.infof("Copied %s:%s to %s", clean(src.sandbox), clean(srcPath), hostDst)
	return nil
}

func (a *app) copyIn(ctx context.Context, c *client.Client, src string, dst cpArg, follow bool) error {
	if src == "-" {
		return c.CopyTo(ctx, dst.sandbox, path.Clean(dst.path), a.stdin)
	}
	contents := strings.HasSuffix(src, "/.") || src == "."
	// A link at SRC is copied as a link, as in docker cp; -L follows it.
	// With "/.", SRC is the folder that the link points to.
	resolve := a.hostPathKeepLink
	if contents {
		resolve = a.hostPath
	}
	hostSrc, err := resolve(src)
	if err != nil {
		return err
	}
	stat := os.Lstat
	if follow {
		stat = os.Stat
	}
	sfi, err := stat(hostSrc)
	if err != nil {
		return &cmdError{msg: err.Error()}
	}
	if contents && !sfi.IsDir() {
		return &cmdError{msg: hostSrc + " is not a folder"}
	}
	dstPath := path.Clean(dst.path)
	into, name := dstPath, filepath.Base(hostSrc)
	if contents {
		name = "."
	}
	hdr, err := c.Stat(ctx, dst.sandbox, dstPath, true)
	switch {
	case err == nil && hdr.FileInfo().IsDir():
	case err == nil:
		if sfi.IsDir() {
			return &cmdError{msg: fmt.Sprintf("cannot copy the folder %s onto the file %s:%s", hostSrc, dst.sandbox, dstPath)}
		}
		into, name = path.Dir(dstPath), path.Base(dstPath)
	case client.IsNotFound(err):
		// The sandbox can be the missing part.
		if _, gerr := c.GetSandbox(ctx, dst.sandbox); gerr != nil {
			return gerr
		}
		if strings.HasSuffix(dst.path, "/") {
			return &cmdError{msg: fmt.Sprintf("folder %s:%s does not exist", dst.sandbox, dstPath)}
		}
		into, name = path.Dir(dstPath), path.Base(dstPath)
	default:
		return err
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(client.WriteTar(pw, hostSrc, client.TarOptions{
			Name:        name,
			FollowLinks: follow,
			OnSkip: func(p, reason string) {
				a.warnf("skipped %s: %s", p, reason)
			},
		}))
	}()
	err = c.CopyTo(ctx, dst.sandbox, into, pr)
	pr.CloseWithError(errors.New("upload ended"))
	if err != nil {
		return err
	}
	a.infof("Copied %s to %s:%s", hostSrc, clean(dst.sandbox), clean(dstPath))
	return nil
}
