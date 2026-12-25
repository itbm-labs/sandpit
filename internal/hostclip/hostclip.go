// Package hostclip uses the clipboard of this computer: it writes text, and
// it reads an image. It runs the clipboard programs of the system.
package hostclip

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const (
	// MaxImage is the largest image that ReadImage returns.
	MaxImage = 20 << 20
	// programWait limits one clipboard program.
	programWait = 5 * time.Second
)

// ErrNoImage tells that the clipboard has no image.
var ErrNoImage = errors.New("the clipboard has no image")

// pngMagic starts each PNG file.
const pngMagic = "\x89PNG\r\n\x1a\n"

// Clipboard is the clipboard of this computer.
type Clipboard struct {
	// write is the command that takes the text from its standard input.
	write []string
	// types lists the types of the content, or is nil.
	types []string
	// image writes the image to its standard output, and decode gives the
	// PNG file of this output. A nil decode takes the output as it is.
	image  []string
	decode func([]byte) ([]byte, error)
	// run runs a program. Tests replace it.
	run func(ctx context.Context, stdin []byte, max int, argv ...string) ([]byte, error)
}

// The PowerShell programs. The text and the image never are in an argument.
const (
	psWrite = "[Console]::InputEncoding=[Text.Encoding]::UTF8; Set-Clipboard -Value ([Console]::In.ReadToEnd())"
	psImage = "Add-Type -AssemblyName System.Windows.Forms,System.Drawing; " +
		"$i=[Windows.Forms.Clipboard]::GetImage(); " +
		"if ($null -ne $i) { $s=New-Object IO.MemoryStream; $i.Save($s,[Drawing.Imaging.ImageFormat]::Png); " +
		"[Console]::Out.Write([Convert]::ToBase64String($s.ToArray())) }"
)

// Find returns the clipboard of this computer, or nil when no clipboard
// program works: a server with no screen has none. In an SSH session, the
// clipboard of the user is on another computer, so Find returns nil too.
func Find(getenv func(string) string, look func(string) (string, error), goos string) *Clipboard {
	if getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != "" {
		return nil
	}
	has := func(names ...string) bool {
		return !slices.ContainsFunc(names, func(n string) bool { _, err := look(n); return err != nil })
	}
	switch goos {
	case "darwin":
		if has("pbcopy", "osascript") {
			return &Clipboard{
				// pbcopy takes the encoding from the locale. In a terminal
				// with no UTF-8 locale, it would change each character that
				// is not ASCII.
				write:  []string{"/usr/bin/env", "LC_ALL=en_US.UTF-8", "pbcopy"},
				types:  []string{"osascript", "-e", "clipboard info"},
				image:  []string{"osascript", "-e", "the clipboard as «class PNGf»"},
				decode: appleData,
				run:    run,
			}
		}
	case "windows":
		if has("powershell.exe") {
			return &Clipboard{
				write:  []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psWrite},
				image:  []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", psImage},
				decode: func(b []byte) ([]byte, error) { return base64.StdEncoding.DecodeString(string(bytes.TrimSpace(b))) },
				run:    run,
			}
		}
	default:
		if getenv("WAYLAND_DISPLAY") != "" && has("wl-copy", "wl-paste") {
			return &Clipboard{
				write: []string{"wl-copy", "--type", "text/plain;charset=utf-8"},
				types: []string{"wl-paste", "--list-types"},
				image: []string{"wl-paste", "--type", "image/png"},
				run:   run,
			}
		}
		if getenv("DISPLAY") != "" && has("xclip") {
			return &Clipboard{
				write: []string{"xclip", "-selection", "clipboard", "-i"},
				types: []string{"xclip", "-selection", "clipboard", "-t", "TARGETS", "-o"},
				image: []string{"xclip", "-selection", "clipboard", "-t", "image/png", "-o"},
				run:   run,
			}
		}
	}
	return nil
}

// WriteText replaces the content of the clipboard with text.
func (c *Clipboard) WriteText(ctx context.Context, text string) error {
	_, err := c.run(ctx, []byte(text), 0, c.write...)
	return err
}

// ReadImage returns the image of the clipboard as a PNG file. It returns
// ErrNoImage when the clipboard has other content. Call it only when the
// user asks for a paste.
func (c *Clipboard) ReadImage(ctx context.Context) ([]byte, error) {
	if c.types != nil {
		// The list is quick, and it does not read the content.
		list, err := c.run(ctx, nil, 64<<10, c.types...)
		if err != nil || !bytes.Contains(list, []byte("image/png")) && !bytes.Contains(list, []byte("PNGf")) {
			return nil, ErrNoImage
		}
	}
	// The programs of macOS and Windows write text: two characters for each
	// byte of the image, or less.
	data, err := c.run(ctx, nil, 2*MaxImage+64, c.image...)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, ErrNoImage
	}
	if c.decode != nil {
		if data, err = c.decode(data); err != nil {
			return nil, fmt.Errorf("the clipboard program gave no image: %w", err)
		}
	}
	if !bytes.HasPrefix(data, []byte(pngMagic)) {
		return nil, ErrNoImage
	}
	if len(data) > MaxImage {
		return nil, fmt.Errorf("the image of the clipboard is larger than %d MiB", MaxImage>>20)
	}
	return data, nil
}

// appleData reads the output of osascript for data: «data PNGf89504E47...».
func appleData(b []byte) ([]byte, error) {
	s, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "«data PNGf")
	s, end := strings.CutSuffix(s, "»")
	if !ok || !end {
		return nil, errors.New("osascript gave an unknown answer")
	}
	return hex.DecodeString(s)
}

// run runs a clipboard program and returns at most max bytes of its output.
func run(ctx context.Context, stdin []byte, max int, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, programWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// wl-copy and xclip leave a process that keeps the content. It must not
	// keep a pipe of this program open.
	cmd.WaitDelay = time.Second
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if max <= 0 {
		return nil, cmd.Run()
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(out, int64(max)+1))
	if len(data) > max {
		cancel()
		_ = cmd.Wait()
		return nil, errors.New("the content of the clipboard is too large")
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return data, rerr
}
