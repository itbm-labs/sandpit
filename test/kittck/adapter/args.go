package main

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The verbs of the adapter. The first group is the adapter contract of the
// Kit Specification conformance suite (docs/spec/conformance.md §2.2 of
// the pinned specification). check-report is a tool of the Sandpit
// scripts: it judges a JSON report of kit-tck runtime.
const (
	verbCapabilities    = "capabilities"
	verbCreate          = "create"
	verbExec            = "exec"
	verbStop            = "stop"
	verbStart           = "start"
	verbRecreate        = "recreate"
	verbRm              = "rm"
	verbVolumePaths     = "volume-paths"
	verbVolumeStorage   = "volume-storage"
	verbVolumeRm        = "volume-rm"
	verbWaitIdle        = "wait-idle"
	verbStatus          = "status"
	verbHostMounts      = "host-mounts"
	verbHostMountRead   = "host-mount-read"
	verbHostMountRm     = "host-mount-rm"
	verbSelection       = "selection"
	verbSelectionPolicy = "selection-policy"
	verbCheckReport     = "check-report"
)

// Limits of the command line. The suite gives short arguments; the limits
// stop a bad caller before the adapter does any work.
const (
	maxTokens     = 4096
	maxTokenBytes = 64 << 10
	maxArgvBytes  = 1 << 20
	maxBudget     = 1 << 20
)

// kv is one NAME=VALUE argument of --arg or --env.
type kv struct {
	Name  string
	Value string
}

// createOpts are the flags of create.
type createOpts struct {
	Name              string
	WorkspaceMode     string
	OpenURLIsolated   bool
	OpenURLBudget     int
	BudgetSet         bool
	ClipboardIsolated string
	DockerAuthConfig  string
	GitIdentityConfig string
	SkillsHostMode    string
	SkillsHostStore   string
	SSHAgent          string
	SSHKnownHosts     string
	Rejects           []string
	Args              []kv
	Env               []kv
}

// invocation is one parsed command line of the adapter.
type invocation struct {
	Verb string
	// ID is the sandbox ID that the adapter printed at create (the
	// sandbox name), the sandbox name of volume-storage and volume-rm,
	// the host folder ID of host-mount-read and host-mount-rm, or the kit
	// reference of host-mounts.
	ID string
	// Kits are the kit operands of create and recreate.
	Kits   []string
	Create createOpts
	// Cwd, Env and Argv are the parts of exec.
	Cwd  string
	Env  []kv
	Argv []string
	// Args are the argument overrides of recreate.
	Args []kv
	// Rejects are the types of selection-policy.
	Rejects []string
	// Path is the guest path of volume-rm, or the relative path of
	// host-mount-read.
	Path string
	// Report and Waivers are the files of check-report.
	Report  string
	Waivers string
}

// usageError is a command line that the adapter does not understand. The
// adapter exits with 1 for it, never with 2: a refusal is an answer of the
// runtime to a request that the adapter understood.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error {
	return &usageError{msg: fmt.Sprintf(format, a...)}
}

// flagKind tells how a flag takes its value.
type flagKind int

const (
	flagValue flagKind = iota
	flagBool
	flagRepeat
)

var createFlags = map[string]flagKind{
	"--name":                flagValue,
	"--workspace-mode":      flagValue,
	"--open-url-isolated":   flagBool,
	"--open-url-budget":     flagValue,
	"--clipboard-isolated":  flagValue,
	"--docker-auth-config":  flagValue,
	"--git-identity-config": flagValue,
	"--reject-capability":   flagRepeat,
	"--skills-host-mode":    flagValue,
	"--skills-host-store":   flagValue,
	"--ssh-agent":           flagValue,
	"--ssh-known-hosts":     flagValue,
	"--arg":                 flagRepeat,
	"--env":                 flagRepeat,
}

var (
	execFlags     = map[string]flagKind{"--cwd": flagValue, "--env": flagRepeat}
	recreateFlags = map[string]flagKind{"--arg": flagRepeat}
	policyFlags   = map[string]flagKind{"--reject-capability": flagRepeat}
	reportFlags   = map[string]flagKind{"--waivers": flagValue}
	noFlags       = map[string]flagKind{}
)

// scanned is the result of scan.
type scanned struct {
	operands []string
	values   map[string][]string
	// rest is the part after "--" when the verb keeps it apart (exec).
	rest    []string
	hasRest bool
}

// scan splits tokens into operands and flags. A flag is "--name VALUE",
// "--name=VALUE" or a boolean "--name". A token after "--" is an operand,
// or goes to rest when keepRest is true. A flag of kind flagValue or
// flagBool can come once.
func scan(tokens []string, flags map[string]flagKind, keepRest bool) (*scanned, error) {
	s := &scanned{values: map[string][]string{}}
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t == "--" {
			if keepRest {
				s.rest, s.hasRest = tokens[i+1:], true
			} else {
				s.operands = append(s.operands, tokens[i+1:]...)
			}
			return s, nil
		}
		if !strings.HasPrefix(t, "-") || t == "-" {
			s.operands = append(s.operands, t)
			continue
		}
		name, value, inline := strings.Cut(t, "=")
		kind, ok := flags[name]
		if !ok {
			return nil, usagef("unknown flag %s", termtext.OneLine(name, 64))
		}
		switch kind {
		case flagBool:
			if inline {
				return nil, usagef("the flag %s takes no value", name)
			}
			value = "true"
		default:
			if !inline {
				if i+1 >= len(tokens) {
					return nil, usagef("the flag %s needs a value", name)
				}
				i++
				value = tokens[i]
			}
		}
		if kind != flagRepeat && len(s.values[name]) > 0 {
			return nil, usagef("give the flag %s at most once", name)
		}
		s.values[name] = append(s.values[name], value)
	}
	return s, nil
}

// one returns the value of a flag that can come once, or "".
func (s *scanned) one(name string) string {
	if v := s.values[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// has tells if the flag is on the command line.
func (s *scanned) has(name string) bool { return len(s.values[name]) > 0 }

// parseArgs parses the command line of the adapter (without the program
// name). It does no input or output: the fuzz test FuzzAdapterArgs calls
// it with any input.
func parseArgs(argv []string) (*invocation, error) {
	if len(argv) == 0 {
		return nil, usagef("give a verb")
	}
	if len(argv) > maxTokens {
		return nil, usagef("too many arguments")
	}
	total := 0
	for i, a := range argv {
		if len(a) > maxTokenBytes {
			return nil, usagef("argument %d is too long", i+1)
		}
		if strings.IndexByte(a, 0) >= 0 {
			return nil, usagef("argument %d has a NUL byte", i+1)
		}
		total += len(a)
	}
	if total > maxArgvBytes {
		return nil, usagef("the arguments are too long")
	}
	inv := &invocation{Verb: argv[0]}
	rest := argv[1:]
	var err error
	switch inv.Verb {
	case verbCapabilities:
		err = parseFixed(inv, rest, 0)
	case verbCreate:
		err = parseCreate(inv, rest)
	case verbExec:
		err = parseExec(inv, rest)
	case verbRecreate:
		err = parseRecreate(inv, rest)
	case verbStop, verbStart, verbRm, verbVolumePaths, verbWaitIdle, verbStatus, verbSelection:
		if err = parseFixed(inv, rest, 1); err == nil {
			err = checkSandboxID(inv.ID)
		}
	case verbVolumeStorage:
		if err = parseFixed(inv, rest, 1); err == nil {
			err = checkSandboxID(inv.ID)
		}
	case verbVolumeRm:
		err = parseVolumeRm(inv, rest)
	case verbHostMounts:
		if err = parseFixed(inv, rest, 1); err == nil {
			err = checkKitOperand(inv.ID)
		}
	case verbHostMountRead:
		err = parseHostMountRead(inv, rest)
	case verbHostMountRm:
		if err = parseFixed(inv, rest, 1); err == nil {
			err = checkMountID(inv.ID)
		}
	case verbSelectionPolicy:
		err = parseSelectionPolicy(inv, rest)
	case verbCheckReport:
		err = parseCheckReport(inv, rest)
	default:
		return nil, usagef("unknown verb %s", termtext.OneLine(inv.Verb, 64))
	}
	if err != nil {
		return nil, err
	}
	return inv, nil
}

// parseFixed parses a verb with n operands (0 or 1) and no flags.
func parseFixed(inv *invocation, rest []string, n int) error {
	s, err := scan(rest, noFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) != n {
		return usagef("%s takes %d operand(s), not %d", inv.Verb, n, len(s.operands))
	}
	if n == 1 {
		inv.ID = s.operands[0]
	}
	return nil
}

func parseCreate(inv *invocation, rest []string) error {
	s, err := scan(rest, createFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) == 0 {
		return usagef("create needs at least one kit")
	}
	for _, k := range s.operands {
		if err := checkKitOperand(k); err != nil {
			return err
		}
	}
	inv.Kits = s.operands
	o := &inv.Create
	o.Name = s.one("--name")
	if s.has("--name") {
		if err := checkSandboxID(o.Name); err != nil {
			return err
		}
	}
	o.WorkspaceMode = s.one("--workspace-mode")
	switch o.WorkspaceMode {
	case "", "internal", "host", "cloned", "none":
	default:
		return usagef("--workspace-mode must be internal, host, cloned or none")
	}
	o.OpenURLIsolated = s.has("--open-url-isolated")
	if s.has("--open-url-budget") {
		n, err := strconv.Atoi(s.one("--open-url-budget"))
		if err != nil || n < 0 || n > maxBudget {
			return usagef("--open-url-budget must be a number from 0 to %d", maxBudget)
		}
		o.OpenURLBudget, o.BudgetSet = n, true
	}
	o.SkillsHostMode = s.one("--skills-host-mode")
	switch o.SkillsHostMode {
	case "", "readonly", "off":
	default:
		return usagef("--skills-host-mode must be readonly or off")
	}
	o.SkillsHostStore = s.one("--skills-host-store")
	switch o.SkillsHostStore {
	case "", "missing", "empty":
	default:
		return usagef("--skills-host-store must be missing or empty")
	}
	paths := []struct {
		flag string
		dst  *string
	}{
		{"--clipboard-isolated", &o.ClipboardIsolated},
		{"--docker-auth-config", &o.DockerAuthConfig},
		{"--ssh-agent", &o.SSHAgent},
		{"--ssh-known-hosts", &o.SSHKnownHosts},
	}
	for _, p := range paths {
		if !s.has(p.flag) {
			continue
		}
		v := s.one(p.flag)
		if err := checkHostPath(p.flag, v); err != nil {
			return err
		}
		*p.dst = path.Clean(v)
	}
	if s.has("--git-identity-config") {
		v := s.one("--git-identity-config")
		if v != "off" {
			if err := checkHostPath("--git-identity-config", v); err != nil {
				return err
			}
			v = path.Clean(v)
		}
		o.GitIdentityConfig = v
	}
	if o.Rejects, err = capabilityTypes(s.values["--reject-capability"]); err != nil {
		return err
	}
	if o.Args, err = pairs("--arg", s.values["--arg"]); err != nil {
		return err
	}
	if o.Env, err = pairs("--env", s.values["--env"]); err != nil {
		return err
	}
	return nil
}

func parseExec(inv *invocation, rest []string) error {
	s, err := scan(rest, execFlags, true)
	if err != nil {
		return err
	}
	if len(s.operands) != 1 {
		return usagef("exec takes one sandbox ID before --")
	}
	inv.ID = s.operands[0]
	if err := checkSandboxID(inv.ID); err != nil {
		return err
	}
	if !s.hasRest || len(s.rest) == 0 {
		return usagef("exec needs -- and a command")
	}
	inv.Argv = s.rest
	if s.has("--cwd") {
		inv.Cwd = s.one("--cwd")
		if !strings.HasPrefix(inv.Cwd, "/") {
			return usagef("--cwd must be an absolute path")
		}
	}
	inv.Env, err = pairs("--env", s.values["--env"])
	return err
}

func parseRecreate(inv *invocation, rest []string) error {
	s, err := scan(rest, recreateFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) == 0 {
		return usagef("recreate needs a sandbox ID")
	}
	inv.ID, inv.Kits = s.operands[0], s.operands[1:]
	if err := checkSandboxID(inv.ID); err != nil {
		return err
	}
	for _, k := range inv.Kits {
		if err := checkKitOperand(k); err != nil {
			return err
		}
	}
	inv.Args, err = pairs("--arg", s.values["--arg"])
	return err
}

func parseVolumeRm(inv *invocation, rest []string) error {
	s, err := scan(rest, noFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) < 1 || len(s.operands) > 2 {
		return usagef("volume-rm takes a sandbox name and an optional guest path")
	}
	inv.ID = s.operands[0]
	if err := checkSandboxID(inv.ID); err != nil {
		return err
	}
	if len(s.operands) == 2 {
		inv.Path = s.operands[1]
		if !strings.HasPrefix(inv.Path, "/") || path.Clean(inv.Path) != inv.Path {
			return usagef("the guest path of volume-rm must be absolute and clean")
		}
	}
	return nil
}

func parseHostMountRead(inv *invocation, rest []string) error {
	s, err := scan(rest, noFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) != 2 {
		return usagef("host-mount-read takes a folder ID and a relative path")
	}
	inv.ID, inv.Path = s.operands[0], s.operands[1]
	if err := checkMountID(inv.ID); err != nil {
		return err
	}
	return checkRelPath(inv.Path)
}

func parseSelectionPolicy(inv *invocation, rest []string) error {
	s, err := scan(rest, policyFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) != 1 {
		return usagef("selection-policy takes one sandbox ID")
	}
	inv.ID = s.operands[0]
	if err := checkSandboxID(inv.ID); err != nil {
		return err
	}
	inv.Rejects, err = capabilityTypes(s.values["--reject-capability"])
	return err
}

func parseCheckReport(inv *invocation, rest []string) error {
	s, err := scan(rest, reportFlags, false)
	if err != nil {
		return err
	}
	if len(s.operands) != 1 {
		return usagef("check-report takes one report file")
	}
	inv.Report, inv.Waivers = s.operands[0], s.one("--waivers")
	if inv.Report == "" || s.has("--waivers") && inv.Waivers == "" {
		return usagef("check-report needs file names")
	}
	return nil
}

// pairs parses NAME=VALUE values. A name is not empty, and comes once.
func pairs(flag string, values []string) ([]kv, error) {
	var out []kv
	seen := map[string]bool{}
	for i, v := range values {
		name, value, ok := strings.Cut(v, "=")
		if !ok || name == "" {
			return nil, usagef("value %d of %s is not NAME=VALUE", i+1, flag)
		}
		if seen[name] {
			return nil, usagef("%s gives %s more than once", flag, termtext.OneLine(name, 64))
		}
		seen[name] = true
		out = append(out, kv{Name: name, Value: value})
	}
	return out, nil
}

// capabilityTypes checks the values of --reject-capability: a capability
// type in the full form (com.docker.sandbox/x@1) or the short form (x@1).
func capabilityTypes(values []string) ([]string, error) {
	var out []string
	for _, v := range values {
		if !validType(v) {
			return nil, usagef("%s is not a capability type", termtext.OneLine(v, 80))
		}
		out = append(out, v)
	}
	return out, nil
}

// validType tells if t looks like a capability type: an optional
// namespace, a name and @ with a version number.
func validType(t string) bool {
	if t == "" || len(t) > 256 {
		return false
	}
	name, version, ok := strings.Cut(t, "@")
	if !ok || name == "" || version == "" || version[0] == '0' {
		return false
	}
	for i := 0; i < len(version); i++ {
		if version[i] < '0' || version[i] > '9' {
			return false
		}
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '/') {
			return false
		}
	}
	return true
}

// checkSandboxID checks a sandbox ID of the suite: the adapter prints the
// sandbox name as the ID, so it follows the rules of a Sandpit sandbox
// name. A name is not a reserved secret scope, and not 12 hex digits,
// which is the form of a Sandpit sandbox ID.
func checkSandboxID(id string) error {
	if len(id) < 2 || len(id) > 63 {
		return usagef("a sandbox ID has 2 to 63 characters")
	}
	for _, part := range strings.Split(id, ".") {
		if part == "" || !isAlnum(part[0]) || !isAlnum(part[len(part)-1]) {
			return usagef("the sandbox ID %s is not valid", termtext.OneLine(id, 64))
		}
		for i := 0; i < len(part); i++ {
			if !isAlnum(part[i]) && part[i] != '-' {
				return usagef("the sandbox ID %s is not valid", termtext.OneLine(id, 64))
			}
		}
	}
	switch strings.ToLower(id) {
	case "default", "global", "system":
		return usagef("the sandbox name %s is reserved", id)
	}
	if len(id) == 12 && strings.Trim(id, "0123456789abcdef") == "" {
		return usagef("the sandbox name %s looks like a sandbox ID of Sandpit", id)
	}
	return nil
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// checkKitOperand checks a kit operand: a kit folder, a descriptor file or
// a kit reference. It must be one line of printable text.
func checkKitOperand(k string) error {
	if k == "" || len(k) > 4096 || !utf8.ValidString(k) || termtext.OneLine(k, 0) != k {
		return usagef("a kit operand is not valid")
	}
	return nil
}

// checkMountID checks a host folder ID of host-mounts.
func checkMountID(id string) error {
	if id == "" || len(id) > 128 {
		return usagef("a host folder ID has 1 to 128 characters")
	}
	for i := 0; i < len(id); i++ {
		if !isAlnum(id[i]) && id[i] != '-' && id[i] != '_' && id[i] != '.' {
			return usagef("the host folder ID %s is not valid", termtext.OneLine(id, 64))
		}
	}
	return nil
}

// checkRelPath checks the relative path of host-mount-read: clean, with no
// step up out of the folder.
func checkRelPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return usagef("the path must be relative and clean, in the folder")
	}
	return nil
}

// checkHostPath checks an absolute host path of a create flag.
func checkHostPath(flag, p string) error {
	if !strings.HasPrefix(p, "/") {
		return usagef("%s must be an absolute path", flag)
	}
	if !utf8.ValidString(p) || termtext.OneLine(p, 0) != p {
		return usagef("%s is not a valid path", flag)
	}
	return nil
}

// refusedError is the error of a request that the runtime refused. The
// adapter exits with 2 for it.
type refusedError struct{ msg string }

func (e *refusedError) Error() string { return e.msg }
