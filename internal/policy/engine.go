package policy

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// state is one version of the policy. A state is never changed after the
// engine installs it; a change makes a new state.
type state struct {
	preset Preset
	// file are the user, approval and env rules, in file order.
	file []*cRule
	// template are the template rules of each sandbox.
	template map[string][]*cRule
	// org is the organisation layer, or nil (see org.go).
	org *orgState
	// kit are the kit rules of each sandbox with a kit network policy
	// (see kit.go).
	kit map[string]*kitLayer
}

type engine struct {
	opts Options
	now  func() time.Time

	// mu guards st.
	mu sync.RWMutex
	st *state

	// wmu serialises changes, so that a change never loses another change.
	wmu sync.Mutex
}

func newEngine(opts Options) (*Engine, error) {
	e := &engine{opts: opts, now: opts.Now}
	if e.now == nil {
		e.now = time.Now
	}
	balancedPreset() // Check the embedded preset early.
	st := &state{preset: PresetBalanced, template: map[string][]*cRule{}}
	if opts.Path != "" {
		loaded, err := e.loadFile(st)
		if err != nil {
			return nil, err
		}
		st = loaded
	}
	e.st = st
	return &Engine{impl: e}, nil
}

// snapshot returns the current state.
func (e *engine) snapshot() *state {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.st
}

func (e *engine) install(st *state) {
	e.mu.Lock()
	e.st = st
	e.mu.Unlock()
}

// loadFile reads the policy file into a new state. It keeps the template
// rules of cur, and the creation times of the rules that cur already has.
func (e *engine) loadFile(cur *state) (*state, error) {
	data, err := readPolicyFile(e.opts.Path)
	if err != nil {
		return nil, fmt.Errorf("read policy file: %w", err)
	}
	preset, rules, err := parseFileCompiled(data)
	if err != nil {
		return nil, fmt.Errorf("policy file %s: %w", e.opts.Path, err)
	}
	created := map[string]time.Time{}
	for _, r := range cur.file {
		created[r.ID] = r.CreatedAt
	}
	for _, r := range rules {
		if t, ok := created[r.ID]; ok {
			r.CreatedAt = t
		}
	}
	return &state{preset: preset, file: rules, template: cur.template, org: cur.org, kit: cur.kit}, nil
}

// change applies fn to a copy of the policy. With fromFile, the copy comes
// from the policy file, so that edits of the file are not lost. When fn
// tells that the file rules or the preset changed, change writes the file.
// Then it installs the new state.
func (e *engine) change(fromFile bool, fn func(st *state) (writeFile bool, err error)) error {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	cur := e.snapshot()
	next := &state{preset: cur.preset, file: cur.file, template: cur.template, org: cur.org, kit: cur.kit}
	if fromFile && e.opts.Path != "" {
		loaded, err := e.loadFile(cur)
		if err != nil {
			return err
		}
		next = loaded
	}
	next.file = slices.Clone(next.file)
	next.template = maps.Clone(next.template)
	if next.template == nil {
		next.template = map[string][]*cRule{}
	}
	next.kit = maps.Clone(next.kit)
	if next.kit == nil {
		next.kit = map[string]*kitLayer{}
	}
	write, err := fn(next)
	if err != nil {
		return err
	}
	if write && e.opts.Path != "" {
		data, err := marshalRules(next.preset, next.file)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(e.opts.Path, data); err != nil {
			return fmt.Errorf("write policy file: %w", err)
		}
	}
	e.install(next)
	return nil
}

func (e *engine) preset() Preset { return e.snapshot().effectivePreset() }

func (e *engine) setPreset(p Preset) error {
	switch p {
	case PresetAllowAll, PresetBalanced, PresetDenyAll:
	default:
		return fmt.Errorf("%w: unknown preset %q; use allow-all, balanced or deny-all", ErrInvalid, p)
	}
	return e.change(true, func(st *state) (bool, error) {
		if err := st.org.checkPreset(p); err != nil {
			return false, err
		}
		st.preset = p
		return true, nil
	})
}

// presetSaved tells if the policy file has a preset. A file that it cannot
// read counts as saved: a change of the preset then gives the error.
func (e *engine) presetSaved() bool {
	if e.opts.Path == "" {
		return true
	}
	data, err := readPolicyFile(e.opts.Path)
	if err != nil {
		return true
	}
	root, err := decodeOneDocument(data)
	if err != nil {
		return true
	}
	if root == nil || root.Kind != yaml.MappingNode {
		return root != nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "default" && !isNull(resolve(root.Content[i+1])) {
			return true
		}
	}
	return false
}

func (e *engine) reload() error {
	return e.change(true, func(*state) (bool, error) { return false, nil })
}

func (e *engine) rules(sandbox string, includePreset bool) []Rule {
	st := e.snapshot()
	var out []Rule
	if st.org != nil {
		for _, r := range st.org.rules {
			out = append(out, cloneRule(r.Rule))
		}
	}
	for _, r := range st.file {
		if sandbox == "" || r.applies(sandbox) {
			out = append(out, cloneRule(r.Rule))
		}
	}
	if sandbox == "" {
		names := slices.Sorted(maps.Keys(st.template))
		for _, n := range names {
			for _, r := range st.template[n] {
				out = append(out, cloneRule(r.Rule))
			}
		}
	} else {
		for _, r := range st.template[sandbox] {
			out = append(out, cloneRule(r.Rule))
		}
	}
	// The kit rules of the current phase.
	if sandbox == "" {
		for _, n := range slices.Sorted(maps.Keys(st.kit)) {
			for _, r := range st.kit[n].active().rules {
				out = append(out, cloneRule(r.Rule))
			}
		}
	} else if k := st.kitOf(sandbox); k != nil {
		for _, r := range k.active().rules {
			out = append(out, cloneRule(r.Rule))
		}
		// The default deny of the kits replaces the preset, unless the
		// kit rules only add to it.
		includePreset = includePreset && k.added
	}
	if includePreset {
		switch st.effectivePreset() {
		case PresetBalanced:
			for _, r := range balancedPreset().rules {
				out = append(out, cloneRule(r.Rule))
			}
		case PresetAllowAll:
			out = append(out, cloneRule(allowAllRule))
		}
	}
	return out
}

// addRule adds a rule. existed tells that the policy had the same rule
// already.
func (e *engine) addRule(r Rule) (_ Rule, existed bool, _ error) {
	switch r.Source {
	case "":
		r.Source = SourceUser
	case SourceUser, SourceApproval, SourceEnv:
	case SourceTemplate:
		return Rule{}, false, fmt.Errorf("%w: use SetTemplateRules for template rules", ErrInvalid)
	case SourceOrg:
		return Rule{}, false, fmt.Errorf("%w: organisation rules come only from the organisation policy", ErrInvalid)
	default:
		return Rule{}, false, fmt.Errorf("%w: AddRule cannot add a rule with source %q", ErrInvalid, r.Source)
	}
	c, err := compileRule(r, "r-")
	if err != nil {
		return Rule{}, false, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := checkLoopback(c); err != nil {
		return Rule{}, false, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if c.Action == Allow && c.Kind != KindGroup {
		for i := range c.pats {
			if p := &c.pats[i]; p.aliasNoPort() {
				return Rule{}, false, fmt.Errorf("%w: %s is another name of %s and needs a port, for example %s:8080", ErrInvalid, p.Host, netconf.HostName, p.Host)
			}
		}
	}
	if c.explicitID && strings.HasPrefix(c.ID, orgIDPrefix) {
		return Rule{}, false, fmt.Errorf("%w: rule IDs that start with %q are for the organisation policy; give the rule another ID", ErrInvalid, orgIDPrefix)
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = e.now().UTC()
	}
	var result Rule
	err = e.change(true, func(st *state) (bool, error) {
		if st.org.ruleByID(c.ID) != nil {
			return false, fmt.Errorf("%w: a rule of the organisation policy has the ID %q; give the rule another ID", ErrInvalid, c.ID)
		}
		if c.Source == SourceUser || c.Source == SourceApproval {
			// A rule of an environment file is kept: such a file is
			// shared, and the engine applies the organisation rules to
			// it at each decision.
			if err := st.org.checkLocalAllow(c); err != nil {
				return false, err
			}
		}
		for _, x := range st.file {
			if x.ID == c.ID {
				if x.canon == c.canon {
					// The same rule is there already.
					result, existed = cloneRule(x.Rule), true
					return false, nil
				}
				return false, fmt.Errorf("%w: a rule with ID %q already exists", ErrConflict, c.ID)
			}
			if x.Kind == c.Kind && x.Sandbox == c.Sandbox && x.hostsKey == c.hostsKey && x.Action != c.Action {
				return false, fmt.Errorf("%w: rule %s already %s %s access to the same hosts in the same scope; remove that rule first",
					ErrConflict, x.ID, verb(x.Action), x.Kind)
			}
		}
		st.file = append(st.file, c)
		result = cloneRule(c.Rule)
		return true, nil
	})
	if err != nil {
		return Rule{}, false, err
	}
	return result, existed, nil
}

func (e *engine) removeRule(id string) error {
	return e.change(true, func(st *state) (bool, error) {
		for i, x := range st.file {
			if x.ID == id {
				st.file = slices.Delete(st.file, i, i+1)
				return true, nil
			}
		}
		if st.org.ruleByID(id) != nil {
			return false, fmt.Errorf("%w: rule %s comes from the organisation policy, and only an administrator can change it", ErrLocked, id)
		}
		for name, list := range st.template {
			for _, x := range list {
				if x.ID == id {
					// The sandbox manager sets the template rules again
					// at each daemon start, so a removal would not last.
					return false, fmt.Errorf("%w: rule %s comes from the agent or the template of sandbox %s, and it comes back at the next daemon start; add a deny rule to block its hosts",
						ErrInvalid, id, name)
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(st.kit)) {
			if st.kit[name].has(id) {
				// The sandbox manager sets the kit rules again at each
				// start, from the kits of the sandbox.
				return false, fmt.Errorf("%w: rule %s comes from the kits of sandbox %s, and it changes only when the kits of the sandbox change; add a deny rule to block its hosts",
					ErrInvalid, id, name)
			}
		}
		if id == RulePresetAllowAll || strings.HasPrefix(id, string(PresetBalanced)+":") {
			return false, fmt.Errorf("%w: rule %s is part of a preset; add a deny rule or change the preset", ErrInvalid, id)
		}
		return false, fmt.Errorf("%w: %q", ErrRuleNotFound, id)
	})
}

func (e *engine) removeScope(sandbox string) error {
	return e.change(true, func(st *state) (bool, error) {
		n := len(st.file)
		st.file = slices.DeleteFunc(st.file, func(x *cRule) bool { return x.Sandbox == sandbox })
		return len(st.file) != n, nil
	})
}

func (e *engine) forgetSandbox(sandbox string) error {
	if sandbox == "" {
		return fmt.Errorf("%w: ForgetSandbox needs a sandbox name", ErrInvalid)
	}
	return e.change(true, func(st *state) (bool, error) {
		delete(st.template, sandbox)
		delete(st.kit, sandbox)
		n := len(st.file)
		st.file = slices.DeleteFunc(st.file, func(x *cRule) bool { return x.Sandbox == sandbox })
		return len(st.file) != n, nil
	})
}

func (e *engine) setTemplateRules(sandbox string, rules []Rule) error {
	if err := validateSandboxName(sandbox); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	compiled := make([]*cRule, 0, len(rules))
	ids := map[string]string{}
	for i, r := range rules {
		if r.Sandbox != "" && r.Sandbox != sandbox {
			return fmt.Errorf("%w: template rule %d is for sandbox %q, not %q", ErrInvalid, i+1, r.Sandbox, sandbox)
		}
		r.Sandbox = sandbox
		r.Source = SourceTemplate
		c, err := compileRule(r, "t-")
		if err != nil {
			return fmt.Errorf("%w: template rule %d: %v", ErrInvalid, i+1, err)
		}
		if canon, dup := ids[c.ID]; dup {
			if canon == c.canon {
				continue // The same rule twice.
			}
			return fmt.Errorf("%w: template rule %d has the ID %q of another template rule", ErrInvalid, i+1, c.ID)
		}
		ids[c.ID] = c.canon
		if c.CreatedAt.IsZero() {
			c.CreatedAt = e.now().UTC()
		}
		compiled = append(compiled, c)
	}
	return e.change(false, func(st *state) (bool, error) {
		if len(compiled) == 0 {
			delete(st.template, sandbox)
		} else {
			st.template[sandbox] = compiled
		}
		return false, nil
	})
}

// verb returns the verb of an action, for messages.
func verb(a Action) string {
	if a == Deny {
		return "denies"
	}
	return "allows"
}
