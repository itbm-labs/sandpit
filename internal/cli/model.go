package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The model server and the permission prompts of an agent: the flags of run
// and create, and the checks around them. The daemon does the work (see
// internal/sandbox/model.go and ask.go).

// modelFlags are the flags of run and create for the model server and the
// permission prompts.
type modelFlags struct {
	provider string
	name     string
	baseURL  string
	context  int
	ask      bool
}

func (f *modelFlags) register(fs *pflag.FlagSet) {
	fs.StringVar(&f.provider, "provider", "", "model server of the agent: "+strings.Join(modelserver.Names(), ", ")+
		"; none selects the model service of the agent (default from the setting agent_models; see docs/local-models.md)")
	fs.StringVar(&f.name, "model", "", "name of the model on the model server (default the only model of the server)")
	fs.StringVar(&f.baseURL, "base-url", "", "URL of the model server, for example http://localhost:11434 (default the usual address of the provider)")
	fs.IntVar(&f.context, "context-window", 0, "context window of the model in tokens (default from the model server)")
	fs.BoolVar(&f.ask, "ask", false, "keep the permission prompts of the agent in its session (default from the setting agent_ask); --ask=false turns them off")
}

// complete registers the shell completion of the flags.
func (a *app) completeModelFlags(cmd *cobra.Command, f *createFlags) {
	_ = cmd.RegisterFlagCompletionFunc("provider", func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		names := append(modelserver.Names(), modelserver.None)
		c, err := a.client()
		if err != nil || len(args) == 0 {
			return names, cobra.ShellCompDirectiveNoFileComp
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		if ag := a.agentInfo(ctx, c, args[0]); ag != nil {
			names = append(slices.Clone(strs(ag.ModelProviders)), modelserver.None)
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	})
	_ = cmd.RegisterFlagCompletionFunc("model", func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) == 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		c, err := a.client()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
		defer cancel()
		got, err := c.CheckModel(ctx, api.ModelCheck{Agent: args[0], List: ptr(true),
			Model: &api.ModelServer{Provider: ptr(f.model.provider), BaseUrl: ptr(f.model.baseURL)}})
		if err != nil || got.Models == nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var out []string
		for _, m := range *got.Models {
			// The names come from the server.
			if modelserver.CheckName(m.Name) == nil {
				out = append(out, m.Name)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	})
}

// modelRequest puts the flags into a create request.
func modelRequest(cmd *cobra.Command, f *modelFlags, req *api.SandboxCreate) error {
	fs := cmd.Flags()
	if flagChanged(fs, "ask") {
		req.Ask = &f.ask
	}
	var m api.ModelServer
	for _, x := range []struct {
		flag, val string
		dst       **string
	}{{"provider", f.provider, &m.Provider}, {"model", f.name, &m.Name}, {"base-url", f.baseURL, &m.BaseUrl}} {
		if !flagChanged(fs, x.flag) {
			continue
		}
		if strings.TrimSpace(x.val) == "" {
			return usagef(cmd, "--%s needs a value", x.flag)
		}
		*x.dst = &x.val
	}
	if flagChanged(fs, "context-window") {
		if f.context <= 0 {
			return usagef(cmd, "--context-window must be a number of tokens, for example 65536")
		}
		m.ContextWindow = &f.context
	}
	if m != (api.ModelServer{}) {
		req.Model = &m
	}
	return nil
}

// checkModel asks the daemon for the model server of a create, before a build
// that can take some minutes. An older daemon does not have the call: that is
// an error only when the request has a model server.
func (a *app) checkModel(ctx context.Context, c *client.Client, req api.SandboxCreate) error {
	_, err := c.CheckModel(ctx, api.ModelCheck{Agent: req.Agent, Model: req.Model})
	if noModelCall(err) {
		if req.Model == nil {
			return nil
		}
		return errOldModels
	}
	return err
}

var errOldModels = &sandpitError{msg: "this daemon does not know model servers, because it is older than this command",
	hint: "Update Sandpit on the computer of the daemon, and start the daemon again: sandpit daemon stop, then sandpit daemon start."}

// noModelCall tells if err is the answer of a daemon that does not have the
// check of model servers.
func noModelCall(err error) bool {
	var e *client.Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented)
}

// oldModelErr changes the error of an older daemon for a create request with
// a model server or with ask. Another error stays as it is.
func oldModelErr(err error) error {
	var e *client.Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return err
	}
	switch {
	case strings.Contains(e.Message, `unknown field "model"`):
		return errOldModels
	case strings.Contains(e.Message, `unknown field "ask"`):
		return &sandpitError{msg: "this daemon does not know --ask, because it is older than this command", hint: errOldModels.hint}
	}
	return err
}

// reuseModel gives the model server and ask of a run to a sandbox that
// exists. The daemon refuses another model server, and changes ask when the
// sandbox is stopped. It does nothing when the request has neither.
func (a *app) reuseModel(ctx context.Context, c *client.Client, sb *api.Sandbox, req api.SandboxCreate) (*api.Sandbox, error) {
	if req.Model == nil && req.Ask == nil {
		return sb, nil
	}
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: sb.Agent, Name: &sb.Name, Workspace: sb.Workspace, Mode: &sb.Mode,
		Model: req.Model, Ask: req.Ask, Start: ptr(false)})
	if err != nil {
		return nil, oldModelErr(err)
	}
	if op, err = a.waitOp(ctx, c, op.Id, "create"); err != nil {
		return nil, err
	}
	if op.Sandbox == nil {
		return sb, nil
	}
	return op.Sandbox, nil
}

// warnModel tells when the model server of a sandbox that exists does not
// answer or does not have the model any more. The agent then gets only
// connection errors. It asks for no server on the internet.
func (a *app) warnModel(ctx context.Context, c *client.Client, sb *api.Sandbox) {
	if sb.Model == nil {
		return
	}
	if p, ok := modelserver.Lookup(str(sb.Model.Provider)); !ok || len(p.URLs) == 0 || strings.HasPrefix(p.URLs[0], "https://") {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := c.CheckModel(ctx, api.ModelCheck{Agent: sb.Agent, Model: sb.Model})
	var e *client.Error
	if !errors.As(err, &e) || e.Status == http.StatusForbidden || noModelCall(err) {
		// A token with the scope run cannot ask, and an older daemon does
		// not know the call.
		return
	}
	text := oneLine(e.Message)
	if e.Hint != "" {
		text += ". " + oneLine(e.Hint)
	}
	a.warnf("%s", text)
}

// modelText is the model server of a sandbox for a person.
func modelText(m *api.ModelServer) string {
	title := str(m.Provider)
	if p, ok := modelserver.Lookup(title); ok {
		title = p.Title
	}
	text := fmt.Sprintf("%s, %s at %s", str(m.Name), title, str(m.BaseUrl))
	if m.ContextWindow != nil && *m.ContextWindow > 0 {
		text += fmt.Sprintf(", %d tokens", *m.ContextWindow)
	}
	return text
}
