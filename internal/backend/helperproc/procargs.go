package helperproc

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// maxProcArgs limits the number of arguments that parseProcArgs reads.
const maxProcArgs = 4096

// parseProcArgs reads the arguments of a process from the value of the
// macOS sysctl kern.procargs2: the argument count as a 32-bit integer in
// the byte order of the host (little-endian on all Macs that Sandpit
// supports), the path of the executable, zero bytes, and then the
// arguments, each with a zero byte at the end. The environment follows
// the arguments; parseProcArgs does not read it.
func parseProcArgs(data []byte) ([]string, error) {
	if len(data) < 4 {
		return nil, errors.New("the process arguments are too short")
	}
	argc := binary.LittleEndian.Uint32(data[:4])
	if argc == 0 || argc > maxProcArgs {
		return nil, errors.New("bad number of process arguments")
	}
	rest := data[4:]
	// The path of the executable.
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, errors.New("the process arguments have no executable path")
	}
	rest = rest[i:]
	// The zero bytes after the path.
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	args := make([]string, 0, min(int(argc), 16))
	for range argc {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			return nil, errors.New("the process arguments end too soon")
		}
		args = append(args, string(rest[:i]))
		rest = rest[i+1:]
	}
	return args, nil
}

// matchHelperArgs tells if args are "<program> <subcommand> --config
// <config>".
func matchHelperArgs(args []string, subcommand, config string) bool {
	c, ok := helperArg(args, subcommand)
	return ok && c == config
}

// helperArg returns the config of the arguments "<program> <subcommand>
// --config <config>". It returns false for other arguments.
func helperArg(args []string, subcommand string) (string, bool) {
	if len(args) != 4 || args[1] != subcommand || args[2] != "--config" {
		return "", false
	}
	return args[3], true
}
