package editor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// URIPrefix is the start of each folder URI of FolderURI.
const URIPrefix = "vscode-remote://ssh-remote+"

// MaxGuestPath is the longest guest folder of FolderURI.
const MaxGuestPath = 4096

// ExtensionTimeout is the longest time that HasExtension waits for the
// list of extensions.
const ExtensionTimeout = 10 * time.Second

// maxOutput is the largest output of a program that Runner.Output keeps.
const maxOutput = 1 << 20

// errGuestPath is the error for a guest folder that FolderURI does not
// take. It does not quote the folder, because it can come from a guest.
var errGuestPath = errors.New("the folder in the sandbox must be an absolute path of at most 4096 bytes of UTF-8 text, with no control characters")

// sshPrefix is the start of the URL of a folder for an editor that runs ssh
// itself, with no extension: ssh://ALIAS/PATH.
const sshPrefix = "ssh://"

// uriPrefix returns the start of the URI of a folder for the editor e.
func (e Editor) uriPrefix() string {
	if e.SSHURL {
		return sshPrefix
	}
	return URIPrefix
}

// URI returns the URI that opens the folder guestPath of the sandbox with
// the alias in the editor e: a URI of FolderURI, or ssh://ALIAS/PATH.
func (e Editor) URI(alias, guestPath string) (string, error) {
	return folderURI(e.uriPrefix(), alias, guestPath)
}

// FolderURI returns the URI that opens the folder guestPath of the sandbox
// with the alias in an editor of Editors:
//
//	vscode-remote://ssh-remote+ALIAS/PATH
//
// Each part of the path is percent-encoded, so the URI has no space, no
// control character and no character that is not ASCII. The editor gets
// the URI as one argument, never through a shell.
func FolderURI(alias, guestPath string) (string, error) {
	return folderURI(URIPrefix, alias, guestPath)
}

func folderURI(prefix, alias, guestPath string) (string, error) {
	if !ValidAlias(alias) {
		return "", errors.New("the SSH alias is not valid")
	}
	if guestPath == "" || len(guestPath) > MaxGuestPath || guestPath[0] != '/' || !utf8.ValidString(guestPath) || strings.ContainsFunc(guestPath, isControl) {
		return "", errGuestPath
	}
	clean := path.Clean(guestPath)
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString(alias)
	if clean == "/" {
		b.WriteString("/")
	}
	for _, part := range strings.Split(clean, "/")[1:] {
		if part == "" {
			continue
		}
		b.WriteString("/")
		b.WriteString(url.PathEscape(part))
	}
	return b.String(), nil
}

// ParseFolderURI reads a URI of FolderURI and returns its alias and its
// guest folder. It takes only a URI in the exact form that FolderURI
// makes.
func ParseFolderURI(uri string) (alias, guestPath string, err error) {
	return parseFolderURI(URIPrefix, uri)
}

func parseFolderURI(prefix, uri string) (alias, guestPath string, err error) {
	bad := errors.New("the URI is not a folder URI of sandpit editor")
	rest, ok := strings.CutPrefix(uri, prefix)
	if !ok || len(uri) > 3*MaxGuestPath+len(prefix)+253 {
		return "", "", bad
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return "", "", bad
	}
	alias = rest[:i]
	p, err := url.PathUnescape(rest[i:])
	if err != nil {
		return "", "", bad
	}
	again, err := folderURI(prefix, alias, p)
	if err != nil || again != uri {
		return "", "", bad
	}
	return alias, path.Clean(p), nil
}

// Runner runs the programs of the editors. Tests replace it.
type Runner interface {
	// Start starts a program and does not wait for its end. The end of ctx
	// does not stop the program.
	Start(ctx context.Context, name string, args ...string) error
	// Output runs a program and returns its standard output. The end of
	// ctx stops the program.
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ExecRunner runs the programs of this computer. It never runs a shell,
// and on Windows it never runs a batch file.
type ExecRunner struct{}

// Start starts the program with no input and no output.
func (ExecRunner) Start(_ context.Context, name string, args ...string) error {
	if runtime.GOOS == "windows" && isBatch(name) {
		return errors.New("sandpit editor does not run a batch file")
	}
	// No context: the editor must keep running after the command ends.
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// Output runs the program with no input and returns at most 1 MiB of its
// standard output. It drops the standard error.
func (ExecRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	if runtime.GOOS == "windows" && isBatch(name) {
		return nil, errors.New("sandpit editor does not run a batch file")
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var out limitedBuffer
	out.max = maxOutput
	cmd.Stdout = &out
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return out.Bytes(), err
}

// limitedBuffer keeps the first max bytes that it gets, and drops the
// rest. The buffer is a field, not an embedded bytes.Buffer: an embedded
// buffer gives limitedBuffer the ReadFrom method of bytes.Buffer, and
// io.Copy (which os/exec uses for the output) then reads all the output
// into the buffer, with no limit.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// Bytes returns the bytes that the buffer kept.
func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

var _ io.Writer = (*limitedBuffer)(nil)

// Launch opens the URI of Editor.URI in the editor program prog:
//
//	PROG --folder-uri vscode-remote://ssh-remote+ALIAS/PATH
//	PROG ssh://ALIAS/PATH
//
// It does not wait for the end of the editor.
func Launch(ctx context.Context, prog, uri string, r Runner) error {
	args := []string{"--folder-uri", uri}
	prefix := URIPrefix
	if strings.HasPrefix(uri, sshPrefix) {
		args, prefix = args[1:], sshPrefix
	}
	if _, _, err := parseFolderURI(prefix, uri); err != nil {
		return err
	}
	if err := r.Start(ctx, prog, args...); err != nil {
		return fmt.Errorf("start the editor %s: %w", progName(prog), err)
	}
	return nil
}

// progName returns the file name of a program path, for messages.
func progName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// HasExtension tells if the editor program prog has an extension that
// opens a folder over SSH (e.RemoteExtension or e.OtherExtensions). It
// runs "PROG --list-extensions" and waits at most ExtensionTimeout. On
// Windows, prog is the program of the window (Code.exe), which cannot list
// the extensions: then known is false. An editor with built-in SSH support
// needs no extension: then has is true.
func HasExtension(ctx context.Context, r Runner, prog string, e Editor) (has, known bool, err error) {
	if e.RemoteExtension == "" {
		return true, true, nil
	}
	if strings.HasSuffix(strings.ToLower(prog), ".exe") {
		return false, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, ExtensionTimeout)
	defer cancel()
	out, err := r.Output(ctx, prog, "--list-extensions")
	if err != nil {
		return false, false, fmt.Errorf("list the extensions of %s: %w", e.Title, err)
	}
	want := append([]string{e.RemoteExtension}, e.OtherExtensions...)
	for _, line := range strings.Split(string(out), "\n") {
		id := strings.TrimSpace(line)
		// The list can have the version: ID@VERSION.
		id, _, _ = strings.Cut(id, "@")
		for _, w := range want {
			if strings.EqualFold(id, w) {
				return true, true, nil
			}
		}
	}
	return false, true, nil
}

// PolicyChecker checks the network policy of a sandbox. *client.Client
// has this method.
type PolicyChecker interface {
	CheckPolicy(ctx context.Context, req api.PolicyCheckRequest) (*api.PolicyCheckResult, error)
}

// BlockedServerHosts returns the hosts of e.ServerHosts that the sandbox
// cannot reach on port 443 with no question: the policy denies them, or it
// asks first. The extension of the editor downloads its server from these
// hosts into the sandbox.
func BlockedServerHosts(ctx context.Context, pc PolicyChecker, sandbox string, e Editor) ([]string, error) {
	var blocked []string
	for _, h := range e.ServerHosts {
		host, port := h, 443
		res, err := pc.CheckPolicy(ctx, api.PolicyCheckRequest{Host: &host, Port: &port, Sandbox: &sandbox})
		if err != nil {
			return nil, err
		}
		if res.Decision != api.PolicyCheckResultDecisionAllow {
			blocked = append(blocked, h)
		}
	}
	return blocked, nil
}

// AllowCommands returns the commands that allow the hosts for the
// sandbox, one for each host.
func AllowCommands(sandbox string, hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, "sandpit policy allow network "+h+" --sandbox "+sandbox)
	}
	return out
}
