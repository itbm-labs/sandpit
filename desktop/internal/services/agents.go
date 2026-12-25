package services

import (
	"context"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// TemplateState tells if the host has a template, and how it gets it.
type TemplateState string

// The states of a template.
const (
	// TemplateReady: the host has the template.
	TemplateReady TemplateState = "ready"
	// TemplateBuild: the template is an official agent template that the
	// first sandbox builds.
	TemplateBuild TemplateState = "build"
	// TemplateDownload: the first sandbox downloads the template.
	TemplateDownload TemplateState = "download"
	// TemplateUnavailable: the template is an official agent template of
	// another Sandpit version or base image, so the daemon cannot make it.
	TemplateUnavailable TemplateState = "unavailable"
)

// AgentTemplate is the template that a new sandbox of an agent uses.
type AgentTemplate struct {
	// Agent is the name of the agent, for example claude.
	Agent string `json:"agent"`
	// Ref is the template reference. It is empty when the daemon must ask
	// the vendor for the newest version of the agent first.
	Ref string `json:"ref"`
	// Official is the name of the official agent template of Ref, for
	// example claude-code. It is empty for another template.
	Official string `json:"official,omitempty"`
	// Version is the version of the agent in a new sandbox, or empty when it
	// is not known.
	Version string `json:"version,omitempty"`
	// State tells if the host has the template.
	State TemplateState `json:"state"`
}

// AgentTemplates is the result of TemplateService.Agents.
type AgentTemplates struct {
	// BaseImage is the base image of the official agent templates. The
	// shell uses it with no other template.
	BaseImage string `json:"base_image"`
	// BaseReady tells that the host has the base image, or an official
	// agent template that has its layers. Without it, the first build also
	// downloads the base image.
	BaseReady bool `json:"base_ready"`
	// Agents has the agents with an official template, the shell, and the
	// agents with an agent file of the user.
	Agents []AgentTemplate `json:"agents"`
}

// shellAgent is the agent with no official template.
const shellAgent = "shell"

// Agents tells for each agent which template a new sandbox uses, and if the
// host has it: the built-in agents, and the agents with an agent file of the
// user.
func (s *TemplateService) Agents(ctx context.Context) (*AgentTemplates, error) {
	h, err := loadHostTemplates(ctx, s.d)
	if err != nil {
		return nil, err
	}
	out := &AgentTemplates{BaseImage: cleanText(h.base, 512), BaseReady: h.hasBase(h.base)}
	add := func(agent string) {
		n := h.need(agent, "", false)
		out.Agents = append(out.Agents, AgentTemplate{
			Agent: agent, Ref: cleanText(n.ref, 512), Official: n.official, Version: cleanText(str(h.info[agent].Version), 64), State: n.state,
		})
	}
	for _, t := range officialtemplates.All() {
		add(t.Agent)
	}
	add(shellAgent)
	for _, name := range h.own {
		if !slices.ContainsFunc(out.Agents, func(a AgentTemplate) bool { return a.Agent == name }) {
			add(name)
		}
	}
	return out, nil
}

// hostTemplates is what the daemon tells about the templates of the host:
// the settings that select a template, the templates of the store, and the
// agents with their versions. A daemon of an earlier version does not tell
// the agents.
type hostTemplates struct {
	base   string
	agents map[string]string
	refs   map[string]bool
	info   map[string]api.AgentInfo
	// own has the agents with an agent file of the user that is valid.
	own []string
}

// loadHostTemplates asks the daemon for its settings, its templates and its
// agents.
func loadHostTemplates(ctx context.Context, d *Deps) (*hostTemplates, error) {
	ds, err := d.Client.DaemonSettings(ctx)
	if err != nil {
		return nil, err
	}
	list, err := d.Client.ListTemplates(ctx)
	if err != nil {
		return nil, err
	}
	agents, err := d.Client.ListAgents(ctx, false)
	if err != nil && AsError(err).Code != CodeNotFound {
		return nil, err
	}
	return newHostTemplates(ds, list, agents), nil
}

func newHostTemplates(ds *api.DaemonSettings, list []api.Template, agents []api.AgentInfo) *hostTemplates {
	h := &hostTemplates{base: officialtemplates.BaseImage(""), refs: map[string]bool{}, info: map[string]api.AgentInfo{}}
	for _, a := range agents {
		h.info[a.Name] = a
		if isOwn(a) && agentName.MatchString(a.Name) && len(h.own) < maxAgents {
			h.own = append(h.own, a.Name)
		}
	}
	if ds != nil && ds.TemplatesBaseImage != nil {
		h.base = officialtemplates.BaseImage(*ds.TemplatesBaseImage)
	}
	if ds != nil && ds.Agents != nil {
		h.agents = *ds.Agents
	}
	for _, t := range list {
		if n, err := imageref.Normalise(t.Ref); err == nil {
			h.refs[n] = true
		}
	}
	return h
}

// isOwn tells if the agent has a valid agent file of the user.
func isOwn(a api.AgentInfo) bool { return a.Source == api.AgentSourceUser && str(a.Error) == "" }

// has tells if the host has the template ref.
func (h *hostTemplates) has(ref string) bool {
	n, err := imageref.Normalise(strings.TrimSpace(ref))
	return err == nil && h.refs[n]
}

// hasBase tells if the host has the layers of the base image base: the image
// itself, or an official agent template on it.
func (h *hostTemplates) hasBase(base string) bool {
	if h.has(base) {
		return true
	}
	for _, t := range officialtemplates.All() {
		if ref, err := t.Ref(base); err == nil && h.has(ref) {
			return true
		}
	}
	b, ok := officialtemplates.BaseByRef(base)
	if !ok {
		return false
	}
	for _, a := range h.info {
		if a.TemplateBases != nil && slices.Contains(*a.TemplateBases, b.Name) {
			return true
		}
	}
	return false
}

// templateNeed is the template that a new sandbox needs.
type templateNeed struct {
	// ref is the template reference, or empty when it is not known.
	ref   string
	state TemplateState
	// base is the base image of an official agent template, and official its
	// name. official is empty for another template.
	base, official string
}

// needOwn returns the template of a new sandbox of an agent whose agent file
// gives the template. The app cannot read the file, so the daemon tells the
// template.
func (h *hostTemplates) needOwn(ag api.AgentInfo) templateNeed {
	ref := str(ag.Template)
	if _, _, ok := officialtemplates.ParseRef(ref); ok {
		return h.need(ag.Name, ref, false)
	}
	n := templateNeed{ref: ref, state: TemplateReady}
	if !ag.TemplateReady && ref != "" {
		n.state = TemplateDownload
	}
	return n
}

// need returns the template of a new sandbox of agent. request is the
// template of the create request, or "". display tells that the sandbox gets
// a display.
func (h *hostTemplates) need(agent, request string, display bool) templateNeed {
	info, setting := h.info[agent], h.agents[agent]
	if _, short := officialtemplates.LookupBase(request); isOwn(info) && (short || strings.TrimSpace(request) == "") {
		if info.CustomTemplate || info.Extends == nil {
			return h.needOwn(info)
		}
		// The agent uses the template and the version of the built-in agent
		// that its file extends.
		agent = *info.Extends
		if strings.TrimSpace(setting) == "" {
			setting = h.agents[agent]
		}
		if info.VersionSetting == nil {
			info.VersionSetting = h.info[agent].VersionSetting
		}
	}
	base := h.base
	b, short := officialtemplates.LookupBase(setting)
	if short {
		base = b.Ref
	}
	if display && strings.TrimSpace(request) == "" && (short || strings.TrimSpace(setting) == "") {
		// Only the full base template has the programs of a display, so the
		// daemon selects it.
		if b, ok := officialtemplates.BaseByRef(base); ok && b.Name != officialtemplates.BaseFull {
			request = officialtemplates.BaseFull
		}
	}
	b, short = officialtemplates.LookupBase(request)
	if short {
		base = b.Ref
	}
	ref, build := officialtemplates.Choose(agent, request, setting, h.base)
	n := templateNeed{ref: ref, base: base}
	if build != nil {
		n.official = build.Name
	}
	if v := str(info.VersionSetting); build != nil && v != "" && v != versionPinned && (short || strings.TrimSpace(request) == "") {
		// Only the daemon knows the name of the template with another version
		// of the agent.
		n.ref, n.state = "", TemplateBuild
		if !short {
			n.ref = str(info.Template)
		}
		if !short && info.TemplateReady || short && info.TemplateBases != nil && slices.Contains(*info.TemplateBases, b.Name) {
			n.state = TemplateReady
		}
		return n
	}
	_, _, official := officialtemplates.ParseRef(ref)
	switch {
	case h.has(ref):
		n.state = TemplateReady
	case build != nil:
		n.state = TemplateBuild
	case ref == "" || official:
		n.state = TemplateUnavailable
	default:
		n.state = TemplateDownload
	}
	return n
}

// versionPinned is the value of agents.<name>.version for the version that
// the Sandpit project tested.
const versionPinned = "pinned"
