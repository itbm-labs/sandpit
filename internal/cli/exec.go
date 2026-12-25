package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) execCmd() *cobra.Command {
	var (
		interactive, tty, detachFlag, noStart bool
		env                                   envOptions
		workdir, user                         string
	)
	cmd := &cobra.Command{
		Use:   "exec [-i] [-t] [-d] [-e K[=V]] [-w DIR] [-u USER] NAME [--] CMD [ARGS...]",
		Short: "Run a command in a sandbox",
		Long: `Exec runs a command in a sandbox and returns its exit code. Put the options
before NAME.

If the sandbox does not run, exec starts it first and tells you so on
stderr. The sandbox then keeps running. With --no-start, exec fails for a
sandbox that does not run.

With -t, the command gets a terminal. Press Ctrl-P Ctrl-Q to detach. A
signal to the CLI, for example when the terminal closes, also detaches: the
command keeps running. To detach with other keys, use --detach-keys or the
setting detach_keys. Without -t, the CLI sends signals (for example Ctrl-C)
to the command.`,
		Example: `  sandpit exec -it claude-my-app -- bash
  sandpit exec claude-my-app -- git status
  echo data | sandpit exec -i claude-my-app -- wc -c
  sandpit exec --no-start claude-my-app -- git status`,
		Args:              minArgs(2, "a sandbox NAME and a command"),
		ValidArgsFunction: a.completeFirstSandbox,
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
			vars, err := a.readEnv(cmd, env)
			if err != nil {
				return err
			}
			req.Env = vars.request()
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
			if err := a.checkCopiedEnv(ctx, c, vars, name); err != nil {
				return err
			}
			x, err := c.CreateExec(ctx, name, req)
			if !noStart && client.IsConflict(err) {
				x, err = a.startAndExec(ctx, c, name, req, err)
			}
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
	env.register(cmd.Flags(), "the command")
	cmd.Flags().StringVarP(&workdir, "workdir", "w", "", "working folder in the sandbox")
	cmd.Flags().StringVarP(&user, "user", "u", "", "user name or UID in the sandbox (default: the agent user)")
	a.addDetachKeys(cmd)
	cmd.Flags().BoolVar(&noStart, "no-start", false, "fail when the sandbox is not running; do not start it")
	return cmd
}

// startAndExec starts a sandbox that does not run and creates the exec
// again. execErr is the error of the first try.
func (a *app) startAndExec(ctx context.Context, c *client.Client, name string, req api.ExecCreate, execErr error) (*api.Exec, error) {
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return nil, execErr
	}
	// The sandbox can run now, for example after a start by another client.
	if sb.State != api.SandboxStateRunning {
		if _, err := a.ensureRunning(ctx, c, sb); err != nil {
			return nil, err
		}
	}
	return c.CreateExec(ctx, name, req)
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
	var follow, noStart bool
	cmd := &cobra.Command{
		Use:   "cp [-L] SRC DST",
		Short: "Copy files between a sandbox and the host",
		Long: `Cp copies files and folders between a sandbox and the host, as docker cp
does. One side is NAME:PATH. A relative PATH in the sandbox starts at the
workdir of the sandbox.

If the sandbox does not run, cp starts it first and tells you so on stderr.
The sandbox then keeps running. With --no-start, cp fails for a sandbox that
does not run.

  - SRC is a folder and DST is a folder that exists: cp copies SRC into DST.
  - SRC ends with "/.": cp copies the contents of SRC.
  - DST does not exist: cp makes DST with the contents of SRC.
  - "-" as SRC reads a tar stream from stdin. "-" as DST writes a tar
    stream to stdout.

A tar stream from a sandbox is untrusted. In a folder, cp skips each link
that points out of the target folder, for example a link to an absolute
path, and each device file. It shows a warning for them and copies the rest.
Cp removes setuid bits. It writes only one name in DST: the name of SRC (or
the new name), and it does not change the mode of a folder that exists. When
a copy fails, cp removes the folder that it made.

A sandbox can make symbolic links in its workspace and in the mounts that
are not read-only. In these folders, cp does not write through a link at
DST, and it does not follow a link in the path of DST that leads out of
the folder.`,
		Example: `  sandpit cp claude-my-app:/home/agent/workspace/out ./out
  sandpit cp ./fixtures claude-my-app:/tmp/
  sandpit cp claude-my-app:/var/log - > logs.tar`,
		Args:              exactArgs(2, "SRC and DST"),
		ValidArgsFunction: a.completeCp,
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
				return a.startAndCopy(ctx, c, src.sandbox, noStart, false, func() error {
					return a.copyOut(ctx, c, src, dst.path, follow)
				})
			}
			if dst.path, err = a.guestPath(ctx, c, dst); err != nil {
				return err
			}
			return a.startAndCopy(ctx, c, dst.sandbox, noStart, src.path == "-", func() error {
				return a.copyIn(ctx, c, src.path, dst, follow)
			})
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow-link", "L", false, "follow a symbolic link at SRC")
	cmd.Flags().BoolVar(&noStart, "no-start", false, "fail when the sandbox is not running; do not start it")
	return cmd
}

// startAndCopy runs copy, and starts the sandbox when it does not run. copy
// runs first, so that a wrong path on the host does not start the sandbox. A
// copy from stdin can run only once: it runs after the start.
func (a *app) startAndCopy(ctx context.Context, c *client.Client, name string, noStart, once bool, copy func() error) error {
	if noStart {
		return copy()
	}
	if !once {
		if err := copy(); !client.IsConflict(err) {
			return err
		}
	}
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	if sb.State != api.SandboxStateRunning {
		if _, err := a.ensureRunning(ctx, c, sb); err != nil {
			return err
		}
	}
	return copy()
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
	lexical, err := a.absPath(dst)
	if err != nil {
		return err
	}
	writable, err := writableFolders(ctx, c)
	if err != nil {
		return err
	}
	d, err := resolveDst(lexical, writable)
	if err != nil {
		return err
	}
	hostDst := d.String()
	base, err := os.OpenRoot(d.base)
	if err != nil {
		return d.openErr(".", err)
	}
	defer base.Close()
	// The stream must have one top entry: the base name of SRC. The guest
	// makes the stream, so the extractor forces this name.
	rename := path.Base(srcPath)
	var into *os.Root
	fi, err := base.Lstat(d.rel)
	switch {
	case err == nil && realpath.MayLink(fi.Mode()):
		// resolveDst resolves the links that are not in a folder that a
		// sandbox can write. A sandbox can make this one, so do not write
		// through it.
		to, _ := base.Readlink(d.rel)
		return &cmdError{
			msg:  fmt.Sprintf("%s is a symbolic link (to %s) in a folder that a sandbox can write; cp does not write through it", hostDst, to),
			hint: "Remove the link, or name the real folder or file.",
		}
	case err == nil && fi.IsDir():
		if into, err = base.OpenRoot(d.rel); err != nil {
			return d.openErr(d.rel, err)
		}
		if contents {
			rename = "."
		}
	case err == nil:
		if contents {
			return &cmdError{msg: fmt.Sprintf("cannot copy the contents of a folder to the file %s", hostDst)}
		}
		if into, err = base.OpenRoot(filepath.Dir(d.rel)); err != nil {
			return d.openErr(filepath.Dir(d.rel), err)
		}
		rename = filepath.Base(d.rel)
	case errors.Is(err, fs.ErrNotExist):
		if strings.HasSuffix(dst, "/") {
			return &cmdError{msg: fmt.Sprintf("folder %s does not exist", hostDst)}
		}
		if into, err = base.OpenRoot(filepath.Dir(d.rel)); err != nil {
			return d.openErr(filepath.Dir(d.rel), err)
		}
		rename = filepath.Base(d.rel)
	default:
		return d.openErr(d.rel, err)
	}
	defer into.Close()
	rc, err := c.CopyFrom(ctx, src.sandbox, srcPath, follow)
	if err != nil {
		return err
	}
	defer rc.Close()
	skipped := &skippedEntries{}
	err = client.ExtractTarRoot(rc, into, client.ExtractOptions{Rename: rename, Cleanup: true, OnRefused: skipped.add})
	if err != nil {
		return fmt.Errorf("copy %s:%s: %w", src.sandbox, srcPath, err)
	}
	skipped.warn(a)
	// The path in the form of the working folder. hostDst has no links, for
	// example /private/tmp for /tmp on macOS.
	a.infof("Copied %s:%s to %s", clean(src.sandbox), clean(srcPath), lexical)
	return nil
}

// maxSkippedShown is the largest number of skipped entries that cp names.
const maxSkippedShown = 10

// skippedEntries are the links and the special files that a copy out of a
// sandbox leaves out.
type skippedEntries struct {
	shown []*client.UnsafeEntryError
	more  int
}

// add is client.ExtractOptions.OnRefused. It skips a link and a special file
// in the copied folder. Each other entry stops the copy: an entry with a bad
// name is no part of a usual folder, and when SRC itself is the refused
// entry, there is nothing to copy.
func (s *skippedEntries) add(e *client.UnsafeEntryError) error {
	if e.Kind == client.UnsafeName || !strings.Contains(strings.Trim(e.Name, "/"), "/") {
		return e
	}
	if len(s.shown) < maxSkippedShown {
		s.shown = append(s.shown, e)
	} else {
		s.more++
	}
	return nil
}

// warn shows the skipped entries. Their names and link targets come from the
// sandbox.
func (s *skippedEntries) warn(a *app) {
	for _, e := range s.shown {
		what := review.QuotePath(e.Name)
		if e.Kind == client.UnsafeLink {
			what = fmt.Sprintf("the link %s -> %s", what, review.QuotePath(truncate(e.Link, 256)))
		}
		a.warnf("cp skipped %s: %s", what, clean(e.Reason))
	}
	switch {
	case s.more == 1:
		a.warnf("cp skipped 1 more link or special file")
	case s.more > 1:
		a.warnf("cp skipped %d more links or special files", s.more)
	}
}

// writableFolders returns the host folders that a sandbox can write: the
// sources of the mounts that are not read-only, of all sandboxes. A
// sandbox can make symbolic links in them.
func writableFolders(ctx context.Context, c *client.Client) ([]string, error) {
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, sb := range list {
		for _, mt := range sb.Mounts {
			if (mt.ReadOnly != nil && *mt.ReadOnly) || !filepath.IsAbs(mt.Source) {
				continue
			}
			src := filepath.Clean(mt.Source)
			out = append(out, src)
			if r, err := realpath.Eval(src); err == nil && r != src {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// hostDst is the host side of a copy out of a sandbox: a folder that the CLI
// opens as an os.Root, and a path in it.
type hostDst struct {
	// base is a real folder. No link of its path is in a folder that a
	// sandbox can write.
	base string
	// rel is the rest of the path, relative to base. The CLI opens it only
	// through the os.Root of base, so that a link in it cannot lead out of
	// base. "." is base itself.
	rel string
	// confined tells that base is in a folder that a sandbox can write.
	confined bool
}

func (d hostDst) String() string { return filepath.Join(d.base, d.rel) }

// openErr is the error for a failed open of rel in d.
func (d hostDst) openErr(rel string, err error) error {
	p := filepath.Join(d.base, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return &cmdError{msg: fmt.Sprintf("folder %s does not exist", p)}
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	e := &cmdError{msg: fmt.Sprintf("cannot open %s: %v", p, err)}
	if d.confined {
		e.hint = "A sandbox can write " + d.base + ", so cp does not follow a symbolic link in it that leads out of it. Name the real path."
	}
	return e
}

// maxLinks is the most symbolic links that resolveDst follows.
const maxLinks = 255

// resolveDst splits the host path p (absolute and clean) of a copy out of a
// sandbox. A sandbox can make symbolic links in the folders that it can
// write (writable), for example in its workspace, so resolveDst resolves
// the links of p as the kernel does only up to the first such folder: the
// links before it are the user's own. It stops there, and the returned rel
// is the rest of p, which the CLI opens only through an os.Root of base.
// Else base is the real parent of p and rel its last element.
func resolveDst(p string, writable []string) (hostDst, error) {
	vol := filepath.VolumeName(p)
	root := vol + string(filepath.Separator)
	cur := root
	todo := splitPath(p[len(vol):])
	links := 0
	for len(todo) > 0 {
		if todo[0] == ".." {
			// cur is a real path, so ".." is its parent.
			cur, todo = filepath.Dir(cur), todo[1:]
			continue
		}
		if inFolders(cur, writable) {
			return hostDst{base: cur, rel: filepath.Join(todo...), confined: true}, nil
		}
		el := todo[0]
		todo = todo[1:]
		next := filepath.Join(cur, el)
		fi, err := os.Lstat(next)
		if err != nil {
			// The open of rel reports a missing folder.
			return hostDst{base: cur, rel: filepath.Join(append([]string{el}, todo...)...)}, nil
		}
		if !realpath.MayLink(fi.Mode()) {
			cur = next
			continue
		}
		if links++; links > maxLinks {
			return hostDst{}, &cmdError{msg: p + ": too many levels of symbolic links"}
		}
		target, err := os.Readlink(next)
		if err != nil && fi.Mode()&fs.ModeSymlink == 0 {
			// An irregular entry that is not a junction.
			cur = next
			continue
		}
		if err != nil {
			return hostDst{}, &cmdError{msg: err.Error()}
		}
		if filepath.IsAbs(target) {
			v := filepath.VolumeName(target)
			cur = v + string(filepath.Separator)
			target = target[len(v):]
		}
		todo = append(splitPath(target), todo...)
	}
	if cur == root {
		return hostDst{base: root, rel: "."}, nil
	}
	return hostDst{base: filepath.Dir(cur), rel: filepath.Base(cur)}, nil
}

// splitPath splits a path into its elements, without empty and "."
// elements.
func splitPath(p string) []string {
	var out []string
	for _, el := range strings.FieldsFunc(p, func(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) }) {
		if el != "." {
			out = append(out, el)
		}
	}
	return out
}

// inFolders tells if p is one of the folders, or in one of them. The
// folders are real paths. On Windows, filepath.Rel ignores case, and the
// real path of p has no short name.
func inFolders(p string, folders []string) bool {
	if runtime.GOOS == "windows" {
		if real, err := realpath.Eval(p); err == nil {
			p = real
		}
	}
	for _, f := range folders {
		if rel, err := filepath.Rel(f, p); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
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
