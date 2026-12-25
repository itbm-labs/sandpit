package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// GitRemoteHelper is the program name of the Git remote helper of Sandpit.
// Git runs git-remote-sandpit for a remote URL of the form sandpit::NAME.
// The helper is a link to the sandpit binary: the binary runs as the
// helper when its program name is GitRemoteHelper.
const GitRemoteHelper = "git-remote-sandpit"

// Limits and fixed values of the Git remote helper.
const (
	// maxGitCommand is the longest command line from Git.
	maxGitCommand = 1024
	// maxGitStderr is the number of bytes of guest stderr that the helper
	// shows. It drops the rest.
	maxGitStderr = 64 << 10
	// maxGuestString is the number of bytes in an escape string (for
	// example OSC) after which the filter shows text again.
	maxGuestString = 4096
	// maxClonePath is the longest path of a clone in the guest.
	maxClonePath = 4096
	// uploadPackTimeout is the --timeout of git upload-pack, in seconds.
	uploadPackTimeout = "600"
)

// IsGitRemoteHelper tells if argv0, the program name of the process, is
// the name of the Git remote helper. It ignores the folder.
func IsGitRemoteHelper(argv0 string) bool {
	return strings.TrimSuffix(filepath.Base(argv0), ".exe") == GitRemoteHelper
}

// GitRemoteMain runs the Git remote helper and returns the exit code. args
// are the arguments after the program name: Git gives the name of the
// remote and the address, which is the part of the URL after "sandpit::".
//
// The helper answers the commands of the Git remote helper protocol on
// stdin and stdout. It connects only to git-upload-pack. So Git can fetch
// from a sandbox in clone mode, but it cannot push to it. A stopped sandbox
// has no Git to connect to. Then the helper gives the branches that the
// daemon fetched at the stop (storedBranches).
//
// For a fetch from a running sandbox, the helper runs "git upload-pack"
// in the clone of the sandbox as the agent user, through the exec API of
// the daemon, and copies the bytes in both directions. It never uses a
// shell. It removes control characters and terminal escape sequences from
// the stderr of the guest before it writes it to stderr. In the output of
// git upload-pack, it replaces control characters with "?" in the side
// band messages and the ref names, because host Git shows them.
func GitRemoteMain(args []string) int {
	return runGitRemote(Deps{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, args)
}

// runGitRemote runs the Git remote helper with d.
func runGitRemote(d Deps, args []string) int {
	a := newApp(d)
	a.ctx = context.Background()
	return a.report(a.gitRemote(a.ctx, args))
}

const gitRemoteHelp = `git-remote-sandpit is the Git remote helper of Sandpit. Git runs it for a
remote URL of the form sandpit::NAME, where NAME is a sandbox in clone mode.
Sandpit adds the remote sandpit-NAME to the host repository of the sandbox.

To get the branches of the sandbox, run:

  git fetch sandpit-NAME

The sandbox must run. For a stopped sandbox, the helper gives the branches
that Sandpit fetched when the sandbox stopped.

The helper can only fetch. Push and "git archive --remote" do not work.
`

func (a *app) gitRemote(ctx context.Context, args []string) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := io.WriteString(a.out, gitRemoteHelp)
		return err
	}
	if len(args) != 2 {
		return &sandpitError{
			msg:  GitRemoteHelper + " is a Git remote helper: Git runs it with a remote name and an address",
			hint: "Fetch from a sandbox with: git fetch sandpit-NAME",
		}
	}
	name := args[1]
	if !validSandboxName(name) {
		return &sandpitError{
			msg:  fmt.Sprintf("the address %q of the Git remote is not a sandbox name", truncate(name, 80)),
			hint: "Use a remote URL of the form sandpit::NAME, where NAME is the name of a sandbox in clone mode.",
		}
	}
	r := bufio.NewReaderSize(a.stdin, maxGitCommand+1)
	service, err := gitCommands(r, a.out)
	if err != nil || service == "" {
		return err
	}
	if err := checkGitService(service, name); err != nil {
		return err
	}
	c, sb, err := a.gitSandbox(ctx, name)
	if err != nil {
		return err
	}
	if sb.Mode == api.Clone && (sb.State == api.SandboxStateStopped || sb.State == api.SandboxStateError) {
		return a.gitStored(sb, r)
	}
	return a.gitConnect(ctx, c, sb, r)
}

// gitCommands reads the commands of Git from r and answers them on w until
// Git asks to connect to a service. It returns the service. It returns ""
// and no error when Git ends the commands with an empty line or the end
// of r.
//
// The answers:
//
//   - "capabilities": "connect", "fetch" and an empty line. Git uses the
//     fetch capability only after the helper answers "fallback" to connect.
//   - "option NAME VALUE": "unsupported". Git sends no option, because the
//     helper does not offer the option capability.
//   - "connect SERVICE": the end of the commands. The caller answers.
//
// Each other command is an error.
func gitCommands(r *bufio.Reader, w io.Writer) (string, error) {
	for {
		line, err := readGitCommand(r)
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		cmd, arg, _ := strings.Cut(line, " ")
		switch {
		case line == "":
			return "", nil
		case line == "capabilities":
			if _, err := io.WriteString(w, "connect\nfetch\n\n"); err != nil {
				return "", err
			}
		case cmd == "option" && arg != "":
			if _, err := io.WriteString(w, "unsupported\n"); err != nil {
				return "", err
			}
		case cmd == "connect" && arg != "":
			return arg, nil
		default:
			return "", &sandpitError{
				msg:  fmt.Sprintf("%s does not support the Git command %q", GitRemoteHelper, truncate(cmd, 40)),
				hint: "The helper supports only fetch.",
			}
		}
	}
}

// readGitCommand reads one command line, without the new line. It returns
// io.EOF at the end of r before a line starts.
func readGitCommand(r *bufio.Reader) (string, error) {
	var b []byte
	for {
		c, err := r.ReadByte()
		switch {
		case errors.Is(err, io.EOF) && len(b) > 0:
			return "", &sandpitError{msg: "the input from Git ended in the middle of a command"}
		case err != nil:
			return "", err
		case c == '\n':
			return string(b), nil
		case len(b) >= maxGitCommand:
			return "", &sandpitError{msg: fmt.Sprintf("a command from Git is longer than %d bytes", maxGitCommand)}
		}
		b = append(b, c)
	}
}

// checkGitService accepts only git-upload-pack, which is a fetch. name is
// the sandbox, for the hints.
func checkGitService(service, name string) error {
	switch service {
	case "git-upload-pack":
		return nil
	case "git-receive-pack":
		return &cmdError{
			msg:  "pushing to a sandbox is not supported",
			hint: fmt.Sprintf("Fetch the work of the sandbox with: git fetch sandpit-%s. The sandbox reads the host repository at /run/sandbox/source: to give it new commits, run 'git fetch source' in the sandbox.", name),
		}
	case "git-upload-archive":
		return &cmdError{
			msg:  `"git archive --remote" is not supported for a sandbox`,
			hint: fmt.Sprintf("Fetch the branch with: git fetch sandpit-%s. Then run git archive on the host.", name),
		}
	}
	return &cmdError{msg: fmt.Sprintf("%s does not support the Git service %q", GitRemoteHelper, truncate(service, 40))}
}

// gitSandbox gets the sandbox name of a remote URL.
func (a *app) gitSandbox(ctx context.Context, name string) (*client.Client, *api.Sandbox, error) {
	c, err := a.client()
	if err != nil {
		return nil, nil, err
	}
	sb, err := c.GetSandbox(ctx, name)
	if client.IsNotFound(err) {
		return nil, nil, &sandpitError{
			msg:  apiMessage(err),
			hint: fmt.Sprintf("Run 'sandpit ls' to see the sandboxes. If you removed the sandbox, remove the remote: git remote remove sandpit-%s", name),
		}
	}
	return c, sb, err
}

// storedBranches returns the branches of the clone of the stopped sandbox
// sb that the host repository has. They are from the check of the daemon at
// the stop. It returns an error that tells what to do when the list can be
// wrong: an empty or a short list makes "git fetch --prune" delete branches.
func storedBranches(sb *api.Sandbox) ([]api.CloneBranch, error) {
	name := clean(sb.Name)
	hint := fmt.Sprintf("Start the sandbox with: sandpit start %s. Then fetch again: git fetch sandpit-%s", name, name)
	stopped := fmt.Sprintf("sandbox %s is not running", name)
	cl := sb.Clone
	switch {
	case cl == nil || !cl.Ready || cl.Unchecked == nil || *cl.Unchecked || cl.CheckedAt == nil:
		return nil, &cmdError{msg: stopped + ", and its clone can have commits that are not on the host", hint: hint}
	case derefInt(cl.UnfetchedCommits) > 0:
		return nil, &cmdError{msg: fmt.Sprintf("%s, and its clone has %s", stopped,
			cloneinfo.Count(*cl.UnfetchedCommits, "commit that is not on the host", "commits that are not on the host")), hint: hint}
	}
	list := deref(cl.Branches)
	for _, b := range list {
		if !workspace.ValidBranch(b.Name) || !workspace.ValidObjectID(b.Commit) {
			list = nil
			break
		}
	}
	if len(list) == 0 {
		return nil, &cmdError{msg: stopped + ", and Sandpit has no list of its branches", hint: hint}
	}
	return list, nil
}

// gitStored answers Git for the stopped sandbox sb. "fallback" tells Git to
// use the list and fetch commands. The objects are in the host repository,
// because the daemon fetched them. Another repository can miss them: the
// fetch of a branch then fails.
func (a *app) gitStored(sb *api.Sandbox, r *bufio.Reader) error {
	list, err := storedBranches(sb)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(a.out, "fallback\n"); err != nil {
		return err
	}
	a.infof("Sandbox %s is not running. Git uses the branches that Sandpit fetched at %s.", clean(sb.Name), clock(*sb.Clone.CheckedAt))
	batch := false
	for {
		line, err := readGitCommand(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		cmd, arg, _ := strings.Cut(line, " ")
		switch {
		case line == "" && !batch:
			return nil
		case line == "":
			// The end of the fetch commands.
			batch = false
			if _, err := io.WriteString(a.out, "\n"); err != nil {
				return err
			}
		case line == "list":
			var b strings.Builder
			for _, br := range list {
				fmt.Fprintf(&b, "%s refs/heads/%s\n", br.Commit, br.Name)
			}
			if head := str(sb.Clone.Branch); slices.ContainsFunc(list, func(br api.CloneBranch) bool { return br.Name == head }) {
				fmt.Fprintf(&b, "@refs/heads/%s HEAD\n", head)
			}
			if _, err := io.WriteString(a.out, b.String()+"\n"); err != nil {
				return err
			}
		case cmd == "option" && arg != "":
			if _, err := io.WriteString(a.out, "unsupported\n"); err != nil {
				return err
			}
		case cmd == "connect":
			// Git asks again before the fetch.
			if err := checkGitService(arg, sb.Name); err != nil {
				return err
			}
			if _, err := io.WriteString(a.out, "fallback\n"); err != nil {
				return err
			}
		case cmd == "fetch" && arg != "":
			batch = true
			id, _, _ := strings.Cut(arg, " ")
			if !workspace.ValidObjectID(id) || !a.gitHasCommit(id) {
				return &cmdError{
					msg:  fmt.Sprintf("sandbox %s is not running, and this repository does not have its commit %s", clean(sb.Name), truncate(id, 12)),
					hint: fmt.Sprintf("Start the sandbox with: sandpit start %s. Or fetch from the repository %s, which has the commit.", clean(sb.Name), clean(sb.Clone.Source)),
				}
			}
		default:
			return &sandpitError{
				msg:  fmt.Sprintf("%s does not support the Git command %q", GitRemoteHelper, truncate(cmd, 40)),
				hint: "The helper supports only fetch.",
			}
		}
	}
}

// gitHasCommit tells if the repository of Git has the commit id. Git runs the
// helper with GIT_DIR.
func (a *app) gitHasCommit(id string) bool {
	_, err := a.probes.run("git", "cat-file", "-e", id+"^{commit}")
	return err == nil
}

// gitConnect connects Git to git upload-pack in the clone of the sandbox sb.
// r is the rest of the input from Git.
func (a *app) gitConnect(ctx context.Context, c *client.Client, sb *api.Sandbox, r io.Reader) error {
	gitDir, err := cloneGitDir(sb)
	if err != nil {
		return err
	}
	x, err := c.CreateExec(ctx, sb.Id, uploadPackRequest(gitDir, a.d.Getenv("GIT_PROTOCOL")))
	if err != nil {
		return err
	}
	reply := &connectReply{w: a.out}
	stdout := &pktFilter{w: reply}
	stderr := newGuestText(a.errOut, maxGitStderr)
	defer stderr.finish()
	// The guest starts git upload-pack at the first attach. A start
	// failure, for example a template with no git, is an error of Attach.
	// The helper then exits with no answer to connect: for Git, it cannot
	// connect.
	s, err := c.Attach(ctx, x.Id, client.AttachOptions{Stdin: r, Stdout: stdout, Stderr: stderr, CloseStdin: true})
	if err != nil {
		if startFailureCode(err) != 0 {
			return &sandpitError{
				msg:  apiMessage(err),
				hint: fmt.Sprintf("The template of sandbox %s must have git in its PATH.", clean(sb.Name)),
			}
		}
		return err
	}
	defer s.Close()
	// The empty line tells Git that the connection is ready. The bytes of
	// git upload-pack come after it.
	if err := reply.send(); err != nil {
		return err
	}

	sigs := make(chan os.Signal, 8)
	a.d.Notify(sigs, forwardSignals...)
	defer a.d.StopNotify(sigs)
	go func() {
		for {
			select {
			case sig := <-sigs:
				_ = s.Signal(signalName(sig))
			case <-s.Done():
				return
			}
		}
	}()

	code, err := s.Wait()
	// A stream that stops in a pkt-line is not valid, and Git stops with
	// an error. The helper still writes the last bytes.
	_ = stdout.flush()
	switch {
	case errors.Is(err, client.ErrNoExitCode):
		return &sandpitError{msg: fmt.Sprintf("the connection to sandbox %s closed before git upload-pack ended", clean(sb.Name))}
	case err != nil:
		return err
	}
	return exitFor(code)
}

// cloneGitDir returns the Git folder of the clone of the sandbox sb in the
// guest. The sandbox must be in clone mode and run, and its clone must be
// ready.
func cloneGitDir(sb *api.Sandbox) (string, error) {
	name := clean(sb.Name)
	if sb.Mode != api.Clone {
		return "", &cmdError{
			msg:  fmt.Sprintf("sandbox %s is not in clone mode, so it has no Git remote", name),
			hint: "Only a sandbox in clone mode has a Git remote. Make one with: sandpit run --mode clone AGENT",
		}
	}
	switch sb.State {
	case api.SandboxStateRunning:
	case api.SandboxStateStarting, api.SandboxStateCreating:
		return "", &cmdError{
			msg:  fmt.Sprintf("sandbox %s is starting", name),
			hint: "Wait until it runs, then fetch again. See the state with: sandpit ls",
		}
	default:
		return "", &cmdError{
			msg:  fmt.Sprintf("sandbox %s is not running", name),
			hint: "Start it with: sandpit start " + name,
		}
	}
	p := ""
	if sb.Clone != nil {
		if !sb.Clone.Ready {
			return "", &cmdError{
				msg:  fmt.Sprintf("the clone of sandbox %s is not ready", name),
				hint: fmt.Sprintf("The sandbox makes its clone at the first start. Wait until 'sandpit start %s' ends, then fetch again. If the clone failed, run: sandpit inspect %s", name, name),
			}
		}
		p = sb.Clone.Path
	}
	if p == "" {
		// A daemon that does not give clone.path makes the clone at the
		// path of the workspace, which is also the workdir.
		p = str(sb.Workspace)
		if p == "" {
			p = str(sb.Workdir)
		}
	}
	if !validClonePath(p) {
		return "", &sandpitError{msg: fmt.Sprintf("the daemon gave no valid path for the clone of sandbox %s", name)}
	}
	// --strict needs the Git folder, not the work tree.
	return path.Join(p, ".git"), nil
}

// validClonePath accepts a clean absolute guest path with no control
// characters.
func validClonePath(p string) bool {
	return p != "" && len(p) <= maxClonePath && strings.HasPrefix(p, "/") && path.Clean(p) == p &&
		utf8.ValidString(p) && !strings.ContainsFunc(p, unicode.IsControl)
}

// uploadPackRequest returns the exec request for git upload-pack in the
// Git folder gitDir. The command runs as the agent user (the default of
// the API), with no terminal, and with stdin. It gets GIT_PROTOCOL only
// when protocol is "version=0", "version=1" or "version=2".
func uploadPackRequest(gitDir, protocol string) api.ExecCreate {
	cmd := []string{"git", "upload-pack", "--strict", "--timeout=" + uploadPackTimeout, gitDir}
	req := api.ExecCreate{Cmd: &cmd, Stdin: ptr(true), Tty: ptr(false), Workdir: ptr("/")}
	if validGitProtocol(protocol) {
		req.Env = &map[string]string{"GIT_PROTOCOL": protocol}
	}
	return req
}

// validGitProtocol tells if v matches "version=[0-2]".
func validGitProtocol(v string) bool {
	return len(v) == len("version=0") && strings.HasPrefix(v, "version=") && v[len(v)-1] >= '0' && v[len(v)-1] <= '2'
}

// validSandboxName checks the address of a remote URL with the rule of the
// daemon for sandbox names: 2 to 63 ASCII letters, digits, hyphens or
// periods. Each part between periods starts and ends with a letter or a
// digit.
func validSandboxName(name string) bool {
	if len(name) < 2 || len(name) > 63 {
		return false
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }
	for _, part := range strings.Split(name, ".") {
		if part == "" || !alnum(part[0]) || !alnum(part[len(part)-1]) {
			return false
		}
		for i := 0; i < len(part); i++ {
			if !alnum(part[i]) && part[i] != '-' {
				return false
			}
		}
	}
	return true
}

// truncate cuts s to at most n bytes, at a rune boundary, and adds "..."
// when it cut s. The caller quotes or cleans the result.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// connectReply writes the answer to the connect command, an empty line,
// before the first byte of the service.
type connectReply struct {
	mu   sync.Mutex
	w    io.Writer
	sent bool
	err  error
}

// send writes the answer once.
func (c *connectReply) send() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.sent {
		c.sent = true
		_, c.err = io.WriteString(c.w, "\n")
	}
	return c.err
}

func (c *connectReply) Write(p []byte) (int, error) {
	if err := c.send(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}

// Kinds of pkt-line for pktFilter.
const (
	pktPack = iota // side band 1: pack data
	pktBand        // side band 2 (progress) or 3 (error): a message
	pktText        // another pkt-line, for example a ref
)

// pktFilter is a writer for the stdout of git upload-pack in the guest.
// The stream is untrusted, and host Git writes parts of it to the
// terminal: the messages of side band 2 and 3, after "remote: ", and the
// ref names that git ls-remote prints. Git 2.43 does not clean them.
//
// The filter reads the stream as pkt-lines. In each pkt-line that is not
// pack data, it replaces with "?" each byte of a control character, of a
// bidirectional format character and of a byte that is not UTF-8 and can
// be a C1 control. It keeps new line and tab. It also keeps NUL in a
// pkt-line that is not a side band message, because the first ref line
// has one, and carriage return in a side band message, because progress
// uses it. The filter does not change the length of a pkt-line, so the
// stream stays valid.
//
// When the stream stops being pkt-lines, for example at a pack with no
// side band, the filter copies the rest as it is. Host Git then reads a
// pack, or stops with an error message that it cleans itself.
type pktFilter struct {
	mu sync.Mutex
	w  io.Writer
	// raw tells that the stream is no longer pkt-lines.
	raw bool
	// hdr holds the first bytes of the length of the next pkt-line.
	hdr []byte
	// left is the number of payload bytes of the current pkt-line that
	// did not come yet.
	left int
	// first tells that the next byte is the first payload byte.
	first bool
	kind  int
	// msg holds the payload of a pkt-line that is not pack data, until
	// the pkt-line is complete.
	msg []byte
	out []byte
}

func (f *pktFilter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(p)
	f.out = f.out[:0]
	for len(p) > 0 {
		switch {
		case f.raw:
			f.out = append(f.out, p...)
			p = nil
		case f.left == 0:
			k := min(4-len(f.hdr), len(p))
			f.hdr = append(f.hdr, p[:k]...)
			p = p[k:]
			if len(f.hdr) < 4 {
				continue
			}
			f.out = append(f.out, f.hdr...)
			l, ok := pktLength(f.hdr)
			f.hdr = f.hdr[:0]
			switch {
			case !ok:
				f.raw = true
			case l > 4:
				// 0000 to 0003 are special pkt-lines with no payload.
				f.left, f.first = l-4, true
			}
		default:
			if f.first {
				f.first = false
				switch p[0] {
				case 1:
					f.kind = pktPack
				case 2, 3:
					f.kind = pktBand
				default:
					f.kind = pktText
				}
			}
			k := min(f.left, len(p))
			if f.kind == pktPack {
				f.out = append(f.out, p[:k]...)
			} else {
				f.msg = append(f.msg, p[:k]...)
			}
			f.left -= k
			p = p[k:]
			if f.left == 0 {
				f.out = f.appendMsg(f.out)
			}
		}
	}
	if len(f.out) > 0 {
		if _, err := f.w.Write(f.out); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// flush writes the bytes that the filter holds: the start of a pkt-line
// that did not end. Call it at the end of the stream.
func (f *pktFilter) flush() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append(f.appendMsg(nil), f.hdr...)
	f.hdr, f.left = f.hdr[:0], 0
	if len(out) == 0 {
		return nil
	}
	_, err := f.w.Write(out)
	return err
}

// appendMsg appends the message in f.msg, with the bad bytes replaced, to
// out.
func (f *pktFilter) appendMsg(out []byte) []byte {
	if len(f.msg) == 0 {
		return out
	}
	if f.kind == pktBand {
		out = append(out, f.msg[0])
		out = appendMasked(out, f.msg[1:], '\r')
	} else {
		out = appendMasked(out, f.msg, 0)
	}
	f.msg = f.msg[:0]
	return out
}

// appendMasked appends b to out. It writes "?" for each byte of a control
// character other than new line, tab and keep, of a bidirectional format
// character, and of a byte that is not UTF-8 and can be a C1 control (0x80
// to 0x9f). So the result has the length of b.
func appendMasked(out, b []byte, keep rune) []byte {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		bad := false
		switch {
		case r == utf8.RuneError && size == 1:
			bad = b[0] >= 0x80 && b[0] <= 0x9f
		case r == '\n' || r == '\t' || r == keep:
		default:
			bad = unicode.IsControl(r) || isBidiControl(r)
		}
		if bad {
			for range size {
				out = append(out, '?')
			}
		} else {
			out = append(out, b[:size]...)
		}
		b = b[size:]
	}
	return out
}

// pktLength reads the length of a pkt-line from its four hex digits, as
// Git does.
func pktLength(h []byte) (int, bool) {
	n := 0
	for _, c := range h {
		var v byte
		switch {
		case c >= '0' && c <= '9':
			v = c - '0'
		case c >= 'a' && c <= 'f':
			v = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			v = c - 'A' + 10
		default:
			return 0, false
		}
		n = n<<4 | int(v)
	}
	return n, true
}

// States of guestText.
const (
	gtText      = iota
	gtEsc       // after ESC
	gtEscInter  // in an escape sequence, after an intermediate byte
	gtCSI       // in a control sequence (ESC [)
	gtString    // in a string (OSC, DCS, SOS, PM, APC), until BEL or ST
	gtStringEsc // after ESC in a string
)

// guestText is a writer for untrusted text, for example the stderr of a
// command in a sandbox. It removes terminal escape sequences, control
// characters other than new line and tab, bidirectional format
// characters and bytes that are not UTF-8. It keeps the state between
// writes, so that a sequence can continue in the next write. It writes at
// most limit bytes, then one note, and drops the rest.
type guestText struct {
	mu    sync.Mutex
	w     io.Writer
	limit int
	n     int
	state int
	// strLen counts the bytes of the current string.
	strLen int
	// pend holds the first bytes of a UTF-8 sequence that is not complete.
	pend []byte
	full bool
	// lastNL tells if the last byte that the writer wrote was a new line.
	lastNL bool
}

func newGuestText(w io.Writer, limit int) *guestText {
	return &guestText{w: w, limit: limit, lastNL: true}
}

func (g *guestText) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.full {
		return len(p), nil
	}
	out := make([]byte, 0, len(p))
	for _, b := range p {
		out = g.feed(out, b)
	}
	if room := g.limit - g.n; len(out) > room {
		out = out[:room]
		for len(out) > 0 && !utf8.Valid(out) {
			out = out[:len(out)-1]
		}
		g.full = true
	}
	if len(out) > 0 {
		g.lastNL = out[len(out)-1] == '\n'
	}
	g.n += len(out)
	if g.full {
		note := "Warning: the sandbox sent more error output. It is not shown.\n"
		if !g.lastNL {
			note = "\n" + note
		}
		out = append(out, note...)
		g.lastNL = true
	}
	if len(out) == 0 {
		return len(p), nil
	}
	if _, err := g.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// finish ends the last line with a new line, so that the next message
// starts on its own line.
func (g *guestText) finish() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.lastNL {
		g.lastNL = true
		_, _ = io.WriteString(g.w, "\n")
	}
}

// feed handles the byte b and appends the bytes to show to out.
func (g *guestText) feed(out []byte, b byte) []byte {
	switch g.state {
	case gtEsc:
		switch {
		case b == '[':
			g.state = gtCSI
		case b == ']' || b == 'P' || b == 'X' || b == '^' || b == '_':
			g.state, g.strLen = gtString, 0
		case b == 0x1b:
			// A new sequence starts.
		case b >= 0x20 && b <= 0x2f:
			g.state = gtEscInter
		case b >= 0x30 && b <= 0x7e:
			g.state = gtText
		default:
			// Not a sequence: handle b as text.
			g.state = gtText
			return g.feed(out, b)
		}
		return out
	case gtEscInter:
		switch {
		case b >= 0x20 && b <= 0x2f:
		case b >= 0x30 && b <= 0x7e:
			g.state = gtText
		default:
			g.state = gtText
			return g.feed(out, b)
		}
		return out
	case gtCSI:
		switch {
		case b >= 0x20 && b <= 0x3f:
			// Parameter and intermediate bytes.
		case b >= 0x40 && b <= 0x7e:
			g.state = gtText
		default:
			g.state = gtText
			return g.feed(out, b)
		}
		return out
	case gtString:
		g.strLen++
		switch {
		case b == 0x07:
			g.state = gtText
		case b == 0x1b:
			g.state = gtStringEsc
		case g.strLen > maxGuestString:
			// Show text again after a long string.
			g.state = gtText
		}
		return out
	case gtStringEsc:
		if b == '\\' {
			g.state = gtText
			return out
		}
		// ESC that is not ST ends the string and starts a new sequence.
		g.state = gtEsc
		return g.feed(out, b)
	}

	if len(g.pend) > 0 || b >= 0x80 {
		return g.feedUTF8(out, b)
	}
	switch {
	case b == 0x1b:
		g.state = gtEsc
	case b == '\n' || b == '\t':
		out = append(out, b)
	case b < 0x20 || b == 0x7f:
		// A control character: drop it.
	default:
		out = append(out, b)
	}
	return out
}

// feedUTF8 adds b to a UTF-8 sequence. It shows a complete rune that is
// not a control or a bidirectional format character. When the sequence is
// not valid, it drops the first byte and handles the others again.
func (g *guestText) feedUTF8(out []byte, b byte) []byte {
	g.pend = append(g.pend, b)
	if !utf8.FullRune(g.pend) {
		return out
	}
	r, size := utf8.DecodeRune(g.pend)
	if r == utf8.RuneError && size <= 1 {
		rest := append([]byte(nil), g.pend[1:]...)
		g.pend = g.pend[:0]
		for _, c := range rest {
			out = g.feed(out, c)
		}
		return out
	}
	if !unicode.IsControl(r) && !isBidiControl(r) && r != utf8.RuneError {
		out = append(out, g.pend[:size]...)
	}
	g.pend = g.pend[:0]
	return out
}

// isBidiControl tells if r changes the direction of the text that
// follows. Such a character can make text look different from its bytes.
func isBidiControl(r rune) bool {
	return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f || r == 0x061c
}
