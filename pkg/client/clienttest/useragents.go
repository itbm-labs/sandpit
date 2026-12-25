package clienttest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"weak"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agentdef/agentapi"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The agents: the built-in agents of Sandpit and the agent files.
//
// The fake checks an agent file with the parser of the daemon, and keeps the
// text in memory. AddAgentFile adds one, and AgentFiles returns them.
// SetAgentInfo gives the answer for one agent. After SetNoAgents, the
// endpoints answer as a daemon that does not have them.
//
//   - GET /v1/agents and GET /v1/agents/{name}: the template fields come
//     from Settings and Templates, as in the daemon. The versions of the
//     built-in agents come from Agents (agents.go). An unknown agent gives
//     404.
//   - POST /v1/agents: a file that is not valid gives 400, and a file for an
//     agent that has one gives 409, unless replace is true.
//   - DELETE /v1/agents/{name}: an agent with no file gives 404.

// agentFileData is the agent data of one fake daemon. Use it only with s.mu
// held.
type agentFileData struct {
	files map[string]api.AgentAdd
	infos map[string]api.AgentInfo
	none  bool
}

// agentFileTable holds the agent data of each fake daemon, as volumeTable
// holds the volumes.
var agentFileTable = struct {
	mu   sync.Mutex
	data map[weak.Pointer[Server]]*agentFileData
}{data: map[weak.Pointer[Server]]*agentFileData{}}

// agentFilesOf returns the agent data of s. The caller holds s.mu.
func (s *Server) agentFilesOf() *agentFileData {
	key := weak.Make(s)
	agentFileTable.mu.Lock()
	defer agentFileTable.mu.Unlock()
	d, ok := agentFileTable.data[key]
	if !ok {
		d = &agentFileData{files: map[string]api.AgentAdd{}, infos: map[string]api.AgentInfo{}}
		agentFileTable.data[key] = d
		runtime.AddCleanup(s, func(k weak.Pointer[Server]) {
			agentFileTable.mu.Lock()
			delete(agentFileTable.data, k)
			agentFileTable.mu.Unlock()
		}, key)
	}
	return d
}

// AddAgentFile adds an agent file. It panics when the file is not valid. Do
// not call it under Lock.
func (s *Server) AddAgentFile(text string) {
	def, err := agentdef.Parse("agent.yaml", []byte(text))
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentFilesOf().files[def.Name] = api.AgentAdd{Definition: text}
}

// AgentFiles returns the agent files by the name of the agent, as a client
// sent them. Do not call it under Lock.
func (s *Server) AgentFiles() map[string]api.AgentAdd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.agentFilesOf().files)
}

// SetAgentInfo sets the answer for the agent info.Name. Do not call it under
// Lock.
func (s *Server) SetAgentInfo(info api.AgentInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentFilesOf().infos[info.Name] = info
}

// SetNoAgents makes the fake answer as an older daemon, which does not have
// the endpoints of the agents. A daemon without the feature
// api.FeatureAgentVersions does the same. Do not call it under Lock.
func (s *Server) SetNoAgents() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentFilesOf().none = true
}

// noAgents answers for a daemon that does not have the endpoints. The caller
// holds s.mu.
func (s *Server) noAgents(w http.ResponseWriter, r *http.Request) bool {
	if !s.agentFilesOf().none && s.hasFeatureLocked(api.FeatureAgentVersions) {
		return false
	}
	writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("no API endpoint %s %s", r.Method, r.URL.Path), "")
	return true
}

// agentInfo returns an agent, or false. The caller holds s.mu.
func (s *Server) agentInfo(name string) (api.AgentInfo, bool) {
	d := s.agentFilesOf()
	if info, ok := d.infos[name]; ok {
		return info, true
	}
	ag, builtin := agents.Lookup(name)
	builtin = builtin && ag.Available()
	info := api.AgentInfo{Name: name, Source: api.AgentSourceBuiltin}
	var def *agentdef.Definition
	if f, ok := d.files[name]; ok {
		var err error
		if def, err = agentdef.Parse(name+agentdef.Extension, []byte(f.Definition)); err != nil {
			return info, false
		}
		ag = def.Adapter(nil)
		info.Source = api.AgentSourceUser
		info.File = ptr("/var/lib/sandpit/agents/" + name + agentdef.Extension)
		info.Definition = ptr(f.Definition)
		if builtin {
			info.Overrides = ptr(true)
		}
	} else if !builtin {
		return info, false
	}
	s.fillAgentTemplate(&info, ag, def)
	agentapi.Fill(&info, ag, def)
	if def == nil || def.Extends == name && !info.CustomTemplate {
		s.fillAgentVersion(&info)
	}
	return info, true
}

// fillAgentTemplate sets the template fields of an agent. The template is
// that of the file, else that of the settings, else the one that Sandpit
// gives the agent. The caller holds s.mu.
func (s *Server) fillAgentTemplate(info *api.AgentInfo, ag agents.Agent, def *agentdef.Definition) {
	if def != nil && len(def.Kits) > 0 {
		info.CustomTemplate = true
		return
	}
	ds := s.settingsLocked()
	base := officialtemplates.BaseImage("")
	if ds.TemplatesBaseImage != nil {
		base = officialtemplates.BaseImage(*ds.TemplatesBaseImage)
	}
	ref := ag.TemplateFor(base)
	if ds.Agents != nil && (*ds.Agents)[ag.Name] != "" {
		ref, info.CustomTemplate = (*ds.Agents)[ag.Name], true
	}
	switch {
	case def == nil:
	case def.Image != "":
		ref, info.CustomTemplate = def.Image, true
	case def.Build != nil:
		ref, info.CustomTemplate = def.Build.Ref(ag.Name, ref), true
	}
	info.Template = ptr(ref)
	if id := s.templateID(ref); id != "" {
		info.TemplateReady, info.TemplateId = true, ptr(id)
	}
}

// fillAgentVersion adds the entry of Agents for a built-in agent, also with
// an agent file that does not give the template. The caller holds s.mu.
func (s *Server) fillAgentVersion(info *api.AgentInfo) {
	i := slices.IndexFunc(s.Agents, func(a api.AgentInfo) bool { return a.Name == info.Name })
	if i < 0 {
		return
	}
	a := s.Agents[i]
	info.VersionSetting, info.Version, info.PinnedVersion = a.VersionSetting, a.Version, a.PinnedVersion
	info.LatestVersion, info.CheckedAt = a.LatestVersion, a.CheckedAt
	if a.Description != "" {
		info.Description = a.Description
	}
	if a.TemplateBases != nil {
		info.TemplateBases = a.TemplateBases
	}
	if a.CustomTemplate {
		info.CustomTemplate = true
	}
	if a.Template != nil {
		info.Template, info.TemplateReady, info.TemplateId = a.Template, a.TemplateReady, a.TemplateId
		if id := s.templateID(*a.Template); id != "" {
			info.TemplateReady, info.TemplateId = true, ptr(id)
		}
	} else if a.TemplateReady {
		info.TemplateReady, info.TemplateId = true, a.TemplateId
	}
}

// templateID returns the ID of the template with the reference ref, or "".
// The caller holds s.mu.
func (s *Server) templateID(ref string) string {
	want, err := imageref.Normalise(ref)
	if err != nil {
		return ""
	}
	for _, t := range s.Templates {
		if n, err := imageref.Normalise(t.Ref); err == nil && n == want {
			return t.Id
		}
	}
	return ""
}

// GetAgent implements api.ServerInterface.
func (s *Server) GetAgent(w http.ResponseWriter, r *http.Request, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w, r) {
		return
	}
	info, ok := s.agentInfo(name)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("no agent %q", name), "To add an agent of your own, run: sandpit agent add FILE")
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// AddAgent implements api.ServerInterface.
func (s *Server) AddAgent(w http.ResponseWriter, r *http.Request, _ api.AddAgentParams) {
	var req api.AgentAdd
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the request body is not valid JSON", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w, r) {
		return
	}
	def, err := agentdef.Parse("", []byte(req.Definition))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the agent file is not valid: "+err.Error(), "Correct the file.")
		return
	}
	d := s.agentFilesOf()
	if _, ok := d.files[def.Name]; ok && (req.Replace == nil || !*req.Replace) {
		writeError(w, http.StatusConflict, "conflict", "an agent file for this agent exists", "To replace the file, use: sandpit agent add --replace")
		return
	}
	d.files[def.Name] = req
	info, _ := s.agentInfo(def.Name)
	writeJSON(w, http.StatusCreated, info)
}

// RemoveAgent implements api.ServerInterface.
func (s *Server) RemoveAgent(w http.ResponseWriter, r *http.Request, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w, r) {
		return
	}
	d := s.agentFilesOf()
	if _, ok := d.files[name]; !ok {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("no agent %q", name), "See the agents with: sandpit agent ls")
		return
	}
	delete(d.files, name)
	w.WriteHeader(http.StatusNoContent)
}
