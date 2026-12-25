package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the options --env and --env-file of run, create and exec.
// They work as in docker run: -e K=V gives a value, -e K takes the value of
// this computer, and an env file has one K=V or K in each line. A value of
// -e wins over a value of a file, and a later one wins over an earlier one.
//
// A value that the CLI takes from the environment or from a file is easy to
// give by mistake, so checkCopiedEnv refuses the variables of the
// credentials. The value of such a variable stays on the host: the sandbox
// gets a placeholder.

// envOptions are the values of --env and --env-file.
type envOptions struct {
	vars  []string
	files []string
}

// register adds the options to fs. what tells which program gets the
// variables.
func (o *envOptions) register(fs *pflag.FlagSet, what string) {
	fs.StringArrayVarP(&o.vars, "env", "e", nil, "environment variable for "+what+": K=V, or K to take the value of this computer (repeatable)")
	fs.StringArrayVar(&o.files, "env-file", nil, "read environment variables from a file with one K=V or K in each line (repeatable; -e wins)")
}

// envSet is the result of the options --env and --env-file.
type envSet struct {
	values map[string]string
	// copied tells for each variable of a file or of the environment of
	// this computer where its value comes from, for the errors.
	copied map[string]string
}

// request returns the variables for an API request, or nil when there are
// none.
func (s envSet) request() *map[string]string {
	if len(s.values) == 0 {
		return nil
	}
	return &s.values
}

// readEnv reads the options. No error and no warning shows a value.
func (a *app) readEnv(cmd *cobra.Command, o envOptions) (envSet, error) {
	out := envSet{values: map[string]string{}, copied: map[string]string{}}
	for _, f := range o.files {
		p, err := a.absPath(f)
		if err != nil {
			return out, err
		}
		data, err := readEnvFile(p)
		if err != nil {
			return out, &sandpitError{msg: fmt.Sprintf("cannot read the env file %s: %v", p, err)}
		}
		entries, err := parseEnvLines(data)
		if err != nil {
			return out, &sandpitError{msg: fmt.Sprintf("the env file %s: %v", p, err),
				hint: "Write one variable in each line, as K=V. A line that starts with # is a comment."}
		}
		for _, e := range entries {
			from := fmt.Sprintf("line %d of %s", e.line, f)
			if !e.set {
				v, ok := a.d.LookupEnv(e.name)
				if !ok {
					// As docker does, with a warning: the user sees which
					// variable the sandbox does not get.
					a.warnf("%s: the variable %s is not set on this computer, so the sandbox does not get it", from, e.name)
					continue
				}
				e.value = v
			} else if inQuotes(e.value) {
				a.warnf("%s: the value of %s has quotes. They are a part of the value", from, e.name)
			}
			out.values[e.name], out.copied[e.name] = e.value, from
		}
	}
	for _, kv := range o.vars {
		k, v, ok := strings.Cut(kv, "=")
		if !validEnvKey(k) {
			return out, usagef(cmd, "bad --env %q: use K=V, or K to take the value of this computer", k)
		}
		if ok {
			out.values[k] = v
			delete(out.copied, k)
			continue
		}
		if v, ok = a.d.LookupEnv(k); !ok {
			a.warnf("-e %s: the variable is not set on this computer, so the sandbox does not get it", k)
			continue
		}
		out.values[k], out.copied[k] = v, "the environment of this computer"
	}
	return out, nil
}

// validEnvKey tells if k can be the name of a variable. The daemon has
// more rules.
func validEnvKey(k string) bool {
	return k != "" && !strings.ContainsFunc(k, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '=' })
}

// inQuotes tells if v has quotes at its two ends.
func inQuotes(v string) bool {
	return len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0]
}

// readEnvFile reads an env file. The file can be a pipe, for example the
// one of a process substitution of a shell.
func readEnvFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, pathErr(err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxEnvFile+1))
	if err != nil {
		return nil, pathErr(err)
	}
	if len(data) > maxEnvFile {
		return nil, fmt.Errorf("the file is larger than %s", humanSize(maxEnvFile))
	}
	return data, nil
}

// pathErr returns the cause of a file error: the caller names the path.
func pathErr(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// envEntry is one line of an env file.
type envEntry struct {
	line  int
	name  string
	value string
	// set is false for a line with only a name.
	set bool
}

// parseEnvLines parses an env file in the format of docker run --env-file. A
// .env file of secret import has another format: see parseEnvFile. There is
// one K=V or K in each line. Spaces at the start of a line, empty lines and
// lines that start with "#" have no meaning. The value is the rest of the
// line as it is, with quotes and with spaces at the end. No error has a
// part of a value.
func parseEnvLines(data []byte) ([]envEntry, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, errors.New("the file is not UTF-8 text")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("the file has a NUL byte")
	}
	var out []envEntry
	n := 0
	for l := range strings.Lines(string(data)) {
		n++
		l = strings.TrimLeft(strings.TrimSuffix(strings.TrimSuffix(l, "\n"), "\r"), " \t")
		if l == "" || l[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		switch {
		case k == "":
			return nil, fmt.Errorf("line %d has no variable name", n)
		case strings.HasPrefix(k, "export ") && ok:
			return nil, fmt.Errorf("line %d starts with export: remove that word", n)
		case !validEnvKey(k):
			// With no "=", the line can be a part of a value.
			return nil, fmt.Errorf("the variable name in line %d has a space or a control character", n)
		}
		out = append(out, envEntry{line: n, name: k, value: v, set: ok})
	}
	return out, nil
}

// checkCopiedEnv refuses a variable of s that holds a credential on the
// host: a guest variable of a credential service, or of a custom secret of
// the global scope or of the sandbox name ("" for a sandbox with no name
// yet). sandpit env up has the same rule for the env key of a file.
func (a *app) checkCopiedEnv(ctx context.Context, c *client.Client, s envSet, name string) error {
	if len(s.copied) == 0 {
		return nil
	}
	services, err := c.ListServices(ctx)
	if err != nil {
		return err
	}
	list, err := c.ListSecrets(ctx)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(s.copied))
	for k := range s.copied {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		i := slices.IndexFunc(services, func(svc api.Service) bool { return slices.Contains(svc.Env, k) })
		if i >= 0 {
			svc := clean(services[i].Name)
			return &sandpitError{msg: fmt.Sprintf("%s (from %s) is a variable of the credential service %s, so the sandbox must not get its value", k, s.copied[k], svc),
				hint: fmt.Sprintf("Leave the variable out, and keep the value on the host: sandpit secret set %s. The sandbox then gets a placeholder, and the gateway adds the value to the requests.", svc)}
		}
		i = slices.IndexFunc(list, func(sec api.Secret) bool {
			return sec.Kind == api.SecretKindCustom && (sec.Scope == "global" || name != "" && sec.Scope == name) && slices.Contains(strs(sec.Env), k)
		})
		if i >= 0 {
			return &sandpitError{msg: fmt.Sprintf("%s (from %s) is a variable of the custom secret %s, so the sandbox must not get its value", k, s.copied[k], clean(list[i].Name)),
				hint: "Leave the variable out. The sandbox has a placeholder in this variable, and the gateway adds the value to the requests."}
		}
	}
	return nil
}
