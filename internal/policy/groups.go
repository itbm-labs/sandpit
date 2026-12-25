package policy

import (
	_ "embed"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/nearest"
)

// Groups of hosts.
//
// A group is a named list of the hosts of a common tool, for example
// "playwright". The groups are in the binary (groups/groups.yaml). A rule
// with the kind KindGroup allows the hosts of its groups. The policy file
// stores the names of the groups, so a new version of Sandpit can correct
// the hosts of a group and the rule stays as it is.
//
// The compiler replaces a group rule with parts: network rules and HTTP
// rules with the ID, the source and the scope of the group rule. The engine
// decides with the parts, and shows the group rule.
//
// # Bounded rules
//
// A shared storage host, such as storage.googleapis.com, has the files of
// each customer of the storage service. A group and a preset can allow only
// some downloads from such a host: a network rule and an HTTP rule for the
// same host pattern, which are both bounded.
//
// A bounded network rule allows only the HTTP requests that an HTTP allow
// rule allows. The decision at PhaseConnection has HTTPRules, so the gateway
// checks each request and refuses traffic that is not HTTP. A request that no
// HTTP rule allows gets the decision that it has with no bounded rule, for
// example a question to the user.
//
// Bounded rules never narrow the access that another rule gives. A bounded
// network rule counts only when no other network rule allows the
// destination, and a bounded HTTP rule applies only to a bounded network
// rule. So the rule "allow: network" of the user for storage.googleapis.com
// opens all of the host.

//go:embed groups/groups.yaml
var groupsYAML []byte

// Limits of a group rule and of the group file.
const (
	maxGroupsPerRule = 32
	maxGroupNameLen  = 40
	maxGroupTextLen  = 300
)

// downloadMethods are the methods of the downloads of a group.
var downloadMethods = []string{"GET", "HEAD"}

// Group is a named list of the hosts of a tool.
type Group struct {
	Name        string
	Description string
	// Docs is the page that names the hosts.
	Docs string
	// Note is a warning for the user, for example that a host takes
	// uploads. It can be empty.
	Note string
	// Hosts are host patterns with a port. The group allows all traffic to
	// them.
	Hosts []string
	// Downloads are hosts of which the group allows only some downloads.
	Downloads []GroupDownload
}

// GroupDownload is a host of which a group allows only GET and HEAD
// requests for some paths.
type GroupDownload struct {
	// Host is a host pattern with a port.
	Host string
	// Paths are path patterns, as in an HTTP rule.
	Paths []string
}

// Groups returns the groups in the order of their names.
func Groups() []Group {
	set := groupTable()
	out := make([]Group, 0, len(set.names))
	for _, n := range set.names {
		out = append(out, set.byName[n].clone())
	}
	return out
}

// GroupByName returns the group with the name.
func GroupByName(name string) (Group, bool) {
	g, ok := groupTable().byName[name]
	if !ok {
		return Group{}, false
	}
	return g.clone(), true
}

// GroupsFor returns the names of the groups that allow the host on the port,
// in the order of their size: the smallest group is the best hint. Path is
// the path of an HTTP request, or "" when it is not known. A group that
// allows only some downloads of the host counts only when the path matches.
func GroupsFor(host string, port uint16, path string) []string {
	t, ok := newTarget(host, netip.Addr{}, port)
	if !ok || t.name == "" {
		return nil
	}
	var forms []string
	if path != "" {
		forms = requestPathForms(path)
	}
	set := groupTable()
	var out []string
	for _, name := range set.bySize {
		if set.byName[name].allows(&t, forms) {
			out = append(out, name)
		}
	}
	return out
}

// GroupHint returns a sentence that names the groups with the host, for the
// reason of a deny, or "".
func GroupHint(host string, port uint16, path string) string {
	names := GroupsFor(host, port, path)
	switch len(names) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("The group %s has this host.", names[0])
	}
	return fmt.Sprintf("The groups %s and %s have this host.", names[0], names[1])
}

// groupEntry is a group with its compiled rules.
type groupEntry struct {
	Group
	// parts are the rules of the group with no ID and no scope.
	parts []Rule
	// pats are the compiled parts, for GroupsFor.
	pats []*cRule
}

func (g *groupEntry) clone() Group {
	c := g.Group
	c.Hosts = slices.Clone(c.Hosts)
	c.Downloads = slices.Clone(c.Downloads)
	for i := range c.Downloads {
		c.Downloads[i].Paths = slices.Clone(c.Downloads[i].Paths)
	}
	return c
}

// allows tells if a rule of the group matches the target, and for a
// download host also the path.
func (g *groupEntry) allows(t *target, forms []string) bool {
	for _, r := range g.pats {
		if r.Bounded && r.Kind == KindNetwork {
			continue // Its HTTP rule decides.
		}
		if _, ok := r.match(t); !ok {
			continue
		}
		if r.Kind == KindNetwork || len(forms) > 0 && r.matchRequest("GET", forms) {
			return true
		}
	}
	return false
}

type groupSet struct {
	byName map[string]*groupEntry
	// names are in alphabetical order.
	names []string
	// bySize are the names from the group with the fewest hosts to the group
	// with the most hosts.
	bySize []string
}

var (
	groupsOnce sync.Once
	groupsSet  *groupSet
	groupsErr  error
)

// groupTable returns the groups. The file is embedded in the binary, and a
// test checks it, so an error is a build defect.
func groupTable() *groupSet {
	groupsOnce.Do(func() { groupsSet, groupsErr = parseGroupFile(groupsYAML) })
	if groupsErr != nil {
		panic(fmt.Sprintf("policy: the embedded group file is not valid: %v", groupsErr))
	}
	return groupsSet
}

// groupFile is the form of groups/groups.yaml.
type groupFile struct {
	Groups []struct {
		Name        string   `yaml:"name"`
		Description string   `yaml:"description"`
		Docs        string   `yaml:"docs"`
		Note        string   `yaml:"note"`
		Include     []string `yaml:"include"`
		Hosts       []string `yaml:"hosts"`
		Downloads   []struct {
			Host  string   `yaml:"host"`
			Paths []string `yaml:"paths"`
		} `yaml:"downloads"`
	} `yaml:"groups"`
}

// parseGroupFile parses a group file and compiles the rules of each group. A
// group can include the hosts of the groups before it.
func parseGroupFile(data []byte) (*groupSet, error) {
	var f groupFile
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	set := &groupSet{byName: map[string]*groupEntry{}}
	for i, in := range f.Groups {
		if err := validateGroupName(in.Name); err != nil {
			return nil, fmt.Errorf("group %d: %w", i+1, err)
		}
		if set.byName[in.Name] != nil {
			return nil, fmt.Errorf("group %d: the name %q is used twice", i+1, in.Name)
		}
		g := Group{Name: in.Name, Description: in.Description, Docs: in.Docs, Note: in.Note}
		if g.Description == "" || len(g.Description) > maxGroupTextLen || len(g.Note) > maxGroupTextLen {
			return nil, fmt.Errorf("group %s: it needs a description, and no text can have more than %d characters", in.Name, maxGroupTextLen)
		}
		if u, err := url.Parse(in.Docs); err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("group %s: docs must be an https URL", in.Name)
		}
		for _, name := range in.Include {
			o := set.byName[name]
			if o == nil {
				return nil, fmt.Errorf("group %s: no group before it has the name %q", in.Name, name)
			}
			g.Hosts = append(g.Hosts, o.Hosts...)
			g.Downloads = append(g.Downloads, o.clone().Downloads...)
		}
		for _, h := range in.Hosts {
			p, err := groupHost(h)
			if err != nil {
				return nil, fmt.Errorf("group %s: %w", in.Name, err)
			}
			if slices.Contains(g.Hosts, p) {
				return nil, fmt.Errorf("group %s: the host %s is in the list twice", in.Name, p)
			}
			g.Hosts = append(g.Hosts, p)
		}
		for _, d := range in.Downloads {
			p, err := groupHost(d.Host)
			if err != nil {
				return nil, fmt.Errorf("group %s: %w", in.Name, err)
			}
			if len(d.Paths) == 0 {
				return nil, fmt.Errorf("group %s: the download host %s needs paths", in.Name, p)
			}
			g.Downloads = append(g.Downloads, GroupDownload{Host: p, Paths: d.Paths})
		}
		e := &groupEntry{Group: g, parts: groupRules(g)}
		if len(e.parts) == 0 {
			return nil, fmt.Errorf("group %s: it has no hosts", in.Name)
		}
		for _, r := range e.parts {
			r.Source = SourceUser
			c, err := compileRule(r, "r-")
			if err != nil {
				return nil, fmt.Errorf("group %s: %w", in.Name, err)
			}
			e.pats = append(e.pats, c)
		}
		set.byName[in.Name] = e
		set.names = append(set.names, in.Name)
	}
	if len(set.names) == 0 {
		return nil, errors.New("the group file has no groups")
	}
	slices.Sort(set.names)
	set.bySize = slices.Clone(set.names)
	size := func(n string) int { return len(set.byName[n].Hosts) + len(set.byName[n].Downloads) }
	slices.SortStableFunc(set.bySize, func(a, b string) int { return size(a) - size(b) })
	return set, nil
}

// groupHost checks a host of a group and adds port 443 when it has no port.
func groupHost(h string) (string, error) {
	p, err := ParsePattern(h)
	if err != nil {
		return "", err
	}
	if p.IsIP() || p.Wildcard == wildAll {
		return "", fmt.Errorf("%s is not a host name", h)
	}
	if p.Port == 0 {
		h += ":443"
	}
	return h, nil
}

// groupRules returns the rules of a group: a network rule for its hosts, and
// for each download host a bounded network rule and a bounded HTTP rule.
func groupRules(g Group) []Rule {
	var out []Rule
	if len(g.Hosts) > 0 {
		out = append(out, Rule{Action: Allow, Kind: KindNetwork, Hosts: g.Hosts})
	}
	for _, d := range g.Downloads {
		out = append(out,
			Rule{Action: Allow, Kind: KindNetwork, Hosts: []string{d.Host}, Bounded: true},
			Rule{Action: Allow, Kind: KindHTTP, Hosts: []string{d.Host}, Methods: downloadMethods, Paths: d.Paths, Bounded: true})
	}
	return out
}

// validateGroupName checks the name of a group: letters in lower case,
// digits and hyphens.
func validateGroupName(s string) error {
	if s == "" || len(s) > maxGroupNameLen {
		return fmt.Errorf("a group name must have 1 to %d characters", maxGroupNameLen)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && (c != '-' || i == 0) {
			return fmt.Errorf("group name %q can have only lower case letters, digits and hyphens", clipText(s))
		}
	}
	return nil
}

// CheckGroups returns an error when a list of group names is not valid for a
// rule. The error names the groups that Sandpit does not know.
func CheckGroups(names []string) error {
	if len(names) == 0 {
		return errors.New("a group rule needs at least one group; \"sandpit policy groups\" lists the groups")
	}
	if len(names) > maxGroupsPerRule {
		return fmt.Errorf("a group rule can have at most %d groups", maxGroupsPerRule)
	}
	set := groupTable()
	for _, n := range names {
		if set.byName[n] != nil {
			continue
		}
		msg := fmt.Sprintf("this version of Sandpit has no group %q", clipText(n))
		if s := set.similar(n); s != "" {
			msg += fmt.Sprintf(" (did you mean %s?)", s)
		}
		return errors.New(msg + "; \"sandpit policy groups\" lists the groups")
	}
	return nil
}

// similar returns the name of a group that the user can have meant, or "".
func (s *groupSet) similar(name string) string {
	name = strings.ToLower(name)
	for _, n := range s.names {
		if n == name {
			return n
		}
	}
	if len(name) < 3 {
		return ""
	}
	for _, n := range s.names {
		if strings.HasPrefix(n, name) || strings.HasPrefix(name, n) {
			return n
		}
	}
	if m := nearest.Matches(name, s.names); len(m) > 0 {
		return m[0] // A typing error, for example "playwrihgt".
	}
	return ""
}

// compileGroups completes the compilation of a group rule: it checks the
// names, and makes the parts of the rule. c has a valid source and scope.
func compileGroups(c *cRule, idPrefix string) (*cRule, error) {
	switch c.Source {
	case SourceUser, SourceApproval, SourceEnv:
	default:
		return nil, fmt.Errorf("a rule with the source %s cannot have groups; give the hosts", c.Source)
	}
	if c.Action != Allow {
		return nil, errors.New("a group rule can only allow; to deny hosts, use a network rule with the hosts")
	}
	if len(c.Methods) > 0 || len(c.Paths) > 0 {
		return nil, errors.New("methods and paths are only for http rules")
	}
	if err := CheckGroups(c.Groups); err != nil {
		return nil, err
	}
	names := slices.Compact(slices.Sorted(slices.Values(c.Groups)))
	c.hostsKey = "groups:" + strings.Join(names, ",")
	c.canon = "allow group\ngroups: " + strings.Join(names, ",") + "\nsandbox: " + c.Sandbox
	if c.Source == SourceEnv {
		c.canon += "\nsource: env"
	}
	if err := c.setID(idPrefix); err != nil {
		return nil, err
	}
	// The hosts of the group in the binary always win over the hosts that
	// the caller gives, for example in a rule that Engine.Rules returned.
	c.Hosts = nil
	for _, n := range names {
		for _, r := range groupTable().byName[n].parts {
			r.ID, r.Source, r.Sandbox = c.ID, c.Source, c.Sandbox
			part, err := compileRule(r, idPrefix)
			if err != nil {
				return nil, fmt.Errorf("group %s: %w", n, err)
			}
			part.parent, part.group = c, n
			c.parts = append(c.parts, part)
			if part.Kind != KindNetwork {
				continue
			}
			for i, h := range part.Hosts {
				if !slices.Contains(c.Hosts, h) {
					c.Hosts = append(c.Hosts, h)
					c.pats = append(c.pats, part.pats[i])
				}
			}
		}
	}
	return c, nil
}

// each calls fn for the rule, or for each part of a group rule. It returns
// false when fn stopped it.
func (c *cRule) each(fn func(*cRule) bool) bool {
	if c.Kind != KindGroup {
		return fn(c)
	}
	for _, p := range c.parts {
		if !fn(p) {
			return false
		}
	}
	return true
}

// markBounded marks the rules of a preset for a host with an HTTP rule as
// bounded. A preset opens a host for some requests with two rules that have
// the same host pattern: allow: network and allow: http.
func markBounded(rules []*cRule) error {
	httpHosts, netHosts := map[string]bool{}, map[string]bool{}
	for _, r := range rules {
		for _, p := range r.pats {
			if r.Kind == KindHTTP {
				httpHosts[p.String()] = true
			} else {
				netHosts[p.String()] = true
			}
		}
	}
	for i, r := range rules {
		n := 0
		for _, p := range r.pats {
			if r.Kind == KindHTTP && !netHosts[p.String()] {
				return fmt.Errorf("rule %d: no network rule opens the host %s of the http rule", i+1, p.String())
			}
			if r.Kind == KindHTTP || httpHosts[p.String()] {
				n++
			}
		}
		if n != 0 && n != len(r.pats) {
			return fmt.Errorf("rule %d: only some of its hosts have an http rule; put these hosts into their own rule", i+1)
		}
		r.Bounded = n != 0
	}
	return nil
}

// HostRules returns the rules that apply to the sandbox, with the rules of
// the preset, in a form that a caller can match with a host: network rules
// and HTTP rules only. Each group rule is replaced by the rules of its
// groups, which have its ID. A caller must skip the bounded HTTP rules when
// it narrows an allow that a bounded network rule did not make (see
// Rule.Bounded).
func (e *Engine) HostRules(sandbox string) []Rule {
	var out []Rule
	for _, r := range e.impl.rules(sandbox, true) {
		if r.Kind != KindGroup {
			out = append(out, r)
			continue
		}
		for _, n := range r.Groups {
			g := groupTable().byName[n]
			if g == nil {
				continue
			}
			for _, p := range g.parts {
				p.ID, p.Source, p.Sandbox, p.CreatedAt = r.ID, r.Source, r.Sandbox, r.CreatedAt
				out = append(out, cloneRule(p))
			}
		}
	}
	return out
}
