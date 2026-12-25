package officialtemplates

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// dockerfile is the part of the Dockerfile of an agent template that the
// daemon uses when it makes the template with no Docker: the pinned
// versions and checksums, the files, and the image config. The Dockerfile
// is the only place that has these values.
type dockerfile struct {
	// args are the default values of the build arguments after FROM.
	args map[string]string
	// labels are the labels of the image.
	labels map[string]string
	// files are the files that COPY adds, in the order of the Dockerfile.
	files []copyFile
	// user, workdir and shell are the last USER, WORKDIR and SHELL.
	user    string
	workdir string
	shell   []string
}

// copyFile is a "COPY --chmod=MODE SOURCE TARGET" instruction.
type copyFile struct {
	// source is the name of the file in the template folder.
	source string
	// target is the absolute path in the image.
	target string
	mode   int64
}

// parseDockerfile reads the Dockerfile of an agent template. It is not a
// parser for each Dockerfile: it accepts only the forms that the agent
// templates use, and it returns an error for each other form, so that no
// change of a Dockerfile gets lost. It does not read the commands of RUN.
// args are values that replace the default values of build arguments after
// FROM, as --build-arg does.
func parseDockerfile(src string, args map[string]string) (*dockerfile, error) {
	d := &dockerfile{args: map[string]string{}, labels: map[string]string{}}
	from := false
	for _, in := range joinLines(src) {
		word, rest, _ := strings.Cut(in, " ")
		rest = strings.TrimSpace(rest)
		if !from && word != "ARG" && word != "FROM" {
			return nil, fmt.Errorf("%s comes before FROM", word)
		}
		var err error
		switch word {
		case "FROM":
			if from || rest != "${BASE_IMAGE}" {
				err = errors.New("the Dockerfile must have one FROM ${BASE_IMAGE}")
			}
			from = true
		case "ARG":
			// An argument before FROM is only for FROM. An argument with no
			// default value comes from the build (TARGETARCH).
			if k, v, ok := strings.Cut(rest, "="); ok && from {
				if a, set := args[k]; set {
					v = a
				}
				err = d.arg(k, v)
			}
		case "RUN":
		case "SHELL":
			d.shell, err = shellForm(rest)
		case "USER":
			d.user, err = plainWord(rest)
		case "WORKDIR":
			d.workdir, err = plainWord(rest)
			if err == nil && !cleanTarget(d.workdir) {
				err = fmt.Errorf("the folder %q is not an absolute path", d.workdir)
			}
		case "LABEL":
			err = d.label(rest)
		case "COPY":
			err = d.copy(rest)
		default:
			err = errors.New("the instruction is not known")
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", word, err)
		}
	}
	if !from {
		return nil, errors.New("no FROM instruction")
	}
	for k := range args {
		if _, ok := d.args[k]; !ok {
			return nil, fmt.Errorf("no ARG %s", k)
		}
	}
	return d, nil
}

// joinLines returns the instructions of a Dockerfile: it removes the
// comments and the empty lines, and joins the continuation lines.
func joinLines(src string) []string {
	var out []string
	cur := ""
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if head, ok := strings.CutSuffix(line, `\`); ok {
			cur += strings.TrimSpace(head) + " "
			continue
		}
		out = append(out, cur+line)
		cur = ""
	}
	if cur != "" {
		out = append(out, strings.TrimSpace(cur))
	}
	return out
}

func (d *dockerfile) arg(k, v string) error {
	if _, dup := d.args[k]; dup {
		return fmt.Errorf("the argument %s occurs two times", k)
	}
	v, err := plainWord(v)
	if err != nil {
		return fmt.Errorf("the argument %s: %w", k, err)
	}
	d.args[k] = v
	return nil
}

// plainWord returns s when it is one word with no quotes and no variables.
func plainWord(s string) (string, error) {
	if s == "" || strings.ContainsAny(s, " \t\r\n'\"\\$`") {
		return "", fmt.Errorf("%q is not one plain word", s)
	}
	return s, nil
}

// shellForm reads the JSON array of SHELL, for example
// ["/bin/bash", "-o", "pipefail", "-c"].
func shellForm(s string) ([]string, error) {
	in, ok := strings.CutPrefix(s, "[")
	in, ok2 := strings.CutSuffix(in, "]")
	if !ok || !ok2 {
		return nil, fmt.Errorf("%q is not an array", s)
	}
	var out []string
	for _, w := range strings.Split(in, ",") {
		v, err := strconv.Unquote(strings.TrimSpace(w))
		if err != nil {
			return nil, fmt.Errorf("%q is not a string", w)
		}
		out = append(out, v)
	}
	return out, nil
}

// label reads the pairs of a LABEL instruction: key="value" or
// key='value'. A value in double quotes must have no escape. It can be one
// build argument, "${NAME}", and it must have no other variable.
func (d *dockerfile) label(s string) error {
	for s != "" {
		k, rest, ok := strings.Cut(s, "=")
		if !ok || rest == "" || strings.ContainsAny(k, " \t'\"$") || k == "" {
			return fmt.Errorf("no pair at %q", s)
		}
		quote := rest[0]
		if quote != '\'' && quote != '"' {
			return fmt.Errorf("the value of %s has no quotes", k)
		}
		v, tail, ok := strings.Cut(rest[1:], string(quote))
		if !ok {
			return fmt.Errorf("the value of %s has no end", k)
		}
		if quote == '"' && strings.ContainsAny(v, "\\$") {
			name, start := strings.CutPrefix(v, "${")
			name, end := strings.CutSuffix(name, "}")
			value, known := d.args[name]
			if !start || !end || !known {
				return fmt.Errorf("the value of %s has an escape or a variable", k)
			}
			v = value
		}
		if tail != "" && !strings.HasPrefix(tail, " ") {
			return fmt.Errorf("text after the value of %s", k)
		}
		if _, dup := d.labels[k]; dup {
			return fmt.Errorf("the label %s occurs two times", k)
		}
		d.labels[k] = v
		s = strings.TrimSpace(tail)
	}
	return nil
}

func (d *dockerfile) copy(s string) error {
	f := strings.Fields(s)
	if len(f) != 3 || !strings.HasPrefix(f[0], "--chmod=") {
		return fmt.Errorf("%q does not have the form --chmod=MODE SOURCE TARGET", s)
	}
	mode, err := strconv.ParseInt(strings.TrimPrefix(f[0], "--chmod="), 8, 32)
	if err != nil || mode&^0o777 != 0 {
		return fmt.Errorf("the mode of %q is not valid", s)
	}
	src, err := plainWord(f[1])
	if err != nil || path.Base(src) != src || src == "." || src == ".." {
		return fmt.Errorf("the source %q is not a file of the template folder", f[1])
	}
	dst, err := plainWord(f[2])
	if err != nil || !cleanTarget(dst) {
		return fmt.Errorf("the target %q is not an absolute path of a file", f[2])
	}
	d.files = append(d.files, copyFile{source: src, target: dst, mode: mode})
	return nil
}

// cleanTarget tells if p is an absolute and clean path that is not the
// root folder.
func cleanTarget(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && p != "/"
}
