// Package hostopen opens a URL in the browser of the host.
//
// The daemon uses it to open the login URLs that the BROWSER shim of a
// sandbox sends, after the checks of package oauth. The CLI can use it to
// open the authorize URL of a login on the host.
//
// # Programs
//
// Open tries these programs, in this order, until one works:
//
//  1. The command of the oauth.open_command setting. When the setting is
//     not empty, Open uses only this command. Its first item must be an
//     absolute path.
//  2. Each program of the BROWSER variable of the daemon. The variable is
//     a list with the separator of the PATH variable (':' on Linux and
//     macOS, ';' on Windows). Open skips an entry with a space or "%s",
//     and a relative path with a folder. It finds a name with no folder in
//     the PATH.
//  3. The program of the system: xdg-open on Linux and the other Unix
//     systems, /usr/bin/open on macOS, and "rundll32 url.dll,
//     FileProtocolHandler" on Windows.
//
// A program works when it ends with the exit status 0, or when it still
// runs after Opener.Wait. A browser that starts in the foreground runs
// until the user closes it.
//
// # Safety
//
// The URL is always the last argument, as one item. Open never runs a
// shell, so no character of the URL has a special meaning. Open takes only
// https URLs. The program gets no standard input. Open keeps at most 4 KiB
// of its output, and writes the output to the log with no query of the
// URL, because the query of a login URL has its state value. No error
// text of this package contains the query.
//
// On Windows, Open runs only a .exe or .com program, also when the
// setting or BROWSER names another file. Windows runs a batch file (.bat
// or .cmd) with cmd.exe, and cmd.exe reads characters of the URL such as
// '&', '|' and '%' as commands. Then a URL from a sandbox could run a
// command on the host.
package hostopen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultWait is the default of Opener.Wait.
const DefaultWait = 10 * time.Second

// MaxURL is the longest URL in bytes that Open takes.
const MaxURL = 8 << 10

// maxOutput is the number of bytes of the output of a program that Open
// keeps for the log.
const maxOutput = 4 << 10

// outputGrace is how long Open waits for the end of the output after a
// program ends. A child process of the program can keep the output open.
const outputGrace = 200 * time.Millisecond

// Errors of Open. They contain no part of the URL.
var (
	// ErrURL is returned for a URL that is not an https URL with a host,
	// or that is too long.
	ErrURL = errors.New("hostopen: the URL must be an https URL with a host and at most 8192 bytes")
	// ErrCommand is returned for an open command whose first item is not
	// an absolute path.
	ErrCommand = errors.New("hostopen: the first item of the open command must be an absolute path")
	// ErrNoOpener is returned when no program could open the URL.
	ErrNoOpener = errors.New("no program on the host could open the URL")
)

// errProgramType is the reason that Open gives on Windows for a program
// that is not a .exe or .com file.
var errProgramType = errors.New("the program must be a .exe or .com file, because Windows runs a batch file with cmd.exe and cmd.exe reads a URL as commands")

// Opener opens URLs on the host. The zero value uses the BROWSER variable
// and the program of the system, and writes no log.
type Opener struct {
	// Command is the oauth.open_command setting: an absolute path and
	// its first arguments. Open adds the URL as the last argument. When
	// Command is not empty, Open uses only this command.
	Command []string
	// Logger gets the output of the programs and their errors. Nil means
	// no log.
	Logger *slog.Logger
	// Getenv reads a variable of the environment. Nil means os.Getenv.
	Getenv func(string) string
	// LookPath finds a program in the PATH. Nil means exec.LookPath.
	LookPath func(string) (string, error)
	// Wait is how long Open waits for a program to end. A program that
	// still runs then counts as a program that works. Zero means
	// DefaultWait.
	Wait time.Duration

	// system replaces the programs of the system in tests.
	system func() [][]string
}

// Open opens the URL with the open command cmd, or with the BROWSER
// variable and the program of the system when cmd is empty. It writes the
// output of the programs to the default logger of log/slog. See Opener.
func Open(ctx context.Context, u *url.URL, cmd []string) error {
	o := Opener{Command: cmd, Logger: slog.Default()}
	return o.Open(ctx, u)
}

// Open opens the URL. It tries the programs in the order of the package
// documentation, and returns nil after the first program that works. It
// returns ErrNoOpener, with the reasons, when no program works, and the
// error of ctx when ctx ends first. A program that still runs when ctx
// ends keeps running.
func (o Opener) Open(ctx context.Context, u *url.URL) error {
	target, err := checkURL(u)
	if err != nil {
		return err
	}
	cands, err := o.candidates()
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		return fmt.Errorf("%w: no program to try; set oauth.open_command or BROWSER", ErrNoOpener)
	}
	var reasons []string
	for _, argv := range cands {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := o.run(ctx, argv, target, u)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reasons = append(reasons, err.Error())
	}
	return fmt.Errorf("%w: %s", ErrNoOpener, strings.Join(reasons, "; "))
}

// checkURL checks the URL and returns the argument to give to a program.
func checkURL(u *url.URL) (string, error) {
	if u == nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" || u.User != nil {
		return "", ErrURL
	}
	s := u.String()
	if len(s) > MaxURL || !strings.HasPrefix(s, "https://") || strings.ContainsFunc(s, func(r rune) bool {
		return r <= ' ' || r == 0x7f || r >= 0x80
	}) {
		return "", ErrURL
	}
	return s, nil
}

// candidates returns the command lines to try, with no URL.
func (o Opener) candidates() ([][]string, error) {
	if len(o.Command) > 0 {
		if !filepath.IsAbs(o.Command[0]) {
			return nil, ErrCommand
		}
		return [][]string{append([]string(nil), o.Command...)}, nil
	}
	var out [][]string
	for _, e := range filepath.SplitList(o.getenv("BROWSER")) {
		if p, ok := o.browserEntry(e); ok {
			out = append(out, []string{p})
		}
	}
	if o.system != nil {
		return append(out, o.system()...), nil
	}
	return append(out, systemCommands(o.lookPath, o.getenv)...), nil
}

// browserEntry returns the program of one entry of the BROWSER variable.
// ok is false for an entry to skip.
func (o Opener) browserEntry(e string) (string, bool) {
	if e == "" || strings.Contains(e, "%s") || strings.ContainsFunc(e, unicode.IsSpace) {
		// An entry with "%s" or arguments is a command line for a shell.
		// Open never runs a shell.
		o.log().Debug("skipped an entry of BROWSER", "reason", "it has a space or %s")
		return "", false
	}
	if filepath.IsAbs(e) {
		return e, true
	}
	if strings.ContainsAny(e, `/\`) {
		// A relative path depends on the folder of the daemon.
		o.log().Debug("skipped an entry of BROWSER", "reason", "it is a relative path")
		return "", false
	}
	p, err := o.lookPath(e)
	if err != nil {
		o.log().Debug("skipped an entry of BROWSER", "program", e, "error", err)
		return "", false
	}
	return p, true
}

// run runs one program with the URL as its last argument.
func (o Opener) run(ctx context.Context, argv []string, target string, u *url.URL) error {
	name := filepath.Base(argv[0])
	args := append(append([]string(nil), argv[1:]...), target)
	cmd := exec.Command(argv[0], args...)
	// cmd.Path is the program that runs, with the file name extension
	// that Windows adds.
	if err := checkProgram(cmd.Path); err != nil {
		o.log().Warn("skipped a URL opener", "program", name, "error", err)
		return fmt.Errorf("%s: %w", name, err)
	}
	cmd.Stdin = nil
	cmd.SysProcAttr = sysProcAttr()
	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return fmt.Errorf("%s: %w", name, err)
	}
	pw.Close()
	out := newCapture(pr)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	wait := o.Wait
	if wait <= 0 {
		wait = DefaultWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-exited:
		out.wait(outputGrace)
		o.logOutput(name, out.bytes(), u)
		if err != nil {
			o.log().Warn("the URL opener failed", "program", name, "host", u.Host, "error", err)
			return fmt.Errorf("%s: %w", name, err)
		}
		o.log().Info("opened a URL on the host", "program", name, "host", u.Host, "path", cleanText(u.EscapedPath(), 256))
		return nil
	case <-timer.C:
		o.log().Info("opened a URL on the host; the program still runs", "program", name, "host", u.Host, "path", cleanText(u.EscapedPath(), 256))
		go func() {
			<-exited
			out.wait(outputGrace)
			o.logOutput(name, out.bytes(), u)
		}()
		return nil
	case <-ctx.Done():
		go func() {
			<-exited
			out.wait(outputGrace)
			o.logOutput(name, out.bytes(), u)
		}()
		return ctx.Err()
	}
}

func (o Opener) log() *slog.Logger {
	if o.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return o.Logger
}

func (o Opener) getenv(k string) string {
	if o.Getenv != nil {
		return o.Getenv(k)
	}
	return os.Getenv(k)
}

func (o Opener) lookPath(name string) (string, error) {
	if o.LookPath != nil {
		return o.LookPath(name)
	}
	return exec.LookPath(name)
}

// logOutput writes the output of a program to the log, with no query of
// the URL.
func (o Opener) logOutput(name string, out []byte, u *url.URL) {
	if len(bytes.TrimSpace(out)) == 0 {
		return
	}
	o.log().Info("output of the URL opener", "program", name, "host", u.Host, "output", Redact(string(out), u))
}

// Redact returns the output of a program with no query of the URL: the
// URL becomes its scheme, host and path, and the raw query, the decoded
// query and each query value of 4 or more bytes become "[query]". It also
// replaces control characters and cuts the text to 4 KiB.
func Redact(s string, u *url.URL) string {
	if u != nil && (u.RawQuery != "" || u.ForceQuery) {
		short := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
		s = strings.ReplaceAll(s, u.String(), short+"?[query]")
		olds := []string{u.RawQuery}
		if q, err := url.QueryUnescape(u.RawQuery); err == nil {
			olds = append(olds, q)
		}
		if vals, err := url.ParseQuery(u.RawQuery); err == nil {
			for _, vs := range vals {
				for _, v := range vs {
					olds = append(olds, v, url.QueryEscape(v))
				}
			}
		}
		for _, old := range olds {
			if len(old) >= 4 {
				s = strings.ReplaceAll(s, old, "[query]")
			}
		}
	}
	return cleanText(s, maxOutput)
}

// cleanText replaces control characters, bidi controls and bad UTF-8 with
// spaces, and cuts the text to at most max bytes.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) ||
			r == ' ' || r == ' ' {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// capture reads the output of a program. It keeps the first maxOutput
// bytes and reads the rest with no copy until the end, so that the program
// and its child processes never block on a full pipe.
type capture struct {
	mu   sync.Mutex
	buf  []byte
	done chan struct{}
}

func newCapture(r io.ReadCloser) *capture {
	c := &capture{done: make(chan struct{})}
	go func() {
		defer close(c.done)
		defer r.Close()
		var chunk [4096]byte
		for {
			n, err := r.Read(chunk[:])
			if n > 0 {
				c.mu.Lock()
				if room := maxOutput - len(c.buf); room > 0 {
					c.buf = append(c.buf, chunk[:min(n, room)]...)
				}
				c.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	return c
}

// wait waits for the end of the output, at most d.
func (c *capture) wait(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.done:
	case <-t.C:
	}
}

// bytes returns a copy of the output that capture keeps.
func (c *capture) bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf...)
}
