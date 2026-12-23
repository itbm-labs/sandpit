//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The clipboard helpers of clipboard@1 (Config.Kit.Clipboard).
//
// The boot step bootKitClipboard runs after startBrowser, so before the
// install hooks. It makes the folder guestproto.KitClipboardDir in the
// folder of the BROWSER shim, with mode 0755, and one helper for each
// name of guestproto.KitClipboardHelpers in it: wl-copy, wl-paste, xclip,
// xsel, pbcopy, pbpaste and clip.exe. Each helper is a symbolic link to
// sandpit-init. In a microVM, the boot share is gone after stage 0, so
// the links go to a copy of sandpit-init in the folder. sandpit-init then
// runs as the helper (ClipboardHelper, cmd/sandpit-init).
//
// kitClipboardPath puts the folder first in the PATH of each hook, of the
// workload and of each exec, so that the helpers run also when the image
// has its own programs with these names.
//
// A helper connects to 127.0.0.1:guestproto.KitClipboardPort. The daemon
// listens there with an OpPortReverse call, and keeps the clipboard on the
// host (see guestproto/kitclipboard.go). The guest agent never keeps
// clipboard content.
//
// checkKitClipboard runs before the install hooks (runKitInstall) and
// again as the kit step "clipboard", before the startup hooks and the
// workload. It makes the helpers again, because a hook can remove them.
// When the guest cannot make them, it stops the kit operation.

func init() {
	registerFeature(guestproto.FeatureKitClipboard)
	registerKitStep("clipboard", func(a *agent, kc *guestproto.KitConfig) error {
		return a.checkKitClipboard(kc)
	})
}

// clipboardCopy is the name of the copy of sandpit-init in the folder of
// the helpers, when a link to sandpit-init cannot work.
const clipboardCopy = ".sandpit-clipboard"

// The time limits of a clipboard helper. Tests change them.
var (
	// clipboardDialWait is the longest time to connect to the clipboard.
	clipboardDialWait = 10 * time.Second
	// clipboardWait is the longest time of one clipboard operation.
	clipboardWait = 2 * time.Minute
)

// checkKitClipboard makes sure that the clipboard helpers exist when the
// kits have the clipboard setting.
func (a *agent) checkKitClipboard(kc *guestproto.KitConfig) error {
	if kc == nil || !kc.Clipboard {
		return nil
	}
	exe, _ := os.Executable()
	if err := makeKitClipboard(a.sys.path(guestproto.BrowserSocketDir), exe, "/proc/self/exe"); err != nil {
		return fmt.Errorf("make the clipboard helpers of clipboard: %w", err)
	}
	return nil
}

// bootKitClipboard is the boot step of the clipboard helpers.
func (a *agent) bootKitClipboard() {
	if a.cfg.Kit == nil || !a.cfg.Kit.Clipboard {
		return
	}
	if err := a.checkKitClipboard(a.cfg.Kit); err != nil {
		a.log.printf("%v", err)
		return
	}
	a.log.printf("the clipboard helpers of clipboard are in %s", guestproto.KitClipboardDir)
}

// makeKitClipboard makes the folder of the helpers in the shim folder
// dir, and the helpers in it. exe is the path of sandpit-init in the
// guest, and self is a path that opens the running sandpit-init. The
// shim folder and the folder of the helpers can exist from an earlier
// boot, but they must not be symbolic links. An old helper is replaced,
// but only a symbolic link or a regular file.
func makeKitClipboard(dir, exe, self string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return fmt.Errorf("make the folder of %s: %w", guestproto.BrowserSocketDir, err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("make the folder %s: %w", guestproto.BrowserSocketDir, err)
	}
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	name := filepath.Base(guestproto.KitClipboardDir)
	if err := unix.Mkdirat(fd, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("make the folder %s: %w", guestproto.KitClipboardDir, err)
	}
	cfd, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return fmt.Errorf("%s is not a folder", guestproto.KitClipboardDir)
		}
		return fmt.Errorf("open %s: %w", guestproto.KitClipboardDir, err)
	}
	defer unix.Close(cfd)
	var st unix.Stat_t
	if err := unix.Fstat(cfd, &st); err != nil {
		return fmt.Errorf("examine %s: %w", guestproto.KitClipboardDir, err)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		if err := unix.Fchown(cfd, os.Geteuid(), os.Getegid()); err != nil {
			return fmt.Errorf("set the owner of %s: %w", guestproto.KitClipboardDir, err)
		}
	}
	// The umask can remove bits of the mode of Mkdirat.
	if err := unix.Fchmod(cfd, 0o755); err != nil {
		return fmt.Errorf("set the mode of %s: %w", guestproto.KitClipboardDir, err)
	}
	target := exe
	if !shimLinkOK(filepath.Join(dir, name), exe, self) {
		if err := removeOldEntry(cfd, clipboardCopy); err != nil {
			return err
		}
		if err := copyShim(cfd, clipboardCopy, self); err != nil {
			return err
		}
		// A relative link works also when the guest root is not "/"
		// (tests).
		target = clipboardCopy
	}
	for _, h := range guestproto.KitClipboardHelpers {
		if err := removeOldEntry(cfd, h); err != nil {
			return err
		}
		if err := unix.Symlinkat(target, cfd, h); err != nil {
			return fmt.Errorf("make the helper %s: %w", h, err)
		}
	}
	return nil
}

// removeOldEntry removes the entry name of the folder fd when it is a
// symbolic link or a regular file. It refuses another type of entry.
func removeOldEntry(fd int, name string) error {
	var st unix.Stat_t
	switch err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if t := st.Mode & unix.S_IFMT; t != unix.S_IFLNK && t != unix.S_IFREG {
			return fmt.Errorf("%s is not a symbolic link or a file", filepath.Join(guestproto.KitClipboardDir, name))
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil {
			return fmt.Errorf("remove the old %s: %w", name, err)
		}
	case !errors.Is(err, unix.ENOENT):
		return fmt.Errorf("examine the old %s: %w", name, err)
	}
	return nil
}

// kitClipboardPath puts guestproto.KitClipboardDir first in the PATH of
// env when the kits of the sandbox have the clipboard setting. It removes
// the folder from the rest of the PATH. An empty PATH becomes the folder
// and the default PATH.
func kitClipboardPath(kc *guestproto.KitConfig, env map[string]string) {
	if kc == nil || !kc.Clipboard {
		return
	}
	p, ok := env["PATH"]
	if !ok || p == "" {
		p = defaultPath
	}
	parts := []string{guestproto.KitClipboardDir}
	for _, d := range strings.Split(p, ":") {
		if d != guestproto.KitClipboardDir {
			parts = append(parts, d)
		}
	}
	env["PATH"] = strings.Join(parts, ":")
}

// clipCmd is one call of a clipboard helper.
type clipCmd struct {
	// op is the operation of the request.
	op string
	// typ is the media type, or "" for text.
	typ string
	// text is the content of a write from the arguments (wl-copy TEXT).
	text []byte
	// hasText tells that the arguments gave the content.
	hasText bool
	// files are the input files of xclip.
	files []string
	// newline adds a newline after text that a read gives (wl-paste
	// with no --no-newline).
	newline bool
	// trim removes one newline at the end of the content of a write
	// (wl-copy --trim-newline, xclip -rmlastnl).
	trim bool
	// help writes the usage.
	help bool
}

// errClipUsage is a usage error of a helper.
type errClipUsage struct{ msg string }

func (e *errClipUsage) Error() string { return e.msg }

func clipUsage(format string, args ...any) error {
	return &errClipUsage{msg: fmt.Sprintf(format, args...)}
}

// parseClipArgs parses the arguments of the helper name. stdinTTY tells
// that the standard input is a terminal (xsel with no mode).
func parseClipArgs(name string, args []string, stdinTTY bool) (clipCmd, error) {
	switch name {
	case "wl-copy":
		return parseWlCopy(args)
	case "wl-paste":
		return parseWlPaste(args)
	case "xclip":
		return parseXclip(args)
	case "xsel":
		return parseXsel(args, stdinTTY)
	case "pbcopy", "clip.exe":
		for _, a := range args {
			if a == "-h" || a == "--help" || a == "/?" {
				return clipCmd{help: true}, nil
			}
		}
		return clipCmd{op: guestproto.KitClipboardWrite}, nil
	case "pbpaste":
		for i := 0; i < len(args); i++ {
			switch a := args[i]; {
			case a == "-h" || a == "--help":
				return clipCmd{help: true}, nil
			case a == "-Prefer" || a == "-prefer":
				// The type preference of macOS. The text is the only
				// type of pbpaste here.
				i++
			default:
				return clipCmd{}, clipUsage("unknown argument %q", clipArg(a, 64))
			}
		}
		return clipCmd{op: guestproto.KitClipboardRead}, nil
	}
	return clipCmd{}, clipUsage("%s is not a clipboard helper", clipArg(name, 64))
}

// optValue returns the value of an option with the long name long or the
// short name short: "--type=V", "--type V", "-t V" or "-tV". ok is false
// when a is not the option.
func optValue(args []string, i *int, short, long string) (string, bool, error) {
	a := args[*i]
	switch {
	case a == long || (short != "" && a == short):
		if *i+1 >= len(args) {
			return "", true, clipUsage("the option %s needs a value", a)
		}
		*i++
		return args[*i], true, nil
	case strings.HasPrefix(a, long+"="):
		return strings.TrimPrefix(a, long+"="), true, nil
	case short != "" && len(a) > len(short) && strings.HasPrefix(a, short) && !strings.HasPrefix(a, "--"):
		return a[len(short):], true, nil
	}
	return "", false, nil
}

func parseWlCopy(args []string) (clipCmd, error) {
	c := clipCmd{op: guestproto.KitClipboardWrite}
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			words = append(words, args[i+1:]...)
			break
		}
		if v, ok, err := optValue(args, &i, "-t", "--type"); ok || err != nil {
			c.typ = v
			if err != nil {
				return c, err
			}
			continue
		}
		if v, ok, err := optValue(args, &i, "-s", "--seat"); ok || err != nil {
			_ = v
			if err != nil {
				return c, err
			}
			continue
		}
		switch a {
		case "-h", "--help":
			return clipCmd{help: true}, nil
		case "-n", "--trim-newline":
			c.trim = true
		case "-c", "--clear":
			c.op = guestproto.KitClipboardClear
		case "-f", "--foreground", "-o", "--paste-once", "-r", "--regular":
			// The clipboard of the host keeps the content. These options
			// change nothing.
		case "-p", "--primary":
			// The sandbox has one clipboard.
		default:
			if strings.HasPrefix(a, "-") && a != "-" {
				return c, clipUsage("unknown option %q", clipArg(a, 64))
			}
			words = append(words, a)
		}
	}
	if c.op == guestproto.KitClipboardClear {
		c.typ = ""
		return c, nil
	}
	if len(words) > 0 {
		c.text, c.hasText = []byte(strings.Join(words, " ")), true
	}
	return c, nil
}

func parseWlPaste(args []string) (clipCmd, error) {
	c := clipCmd{op: guestproto.KitClipboardRead, newline: true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if v, ok, err := optValue(args, &i, "-t", "--type"); ok || err != nil {
			c.typ = v
			if err != nil {
				return c, err
			}
			continue
		}
		if v, ok, err := optValue(args, &i, "-s", "--seat"); ok || err != nil {
			_ = v
			if err != nil {
				return c, err
			}
			continue
		}
		switch a {
		case "-h", "--help":
			return clipCmd{help: true}, nil
		case "-n", "--no-newline":
			c.newline = false
		case "-l", "--list-types":
			c.op = guestproto.KitClipboardTypes
		case "-p", "--primary":
			// The sandbox has one clipboard.
		case "-w", "--watch":
			return c, clipUsage("the option %s does not work in a sandbox", a)
		default:
			return c, clipUsage("unknown argument %q", clipArg(a, 64))
		}
	}
	if c.op == guestproto.KitClipboardTypes {
		c.typ = ""
	}
	return c, nil
}

// xclipOption tells if a is an abbreviation of the xclip option name with
// at least min letters, for example "-sel" for "-selection".
func xclipOption(a, name string, minLen int) bool {
	a = strings.TrimPrefix(a, "-")
	return len(a) >= minLen && strings.HasPrefix(name, a)
}

func parseXclip(args []string) (clipCmd, error) {
	c := clipCmd{op: guestproto.KitClipboardWrite}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			c.files = append(c.files, a)
			continue
		}
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", clipUsage("the option %s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "-h" || xclipOption(a, "help", 1):
			return clipCmd{help: true}, nil
		case xclipOption(a, "in", 1):
			c.op = guestproto.KitClipboardWrite
		case xclipOption(a, "out", 1):
			c.op = guestproto.KitClipboardRead
		case xclipOption(a, "selection", 2):
			// The sandbox has one clipboard, so each selection is the
			// clipboard.
			if _, err := next(); err != nil {
				return c, err
			}
		case xclipOption(a, "target", 1):
			v, err := next()
			if err != nil {
				return c, err
			}
			c.typ = v
		case xclipOption(a, "loops", 1), xclipOption(a, "display", 1):
			if _, err := next(); err != nil {
				return c, err
			}
		case xclipOption(a, "rmlastnl", 1):
			c.trim = true
		case xclipOption(a, "filter", 1), xclipOption(a, "quiet", 1), xclipOption(a, "silent", 2),
			xclipOption(a, "verbose", 1), xclipOption(a, "noutf8", 1), xclipOption(a, "sensitive", 2):
		default:
			return c, clipUsage("unknown option %q", clipArg(a, 64))
		}
	}
	if c.typ == "TARGETS" {
		if c.op != guestproto.KitClipboardRead {
			return c, clipUsage("TARGETS works only with -o")
		}
		c.op, c.typ = guestproto.KitClipboardTypes, ""
	}
	if c.op == guestproto.KitClipboardRead && len(c.files) > 0 {
		return c, clipUsage("-o takes no file")
	}
	return c, nil
}

func parseXsel(args []string, stdinTTY bool) (clipCmd, error) {
	var in, out, clear bool
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--help":
				return clipCmd{help: true}, nil
			case "--input":
				in = true
			case "--output":
				out = true
			case "--clear", "--delete":
				clear = true
			case "--clipboard", "--primary", "--secondary", "--keep", "--exchange", "--nodetach",
				"--append", "--follow", "--verbose", "--trim", "--zeroflush":
			default:
				return clipCmd{}, clipUsage("unknown option %q", clipArg(a, 64))
			}
			continue
		}
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			return clipCmd{}, clipUsage("unknown argument %q", clipArg(a, 64))
		}
		for _, f := range a[1:] {
			switch f {
			case 'h':
				return clipCmd{help: true}, nil
			case 'i':
				in = true
			case 'o':
				out = true
			case 'c', 'd':
				clear = true
			case 'b', 'p', 's', 'k', 'x', 'n', 'a', 'f', 'v':
			default:
				return clipCmd{}, clipUsage("unknown option -%c", f)
			}
		}
	}
	switch {
	case clear:
		return clipCmd{op: guestproto.KitClipboardClear}, nil
	case in && out:
		return clipCmd{}, clipUsage("use --input or --output, not both")
	case in:
		return clipCmd{op: guestproto.KitClipboardWrite}, nil
	case out:
		return clipCmd{op: guestproto.KitClipboardRead}, nil
	case !stdinTTY:
		return clipCmd{op: guestproto.KitClipboardWrite}, nil
	}
	return clipCmd{op: guestproto.KitClipboardRead}, nil
}

// clipArg returns at most n bytes of s, with no control character.
func clipArg(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// clipOptions are the files and the address of a helper. Tests change
// them.
type clipOptions struct {
	name   string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	tty    bool
	addr   string
}

const clipUsageText = `Usage: %[1]s [OPTION]...

%[1]s reads or writes the clipboard of the sandbox. The kits of the
sandbox have clipboard@1, and Sandpit keeps the clipboard on the host.
The options of %[1]s are the common options of the program with this
name. Text is UTF-8 (text/plain). Use the type image/png for an image.
`

// ClipboardHelper runs sandpit-init as the clipboard helper name, one of
// guestproto.KitClipboardHelpers, and returns the exit code: 0 when the
// operation worked, 1 when it failed, and 2 for a usage error.
func ClipboardHelper(name string, args []string) int {
	tty := false
	if _, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS); err == nil {
		tty = true
	}
	return runClipboardHelper(clipOptions{
		name:   name,
		stdin:  os.Stdin,
		stdout: os.Stdout,
		stderr: os.Stderr,
		tty:    tty,
		addr:   net.JoinHostPort("127.0.0.1", strconv.Itoa(int(guestproto.KitClipboardPort))),
	}, args)
}

func runClipboardHelper(o clipOptions, args []string) int {
	c, err := parseClipArgs(o.name, args, o.tty)
	if err != nil {
		fmt.Fprintf(o.stderr, "%s: %s\n", o.name, err)
		return 2
	}
	if c.help {
		fmt.Fprintf(o.stdout, clipUsageText, o.name)
		return 0
	}
	if c.typ != "" {
		if err := guestproto.CheckKitClipboardType(c.typ); err != nil {
			fmt.Fprintf(o.stderr, "%s: %s\n", o.name, sentence(err))
			return 2
		}
	}
	var data []byte
	if c.op == guestproto.KitClipboardWrite {
		if data, err = clipInput(o, c); err != nil {
			fmt.Fprintf(o.stderr, "%s: %s\n", o.name, sentence(err))
			return 1
		}
		if c.trim {
			data = bytes.TrimSuffix(data, []byte("\n"))
		}
	}
	ans, out, err := askClipboard(o.addr, guestproto.KitClipboardRequest{Op: c.op, Type: c.typ, Size: int64(len(data))}, data)
	if err != nil {
		fmt.Fprintf(o.stderr, "%s: %s\n", o.name, sentence(err))
		return 1
	}
	if !ans.OK {
		msg := ans.Error
		if msg == "" {
			msg = "The clipboard operation failed."
		}
		fmt.Fprintf(o.stderr, "%s: %s\n", o.name, msg)
		return 1
	}
	switch c.op {
	case guestproto.KitClipboardTypes:
		for _, t := range ans.Types {
			fmt.Fprintln(o.stdout, t)
		}
	case guestproto.KitClipboardRead:
		if c.newline && strings.HasPrefix(ans.Type, "text/") {
			out = append(out, '\n')
		}
		if _, err := o.stdout.Write(out); err != nil {
			fmt.Fprintf(o.stderr, "%s: %s\n", o.name, sentence(err))
			return 1
		}
	}
	return 0
}

// clipInput returns the content of a write: the text of the arguments,
// the files of xclip, or the standard input. It reads at most
// guestproto.MaxKitClipboardBytes bytes.
func clipInput(o clipOptions, c clipCmd) ([]byte, error) {
	if c.hasText {
		if len(c.text) > guestproto.MaxKitClipboardBytes {
			return nil, fmt.Errorf("the content has more than %d bytes", guestproto.MaxKitClipboardBytes)
		}
		return c.text, nil
	}
	var buf bytes.Buffer
	readAll := func(r io.Reader) error {
		n, err := io.Copy(&buf, io.LimitReader(r, int64(guestproto.MaxKitClipboardBytes+1-buf.Len())))
		if err != nil {
			return err
		}
		if n > 0 && buf.Len() > guestproto.MaxKitClipboardBytes {
			return fmt.Errorf("the content has more than %d bytes", guestproto.MaxKitClipboardBytes)
		}
		return nil
	}
	if len(c.files) == 0 {
		if err := readAll(o.stdin); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	for _, name := range c.files {
		if name == "-" {
			if err := readAll(o.stdin); err != nil {
				return nil, err
			}
			continue
		}
		f, err := os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("cannot open the file %q", clipArg(name, 128))
		}
		err = readAll(f)
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// askClipboard sends the request req with data to the clipboard at addr,
// and returns the answer and its data.
func askClipboard(addr string, req guestproto.KitClipboardRequest, data []byte) (guestproto.KitClipboardAnswer, []byte, error) {
	c, err := net.DialTimeout("tcp", addr, clipboardDialWait)
	if err != nil {
		return guestproto.KitClipboardAnswer{}, nil, errors.New("cannot connect to the clipboard of the sandbox; the kits of the sandbox may not have clipboard@1")
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(clipboardWait))
	if err := guestproto.WriteKitClipboardRequest(c, req, data); err != nil {
		return guestproto.KitClipboardAnswer{}, nil, fmt.Errorf("cannot send the request to the clipboard: %w", err)
	}
	ans, out, err := guestproto.ReadKitClipboardAnswer(c)
	if err != nil {
		return guestproto.KitClipboardAnswer{}, nil, errors.New("the clipboard of the sandbox gave no answer")
	}
	return ans, out, nil
}
