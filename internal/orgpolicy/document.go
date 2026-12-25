package orgpolicy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/signing"
)

// The values of apiVersion and kind.
const (
	APIVersion   = "sandpit.dev/v1"
	DocumentKind = "OrgPolicy"
)

// Limits of a policy document.
const (
	// MaxDocument is the largest policy file in bytes.
	MaxDocument = 1 << 20
	// MaxRules is the largest number of rules.
	MaxRules = 1024
	// MaxHostsPerRule, MaxMethodsPerRule and MaxPathsPerRule are the
	// limits of one rule. They are the limits of the policy engine.
	MaxHostsPerRule   = 256
	MaxMethodsPerRule = 16
	MaxPathsPerRule   = 64
	// MaxRuleID is the longest rule ID. The policy engine adds the
	// prefix "org-" to the ID, and its limit is 64 characters.
	MaxRuleID = 60
	// MaxDecisionHooks is the largest number of decision hooks.
	MaxDecisionHooks = 8
	// MaxHookTimeout is the longest timeout of a decision hook.
	MaxHookTimeout = time.Minute
	// MaxListItems is the largest number of entries of the lists of
	// names: backends, workspace modes, helpers and kit capabilities.
	MaxListItems = 64
	// MaxKitPatterns is the largest number of kit reference patterns.
	MaxKitPatterns = 256
	// MaxValidity is the longest time from issued to expires.
	MaxValidity = 400 * 24 * time.Hour
	// ClockSkew is the time that the clock of the host can be wrong.
	// A bundle issued up to ClockSkew in the future is valid, and a
	// bundle stays valid for ClockSkew after it expires.
	ClockSkew = 5 * time.Minute
	// ExpiryWarning is the time before the expiry from which
	// Status.ExpiresSoon is true.
	ExpiryWarning = 7 * 24 * time.Hour

	maxHost        = 300
	maxPath        = 1024
	maxName        = 64
	maxKitPattern  = 512
	maxCapability  = 128
	maxHookURL     = 2048
	maxHookExec    = 4096
	maxYAMLMessage = 300
)

// Mode is the network mode of the organisation policy.
type Mode string

// Network modes.
const (
	// ModeClosed allows only the destinations that an allow rule of the
	// organisation policy matches. It is the default.
	ModeClosed Mode = "closed"
	// ModeOpen puts the deny rules and the HTTP rules of the
	// organisation policy on top of the local policy.
	ModeOpen Mode = "open"
)

// Switch tells if the user can use a feature.
type Switch string

// Switch values. A document can also write "on", which is SwitchAllowed.
const (
	// SwitchAllowed lets the user use the feature. It is the default.
	SwitchAllowed Switch = "allowed"
	// SwitchOff turns the feature off.
	SwitchOff Switch = "off"
)

// Allowed tells if the switch lets the user use the feature.
func (s Switch) Allowed() bool { return s != SwitchOff }

// The presets of the policy engine, from the widest to the narrowest.
const (
	PresetAllowAll = "allow-all"
	PresetBalanced = "balanced"
	PresetDenyAll  = "deny-all"
)

// presetRank orders the presets: a higher rank allows more.
func presetRank(p string) int {
	switch p {
	case PresetDenyAll:
		return 0
	case PresetBalanced:
		return 1
	case PresetAllowAll, "":
		return 2
	}
	return -1
}

// WiderPreset tells if the preset a allows more than the preset b. The
// empty preset is allow-all.
func WiderPreset(a, b string) bool { return presetRank(a) > presetRank(b) }

// The workspace modes of the sandbox manager.
var workspaceModes = []string{"direct", "mountless", "clone", "review"}

// Document is a parsed and valid organisation policy document. ParseDocument
// makes it. Each value has its default: an empty Mode is never left, and
// an empty Switch is never left.
type Document struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Metadata   Metadata  `json:"metadata"`
	Network    Network   `json:"network"`
	Sandboxes  Sandboxes `json:"sandboxes"`
	Secrets    Secrets   `json:"secrets"`
	Kits       Kits      `json:"kits"`
	Mirror     Mirror    `json:"mirror"`
	// EventSinks are the event sinks of the organisation. The user
	// cannot remove or change them. They use the format of the
	// event_sinks key of the settings.
	EventSinks []config.EventSink `json:"event_sinks,omitempty"`
	// Signatures are the signature rules for the images of kits and
	// templates. The rules of the user add to them.
	Signatures []signing.Rule `json:"signatures,omitempty"`
}

// Metadata names a document and tells when it is valid.
type Metadata struct {
	// Name is the name of the policy: 1 to 64 lower case letters,
	// digits, ".", "_" and "-". It starts with a letter or a digit.
	Name string `json:"name"`
	// Serial is the version of the policy. It starts at 1. Each new
	// bundle must have the same serial or a higher one.
	Serial int64 `json:"serial"`
	// Issued is the time that the policy starts to be valid.
	Issued time.Time `json:"issued"`
	// Expires is the time that the policy stops to be valid. It is at
	// most MaxValidity after Issued.
	Expires time.Time `json:"expires"`
}

// Network holds the network rules of the organisation.
type Network struct {
	// Mode is ModeClosed or ModeOpen.
	Mode Mode `json:"mode"`
	// Preset is the preset that each sandbox must use, or "" to let the
	// user choose a preset up to MaxPreset.
	Preset string `json:"preset,omitempty"`
	// MaxPreset is the widest preset that the user can choose, or "" for
	// no limit.
	MaxPreset string `json:"max_preset,omitempty"`
	// Approvals is SwitchOff when the proxy must not ask the user. A
	// decision that would ask is then a deny.
	Approvals Switch `json:"approvals"`
	// Rules are the locked rules, in the order of the document.
	Rules []Rule `json:"rules,omitempty"`
	// DecisionHooks run before the decision hooks of the user. The user
	// cannot remove them.
	DecisionHooks []config.DecisionHook `json:"decision_hooks,omitempty"`
}

// Rule is a locked rule of the organisation. Its syntax is the syntax of
// a rule of the policy file, with no sandbox and no source. The policy
// engine checks each host pattern, method and path again when the daemon
// installs the policy.
type Rule struct {
	// ID is the ID that the document gives, or "". The policy engine
	// adds the prefix "org-".
	ID string `json:"id,omitempty"`
	// Action is "allow" or "deny".
	Action string `json:"decision"`
	// Kind is "network" or "http".
	Kind string `json:"kind"`
	// Hosts are host patterns, as in the policy file.
	Hosts []string `json:"hosts"`
	// Methods are the HTTP methods of an http rule. Empty means all.
	Methods []string `json:"methods,omitempty"`
	// Paths are the HTTP paths of an http rule. Empty means all.
	Paths []string `json:"paths,omitempty"`
}

// Sandboxes holds the limits for sandboxes.
type Sandboxes struct {
	// Backends are the backends that sandboxes can use. Empty means all.
	Backends []string `json:"backends,omitempty"`
	// WorkspaceModes are the workspace modes that sandboxes can use:
	// direct, mountless, clone and review. Empty means all.
	WorkspaceModes []string `json:"workspace_modes,omitempty"`
	// SSHAgent is SwitchOff when no sandbox can use the SSH agent of the
	// host.
	SSHAgent Switch `json:"ssh_agent"`
	// BrowserShim is SwitchOff when no sandbox gets the browser shim.
	BrowserShim Switch `json:"browser_shim"`
	// Docker is SwitchOff when no sandbox gets a Docker engine.
	Docker Switch `json:"docker"`
	// Plugins is SwitchOff when the daemon must not use driver plug-ins.
	Plugins Switch `json:"plugins"`
	// Display is SwitchOff when no sandbox can have a display.
	Display Switch `json:"display"`
}

// Secrets holds the limits for secrets.
type Secrets struct {
	// Helpers are the credential helpers that secrets can use. Empty
	// means all.
	Helpers []string `json:"helpers,omitempty"`
	// ImportEnv is SwitchOff when the user cannot import secrets from
	// environment variables.
	ImportEnv Switch `json:"import_env"`
}

// Kits holds the limits for kits.
type Kits struct {
	// Allowed are patterns of the kit references that sandboxes can use.
	// Empty means all kits. See Constraints.KitAllowed. In the document,
	// kits.allowed is a list of patterns, true (all kits) or false (no
	// kits).
	Allowed []string `json:"allowed,omitempty"`
	// DenyAll is true when kits.allowed is false: sandboxes cannot use
	// kits.
	DenyAll bool `json:"deny_all,omitempty"`
	// DeniedCapabilities are the kit capability types that sandboxes
	// cannot use. See Constraints.KitCapabilityAllowed.
	DeniedCapabilities []string `json:"denied_capabilities,omitempty"`
}

// Mirror holds the limits for the registry mirror.
type Mirror struct {
	// HostCredentials is SwitchOff when the mirror must not use the
	// registry credentials of the host.
	HostCredentials Switch `json:"host_credentials"`
}

// The YAML form of a document. Decoding uses these types with known
// fields only, so that an unknown key is an error.
type rawDocument struct {
	APIVersion string             `yaml:"apiVersion"`
	Kind       string             `yaml:"kind"`
	Metadata   rawMetadata        `yaml:"metadata"`
	Network    rawNetwork         `yaml:"network"`
	Sandboxes  rawSandboxes       `yaml:"sandboxes"`
	Secrets    rawSecrets         `yaml:"secrets"`
	Kits       rawKits            `yaml:"kits"`
	Mirror     rawMirror          `yaml:"mirror"`
	EventSinks []config.EventSink `yaml:"event_sinks"`
	Signatures []signing.Rule     `yaml:"signatures"`
}

type rawMetadata struct {
	Name    string `yaml:"name"`
	Serial  int64  `yaml:"serial"`
	Issued  string `yaml:"issued"`
	Expires string `yaml:"expires"`
}

type rawNetwork struct {
	Mode          string                `yaml:"mode"`
	Preset        string                `yaml:"preset"`
	MaxPreset     string                `yaml:"max_preset"`
	Approvals     string                `yaml:"approvals"`
	Rules         []rawRule             `yaml:"rules"`
	DecisionHooks []config.DecisionHook `yaml:"decision_hooks"`
}

type rawRule struct {
	Allow   string   `yaml:"allow"`
	Deny    string   `yaml:"deny"`
	ID      string   `yaml:"id"`
	Hosts   []string `yaml:"hosts"`
	Methods []string `yaml:"methods"`
	Paths   []string `yaml:"paths"`
}

type rawSandboxes struct {
	Backends       []string `yaml:"backends"`
	WorkspaceModes []string `yaml:"workspace_modes"`
	SSHAgent       string   `yaml:"ssh_agent"`
	BrowserShim    string   `yaml:"browser_shim"`
	Docker         string   `yaml:"docker"`
	Plugins        string   `yaml:"plugins"`
	Display        string   `yaml:"display"`
}

type rawSecrets struct {
	Helpers   []string `yaml:"helpers"`
	ImportEnv string   `yaml:"import_env"`
}

type rawKits struct {
	Allowed            kitList  `yaml:"allowed"`
	DeniedCapabilities []string `yaml:"denied_capabilities"`
}

// kitList is the value of kits.allowed: a list of patterns, true or
// false.
type kitList struct {
	patterns []string
	none     bool
}

// UnmarshalYAML reads a list of patterns, true (all kits) or false (no
// kits).
func (k *kitList) UnmarshalYAML(n *yaml.Node) error {
	switch {
	case n.Kind == yaml.ScalarNode && n.ShortTag() == "!!bool":
		var b bool
		if err := n.Decode(&b); err != nil {
			return err
		}
		k.patterns, k.none = nil, !b
		return nil
	case n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null":
		k.patterns, k.none = nil, false
		return nil
	case n.Kind == yaml.SequenceNode:
		k.none = false
		return n.Decode(&k.patterns)
	}
	return fmt.Errorf("kits.allowed must be a list of kit reference patterns, true or false (line %d)", n.Line)
}

type rawMirror struct {
	HostCredentials string `yaml:"host_credentials"`
}

// ParseDocument parses and checks an organisation policy document. Load and
// VerifyBundle call it only after the signature check. It refuses a file
// larger than MaxDocument, more than one YAML document, an unknown key and
// each value that Validate refuses. It does not compare the times with the
// clock: VerifyBundle does.
func ParseDocument(data []byte) (*Document, error) {
	if len(data) > MaxDocument {
		return nil, fmt.Errorf("the policy file has more than %d bytes", MaxDocument)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("the policy file is not valid UTF-8")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var raw rawDocument
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the policy file is empty")
		}
		return nil, yamlError(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("the policy file must hold only one YAML document")
	}
	d, err := raw.document()
	if err != nil {
		return nil, err
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return d, nil
}

// fieldNotFound matches the error of the YAML decoder for an unknown key.
var fieldNotFound = regexp.MustCompile(`field (\S+) not found in type \S+`)

// yamlError makes an error of the YAML decoder easier to read, and cuts
// it.
func yamlError(err error) error {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "yaml: ")
	msg = strings.ReplaceAll(msg, "unmarshal errors:\n", "")
	msg = fieldNotFound.ReplaceAllString(msg, "unknown key $1")
	msg = strings.Join(strings.Fields(msg), " ")
	return fmt.Errorf("the policy file is not valid: %s", cleanText(msg, maxYAMLMessage))
}

// document converts the YAML form into a Document, with the defaults.
func (r *rawDocument) document() (*Document, error) {
	d := &Document{
		APIVersion: r.APIVersion,
		Kind:       r.Kind,
		Metadata: Metadata{
			Name:   r.Metadata.Name,
			Serial: r.Metadata.Serial,
		},
		Network: Network{
			Mode:          Mode(r.Network.Mode),
			Preset:        r.Network.Preset,
			MaxPreset:     r.Network.MaxPreset,
			DecisionHooks: r.Network.DecisionHooks,
		},
		Sandboxes: Sandboxes{
			Backends:       emptyNil(r.Sandboxes.Backends),
			WorkspaceModes: emptyNil(r.Sandboxes.WorkspaceModes),
		},
		Secrets: Secrets{Helpers: emptyNil(r.Secrets.Helpers)},
		Kits: Kits{
			Allowed:            emptyNil(r.Kits.Allowed.patterns),
			DenyAll:            r.Kits.Allowed.none,
			DeniedCapabilities: emptyNil(r.Kits.DeniedCapabilities),
		},
		EventSinks: r.EventSinks,
		Signatures: r.Signatures,
	}
	var err error
	if d.Metadata.Issued, err = parseTime("metadata.issued", r.Metadata.Issued); err != nil {
		return nil, err
	}
	if d.Metadata.Expires, err = parseTime("metadata.expires", r.Metadata.Expires); err != nil {
		return nil, err
	}
	if d.Network.Mode == "" {
		d.Network.Mode = ModeClosed
	}
	for _, s := range []struct {
		key string
		in  string
		out *Switch
	}{
		{"network.approvals", r.Network.Approvals, &d.Network.Approvals},
		{"sandboxes.ssh_agent", r.Sandboxes.SSHAgent, &d.Sandboxes.SSHAgent},
		{"sandboxes.browser_shim", r.Sandboxes.BrowserShim, &d.Sandboxes.BrowserShim},
		{"sandboxes.docker", r.Sandboxes.Docker, &d.Sandboxes.Docker},
		{"sandboxes.plugins", r.Sandboxes.Plugins, &d.Sandboxes.Plugins},
		{"sandboxes.display", r.Sandboxes.Display, &d.Sandboxes.Display},
		{"secrets.import_env", r.Secrets.ImportEnv, &d.Secrets.ImportEnv},
		{"mirror.host_credentials", r.Mirror.HostCredentials, &d.Mirror.HostCredentials},
	} {
		if *s.out, err = parseSwitch(s.key, s.in); err != nil {
			return nil, err
		}
	}
	if len(r.Network.Rules) > MaxRules {
		return nil, fmt.Errorf("network.rules has %d rules; the limit is %d", len(r.Network.Rules), MaxRules)
	}
	for i, rr := range r.Network.Rules {
		rule := Rule{
			ID:      rr.ID,
			Hosts:   emptyNil(rr.Hosts),
			Methods: emptyNil(rr.Methods),
			Paths:   emptyNil(rr.Paths),
		}
		switch {
		case rr.Allow != "" && rr.Deny != "":
			return nil, fmt.Errorf("network.rules[%d]: a rule must have only one of allow and deny", i)
		case rr.Allow != "":
			rule.Action, rule.Kind = "allow", rr.Allow
		case rr.Deny != "":
			rule.Action, rule.Kind = "deny", rr.Deny
		default:
			return nil, fmt.Errorf("network.rules[%d]: a rule must have allow or deny, for example allow: network", i)
		}
		d.Network.Rules = append(d.Network.Rules, rule)
	}
	return d, nil
}

// emptyNil returns nil for an empty list, so that an empty list and no
// list are the same.
func emptyNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// parseTime reads an RFC 3339 time with a time zone, for example
// 2027-03-01T00:00:00Z.
func parseTime(key, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("%s is missing; give an RFC 3339 time, for example 2027-03-01T00:00:00Z", key)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 time, for example 2027-03-01T00:00:00Z, not %q", key, cleanText(s, 64))
	}
	return t.UTC(), nil
}

// parseSwitch reads allowed, on or off. Empty is allowed.
func parseSwitch(key, s string) (Switch, error) {
	switch s {
	case "", string(SwitchAllowed), "on":
		return SwitchAllowed, nil
	case string(SwitchOff):
		return SwitchOff, nil
	}
	return "", fmt.Errorf("%s must be allowed or off, not %q", key, cleanText(s, 64))
}

// Validate checks a document. ParseDocument calls it. It does not compare
// the times with the clock.
func (d *Document) Validate() error {
	if d.APIVersion != APIVersion {
		return fmt.Errorf("apiVersion must be %s, not %q", APIVersion, cleanText(d.APIVersion, 64))
	}
	if d.Kind != DocumentKind {
		return fmt.Errorf("kind must be %s, not %q", DocumentKind, cleanText(d.Kind, 64))
	}
	if err := d.Metadata.validate(); err != nil {
		return err
	}
	if err := d.Network.validate(); err != nil {
		return err
	}
	if err := d.Sandboxes.validate(); err != nil {
		return err
	}
	if err := checkNames("secrets.helpers", d.Secrets.Helpers, validName); err != nil {
		return err
	}
	if err := checkSwitches(map[string]Switch{"secrets.import_env": d.Secrets.ImportEnv, "mirror.host_credentials": d.Mirror.HostCredentials}); err != nil {
		return err
	}
	if err := d.Kits.validate(); err != nil {
		return err
	}
	if err := signing.CheckRules(d.Signatures); err != nil {
		return err
	}
	if err := config.ValidateEventSinks(d.EventSinks); err != nil {
		return err
	}
	return nil
}

func (m Metadata) validate() error {
	if !validName(m.Name) {
		return fmt.Errorf("metadata.name must be 1 to %d lower case letters, digits, \".\", \"_\" and \"-\", and start with a letter or a digit, not %q", maxName, cleanText(m.Name, 80))
	}
	if m.Serial < 1 {
		return fmt.Errorf("metadata.serial must be a number from 1, not %d", m.Serial)
	}
	switch {
	case m.Issued.IsZero():
		return errors.New("metadata.issued is missing")
	case m.Expires.IsZero():
		return errors.New("metadata.expires is missing")
	case !m.Expires.After(m.Issued):
		return errors.New("metadata.expires must be after metadata.issued")
	case m.Expires.Sub(m.Issued) > MaxValidity:
		return fmt.Errorf("metadata.expires must be at most %d days after metadata.issued", int(MaxValidity/(24*time.Hour)))
	}
	return nil
}

func (n Network) validate() error {
	switch n.Mode {
	case ModeClosed, ModeOpen:
	default:
		return fmt.Errorf("network.mode must be closed or open, not %q", cleanText(string(n.Mode), 64))
	}
	for key, p := range map[string]string{"network.preset": n.Preset, "network.max_preset": n.MaxPreset} {
		if p != "" && presetRank(p) < 0 {
			return fmt.Errorf("%s must be allow-all, balanced or deny-all, not %q", key, cleanText(p, 64))
		}
	}
	if n.Preset != "" && n.MaxPreset != "" && WiderPreset(n.Preset, n.MaxPreset) {
		return fmt.Errorf("network.preset %s allows more than network.max_preset %s", n.Preset, n.MaxPreset)
	}
	if err := checkSwitches(map[string]Switch{"network.approvals": n.Approvals}); err != nil {
		return err
	}
	if len(n.Rules) > MaxRules {
		return fmt.Errorf("network.rules has %d rules; the limit is %d", len(n.Rules), MaxRules)
	}
	ids := map[string]int{}
	for i, r := range n.Rules {
		if err := r.validate(); err != nil {
			return fmt.Errorf("network.rules[%d]: %w", i, err)
		}
		if r.ID == "" {
			continue
		}
		if j, dup := ids[r.ID]; dup {
			return fmt.Errorf("network.rules[%d] has the same id %q as network.rules[%d]; give each rule a different id", i, r.ID, j)
		}
		ids[r.ID] = i
	}
	if len(n.DecisionHooks) > MaxDecisionHooks {
		return fmt.Errorf("network.decision_hooks has %d hooks; the limit is %d", len(n.DecisionHooks), MaxDecisionHooks)
	}
	for i, h := range n.DecisionHooks {
		if err := validateHook(h); err != nil {
			return fmt.Errorf("network.decision_hooks[%d]: %w", i, err)
		}
	}
	return nil
}

// knownMethods are the HTTP methods of the policy engine.
var knownMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "ANY"}

func (r Rule) validate() error {
	switch r.Action {
	case "allow", "deny":
	default:
		return fmt.Errorf("the decision must be allow or deny, not %q", cleanText(r.Action, 64))
	}
	switch r.Kind {
	case "network", "http":
	default:
		return fmt.Errorf("%s must be network or http, not %q", r.Action, cleanText(r.Kind, 64))
	}
	if r.ID != "" {
		if err := validateRuleID(r.ID); err != nil {
			return err
		}
	}
	if len(r.Hosts) == 0 {
		return errors.New("a rule needs at least one host")
	}
	if len(r.Hosts) > MaxHostsPerRule {
		return fmt.Errorf("a rule can have at most %d hosts", MaxHostsPerRule)
	}
	for i, h := range r.Hosts {
		if h == "" || len(h) > maxHost || hasSpaceOrControl(h) {
			return fmt.Errorf("hosts[%d] must be a host pattern of 1 to %d characters with no spaces, not %q", i, maxHost, cleanText(h, 80))
		}
	}
	if r.Kind == "network" && (len(r.Methods) > 0 || len(r.Paths) > 0) {
		return errors.New("methods and paths are only for http rules")
	}
	if len(r.Methods) > MaxMethodsPerRule {
		return fmt.Errorf("a rule can have at most %d methods", MaxMethodsPerRule)
	}
	for i, m := range r.Methods {
		if !slices.Contains(knownMethods, m) {
			return fmt.Errorf("methods[%d]: unknown HTTP method %q; write the method in upper case, for example GET", i, cleanText(m, 32))
		}
	}
	if len(r.Paths) > MaxPathsPerRule {
		return fmt.Errorf("a rule can have at most %d paths", MaxPathsPerRule)
	}
	for i, p := range r.Paths {
		if !strings.HasPrefix(p, "/") || len(p) > maxPath || hasSpaceOrControl(p) {
			return fmt.Errorf("paths[%d] must start with / and have at most %d characters with no spaces, not %q", i, maxPath, cleanText(p, 80))
		}
	}
	return nil
}

// validateRuleID checks the ID of a rule: 1 to MaxRuleID letters, digits,
// "-", "_" and ".", and a letter or a digit first.
func validateRuleID(id string) error {
	ok := len(id) <= MaxRuleID
	for i := 0; ok && i < len(id); i++ {
		c := id[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		ok = alnum || i > 0 && (c == '-' || c == '_' || c == '.')
	}
	if !ok {
		return fmt.Errorf("id must be 1 to %d letters, digits, \"-\", \"_\" and \".\", and start with a letter or a digit, not %q", MaxRuleID, cleanText(id, 80))
	}
	return nil
}

// validateHook checks a decision hook of the organisation: one of exec (an
// absolute path) and url (https://, or http:// to a loopback address). The
// error does not hold the URL, because a URL can hold a token.
func validateHook(h config.DecisionHook) error {
	if (h.Exec == "") == (h.URL == "") {
		return errors.New("set exec or url")
	}
	if t := h.Timeout.D(); t < 0 || t > MaxHookTimeout {
		return fmt.Errorf("timeout must be from 0 to %s", MaxHookTimeout)
	}
	if h.Exec != "" {
		if len(h.Exec) > maxHookExec || !filepath.IsAbs(h.Exec) || hasControl(h.Exec) {
			return fmt.Errorf("exec must be the absolute path of a program, not %q", cleanText(h.Exec, 80))
		}
		return nil
	}
	if len(h.URL) > maxHookURL {
		return fmt.Errorf("url has more than %d bytes", maxHookURL)
	}
	u, err := url.Parse(h.URL)
	if err != nil || u.Opaque != "" || u.Hostname() == "" {
		return errors.New("url is not a valid URL; use for example https://opa.example.com/v1/sandpit")
	}
	if u.User != nil {
		return errors.New("url must not have a user name or a password")
	}
	if u.Fragment != "" || strings.Contains(h.URL, "#") {
		return errors.New("url must not have a fragment (#)")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return errors.New("the port of url must be a number from 1 to 65535")
		}
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return errors.New("url must start with https://; http:// is valid only for a loopback address, such as 127.0.0.1 or localhost")
		}
	default:
		return errors.New("url must start with https://, or with http:// for a loopback address")
	}
	return nil
}

// loopbackHost tells if host is localhost or a loopback address.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

func (s Sandboxes) validate() error {
	if err := checkNames("sandboxes.backends", s.Backends, validName); err != nil {
		return err
	}
	if err := checkNames("sandboxes.workspace_modes", s.WorkspaceModes, func(m string) bool { return slices.Contains(workspaceModes, m) }); err != nil {
		return fmt.Errorf("%w; the modes are %s", err, strings.Join(workspaceModes, ", "))
	}
	return checkSwitches(map[string]Switch{
		"sandboxes.ssh_agent":    s.SSHAgent,
		"sandboxes.browser_shim": s.BrowserShim,
		"sandboxes.docker":       s.Docker,
		"sandboxes.plugins":      s.Plugins,
		"sandboxes.display":      s.Display,
	})
}

func (k Kits) validate() error {
	if len(k.Allowed) > MaxKitPatterns {
		return fmt.Errorf("kits.allowed has %d patterns; the limit is %d", len(k.Allowed), MaxKitPatterns)
	}
	for i, p := range k.Allowed {
		if p == "" || len(p) > maxKitPattern || hasSpaceOrControl(p) {
			return fmt.Errorf("kits.allowed[%d] must be a kit reference pattern of 1 to %d characters with no spaces, not %q", i, maxKitPattern, cleanText(p, 80))
		}
	}
	return checkNames("kits.denied_capabilities", k.DeniedCapabilities, validCapability)
}

// checkSwitches checks that each switch is SwitchAllowed or SwitchOff.
func checkSwitches(m map[string]Switch) error {
	for key, s := range m {
		if s != SwitchAllowed && s != SwitchOff {
			return fmt.Errorf("%s must be allowed or off, not %q", key, cleanText(string(s), 64))
		}
	}
	return nil
}

// checkNames checks a list of names: at most MaxListItems, each valid and
// different.
func checkNames(key string, names []string, valid func(string) bool) error {
	if len(names) > MaxListItems {
		return fmt.Errorf("%s has %d entries; the limit is %d", key, len(names), MaxListItems)
	}
	for i, n := range names {
		if !valid(n) {
			return fmt.Errorf("%s[%d] is not valid: %q", key, i, cleanText(n, 80))
		}
		if slices.Contains(names[:i], n) {
			return fmt.Errorf("%s[%d]: %q is also an earlier entry", key, i, cleanText(n, 80))
		}
	}
	return nil
}

// validName tells if s is 1 to maxName lower case letters, digits, ".",
// "_" and "-", with a letter or a digit first.
func validName(s string) bool {
	if s == "" || len(s) > maxName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '-' && c != '_' && c != '.') {
			return false
		}
	}
	return true
}

// validCapability tells if s is a kit capability type, with or without
// the namespace and the version: for example docker-auth,
// docker-auth@1 or com.docker.sandbox/docker-auth@1.
func validCapability(s string) bool {
	if s == "" || len(s) > maxCapability {
		return false
	}
	ns, name, version := splitCapability(s)
	if !validName(name) || ns == "" {
		return false
	}
	for i := 0; i < len(ns); i++ {
		c := ns[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '/') {
			return false
		}
	}
	for i := 0; i < len(version); i++ {
		if version[i] < '0' || version[i] > '9' {
			return false
		}
	}
	return !strings.Contains(s, "@") || version != ""
}

// hasSpaceOrControl tells if s has a space, a control character or bad
// UTF-8.
func hasSpaceOrControl(s string) bool {
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return true
		}
	}
	return false
}

// hasControl tells if s has a control character or bad UTF-8.
func hasControl(s string) bool {
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return true
		}
	}
	return false
}
