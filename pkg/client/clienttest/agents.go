package clienttest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Agents.
//
// GET /v1/agents gives all agents (useragents.go). Agents has the versions of
// the built-in agents, and can give an agent another template. With
// check=true, each agent of AgentNewest first gets its latest_version, and
// each agent of AgentCheckErrors its check_error.
//
// POST /v1/agents/{name}/update refuses an unknown agent and an agent with
// no pinned_version (400), and an agent with a custom template (409). The
// operation of the kind agent.update ends as the other operations do
// (OpPolls): the agent then has the version of the request, and Templates
// has its template. With no version, the agent gets the version of
// AgentNewest. With FailUpdate, the operation fails with that error
// instead. AgentUpdates records each accepted request.
//
// POST /v1/templates/pull with an agent refuses an agent with no official
// template (400). The operation adds the official template on the base image
// of the request, or of the settings. With no base image in both, an agent
// of Agents gets its Template. Pulls records "<agent>@<base>".

// AgentUpdate is a request to update an agent.
type AgentUpdate struct {
	Name string
	// Version is the version of the request, or empty.
	Version string
}

// defaultAgents returns the first value of Agents.
func defaultAgents() []api.AgentInfo {
	agent := func(name, description, version string) api.AgentInfo {
		return api.AgentInfo{Name: name, Description: description, VersionSetting: ptr("pinned"), Version: &version, PinnedVersion: &version}
	}
	return []api.AgentInfo{
		agent("claude", "Claude Code", "2.1.0"),
		agent("codex", "OpenAI Codex CLI", "0.100.0"),
	}
}

// ListAgents implements api.ServerInterface.
func (s *Server) ListAgents(w http.ResponseWriter, r *http.Request, params api.ListAgentsParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w, r) {
		return
	}
	check := params.Check != nil && *params.Check
	if check {
		for i := range s.Agents {
			if v := s.AgentNewest[s.Agents[i].Name]; v != "" {
				s.Agents[i].LatestVersion, s.Agents[i].CheckedAt = &v, ptr(time.Now().UTC())
			}
		}
	}
	d := s.agentFilesOf()
	names := map[string]bool{}
	for _, a := range agents.Builtin() {
		if a.Available() {
			names[a.Name] = true
		}
	}
	for n := range d.files {
		names[n] = true
	}
	for n := range d.infos {
		names[n] = true
	}
	out := []api.AgentInfo{}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		info, ok := s.agentInfo(n)
		if !ok {
			continue
		}
		info.Definition = nil
		if e := s.AgentCheckErrors[n]; e != "" && check {
			info.CheckError = &e
		}
		out = append(out, info)
	}
	writeJSON(w, http.StatusOK, out)
}

// UpdateAgent implements api.ServerInterface.
func (s *Server) UpdateAgent(w http.ResponseWriter, r *http.Request, name string, _ api.UpdateAgentParams) {
	var req api.AgentUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is not valid JSON", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w, r) {
		return
	}
	i := slices.IndexFunc(s.Agents, func(a api.AgentInfo) bool { return a.Name == name })
	info, known := s.agentInfo(name)
	switch {
	case !known:
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("unknown agent %q", name), "")
		return
	case i < 0 || info.PinnedVersion == nil:
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the agent %s has no version", name), "")
		return
	case info.CustomTemplate:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the settings have a template for the agent %s, so Sandpit cannot change its version", name), "")
		return
	}
	version := ""
	if req.Version != nil {
		version = *req.Version
	}
	s.AgentUpdates = append(s.AgentUpdates, AgentUpdate{name, version})
	fail, warnings := s.FailUpdate, s.PullWarnings
	op := s.newOp(api.OperationKindAgentUpdate, name, func(op *api.Operation) {
		if fail != nil {
			op.State, op.Error = api.OperationStateFailed, fail
			return
		}
		a := &s.Agents[i]
		setting, v := version, version
		switch version {
		case "pinned":
			v = *a.PinnedVersion
		case "", "latest":
			if v = s.AgentNewest[name]; v == "" {
				v = *a.PinnedVersion
			}
			a.LatestVersion, a.CheckedAt = ptr(v), ptr(time.Now().UTC())
			if version == "" && *a.VersionSetting != "latest" {
				if setting = v; v == *a.PinnedVersion {
					setting = "pinned"
				}
			}
		}
		if setting == "" {
			setting = *a.VersionSetting
		}
		ref := fmt.Sprintf("%s/%s:%s", officialRegistry, name, strings.ReplaceAll(v, ".", "-"))
		t := api.Template{
			Id: fmt.Sprintf("%012d", len(s.Templates)+1), Ref: ref, Digest: "sha256:" + strings.Repeat("ab", 32),
			SizeBytes: 1 << 20, PulledAt: time.Now().UTC(), Agent: &name, AgentVersion: &v,
		}
		if j := slices.IndexFunc(s.Templates, func(t api.Template) bool { return t.Ref == ref }); j >= 0 {
			t = s.Templates[j]
		} else {
			s.Templates = append(s.Templates, t)
		}
		a.VersionSetting, a.Version, a.Template, a.TemplateReady, a.TemplateId = &setting, &v, &ref, true, &t.Id
		op.Template = &t
		if len(warnings) > 0 {
			op.Warnings = &warnings
		}
	})
	writeJSON(w, http.StatusAccepted, op)
}

// pullAgent answers POST /v1/templates/pull for the agent name on the base
// image base.
func (s *Server) pullAgent(w http.ResponseWriter, name, base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tp, ok := officialtemplates.ForAgent(name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the agent %q has no template of its own", name), "")
		return
	}
	image := base
	if image == "" && s.Settings.TemplatesBaseImage != nil {
		image = *s.Settings.TemplatesBaseImage
	}
	ref, err := tp.Ref(officialtemplates.BaseImage(image))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	t := api.Template{
		Id: fmt.Sprintf("%012d", len(s.Templates)+1), Ref: ref, Digest: "sha256:" + strings.Repeat("ab", 32),
		SizeBytes: 1 << 20, PulledAt: time.Now().UTC(), Agent: &name,
	}
	if i := slices.IndexFunc(s.Agents, func(a api.AgentInfo) bool { return a.Name == name }); i >= 0 {
		a := s.Agents[i]
		t.AgentVersion = a.Version
		if image == "" && !a.CustomTemplate && a.Template != nil {
			t.Ref = *a.Template
		}
	}
	if s.PullDigest != "" {
		t.Digest = s.PullDigest
	}
	s.Pulls = append(s.Pulls, name+"@"+base)
	s.showPull(s.pullOp(w, name, t), &tp)
}
