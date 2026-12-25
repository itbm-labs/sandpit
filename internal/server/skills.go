package server

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/skills"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The skills of the user. POST /v1/skills reads the files as a tar stream
// from the request body, and package skills checks each name and size.

// SkillStore holds the skills (Options.Skills). *skills.Store satisfies it.
// With nil, the routes answer 503.
type SkillStore interface {
	List() ([]skills.Skill, error)
	Put(sk skills.Skill, r io.Reader, replace bool) (skills.Skill, error)
	Remove(name, scope, workspace string) (skills.Skill, error)
}

// ListSkills implements api.ServerInterface.
func (s *server) ListSkills(w http.ResponseWriter, r *http.Request) {
	st, ok := s.skillStore(w, r)
	if !ok {
		return
	}
	list, err := st.List()
	if err != nil {
		s.writeError(w, r, skillError(err))
		return
	}
	out := api.SkillList{Items: make([]api.Skill, 0, len(list))}
	for _, sk := range list {
		out.Items = append(out.Items, apiSkill(sk))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) skillStore(w http.ResponseWriter, r *http.Request) (SkillStore, bool) {
	if s.opts.Skills == nil {
		s.writeError(w, r, unavailable("the skill store is not available"))
		return nil, false
	}
	return s.opts.Skills, true
}

// AddSkill implements api.ServerInterface.
func (s *server) AddSkill(w http.ResponseWriter, r *http.Request, p api.AddSkillParams) {
	st, ok := s.skillStore(w, r)
	if !ok {
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/x-tar" {
		s.writeError(w, r, newError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid, "the request body must be a tar stream (Content-Type: application/x-tar)"))
		return
	}
	sk := skills.Skill{Name: deref(p.Name), Source: p.Source, Commit: deref(p.Commit), Ref: deref(p.Ref), Path: deref(p.Path),
		Scope: skillScope(p.Scope), Workspace: deref(p.Workspace)}
	if sk.Name != "" {
		if err := skills.CheckName(sk.Name); err != nil {
			s.writeError(w, r, skillError(err))
			return
		}
	}
	if sk.Workspace != "" && (!filepath.IsAbs(sk.Workspace) || filepath.Clean(sk.Workspace) != sk.Workspace) {
		s.writeError(w, r, invalid("the workspace must be an absolute and clean path on the daemon host"))
		return
	}
	for name := range strings.SplitSeq(deref(p.Agents), ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		ag, ok := agents.Lookup(name)
		if ok {
			_, ok = agents.SkillFolder(ag)
		}
		if !ok {
			s.writeError(w, r, invalid("the agent %q does not exist, or it reads no skills", cleanParam(name)).withHint("Show the agents: sandpit agent ls"))
			return
		}
		sk.Agents = append(sk.Agents, ag.Name)
	}
	body := &importBody{r: http.MaxBytesReader(w, r.Body, skills.MaxStream), rc: http.NewResponseController(w)}
	defer body.done()
	got, err := st.Put(sk, body, deref(p.Replace))
	if err != nil {
		if body.tooLarge {
			s.writeError(w, r, newError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid, "the skill is larger than %d MiB", skills.MaxBytes>>20))
			return
		}
		s.writeError(w, r, skillError(err))
		return
	}
	s.log.Info("skill added", "skill", got.Name, "scope", got.Scope, "digest", got.Digest)
	writeJSON(w, http.StatusOK, apiSkill(got))
}

// DeleteSkill implements api.ServerInterface.
func (s *server) DeleteSkill(w http.ResponseWriter, r *http.Request, name string, p api.DeleteSkillParams) {
	st, ok := s.skillStore(w, r)
	if !ok {
		return
	}
	got, err := st.Remove(name, skillScope(p.Scope), deref(p.Workspace))
	if err != nil {
		s.writeError(w, r, skillError(err))
		return
	}
	s.log.Info("skill removed", "skill", got.Name, "scope", got.Scope)
	w.WriteHeader(http.StatusNoContent)
}

// skillScope returns the scope of a request. The default is user.
func skillScope(v *api.SkillScope) string {
	if v == nil || *v == "" {
		return skills.ScopeUser
	}
	return string(*v)
}

// skillError maps an error of the store.
func skillError(err error) error {
	switch {
	case errors.Is(err, skills.ErrInvalid):
		return invalid("%s", err.Error())
	case errors.Is(err, skills.ErrExists):
		return newError(http.StatusConflict, sandbox.CodeConflict, "%s", err.Error()).withHint("Replace it with replace=true (sandpit skill add --replace), or remove it first.")
	case errors.Is(err, skills.ErrNotFound):
		return newError(http.StatusNotFound, sandbox.CodeNotFound, "%s", err.Error()).withHint("Show the skills: sandpit skill ls")
	case errors.Is(err, context.Canceled):
		return err
	}
	return newError(http.StatusInternalServerError, sandbox.CodeInternal, "the skill store failed: %s", err.Error())
}

func apiSkill(sk skills.Skill) api.Skill {
	out := api.Skill{Name: sk.Name, Source: sk.Source, Digest: sk.Digest, Scope: api.SkillScope(sk.Scope), Files: sk.Files, Bytes: sk.Bytes,
		AddedAt: sk.Added, UpdatedAt: sk.Updated, Description: ptrIf(sk.Description), License: ptrIf(sk.License), Commit: ptrIf(sk.Commit),
		Ref: ptrIf(sk.Ref), Path: ptrIf(sk.Path), Workspace: ptrIf(sk.Workspace)}
	if len(sk.Agents) > 0 {
		out.Agents = &sk.Agents
	}
	return out
}
