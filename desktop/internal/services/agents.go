package services

import (
	"context"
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
	// another Sandpit version or base image, so nothing can make it.
	TemplateUnavailable TemplateState = "unavailable"
)

// AgentTemplate is the template that a new sandbox of an agent uses.
type AgentTemplate struct {
	// Agent is the name of the agent, for example claude.
	Agent string `json:"agent"`
	// Ref is the template reference.
	Ref string `json:"ref"`
	// Official is the name of the official agent template of Ref, for
	// example claude-code. It is empty for another template.
	Official string `json:"official,omitempty"`
	// State tells if the host has the template.
	State TemplateState `json:"state"`
}

// AgentTemplates is the result of TemplateService.Agents.
type AgentTemplates struct {
	// BaseImage is the base image of the official agent templates. The
	// shell uses it with no other template.
	BaseImage string `json:"base_image"`
	// BaseReady tells that the host has the base image. Without it, the
	// first build also downloads the base image.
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
	out := &AgentTemplates{BaseImage: cleanText(h.base, 512), BaseReady: h.has(h.base)}
	own := map[string]templateNeed{}
	var names []string
	// An older daemon has no agent files, and does not have the call.
	list, _ := s.d.Client.ListAgents(ctx)
	for _, ag := range list {
		if ag.Source == api.AgentSourceUser && deref(ag.Error) == "" && agentName.MatchString(ag.Name) && len(own) < maxAgents {
			own[ag.Name] = h.needOwn(&ag)
			names = append(names, ag.Name)
		}
	}
	add := func(agent string) {
		n, ok := own[agent]
		if !ok {
			n = h.need(agent, "")
		}
		delete(own, agent)
		at := AgentTemplate{Agent: agent, Ref: cleanText(n.ref, 512), State: n.state}
		if n.build != nil {
			at.Official = n.build.Name
		}
		out.Agents = append(out.Agents, at)
	}
	for _, t := range officialtemplates.All() {
		add(t.Agent)
	}
	add(shellAgent)
	for _, name := range names {
		if _, ok := own[name]; ok {
			add(name)
		}
	}
	return out, nil
}

// hostTemplates is what the daemon tells about the templates of the host:
// the settings that select a template, and the templates of the store.
type hostTemplates struct {
	base   string
	agents map[string]string
	refs   map[string]bool
}

// loadHostTemplates asks the daemon for its settings and its templates.
func loadHostTemplates(ctx context.Context, d *Deps) (*hostTemplates, error) {
	ds, err := d.Client.DaemonSettings(ctx)
	if err != nil {
		return nil, err
	}
	list, err := d.Client.ListTemplates(ctx)
	if err != nil {
		return nil, err
	}
	return newHostTemplates(ds, list), nil
}

func newHostTemplates(ds *api.DaemonSettings, list []api.Template) *hostTemplates {
	h := &hostTemplates{base: officialtemplates.BaseImage(""), refs: map[string]bool{}}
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

// has tells if the host has the template ref.
func (h *hostTemplates) has(ref string) bool {
	n, err := imageref.Normalise(strings.TrimSpace(ref))
	return err == nil && h.refs[n]
}

// templateNeed is the template that a new sandbox needs.
type templateNeed struct {
	ref   string
	state TemplateState
	// build is the official agent template of ref, or nil.
	build *officialtemplates.Template
}

// needOwn returns the template of a new sandbox of an agent with an agent
// file. The app cannot read the file, so the daemon tells the template.
func (h *hostTemplates) needOwn(ag *api.AgentInfo) templateNeed {
	if name := deref(ag.OfficialTemplate); name != "" {
		// The agent file uses an official agent template that is not there.
		if ref, err := officialtemplates.RefFor(name, h.base); err == nil {
			return h.need(ag.Name, ref)
		}
	}
	n := templateNeed{ref: deref(ag.Template), state: TemplateReady}
	if !ag.TemplateReady && n.ref != "" {
		n.state = TemplateDownload
	}
	return n
}

// need returns the template of a new sandbox of a built-in agent. request is the
// template of the create request, or "".
func (h *hostTemplates) need(agent, request string) templateNeed {
	ref, build := officialtemplates.Choose(agent, request, h.agents[agent], h.base)
	n := templateNeed{ref: ref, build: build}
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
