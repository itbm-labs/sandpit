package envfile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// ModelServer is the model server of an entry (see package modelserver). The
// daemon checks that the server runs and has the model.
type ModelServer struct {
	// Provider is the name of a provider, or modelserver.None for the model
	// service of the agent.
	Provider string `json:"provider"`
	// Name is the name of the model. Empty means the only model of the
	// server.
	Name string `json:"name,omitempty"`
	// BaseURL is the URL of the server, as a program on the host uses it.
	// Empty means the usual address of the provider.
	BaseURL string `json:"base_url,omitempty"`
	// ContextWindow is the context window in tokens. 0 means the value that
	// the server tells.
	ContextWindow int `json:"context_window,omitempty"`
}

func (d *decoder) model(n *yaml.Node, field string, s *Spec) error {
	if isNull(n) {
		return nil
	}
	m := &ModelServer{}
	s.Model = m
	return d.mapping(n, field, []string{"provider", "name", "base_url", "context_window"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "provider":
			m.Provider, err = d.str(v, sub)
		case "name":
			m.Name, err = d.str(v, sub)
		case "base_url":
			m.BaseURL, err = d.str(v, sub)
		case "context_window":
			m.ContextWindow, err = d.int(v, sub)
		}
		return err
	})
}

// ask decodes the ask key. Null means that the file does not tell it.
func (d *decoder) ask(n *yaml.Node, field string) (*bool, error) {
	if isNull(n) {
		return nil, nil
	}
	v, err := d.bool(n, field)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (v *validator) model(s *Spec, field string) {
	m := s.Model
	if m == nil {
		return
	}
	names := strings.Join(modelserver.Names(), ", ") + " or " + modelserver.None
	if m.Provider == "" {
		v.add(field+".provider", "the model needs a provider: %s", names)
		return
	}
	if m.Provider == modelserver.None {
		if *m != (ModelServer{Provider: modelserver.None}) {
			v.add(field, "the provider %s means the model service of the agent, so it has no other key", modelserver.None)
		}
		return
	}
	p, ok := modelserver.Lookup(m.Provider)
	if !ok {
		v.add(field+".provider", "unknown provider %s; use %s", quote(m.Provider, 32), names)
		return
	}
	if m.Name != "" {
		if err := modelserver.CheckName(m.Name); err != nil {
			v.add(field+".name", "%v", err)
		}
	}
	if err := modelserver.CheckContext(m.ContextWindow); err != nil {
		v.add(field+".context_window", "%v", err)
	}
	if m.BaseURL != "" || len(p.URLs) == 0 {
		if _, err := modelserver.Parse(m.Provider, m.BaseURL); err != nil {
			v.add(field+".base_url", "%v", err)
		}
	}
}

// request returns the model server of a create request.
func (m *ModelServer) request() *api.ModelServer {
	if m == nil {
		return nil
	}
	out := &api.ModelServer{Provider: ptr(m.Provider)}
	if m.Name != "" {
		out.Name = ptr(m.Name)
	}
	if m.BaseURL != "" {
		out.BaseUrl = ptr(m.BaseURL)
	}
	if m.ContextWindow != 0 {
		out.ContextWindow = ptr(m.ContextWindow)
	}
	return out
}

// Prefixes of the texts of modelSensitive. Changes selects the texts with
// them.
const (
	sensitiveModel = "sends the prompts and the code"
	sensitiveAsk   = "runs the agent with no permission prompts"
)

// modelSensitive returns the texts for the user before a sandbox gets the
// model server and the permission prompts of the entry.
func (s *Spec) modelSensitive() []string {
	var out []string
	switch m := s.Model; {
	case m == nil:
	case m.Provider == modelserver.None:
		// The user can have a local model so that the code stays on the
		// computer.
		out = append(out, sensitiveModel+" of the agent to the model service of the agent, also when your setting agent_models gives a model server")
	default:
		text := sensitiveModel + " of the agent to "
		if m.Name != "" {
			text += "the model " + quote(m.Name, 256) + " on "
		}
		p, _ := modelserver.Lookup(m.Provider)
		text += p.Title
		where := m.BaseURL
		if where == "" && len(p.URLs) > 0 {
			where = p.URLs[0]
		}
		out = append(out, text+" at "+quote(where, 256))
	}
	if s.Ask != nil && !*s.Ask {
		out = append(out, sensitiveAsk+", also when your setting agent_ask keeps them")
	}
	return out
}

// modelDrift compares the model server and the permission prompts of the
// file with a sandbox. A key that the file does not have is no drift,
// because the settings of the user can give the value.
func (s *Spec) modelDrift(sb *api.Sandbox, add func(field, want, have string)) {
	if m := s.Model; m != nil {
		have := sb.Model
		if m.Provider == modelserver.None {
			if have != nil {
				add("model", modelserver.None, modelText(have))
			}
		} else if have == nil {
			add("model", modelText(m.request()), modelserver.None)
		} else if !sameModel(m, have) {
			add("model", modelText(m.request()), modelText(have))
		}
	}
	if s.Ask != nil && *s.Ask != boolOr(sb.Ask) {
		add("ask", strconv.FormatBool(*s.Ask), strconv.FormatBool(boolOr(sb.Ask)))
	}
}

// sameModel compares only the values that the file gives.
func sameModel(m *ModelServer, have *api.ModelServer) bool {
	p, ok := modelserver.Lookup(m.Provider)
	if !ok || m.Provider != str(have.Provider) {
		return false
	}
	if m.Name != "" {
		// Some servers accept a name with no tag.
		if _, ok := p.Find([]modelserver.Model{{Name: str(have.Name)}}, m.Name); !ok {
			return false
		}
	}
	if m.BaseURL != "" {
		want, err := modelserver.Parse(m.Provider, m.BaseURL)
		got, err2 := modelserver.Parse(m.Provider, str(have.BaseUrl))
		if err != nil || err2 != nil || !want.Same(got) {
			return false
		}
	}
	return m.ContextWindow == 0 || have.ContextWindow != nil && *have.ContextWindow == m.ContextWindow
}

// modelText is a model server in the text of a drift.
func modelText(m *api.ModelServer) string {
	text := cleanText(str(m.Provider), 64)
	if n := str(m.Name); n != "" {
		text += " " + cleanText(n, 256)
	}
	if u := str(m.BaseUrl); u != "" {
		text += " at " + cleanText(u, 256)
	}
	if m.ContextWindow != nil && *m.ContextWindow != 0 {
		text += fmt.Sprintf(" with %d tokens", *m.ContextWindow)
	}
	return text
}

// errOldModels is the error of a daemon that does not know the keys model
// and ask.
var errOldModels = errors.New("the daemon does not know the keys model and ask, because it is older than this command. " +
	"Update Sandpit on the computer of the daemon, and start the daemon again")

// oldModelErr changes the error of an older daemon for a create request with
// the keys model or ask. Another error stays as it is.
func oldModelErr(err error) error {
	var e *client.Error
	if errors.As(err, &e) && e.Status == http.StatusBadRequest &&
		(strings.Contains(e.Message, `unknown field "model"`) || strings.Contains(e.Message, `unknown field "ask"`)) {
		return errOldModels
	}
	return err
}

// checkModel checks the model server before Apply removes a sandbox to make
// it again. A server that does not run stops the create, and then the user
// has no sandbox. The settings of the user can give the server too.
func (a *applier) checkModel(ctx context.Context, req api.SandboxCreate) error {
	_, err := a.c.CheckModel(ctx, api.ModelCheck{Agent: req.Agent, Model: req.Model})
	var e *client.Error
	if errors.As(err, &e) {
		switch e.Status {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			if req.Model == nil && req.Ask == nil {
				return nil
			}
			return errOldModels
		}
	}
	return err
}
