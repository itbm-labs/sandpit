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
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The agents: the built-in agents of Sandpit and the agent files.
//
// The fake checks an agent file with the parser of the daemon, and keeps the
// text in memory. AddAgentFile adds one, and AgentFiles returns them.
// SetAgentInfo gives the answer for one agent. After SetNoAgents, the
// endpoints answer as a daemon that does not have them.
//
//   - GET /v1/agents and GET /v1/agents/{name}: a built-in agent has its
//     template on the host. An unknown agent gives 404.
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
// the endpoints of the agents. Do not call it under Lock.
func (s *Server) SetNoAgents() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentFilesOf().none = true
}

// noAgents answers for a daemon that does not have the endpoints. The caller
// holds s.mu.
func (s *Server) noAgents(w http.ResponseWriter) bool {
	if !s.agentFilesOf().none {
		return false
	}
	http.Error(w, "404 page not found", http.StatusNotFound)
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
	info := api.AgentInfo{Name: name, Source: api.AgentSourceBuiltin, TemplateReady: true, Template: ptr("ghcr.io/itbm-labs/sandpit/" + name + ":1")}
	if f, ok := d.files[name]; ok {
		def, err := agentdef.Parse(name+agentdef.Extension, []byte(f.Definition))
		if err != nil {
			return info, false
		}
		ag = def.Adapter(nil)
		info.Source = api.AgentSourceUser
		info.File = ptr("/var/lib/sandpit/agents/" + name + agentdef.Extension)
		info.Definition = ptr(f.Definition)
		if builtin {
			info.Overrides = ptr(true)
		}
		if def.Extends != "" {
			info.Extends = ptr(def.Extends)
		}
		if def.Image != "" {
			info.Template, info.CustomTemplate = ptr(def.Image), true
		}
		if def.Build != nil {
			info.Template, info.CustomTemplate, info.TemplateReady = ptr("sandpit.invalid/agents/"+name+":fake"), true, false
			b := &api.AgentBuild{Install: []api.AgentInstall{}}
			for _, in := range def.Build.Install {
				b.Install = append(b.Install, api.AgentInstall{Run: in.Run, User: api.AgentInstallUser(in.User)})
			}
			info.Build = b
		}
		if len(def.Kits) > 0 {
			list := []api.KitRefArgs{}
			for _, k := range def.Kits {
				list = append(list, api.KitRefArgs{Ref: k.Ref})
			}
			info.Kits, info.Template, info.CustomTemplate, info.TemplateReady = &list, nil, true, false
		}
	} else if !builtin {
		return info, false
	}
	info.Description = ag.Description
	info.Services, info.Hosts = ptr(ag.Services), ptr(ag.Rules)
	if len(ag.Env) > 0 {
		info.Env = ptr(ag.Env)
	}
	if info.Kits == nil {
		info.Command, info.PermissionFlags = ptr(ag.Command), ptr(ag.PermissionFlags)
		if len(ag.Prompt) > 0 {
			info.Prompt = ptr(ag.Prompt)
		}
	}
	return info, true
}

// ListAgents implements api.ServerInterface.
func (s *Server) ListAgents(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w) {
		return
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
		if info, ok := s.agentInfo(n); ok {
			info.Definition = nil
			out = append(out, info)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GetAgent implements api.ServerInterface.
func (s *Server) GetAgent(w http.ResponseWriter, _ *http.Request, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w) {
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
	if s.noAgents(w) {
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
func (s *Server) RemoveAgent(w http.ResponseWriter, _ *http.Request, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noAgents(w) {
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
