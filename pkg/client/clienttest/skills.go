package clienttest

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/skills"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Skills. The fake keeps them with the store of the daemon in its temporary
// folder, so it checks the files as the daemon does. It does not check the
// names of the agents.

// skillStore returns the store. A fake of StartAt makes its folder.
func (s *Server) skillStore() (*skills.Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == "" {
		dir, err := os.MkdirTemp("", "sp")
		if err != nil {
			return nil, err
		}
		s.dir = dir
	}
	return skills.NewStore(filepath.Join(s.dir, "skills")), nil
}

// ListSkills implements api.ServerInterface.
func (s *Server) ListSkills(w http.ResponseWriter, _ *http.Request) {
	out := api.SkillList{Items: []api.Skill{}}
	st, err := s.skillStore()
	if err == nil {
		var list []skills.Skill
		list, err = st.List()
		for _, sk := range list {
			out.Items = append(out.Items, apiSkill(sk))
		}
	}
	if err != nil {
		writeSkillError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// AddSkill implements api.ServerInterface.
func (s *Server) AddSkill(w http.ResponseWriter, r *http.Request, p api.AddSkillParams) {
	sk := skills.Skill{Name: deref(p.Name), Source: p.Source, Commit: deref(p.Commit), Ref: deref(p.Ref), Path: deref(p.Path),
		Scope: string(deref(p.Scope)), Workspace: deref(p.Workspace)}
	if sk.Scope == "" {
		sk.Scope = skills.ScopeUser
	}
	if v := deref(p.Agents); v != "" {
		sk.Agents = strings.Split(v, ",")
	}
	st, err := s.skillStore()
	if err == nil {
		sk, err = st.Put(sk, r.Body, deref(p.Replace))
	}
	if err != nil {
		writeSkillError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apiSkill(sk))
}

// DeleteSkill implements api.ServerInterface.
func (s *Server) DeleteSkill(w http.ResponseWriter, _ *http.Request, name string, p api.DeleteSkillParams) {
	scope := string(deref(p.Scope))
	if scope == "" {
		scope = skills.ScopeUser
	}
	st, err := s.skillStore()
	if err == nil {
		_, err = st.Remove(name, scope, deref(p.Workspace))
	}
	if err != nil {
		writeSkillError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeSkillError(w http.ResponseWriter, err error) {
	e := api.Error{Code: "internal", Message: err.Error()}
	switch {
	case errors.Is(err, skills.ErrInvalid):
		e.Code = "invalid_argument"
	case errors.Is(err, skills.ErrExists):
		e.Code, e.Hint = "conflict", ptr("Replace it with replace=true (sandpit skill add --replace), or remove it first.")
	case errors.Is(err, skills.ErrNotFound):
		e.Code = "not_found"
	}
	writeAPIError(w, &e)
}

func apiSkill(sk skills.Skill) api.Skill {
	out := api.Skill{Name: sk.Name, Source: sk.Source, Digest: sk.Digest, Scope: api.SkillScope(sk.Scope), Files: sk.Files, Bytes: sk.Bytes,
		AddedAt: sk.Added, UpdatedAt: sk.Updated}
	for _, f := range []struct {
		v  string
		to **string
	}{{sk.Description, &out.Description}, {sk.License, &out.License}, {sk.Commit, &out.Commit}, {sk.Ref, &out.Ref}, {sk.Path, &out.Path}, {sk.Workspace, &out.Workspace}} {
		if f.v != "" {
			*f.to = ptr(f.v)
		}
	}
	if len(sk.Agents) > 0 {
		out.Agents = &sk.Agents
	}
	return out
}
