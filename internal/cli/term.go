package cli

import (
	"errors"
	"io"
	"os"

	"golang.org/x/term"
)

// fileTerminal is the real terminal of the process.
type fileTerminal struct {
	in, out *os.File
}

func newFileTerminal(stdin io.Reader, stdout io.Writer) Terminal {
	t := &fileTerminal{}
	if f, ok := stdin.(*os.File); ok {
		t.in = f
	}
	if f, ok := stdout.(*os.File); ok {
		t.out = f
	}
	return t
}

var errNoTerminal = errors.New("stdin is not a terminal")

func (t *fileTerminal) StdinIsTerminal() bool {
	return t.in != nil && term.IsTerminal(int(t.in.Fd()))
}

func (t *fileTerminal) StdoutIsTerminal() bool {
	return t.out != nil && term.IsTerminal(int(t.out.Fd()))
}

func (t *fileTerminal) MakeRaw() (func() error, error) {
	if !t.StdinIsTerminal() {
		return nil, errNoTerminal
	}
	fd := int(t.in.Fd())
	st, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	return func() error { return term.Restore(fd, st) }, nil
}

func (t *fileTerminal) Size() (int, int, error) {
	for _, f := range []*os.File{t.out, t.in} {
		if f != nil && term.IsTerminal(int(f.Fd())) {
			return term.GetSize(int(f.Fd()))
		}
	}
	return 0, 0, errNoTerminal
}

func (t *fileTerminal) ReadPassword() ([]byte, error) {
	if !t.StdinIsTerminal() {
		return nil, errNoTerminal
	}
	return term.ReadPassword(int(t.in.Fd()))
}
