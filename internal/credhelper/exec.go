package credhelper

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// ExecName is the name of the helper that is a part of the daemon. Its keys
// are the names of the commands of the setting credential_helpers.commands,
// for example gh for [/usr/bin/gh, auth, token]. The output of the command
// is the value. A client of the API selects a command by its key, and only
// the settings file has the command, so no client can give the daemon a
// program to run. The daemon never runs a program with the name
// sandpit-credential-exec.
//
// The limits of a helper apply: the time, the size of the output, the
// variables and the number of processes. The exit codes of the protocol do
// not apply, because the command does not know them.
const ExecName = "exec"

// execPath is the Path of the helper ExecName in a list.
const execPath = "credential_helpers.commands"

// command returns the program and the arguments of the command with the key,
// after a check of the program.
func (r *Runner) command(c Config, key string) ([]string, error) {
	fail := func(class error) *Error {
		return &Error{Helper: ExecName, Verb: VerbGet, Code: -1, Err: class}
	}
	argv := c.Commands[key]
	if len(argv) == 0 {
		e := fail(ErrNotFound)
		e.Hint = "The settings file has no command with this key. Add it on the computer of the daemon: sandpit settings set credential_helpers.commands.KEY PROGRAM ARGUMENT..."
		return nil, e
	}
	if problem := r.checkCommand(argv[0]); problem != "" {
		e := fail(ErrUnsafe)
		e.Detail = problem
		e.Hint = "Correct the program of the command in credential_helpers.commands. " + cleanText(problem, 400)
		return nil, e
	}
	return slices.Clone(argv), nil
}

// execGet runs the command with the key.
func (r *Runner) execGet(ctx context.Context, c Config, key string) (Value, error) {
	argv, err := r.command(c, key)
	if err != nil {
		return Value{}, err
	}
	res, err := r.runArgs(ctx, c, ExecName, VerbGet, argv, nil, c.timeout())
	if err != nil {
		return Value{}, err
	}
	defer res.wipe()
	// The end of a line is not a part of the value.
	value := bytes.TrimRight(res.stdout, "\r\n")
	bad := func(class error, reason string) (Value, error) {
		e := &Error{Helper: ExecName, Verb: VerbGet, Code: res.code, Err: class, Reason: reason}
		e.Stderr = cleanStderr(res.stderr, value)
		e.Hint = "Run the command by hand as the user of the daemon to find the problem. The daemon log has the start of its error output."
		return Value{}, e
	}
	switch {
	case res.overflow:
		return bad(ErrBadOutput, fmt.Sprintf("the output is larger than %d bytes", MaxOutput))
	case res.code != 0:
		return bad(ErrFailed, "")
	case len(value) == 0:
		return bad(ErrBadOutput, "the command printed nothing")
	case len(value) > MaxValueSize:
		return bad(ErrBadOutput, fmt.Sprintf("the value is larger than %d bytes", MaxValueSize))
	case !utf8.Valid(value):
		return bad(ErrBadOutput, "the output is not valid UTF-8")
	}
	return Value{Data: bytes.Clone(value)}, nil
}

// checkCommand checks the program of a command and returns the problem, or
// "". It has the rule of a helper program for the file. It does not check
// the folder: the settings name the program with its full path, and a
// folder such as /opt/homebrew/bin belongs to a group.
func (r *Runner) checkCommand(p string) string {
	if !filepath.IsAbs(p) {
		return fmt.Sprintf("%s is not an absolute path", p)
	}
	real, err := realpath.Eval(p)
	if err != nil {
		return fmt.Sprintf("cannot find %s: %v", p, pathErr(err))
	}
	return r.owner.check(real, false)
}

// execKeys returns the keys of the commands, with the name of each program.
func execKeys(c Config) []Key {
	out := make([]Key, 0, len(c.Commands))
	for _, k := range slices.Sorted(maps.Keys(c.Commands)) {
		if argv := c.Commands[k]; ValidKey(k) && len(argv) > 0 {
			out = append(out, Key{Key: k, Description: cleanText(filepath.Base(argv[0]), MaxDescription)})
		}
	}
	return out
}
