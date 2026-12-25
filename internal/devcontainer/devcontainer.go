// Package devcontainer reads a devcontainer.json file
// (https://containers.dev) and tells what Sandpit uses of it. It is a pure
// reader: it runs nothing, makes nothing and connects to nothing. The
// commands sandpit run --devcontainer and sandpit env up use the result.
//
// # What a sandbox gets
//
// The image, or the image that a build of the Dockerfile gives, is the base
// image of the sandbox. The variables, the ports, the mounts in the workspace
// and the lifecycle commands go into the sandbox too. Config.Ignored has each
// other key with the reason, so that the user sees what is missing.
//
// # Trust
//
// The file is in the workspace, and an agent in a sandbox can change it. So
// it has no effect outside the sandbox:
//
//   - initializeCommand is for the host, and Sandpit never runs it.
//   - ${localEnv:NAME} never reads a variable of the host. It gives the
//     default value of the file, else the variable has no value and the file
//     tells so.
//   - A bind mount, the Dockerfile and the build context must be in the
//     workspace, after the symbolic links.
//   - A port gets only the loopback address of the host.
//   - runArgs, privileged, capAdd and securityOpt have no effect.
package devcontainer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/termtext"
)

// Limits of a file.
const (
	// MaxFileSize is the largest devcontainer.json and Dockerfile.
	MaxFileSize = 256 << 10
	// MaxCommands is the largest number of lifecycle command lines.
	MaxCommands = 16
	// MaxCommand is the longest lifecycle command line in bytes.
	MaxCommand = 4 << 10
	maxPorts   = 32
	maxEnv     = 128
	maxText    = 4 << 10
)

// ErrNotFound is the error of Find when the workspace has no file.
var ErrNotFound = errors.New("no devcontainer.json found")

// Config is what Sandpit uses of a devcontainer.json file.
type Config struct {
	// Path is the absolute path of the file.
	Path string `json:"path"`
	// Name is the name of the dev container.
	Name string `json:"name,omitempty"`
	// Image is the image. It is empty for a build.
	Image string `json:"image,omitempty"`
	// Build is the build of a Dockerfile, or nil.
	Build *Build `json:"build,omitempty"`
	// Env are the variables of containerEnv and remoteEnv.
	Env map[string]string `json:"env,omitempty"`
	// User is the remoteUser of the file, when it is not root.
	User string `json:"user,omitempty"`
	// Ports are the published ports.
	Ports []Port `json:"ports,omitempty"`
	// Mounts are the bind mounts in the workspace.
	Mounts []Mount `json:"mounts,omitempty"`
	// Shadows are the volumes in the workspace: folders that are on the disk
	// of the sandbox, relative to the workspace.
	Shadows []string `json:"shadows,omitempty"`
	// Create are the shell lines that run one time after the create:
	// onCreateCommand, updateContentCommand and postCreateCommand.
	Create []Line `json:"create,omitempty"`
	// Start are the shell lines of postStartCommand.
	Start []Line `json:"start,omitempty"`
	// Ignored has each key that has no effect.
	Ignored []Note `json:"ignored,omitempty"`
}

// Build is the build of a Dockerfile.
type Build struct {
	// Dockerfile and Context are absolute host paths in the workspace.
	Dockerfile string `json:"dockerfile"`
	Context    string `json:"context"`
	// Target is the build stage, or "".
	Target string `json:"target,omitempty"`
	// Args are the build arguments.
	Args map[string]string `json:"args,omitempty"`
	// Digest is the SHA-256 digest of the Dockerfile.
	Digest string `json:"digest"`
	// NeedsContext tells that the Dockerfile can read files of the context.
	// Without it, the build needs only the Dockerfile.
	NeedsContext bool `json:"needs_context,omitempty"`
}

// Port is a published port on the loopback address of the host.
type Port struct {
	Host  int `json:"host"`
	Guest int `json:"guest"`
}

// String returns the port in the syntax of sandpit port publish.
func (p Port) String() string { return strconv.Itoa(p.Host) + ":" + strconv.Itoa(p.Guest) }

// Mount is a bind mount of a folder of the workspace.
type Mount struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Line is one lifecycle command, as a line for "sh -c".
type Line struct {
	// Key is the key of the file, for example postCreateCommand.
	Key  string `json:"key"`
	Text string `json:"text"`
}

// Note is a key that has no effect, with the reason.
type Note struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// Digest returns a digest of all that the sandbox gets of the file. A key that
// has no effect is not in it.
func (c *Config) Digest() string {
	used := *c
	used.Ignored = nil
	b, err := json.Marshal(used)
	if err != nil {
		// Strings, numbers and maps with string keys do not fail.
		panic("devcontainer: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ImageKey returns a key of the build: two configurations with the same key
// give the same image, except for a change in the build context.
func (c *Config) ImageKey() string {
	b := *c.Build
	b.Dockerfile, b.Context = "", ""
	d, err := json.Marshal(b)
	if err != nil {
		panic("devcontainer: " + err.Error())
	}
	sum := sha256.Sum256(append([]byte("devcontainer image 1\n"), d...))
	return hex.EncodeToString(sum[:])
}

// CheckPaths returns an error when the build context or the source of a mount
// is not the folder that Load found. An agent in the workspace can put a link
// in the place of one while the command runs, so call it directly before the
// use of the folders.
func (c *Config) CheckPaths() error {
	var paths []string
	if c.Build != nil {
		paths = append(paths, c.Build.Context)
	}
	for _, m := range c.Mounts {
		paths = append(paths, m.Source)
	}
	for _, p := range paths {
		if real, err := realpath.Eval(p); err != nil || real != p {
			return fmt.Errorf("the folder %s of the dev container changed while the command ran", termtext.OneLine(p, 512))
		}
	}
	return nil
}

// ReadDockerfile returns the Dockerfile, when it still has the digest that
// Load found.
func (b *Build) ReadDockerfile() ([]byte, error) {
	data, err := readFile(b.Dockerfile)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != b.Digest {
		return nil, fmt.Errorf("the Dockerfile %s changed while the command ran", termtext.OneLine(b.Dockerfile, 512))
	}
	return data, nil
}

// Lines returns the texts of lines.
func Lines(lines []Line) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, l.Text)
	}
	return out
}

// Find returns the path of the devcontainer.json file of a workspace:
// .devcontainer/devcontainer.json, .devcontainer.json or
// .devcontainer/<folder>/devcontainer.json. More than one file of the last
// form is an error that names them.
func Find(workspace string) (string, error) {
	for _, rel := range []string{filepath.Join(".devcontainer", "devcontainer.json"), ".devcontainer.json"} {
		p := filepath.Join(workspace, rel)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	dir := filepath.Join(workspace, ".devcontainer")
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	var found []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name(), "devcontainer.json")
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("%w in %s", ErrNotFound, workspace)
	case 1:
		return found[0], nil
	}
	names := make([]string, 0, len(found))
	for _, p := range found[:min(len(found), 8)] {
		rel, _ := filepath.Rel(workspace, p)
		names = append(names, fmt.Sprintf("%q", rel))
	}
	return "", fmt.Errorf("the workspace has %d devcontainer.json files: %s; give the path of one of them", len(found), strings.Join(names, ", "))
}

// Load reads the file at path for the workspace folder workspace. guest is the
// path of the workspace in the sandbox.
func Load(file, workspace, guest string) (*Config, error) {
	file, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	r := &reader{c: &Config{Path: file, Env: map[string]string{}}, workspace: workspace, guest: guest}
	real, err := r.inWorkspace("the file", file)
	if err != nil {
		return nil, err
	}
	data, err := readFile(real)
	if err != nil {
		return nil, err
	}
	if err := r.read(data); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return r.c, nil
}

// readFile reads a small regular file. An agent can make a named pipe in the
// workspace, and the open of a pipe waits, so the check comes first.
func readFile(p string) ([]byte, error) {
	if fi, err := os.Stat(p); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileSize {
		return nil, fmt.Errorf("%s is larger than %d KiB", p, MaxFileSize>>10)
	}
	return b, nil
}

// reader reads one file.
type reader struct {
	c                *Config
	workspace, guest string
	// legacy holds the keys dockerFile and context of the old format.
	legacy build
	build  *build
	env    []field
	remote []field
}

// build is the build key.
type build struct {
	Dockerfile string            `json:"dockerfile"`
	Context    string            `json:"context"`
	Target     string            `json:"target"`
	Args       map[string]string `json:"args"`
}

func (r *reader) ignore(key, format string, args ...any) {
	r.c.Ignored = append(r.c.Ignored, Note{Key: key, Reason: fmt.Sprintf(format, args...)})
}

// ignored has the reason for each known key that has no effect.
var ignored = map[string]string{
	"initializeCommand":           "it is a command for the host, and Sandpit runs no command of the file on the host",
	"runArgs":                     "a sandbox is not a container of the host, so it has no arguments of docker run",
	"privileged":                  "a sandbox does not give a program more rights on the host",
	"capAdd":                      "a sandbox does not give a program more rights on the host",
	"securityOpt":                 "a sandbox does not give a program more rights on the host",
	"init":                        "a sandbox always has an init process",
	"workspaceMount":              "the workspace has the same path in the sandbox as on the host",
	"workspaceFolder":             "the workspace has the same path in the sandbox as on the host",
	"customizations":              "it has the settings of an editor",
	"settings":                    "it has the settings of an editor",
	"extensions":                  "it has the settings of an editor",
	"devPort":                     "it has the settings of an editor",
	"portsAttributes":             "it has the settings of an editor",
	"otherPortsAttributes":        "it has the settings of an editor",
	"postAttachCommand":           "a sandbox runs no command at an attach",
	"waitFor":                     "Sandpit always waits for all the commands",
	"userEnvProbe":                "the agent gets the variables of the sandbox",
	"overrideCommand":             "the agent is the command of the sandbox",
	"shutdownAction":              "sandpit stop stops the sandbox",
	"updateRemoteUserUID":         "the user of the sandbox always has your user ID",
	"overrideFeatureInstallOrder": "there are no features to install",
	"hostRequirements":            "give the limits of the sandbox with --cpus, --memory and --disk, or with resources in sandpit.yaml",
	"secrets":                     "set a secret with sandpit secret set, so that the sandbox does not get its value",
}

// quiet are keys that need no note.
var quiet = []string{"$schema", "name"}

func (r *reader) read(data []byte) error {
	fields, err := topObject(data)
	if err != nil {
		return err
	}
	for _, f := range fields {
		if f.key == "dockerComposeFile" {
			return errors.New("the dev container uses Docker Compose (dockerComposeFile), and a sandbox has one image. " +
				"Use the base template docker (--template docker), and run docker compose in the sandbox")
		}
	}
	var user, containerUser string
	for _, f := range fields {
		if err := r.field(f, &user, &containerUser); err != nil {
			return fmt.Errorf("%s: %w", f.key, err)
		}
	}
	if err := r.image(); err != nil {
		return err
	}
	if user == "" {
		user = containerUser
	}
	if err := r.user(user); err != nil {
		return err
	}
	if err := r.variables(); err != nil {
		return err
	}
	if n := len(r.c.Create) + len(r.c.Start); n > MaxCommands {
		return fmt.Errorf("the file has %d lifecycle commands; the limit is %d", n, MaxCommands)
	}
	if len(r.c.Ports) > maxPorts {
		return fmt.Errorf("the file has %d ports; the limit is %d", len(r.c.Ports), maxPorts)
	}
	return nil
}

// field reads one key.
func (r *reader) field(f field, user, containerUser *string) error {
	if string(f.raw) == "null" {
		return nil
	}
	switch f.key {
	case "name":
		return r.text(f.raw, &r.c.Name)
	case "image":
		return r.text(f.raw, &r.c.Image)
	case "dockerFile":
		return r.text(f.raw, &r.legacy.Dockerfile)
	case "context":
		return r.text(f.raw, &r.legacy.Context)
	case "build":
		return r.readBuild(f.raw)
	case "features":
		return r.features(f.raw)
	case "containerEnv":
		var err error
		r.env, err = object(f.raw)
		return err
	case "remoteEnv":
		var err error
		r.remote, err = object(f.raw)
		return err
	case "remoteUser":
		return r.text(f.raw, user)
	case "containerUser":
		return r.text(f.raw, containerUser)
	case "forwardPorts", "appPort":
		return r.ports(f.key, f.raw)
	case "mounts":
		return r.mounts(f.raw)
	case "onCreateCommand", "updateContentCommand", "postCreateCommand", "postStartCommand":
		return r.command(f.key, f.raw)
	}
	switch why, ok := ignored[f.key]; {
	case ok:
		r.ignore(f.key, "%s", why)
	case !slices.Contains(quiet, f.key):
		r.ignore(termtext.OneLine(f.key, 64), "Sandpit does not know this key")
	}
	return nil
}

// text reads a string and replaces its variables.
func (r *reader) text(raw json.RawMessage, dst *string) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return errors.New("must be a string")
	}
	s, missing := r.expand(s)
	if missing != "" {
		return fmt.Errorf("the value needs %s, and Sandpit does not read the variables of the host", missing)
	}
	*dst = s
	return checkText(s)
}

func checkText(s string) error {
	switch {
	case len(s) > maxText:
		return fmt.Errorf("the value has %d bytes; the limit is %d", len(s), maxText)
	case strings.ContainsFunc(s, func(c rune) bool { return c < ' ' && c != '\t' || c == 0x7f }):
		return errors.New("the value has a control character")
	}
	return nil
}

var varRe = regexp.MustCompile(`\$\{(localEnv|env|containerEnv|localWorkspaceFolder|containerWorkspaceFolder|localWorkspaceFolderBasename|containerWorkspaceFolderBasename|devcontainerId)(?::([^}:]*))?(?::([^}]*))?\}`)

// expand replaces the variables of the reference in s. missing names the
// first variable with no value: a variable of the host with no default. All
// other text with "${" stays, because it can be for the shell.
func (r *reader) expand(s string) (out, missing string) {
	out = varRe.ReplaceAllStringFunc(s, func(ref string) string {
		m := varRe.FindStringSubmatch(ref)
		switch m[1] {
		case "localWorkspaceFolder":
			return r.workspace
		case "containerWorkspaceFolder":
			return r.guest
		case "localWorkspaceFolderBasename":
			return filepath.Base(r.workspace)
		case "containerWorkspaceFolderBasename":
			return path.Base(r.guest)
		case "devcontainerId":
			sum := sha256.Sum256([]byte(r.workspace + "\n" + r.c.Path))
			return hex.EncodeToString(sum[:8])
		case "containerEnv":
			if v, ok := r.c.Env[m[2]]; ok {
				return v
			}
		}
		if strings.Count(ref, ":") > 1 {
			return m[3]
		}
		if missing == "" {
			missing = "the variable " + termtext.OneLine(m[2], 64)
		}
		return ""
	})
	return out, missing
}

func (r *reader) readBuild(raw json.RawMessage) error {
	fields, err := object(raw)
	if err != nil {
		return err
	}
	b := &build{}
	for _, f := range fields {
		switch f.key {
		case "dockerfile", "dockerFile":
			err = r.text(f.raw, &b.Dockerfile)
		case "context":
			err = r.text(f.raw, &b.Context)
		case "target":
			err = r.text(f.raw, &b.Target)
		case "args":
			var args []field
			if args, err = object(f.raw); err != nil {
				break
			}
			b.Args = map[string]string{}
			for _, a := range args {
				var v string
				if err := r.text(a.raw, &v); err != nil {
					return fmt.Errorf("args.%s: %w", termtext.OneLine(a.key, 64), err)
				}
				if !envNameRe.MatchString(a.key) {
					return fmt.Errorf("args: %q is not the name of a build argument", termtext.OneLine(a.key, 64))
				}
				b.Args[a.key] = v
			}
		case "cacheFrom":
			r.ignore("build.cacheFrom", "Sandpit keeps the image of the build")
		default:
			r.ignore("build."+termtext.OneLine(f.key, 64), "Sandpit does not use this option of the build")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.key, err)
		}
	}
	r.build = b
	return nil
}

// contextRe finds the instructions that can read the build context.
var contextRe = regexp.MustCompile(`(?im)^\s*(?:onbuild\s+)?(?:copy|add)\s|--mount`)

// image checks the image and the build.
func (r *reader) image() error {
	b := r.build
	if b == nil && r.legacy.Dockerfile != "" {
		b = &r.legacy
	}
	switch {
	case b != nil && b.Dockerfile != "":
		// As in the reference, the build wins over an image.
		if r.c.Image != "" {
			r.ignore("image", "the file has a Dockerfile too")
			r.c.Image = ""
		}
	case r.c.Image == "":
		return errors.New("the file has no image and no Dockerfile")
	default:
		return nil
	}
	dir := filepath.Dir(r.c.Path)
	df, err := r.inWorkspace("the Dockerfile", join(dir, b.Dockerfile))
	if err != nil {
		return err
	}
	ctx, err := r.inWorkspace("the build context", join(dir, defaultString(b.Context, ".")))
	if err != nil {
		return err
	}
	if fi, err := os.Stat(ctx); err != nil || !fi.IsDir() {
		return fmt.Errorf("the build context %q is not a folder", b.Context)
	}
	data, err := readFile(df)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	r.c.Build = &Build{Dockerfile: df, Context: ctx, Target: b.Target, Args: b.Args, Digest: hex.EncodeToString(sum[:]), NeedsContext: contextRe.Match(data)}
	if len(r.c.Build.Args) == 0 {
		r.c.Build.Args = nil
	}
	return nil
}

// join returns the path p of the file in the folder dir.
func join(dir, p string) string {
	p = filepath.FromSlash(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

func defaultString(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// inWorkspace returns the real path of p, and refuses a path that is not in
// the workspace.
func (r *reader) inWorkspace(what, p string) (string, error) {
	real, err := realpath.Eval(p)
	if err != nil {
		return "", fmt.Errorf("%s %q does not exist", what, termtext.OneLine(p, 512))
	}
	ws, err := realpath.Eval(r.workspace)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(ws, real); err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s %q is outside the workspace", what, termtext.OneLine(p, 512))
	}
	return real, nil
}

var userRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// user sets the user whose files and groups the agent user gets.
func (r *reader) user(name string) error {
	switch {
	case name == "", name == "agent":
	case name == "root", name == "0":
		r.ignore("remoteUser", "the agent runs as the user agent, not as root")
	case strings.Trim(name, "0123456789") == "":
		r.ignore("remoteUser", "Sandpit needs the name of the user, not the user ID")
	case !userRe.MatchString(name):
		return fmt.Errorf("remoteUser: %q is not the name of a user", termtext.OneLine(name, 64))
	default:
		r.c.User = name
	}
	return nil
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// variables sets the variables of containerEnv, and then of remoteEnv, which
// can use them.
func (r *reader) variables() error {
	for _, list := range []struct {
		key    string
		fields []field
	}{{"containerEnv", r.env}, {"remoteEnv", r.remote}} {
		for _, f := range list.fields {
			key := list.key + "." + termtext.OneLine(f.key, 128)
			if !envNameRe.MatchString(f.key) {
				return fmt.Errorf("%s: the name of the variable is not valid", key)
			}
			if string(f.raw) == "null" {
				// remoteEnv removes a variable with null.
				delete(r.c.Env, f.key)
				continue
			}
			var s string
			if err := json.Unmarshal(f.raw, &s); err != nil {
				return fmt.Errorf("%s: must be a string", key)
			}
			v, missing := r.expand(s)
			if missing != "" {
				r.ignore(key, "it needs %s, and Sandpit does not read the variables of the host or of the image; give the value with --env, or set a secret", missing)
				continue
			}
			if err := checkText(v); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			r.c.Env[f.key] = v
		}
	}
	if len(r.c.Env) > maxEnv {
		return fmt.Errorf("the file has %d variables; the limit is %d", len(r.c.Env), maxEnv)
	}
	return nil
}

// features notes each feature. Sandpit does not install features yet.
func (r *reader) features(raw json.RawMessage) error {
	fields, err := object(raw)
	if err != nil {
		return err
	}
	for _, f := range fields {
		r.ignore("features."+termtext.OneLine(f.key, 256), "Sandpit does not install features; add the tools to the Dockerfile, or install them in postCreateCommand")
	}
	return nil
}

// ports reads forwardPorts and appPort.
func (r *reader) ports(key string, raw json.RawMessage) error {
	list := []json.RawMessage{raw}
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &list); err != nil {
			return err
		}
	}
	for _, item := range list {
		var s string
		if json.Unmarshal(item, &s) != nil {
			s = string(item)
		}
		host, guest, two := strings.Cut(s, ":")
		if !two {
			guest = host
		}
		h, err1 := strconv.Atoi(host)
		g, err2 := strconv.Atoi(guest)
		switch {
		case two && err1 != nil && err2 == nil && key == "forwardPorts":
			r.ignore(key, "%q is a port of another container", termtext.OneLine(s, 128))
			continue
		case err1 != nil || err2 != nil || h < 1 || h > 65535 || g < 1 || g > 65535:
			return fmt.Errorf("%q is not a port", termtext.OneLine(s, 64))
		}
		p := Port{Host: h, Guest: g}
		if !slices.ContainsFunc(r.c.Ports, func(o Port) bool { return o.Host == h }) {
			r.c.Ports = append(r.c.Ports, p)
		}
	}
	return nil
}

// mounts reads the mounts. A mount that is not safe has no effect.
func (r *reader) mounts(raw json.RawMessage) error {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return errors.New("must be a list")
	}
	for i, item := range list {
		m := map[string]string{}
		var s string
		if json.Unmarshal(item, &s) == nil {
			for part := range strings.SplitSeq(s, ",") {
				k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
				m[k] = v
			}
		} else {
			fields, err := object(item)
			if err != nil {
				return fmt.Errorf("item %d: must be a string or an object", i+1)
			}
			for _, f := range fields {
				var v any
				_ = json.Unmarshal(f.raw, &v)
				m[f.key] = fmt.Sprint(v)
			}
		}
		if err := r.mount(m); err != nil {
			return fmt.Errorf("item %d: %w", i+1, err)
		}
	}
	return nil
}

func first(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if m[k] != "" {
			return m[k]
		}
	}
	return ""
}

func (r *reader) mount(m map[string]string) error {
	src, missing := r.expand(first(m, "source", "src"))
	dst, missing2 := r.expand(first(m, "target", "destination", "dst"))
	key := "mounts " + termtext.OneLine(first(m, "target", "destination", "dst"), 256)
	if missing+missing2 != "" {
		r.ignore(key, "it needs %s, and Sandpit does not read the variables of the host. To share a folder, use --mount SRC:DST", first(map[string]string{"a": missing, "b": missing2}, "a", "b"))
		return nil
	}
	if err := errors.Join(checkText(src), checkText(dst)); err != nil {
		return err
	}
	if !path.IsAbs(dst) {
		return fmt.Errorf("the target %q is not an absolute path", termtext.OneLine(dst, 256))
	}
	dst = path.Clean(dst)
	_, ro := m["readonly"]
	if v := first(m, "readonly", "ro"); v == "false" || v == "0" {
		ro = false
	}
	rel, inside := strings.CutPrefix(dst, strings.TrimSuffix(r.guest, "/")+"/")
	switch typ := defaultString(m["type"], "volume"); {
	case strings.HasSuffix(src, "docker.sock"), strings.HasSuffix(dst, "docker.sock"):
		r.ignore(key, "a sandbox never gets the Docker Engine of the host; the base template docker has a Docker Engine in the sandbox")
	case typ == "bind":
		real, err := r.inWorkspace("the source", src)
		if err != nil {
			r.ignore(key, "%s. To share a folder, use --mount SRC:DST", err.Error())
			return nil
		}
		r.c.Mounts = append(r.c.Mounts, Mount{Source: real, Target: dst, ReadOnly: ro})
	case typ == "volume" && inside:
		r.c.Shadows = append(r.c.Shadows, rel)
	case typ == "volume":
		r.ignore(key, "the disk of the sandbox keeps the folder, so it needs no volume")
	default:
		r.ignore(key, "a sandbox has no mounts of the type %s", termtext.OneLine(typ, 32))
	}
	return nil
}

// command reads a lifecycle command: a line for the shell, a program with its
// arguments, or an object of commands. The reference runs the commands of an
// object at the same time. Here they run one after the other, in the order of
// the file.
func (r *reader) command(key string, raw json.RawMessage) error {
	var lines []string
	add := func(raw json.RawMessage) error {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			lines = append(lines, s)
			return nil
		}
		var words []string
		if err := json.Unmarshal(raw, &words); err != nil {
			return errors.New("must be a string, a list of strings or an object of these")
		}
		for i, w := range words {
			words[i] = termtext.ShellWord(w)
		}
		lines = append(lines, strings.Join(words, " "))
		return nil
	}
	if raw[0] == '{' {
		fields, err := object(raw)
		if err != nil {
			return err
		}
		for _, f := range fields {
			if err := add(f.raw); err != nil {
				return fmt.Errorf("%s: %w", termtext.OneLine(f.key, 64), err)
			}
		}
	} else if err := add(raw); err != nil {
		return err
	}
	for _, s := range lines {
		s, missing := r.expand(s)
		switch {
		case strings.TrimSpace(s) == "":
			continue
		case missing != "":
			return fmt.Errorf("the command needs %s, and Sandpit does not read the variables of the host", missing)
		case len(s) > MaxCommand:
			return fmt.Errorf("the command has %d bytes; the limit is %d", len(s), MaxCommand)
		case strings.ContainsRune(s, 0):
			return errors.New("the command has a NUL character")
		}
		l := Line{Key: key, Text: s}
		if key == "postStartCommand" {
			r.c.Start = append(r.c.Start, l)
			continue
		}
		r.c.Create = append(r.c.Create, l)
	}
	// The order of the commands is the one of the reference, not the one of
	// the file.
	order := []string{"onCreateCommand", "updateContentCommand", "postCreateCommand"}
	slices.SortStableFunc(r.c.Create, func(a, b Line) int { return slices.Index(order, a.Key) - slices.Index(order, b.Key) })
	return nil
}
