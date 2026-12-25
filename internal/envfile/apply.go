package envfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/parallel"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The actions of a ResultItem.
const (
	ResultCreated   = "created"   // Apply created the sandbox
	ResultRecreated = "recreated" // Apply removed the sandbox and created it again
	ResultUpdated   = "updated"   // Apply changed rules, ports, secrets or MCP servers
	ResultStarted   = "started"   // Apply only started the sandbox
	ResultUnchanged = "unchanged" // nothing changed
	ResultStopped   = "stopped"   // Down stopped the sandbox
	ResultRemoved   = "removed"   // Down removed the sandbox
	ResultMissing   = "missing"   // Down found no sandbox
	ResultFailed    = "failed"    // an error stopped the work for the entry
)

// minCustomValue is the shortest value of a custom secret, after the white
// space at the start and the end is removed, as in the daemon.
const minCustomValue = 8

// secretTries is how many times Apply asks for a value that is too short.
const secretTries = 3

var (
	// ErrDeclined is the error when the user answers no.
	ErrDeclined = errors.New("the user did not confirm")
	// ErrNeedInput is the error when Apply or Down must ask the user, and
	// has no Prompter. The error text names what is needed, for example
	// the custom secret, never a value.
	ErrNeedInput = errors.New("an answer of the user is needed")
)

// ApplyOptions change Apply.
type ApplyOptions struct {
	// Prompter asks for the values of custom secrets, and for the
	// confirmation of a recreate. With no Prompter, a question gives an
	// error that wraps ErrNeedInput.
	Prompter Prompter
	// Output receives the progress. Nil drops it.
	Output Output
	// Recreate removes each sandbox with drift and creates it again,
	// after a confirmation. Its disk and the changes in it are lost.
	Recreate bool
	// Yes answers yes to each confirmation. It does not answer the
	// questions for secret values.
	Yes bool
	// CreateError, when set, changes the error of a create. The caller can
	// so tell the user what to do with an older daemon.
	CreateError func(ctx context.Context, err error) error
	// RunCreate, when set, runs the create req of the entry key: it calls
	// send, waits for the end of the operation, and asks the user to approve
	// the permissions of the kits. After an answer it can change req and call
	// send one more time. It returns the last operation, or nil when no
	// create started. Without RunCreate, Apply asks nothing, and an approval
	// waits in the daemon.
	RunCreate func(ctx context.Context, key string, req *api.SandboxCreate, send func() (*api.Operation, error)) (*api.Operation, error)
	// beforeCreate, when set, runs before each create. The tests use it to
	// change the host between the plan and the create.
	beforeCreate func(ctx context.Context, req api.SandboxCreate) error
}

// DownOptions change Down.
type DownOptions struct {
	// Remove removes the sandboxes and their disks, in place of a stop.
	Remove bool
	// Yes answers yes to the confirmation of a removal.
	Yes bool
	// Prompter asks for the confirmation of a removal.
	Prompter Prompter
	// Output receives the progress. Nil drops it.
	Output Output
}

// Result is the result of Apply or Down.
type Result struct {
	Items []ResultItem `json:"items"`
}

// ResultItem is the result for one entry.
type ResultItem struct {
	Key string `json:"key"`
	// Name is the sandbox name. It is empty when no sandbox exists.
	Name string `json:"name,omitempty"`
	// State is the state of the sandbox at the end, for example running.
	State string `json:"state,omitempty"`
	// Action is one of the Result constants.
	Action string `json:"action"`
	// Setup is the number of setup lines that ran with success.
	Setup int `json:"setup,omitempty"`
	// Warnings are notes for the user, for example drift.
	Warnings []string `json:"warnings,omitempty"`
	// MCPApproval are the names of the MCP servers of the file that the
	// sandbox has and that wait for an approval (sandpit mcp approve).
	MCPApproval []string `json:"mcp_approval,omitempty"`
	// Error tells why the work for the entry stopped.
	Error string `json:"error,omitempty"`
	// Sandbox is the sandbox at the end, or nil.
	Sandbox *api.Sandbox `json:"-"`
}

// applier holds the state of one Apply or Down.
type applier struct {
	c   *client.Client
	o   ApplyOptions
	out Output
	// values holds the values of the custom secrets of the current item,
	// by name, from the time the user gives them until the item is done.
	values map[string]string
}

func outputOf(o Output) Output {
	if o == nil {
		return nopOutput{}
	}
	return o
}

// confirm asks the user, or answers yes with Yes.
func (a *applier) confirm(ctx context.Context, question string) (bool, error) {
	if a.o.Yes {
		return true, nil
	}
	if a.o.Prompter == nil {
		return false, fmt.Errorf("%w: %s", ErrNeedInput, question)
	}
	return a.o.Prompter.Confirm(ctx, question)
}

// lostCheckpoints returns the sentence of a question about the checkpoints
// that go with the sandboxes list, or "". Without a question, it asks nothing
// from the daemon.
func (a *applier) lostCheckpoints(ctx context.Context, list ...*api.Sandbox) (string, error) {
	if a.o.Yes {
		return "", nil
	}
	var made []string
	for _, sb := range list {
		n, err := UserCheckpoints(ctx, a.c, sb)
		if err != nil {
			return "", err
		}
		if n > 0 {
			made = append(made, fmt.Sprintf("%s: %d", cleanText(sb.Name, 128), n))
		}
	}
	if len(made) == 0 {
		return "", nil
	}
	slices.Sort(made)
	return " The checkpoints that you made are lost too (" + strings.Join(made, ", ") + ").", nil
}

// UserCheckpoints returns the number of checkpoints of a sandbox that the user
// made. The daemon made the others, and it also removes them itself.
func UserCheckpoints(ctx context.Context, c *client.Client, sb *api.Sandbox) (int, error) {
	if sb.Checkpoints == nil || *sb.Checkpoints <= 0 {
		return 0, nil
	}
	list, err := c.ListCheckpoints(ctx, sb.Id)
	if err != nil {
		if client.IsNotFound(err) {
			return 0, nil
		}
		return 0, err
	}
	n := 0
	for _, cp := range list {
		if cp.Reason == api.CheckpointReasonManual {
			n++
		}
	}
	return n, nil
}

// Apply makes the sandboxes of p as the file tells: see the package
// documentation. It works on each item in order, and continues with the
// next item after an error. It returns the result of each item, and the
// errors joined with errors.Join, each one with the key of its entry.
// The caller must check the trust of the file first (TrustStore).
func Apply(ctx context.Context, c *client.Client, p *Plan, o ApplyOptions) (*Result, error) {
	a := &applier{c: c, o: o, out: outputOf(o.Output)}
	res := &Result{Items: []ResultItem{}}
	var errs []error
	for _, it := range p.Items {
		ri, err := a.item(ctx, it)
		if err != nil {
			if ri.Action == "" {
				ri.Action = ResultFailed
			}
			ri.Error = cleanText(err.Error(), 2048)
			errs = append(errs, fmt.Errorf("%s: %w", it.Key, err))
		}
		res.Items = append(res.Items, ri)
		if ctx.Err() != nil {
			break
		}
	}
	return res, errors.Join(errs...)
}

func (a *applier) warn(ri *ResultItem, msg string) {
	ri.Warnings = append(ri.Warnings, msg)
	a.out.Warn(ri.Key, msg)
}

func (a *applier) item(ctx context.Context, it *Item) (ResultItem, error) {
	ri := ResultItem{Key: it.Key, Name: it.Name()}
	if sb := it.Sandbox; sb != nil {
		// An error before the first change shows the state too.
		ri.Sandbox, ri.State = sb, string(sb.State)
	}
	a.values = map[string]string{}
	defer func() { a.values = nil }()
	for _, w := range it.Warnings {
		a.warn(&ri, w)
	}
	secrets, err := a.c.ListSecrets(ctx)
	if err != nil {
		return ri, err
	}
	if missing := missingSecrets(it.Spec, it.Name(), secrets); len(missing) > 0 {
		name := missing[0]
		if len(missing) > 1 {
			name = "NAME"
		}
		return ri, fmt.Errorf("the required secrets %s do not exist; set each one with: sandpit secret set %s", strings.Join(missing, ", "), name)
	}
	sb := it.Sandbox
	action := ""
	if sb != nil && len(it.Drift) > 0 {
		recreate := false
		if a.o.Recreate {
			lost, err := a.lostCheckpoints(ctx, sb)
			if err != nil {
				return ri, err
			}
			ok, err := a.confirm(ctx, fmt.Sprintf("Remove sandbox %s and create it again? Its disk and the changes in it are lost.%s", cleanText(sb.Name, 128), lost))
			if err != nil {
				return ri, err
			}
			recreate = ok
		}
		if recreate {
			// The daemon removes the secrets of the sandbox scope with
			// the sandbox, so all custom secrets need a value. Ask
			// before the removal, so that the sandbox stays when the
			// user gives no answer.
			if err := a.askSecrets(ctx, it.Key, diffSecrets(it.Spec, "", nil)); err != nil {
				return ri, err
			}
			// Check the paths of the create before the removal too.
			if err := checkPaths(it); err != nil {
				return ri, err
			}
			if err := a.checkModel(ctx, it.Request); err != nil {
				return ri, err
			}
			a.out.Progress(it.Key, "Removing sandbox "+cleanText(sb.Name, 128))
			if err := a.remove(ctx, sb.Name, &ri); err != nil {
				return ri, err
			}
			// The daemon removes the MCP server definitions of the scope
			// with the sandbox, but later. Remove the definitions of the
			// file now, so that the new sandbox gets new definitions.
			a.removeMCP(ctx, it.Key, sb.Name, &ri)
			ri.Sandbox, ri.State = nil, ""
			sb, action = nil, ResultRecreated
		} else {
			for _, d := range it.Drift {
				a.warn(&ri, "drift: "+d.String()+". Recreate the sandbox to change it")
			}
		}
	}
	if sb == nil {
		if action == "" {
			// Ask before the create, so that no sandbox stays when the
			// user gives no answer. The scope of a new name can already
			// have some of the secrets.
			if err := a.askSecrets(ctx, it.Key, diffSecrets(it.Spec, it.Name(), secrets)); err != nil {
				return ri, err
			}
		}
		return a.createItem(ctx, it, ri, action)
	}
	ri.Name, ri.Sandbox, ri.State = sb.Name, sb, string(sb.State)
	changed, err := a.reconcile(ctx, it, sb, secrets, &ri)
	if err != nil {
		return ri, err
	}
	sb, started, err := a.run(ctx, it.Key, sb, &ri)
	if err != nil {
		return ri, err
	}
	if it.RunSetup {
		n, err := a.setup(ctx, it.Key, sb, it.Spec, it.SetupFrom, &ri)
		ri.Setup = n
		if err != nil {
			return ri, err
		}
		changed = true
	}
	if err := a.startAgent(ctx, it.Key, sb, &ri); err != nil {
		return ri, err
	}
	a.warnMCPApproval(&ri)
	switch {
	case changed:
		ri.Action = ResultUpdated
	case started:
		ri.Action = ResultStarted
	default:
		ri.Action = ResultUnchanged
	}
	return ri, nil
}

// createItem creates the sandbox of an item and makes it as the entry
// tells: secrets, env rules, ports, start, setup and agent. When a step
// before the setup fails, it removes the new sandbox again, so that the
// next Apply creates it again and runs the setup. When the setup fails,
// the sandbox stays, and the next Apply continues the setup (LabelSetup).
func (a *applier) createItem(ctx context.Context, it *Item, ri ResultItem, action string) (ResultItem, error) {
	if action == "" {
		action = ResultCreated
	}
	sb, err := a.create(ctx, it, &ri)
	if err != nil {
		return ri, err
	}
	ri.Name, ri.Sandbox, ri.State = sb.Name, sb, string(sb.State)
	for _, w := range strs(sb.Warnings) {
		a.warn(&ri, cleanText(w, 1024))
	}
	undo := func(err error) (ResultItem, error) {
		a.out.Progress(it.Key, "Removing the new sandbox "+cleanText(sb.Name, 128)+", because it is not complete")
		// Remove the sandbox also when ctx is cancelled.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if rerr := a.remove(rctx, sb.Name, &ri); rerr != nil {
			a.warn(&ri, "cannot remove the new sandbox "+cleanText(sb.Name, 128)+": "+cleanText(rerr.Error(), 512))
			ri.Action = action
			return ri, err
		}
		ri.Sandbox, ri.State, ri.MCPApproval = nil, "", nil
		return ri, err
	}
	// Read the secrets again: a removal before a recreate removed the
	// secrets of the scope.
	secrets, err := a.c.ListSecrets(ctx)
	if err != nil {
		return undo(err)
	}
	if _, err := a.reconcile(ctx, it, sb, secrets, &ri); err != nil {
		return undo(err)
	}
	sb, _, err = a.run(ctx, it.Key, sb, &ri)
	if err != nil {
		return undo(err)
	}
	ri.Action = action
	if d := it.Spec.Dev; d != nil && d.User != "" {
		_, stderr := a.out.SetupOutput(it.Key)
		if err := AdoptUser(ctx, a.c, sb.Name, d.User, stderr); err != nil {
			a.warn(&ri, "cannot give the agent the files of the user "+d.User+" of the image: "+cleanText(err.Error(), 512))
		}
	}
	if len(it.Spec.Setup) > 0 {
		n, err := a.setup(ctx, it.Key, sb, it.Spec, 0, &ri)
		ri.Setup = n
		if err != nil {
			return ri, err
		}
	}
	if err := a.startAgent(ctx, it.Key, sb, &ri); err != nil {
		return ri, err
	}
	a.warnMCPApproval(&ri)
	return ri, nil
}

// wait waits for the operation op, and shows each new progress text of the
// daemon, for example the amount of a download.
func (a *applier) wait(ctx context.Context, key string, op *api.Operation) (*api.Operation, error) {
	last := ""
	return a.c.Wait(ctx, op.Id, client.OnProgress(func(op api.Operation) {
		if p := cleanText(str(op.Progress), 512); p != "" && p != last {
			last = p
			a.out.Progress(key, p)
		}
	}))
}

// run waits until the state of sb settles, and starts sb when it does not
// run. It tells if it started sb.
func (a *applier) run(ctx context.Context, key string, sb *api.Sandbox, ri *ResultItem) (*api.Sandbox, bool, error) {
	sb, err := a.settle(ctx, key, sb)
	if err != nil {
		return nil, false, err
	}
	started := false
	if sb.State != api.SandboxStateRunning {
		a.out.Progress(key, "Starting sandbox "+cleanText(sb.Name, 128))
		if sb, err = a.start(ctx, key, sb.Name); err != nil {
			return nil, false, err
		}
		started = true
		a.warnFailedPorts(ri, sb)
	}
	ri.Sandbox, ri.State = sb, string(sb.State)
	return sb, started, nil
}

// startAgent starts the agent session of sb when it does not run, with no
// terminal attached, and reads the sandbox again. The list of the sandboxes
// does not have the agent session, so startAgent reads the sandbox first.
func (a *applier) startAgent(ctx context.Context, key string, sb *api.Sandbox, ri *ResultItem) error {
	if sb.AgentSession == nil {
		if nsb, err := a.c.GetSandbox(ctx, sb.Name); err == nil {
			sb = nsb
		}
	}
	if s := sb.AgentSession; s == nil || !s.Running {
		a.out.Progress(key, "Starting the agent")
		if _, err := a.c.CreateExec(ctx, sb.Name, api.ExecCreate{Agent: ptr(true), Tty: ptr(true), Stdin: ptr(true)}); err != nil {
			return fmt.Errorf("start the agent: %w", err)
		}
	}
	if nsb, err := a.c.GetSandbox(ctx, sb.Name); err == nil {
		ri.Sandbox, ri.State = nsb, string(nsb.State)
	}
	return nil
}

// createWait limits the wait for the end of a create after Apply stopped
// to wait for it, for example after Ctrl-C. Then Apply removes the new
// sandbox.
const createWait = 5 * time.Minute

// create creates the sandbox of an item, stopped, and returns it. When it
// cannot return the new sandbox, or when the daemon shares other host
// folders than the plan, it removes the new sandbox again. So the next
// Apply creates it again and runs the setup.
func (a *applier) create(ctx context.Context, it *Item, ri *ResultItem) (*api.Sandbox, error) {
	if err := it.checkDevImage(); err != nil {
		return nil, err
	}
	if err := checkPaths(it); err != nil {
		return nil, err
	}
	if a.o.beforeCreate != nil {
		if err := a.o.beforeCreate(ctx, it.Request); err != nil {
			return nil, err
		}
	}
	a.out.Progress(it.Key, "Creating the sandbox")
	createError := func(err error) error {
		if a.o.CreateError != nil {
			return a.o.CreateError(ctx, err)
		}
		return err
	}
	send := func() (*api.Operation, error) {
		op, err := a.c.CreateSandbox(ctx, it.Request)
		return op, oldModelErr(err)
	}
	done, err := a.runCreate(ctx, it, send)
	if err != nil {
		if done == nil || done.State == api.OperationStateFailed {
			// No create started, or the daemon removed the sandbox again.
			return nil, createError(err)
		}
		// Ctrl-C or a failed poll: the daemon continues the create.
		a.discard(ctx, it.Key, done, ri)
		return nil, err
	}
	sb, err := a.newSandbox(ctx, done)
	if err == nil {
		err = checkCreated(it, sb)
	}
	if err != nil {
		a.discard(ctx, it.Key, done, ri)
		return nil, err
	}
	return sb, nil
}

// runCreate runs the create of it with send, and waits for its end. The
// operation is nil when no create started.
func (a *applier) runCreate(ctx context.Context, it *Item, send func() (*api.Operation, error)) (*api.Operation, error) {
	if a.o.RunCreate != nil {
		return a.o.RunCreate(ctx, it.Key, &it.Request, send)
	}
	op, err := send()
	if err != nil {
		return nil, err
	}
	done, err := a.wait(ctx, it.Key, op)
	if done == nil {
		done = op
	}
	return done, err
}

// newSandbox returns the sandbox of a create operation that succeeded.
func (a *applier) newSandbox(ctx context.Context, op *api.Operation) (*api.Sandbox, error) {
	if op.Sandbox != nil {
		return op.Sandbox, nil
	}
	if op.Target == nil {
		return nil, errors.New("the daemon did not return the new sandbox")
	}
	return a.c.GetSandbox(ctx, *op.Target)
}

// discard removes the sandbox of the create operation op, also when ctx is
// cancelled. When op did not end, discard first cancels it, and waits for its
// end, for at most createWait: the daemon does not cancel the create of a
// sandbox that is complete, and an older daemon cancels no create. When the
// sandbox stays, it adds a warning to ri.
func (a *applier) discard(ctx context.Context, key string, op *api.Operation, ri *ResultItem) {
	name := ""
	switch {
	case op.Sandbox != nil:
		name = op.Sandbox.Name
	case op.Target != nil:
		name = *op.Target
	}
	if op.State != api.OperationStateSucceeded {
		a.out.Progress(key, "Waiting for the end of the create, to remove the new sandbox")
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createWait)
		// The daemon then stops the create and removes the sandbox. An older
		// daemon cannot: it completes the create first.
		_, _ = a.c.CancelOperation(wctx, op.Id)
		done, err := a.c.Wait(wctx, op.Id)
		cancel()
		switch {
		case done != nil && done.State == api.OperationStateFailed && done.Sandbox == nil:
			// The daemon removed the sandbox.
			return
		case done != nil && done.State == api.OperationStateFailed:
			// The daemon could not remove the sandbox of the cancelled
			// create.
			name = done.Sandbox.Name
		case err != nil:
			a.warn(ri, "the new sandbox "+cleanText(name, 128)+" stays and is not complete. Remove it (sandpit rm -f "+
				cleanText(name, 128)+"): "+cleanText(err.Error(), 512))
			return
		case done.Sandbox != nil:
			name = done.Sandbox.Name
		}
	}
	if name == "" {
		return
	}
	a.out.Progress(key, "Removing the new sandbox "+cleanText(name, 128)+", because it is not complete")
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := a.remove(rctx, name, ri); err != nil {
		a.warn(ri, "cannot remove the new sandbox "+cleanText(name, 128)+": "+cleanText(err.Error(), 512))
	}
}

// checkPaths refuses a create when the real host path of the workspace or
// of a mount source is not the path of the plan. An agent can change a
// symbolic link in the folder of the file after the user accepted the
// plan.
func checkPaths(it *Item) error {
	if it.realPaths == nil || slices.Equal(requestPaths(it.Request), it.realPaths) {
		return nil
	}
	return errors.New("the workspace or a mount source of the entry is now another folder, because a symbolic link changed after the plan. " +
		"Make the plan again and examine it")
}

// checkCreated refuses a new sandbox when the real host path of its
// workspace or of a mount source is not the path of the plan. The daemon
// resolves the symbolic links of the request again, and an agent can
// change a link after checkPaths. The first mount of a sandbox with a
// workspace is the workspace, and its source is the real path.
func checkCreated(it *Item, sb *api.Sandbox) error {
	if it.realPaths == nil {
		return nil
	}
	var have []string
	if it.Request.Workspace != nil {
		src := ""
		if len(sb.Mounts) > 0 {
			src = sb.Mounts[0].Source
		}
		have = append(have, src)
	}
	if it.Request.Mounts != nil {
		for _, m := range *it.Request.Mounts {
			src := ""
			if i := MountAt(sb.Mounts, m.Destination); i >= 0 {
				src = sb.Mounts[i].Source
			}
			have = append(have, src)
		}
	}
	if slices.Equal(have, it.realPaths) {
		return nil
	}
	return errors.New("the workspace or a mount source of the new sandbox is another folder than in the plan, because a symbolic link changed during the create. " +
		"Make the plan again and examine it")
}

// reconcile defines the custom secrets, and changes the env rules, the
// published ports and the MCP server definitions of sb as the entry of it
// tells. It tells if it changed something. It sets ri.MCPApproval.
func (a *applier) reconcile(ctx context.Context, it *Item, sb *api.Sandbox, secrets []api.Secret, ri *ResultItem) (bool, error) {
	s := it.Spec
	live := &Item{Key: s.Key, Spec: s, Sandbox: sb, mcp: it.mcp, updates: it.updates}
	if err := live.diffLive(ctx, a.c, secrets); err != nil {
		return false, err
	}
	for _, w := range live.Warnings {
		if !slices.Contains(ri.Warnings, w) {
			a.warn(ri, w)
		}
	}
	name := sb.Name
	changed := false
	for _, sc := range live.Secrets {
		if err := a.defineSecret(ctx, s.Key, name, sc); err != nil {
			return changed, err
		}
		changed = true
	}
	for _, r := range live.RemoveRules {
		a.out.Progress(s.Key, "Removing the env rule "+cleanText(r.Id, 64))
		if err := a.c.DeletePolicyRules(ctx, api.DeletePolicyRulesParams{Id: ptr(r.Id)}); err != nil && !client.IsNotFound(err) {
			return changed, err
		}
		changed = true
	}
	for _, r := range live.AddRules {
		a.out.Progress(s.Key, "Adding the env rule: "+createRuleText(r))
		if _, err := a.c.CreatePolicyRule(ctx, r); client.IsNoGroups(err) {
			return changed, fmt.Errorf("the daemon does not have groups of hosts, because it is older than this CLI; update the daemon, or write the hosts of the group %s in network.allow (sandpit policy groups shows them)", strings.Join(strs(r.Groups), ", "))
		} else if err != nil {
			return changed, err
		}
		changed = true
	}
	for _, p := range live.RemovePorts {
		a.out.Progress(s.Key, "Removing the published port "+portText(p))
		m := apiMapping(p)
		if err := a.c.UnpublishPortAddr(ctx, name, m.HostIP.String(), int(m.HostPort)); err != nil && !client.IsNotFound(err) {
			return changed, err
		}
		changed = true
	}
	var made []string
	for _, p := range live.AddPorts {
		a.out.Progress(s.Key, "Publishing the port "+portText(p))
		got, err := a.c.PublishPort(ctx, name, p)
		if err != nil {
			a.savePorts(ctx, live, made, ri)
			return changed, err
		}
		if got != nil && portID(*got) != "" {
			made = append(made, portID(*got))
		}
		if got != nil && got.State != nil && *got.State == api.PortStateFailed {
			a.warn(ri, "sandbox "+cleanText(name, 128)+" cannot open the published port "+portText(*got)+portError(*got))
		} else if got != nil && p.HostPort == 0 {
			// The daemon selected the host port.
			a.out.Progress(s.Key, "Published "+portText(*got))
		}
		changed = true
	}
	a.savePorts(ctx, live, made, ri)
	for _, p := range live.RetryPorts {
		a.out.Progress(s.Key, "Trying again to open the published port "+portText(p))
		// The port stays failed when this does not work, as after a start.
		if _, err := a.c.PublishPort(ctx, name, p); err != nil {
			a.warn(ri, "sandbox "+cleanText(name, 128)+" cannot open the published port "+portText(p)+": "+cleanText(err.Error(), 512))
			continue
		}
		changed = true
	}
	for _, m := range live.RemoveMCP {
		a.out.Progress(s.Key, "Removing the MCP server "+cleanText(m, 64))
		if err := a.c.DeleteMCPServer(ctx, name, m); err != nil && !client.IsNotFound(err) {
			return changed, fmt.Errorf("remove the MCP server %s: %w", cleanText(m, 64), err)
		}
		changed = true
	}
	waiting := slices.Clone(live.mcpWaiting)
	for _, m := range live.AddMCP {
		a.out.Progress(s.Key, "Defining the MCP server "+m.Name)
		got, err := a.c.PutMCPServer(ctx, name, m.Name, m.Spec)
		if err != nil {
			return changed, fmt.Errorf("define the MCP server %s: %w", m.Name, err)
		}
		changed = true
		if got == nil || got.Approved == nil || !*got.Approved {
			waiting = append(waiting, m.Name)
		}
	}
	// Keep the order of the file.
	ri.MCPApproval = nil
	for _, d := range it.mcp {
		if slices.Contains(waiting, d.Name) {
			ri.MCPApproval = append(ri.MCPApproval, d.Name)
		}
	}
	return changed, nil
}

// savePorts records in the labels of the sandbox of it that Apply published
// the ports with the IDs made (LabelPorts). A sandbox with no labels of an
// entry gets no record. A problem is a warning: the ports are open.
func (a *applier) savePorts(ctx context.Context, it *Item, made []string, ri *ResultItem) {
	if l := it.Sandbox.Labels; len(made) == 0 || !it.updates || l == nil || (*l)[LabelFile] == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), labelWait)
	defer cancel()
	ids := slices.Concat(it.madePorts, made)
	if it.oldPorts {
		ids = slices.Insert(ids, 0, partialPorts)
	}
	labels := map[string]string{LabelPorts: strings.Join(ids, " ")}
	if _, err := a.c.UpdateSandbox(ctx, it.Sandbox.Name, api.SandboxUpdate{Labels: &labels}); err != nil {
		a.warn(ri, "cannot record the published ports, so env up does not remove them when the file changes: "+cleanText(err.Error(), 512))
	}
}

// warnMCPApproval warns for each MCP server of ri that waits for an
// approval.
func (a *applier) warnMCPApproval(ri *ResultItem) {
	for _, name := range ri.MCPApproval {
		a.warn(ri, fmt.Sprintf("the MCP server %s waits for an approval. Check it and approve it with: sandpit mcp approve %s --sandbox %s",
			name, name, cleanText(ri.Name, 128)))
	}
}

// removeMCP removes the MCP server definitions with the source env of the
// scope of a sandbox that Apply or Down removed. The daemon removes them
// too, but later. A problem is a warning: the sandbox is gone.
func (a *applier) removeMCP(ctx context.Context, key, sandbox string, ri *ResultItem) {
	if !mcpScope(sandbox) {
		return
	}
	list, err := a.c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: &sandbox})
	if err != nil {
		var ae *client.Error
		if errors.As(err, &ae) && (ae.Code == client.CodeUnavailable || ae.Code == client.CodeNotImplemented || ae.Code == client.CodeNotFound) {
			return
		}
		a.warn(ri, "cannot read the MCP servers of the removed sandbox "+cleanText(sandbox, 128)+": "+cleanText(err.Error(), 512))
		return
	}
	for _, h := range list {
		if str(h.Scope) != sandbox || h.Source == nil || *h.Source != api.McpServerSourceEnv {
			continue
		}
		name := cleanText(str(h.Name), 64)
		a.out.Progress(key, "Removing the MCP server "+name)
		if err := a.c.DeleteMCPServer(ctx, sandbox, str(h.Name)); err != nil && !client.IsNotFound(err) {
			a.warn(ri, "cannot remove the MCP server "+name+" of the removed sandbox "+cleanText(sandbox, 128)+": "+cleanText(err.Error(), 512))
		}
	}
}

// askSecrets asks for the value of each custom secret of changes that has
// no value yet. A value stays only in memory, until the item is done.
func (a *applier) askSecrets(ctx context.Context, key string, changes []SecretChange) error {
	for _, sc := range changes {
		if _, ok := a.values[sc.Name]; ok {
			continue
		}
		if a.o.Prompter == nil {
			return fmt.Errorf("%w: the custom secret %s of the entry %s needs a value", ErrNeedInput, sc.Name, key)
		}
		prompt := fmt.Sprintf("Value of the custom secret %s for %s (entry %s)", sc.Name, customText(specHosts(sc.Spec), nil), key)
		value, err := a.o.Prompter.Secret(ctx, prompt)
		if err != nil {
			return err
		}
		// Ask again after a value that is too short, so that a typing error
		// does not stop the command.
		for try := 1; len(strings.TrimSpace(value)) < minCustomValue; try++ {
			if try == secretTries {
				return fmt.Errorf("the value of the custom secret %s must have at least %d bytes", sc.Name, minCustomValue)
			}
			a.out.Warn(key, fmt.Sprintf("the value of the custom secret %s must have at least %d bytes; type it again", sc.Name, minCustomValue))
			if value, err = a.o.Prompter.Secret(ctx, prompt); err != nil {
				return err
			}
		}
		a.values[sc.Name] = value
	}
	return nil
}

// defineSecret defines a custom secret in the scope of the sandbox name.
// The value goes only to the daemon.
func (a *applier) defineSecret(ctx context.Context, key, name string, sc SecretChange) error {
	if err := a.askSecrets(ctx, key, []SecretChange{sc}); err != nil {
		return err
	}
	a.out.Progress(key, "Defining the custom secret "+sc.Name)
	if _, err := a.c.PutCustomSecret(ctx, name, sc.Name, a.values[sc.Name], sc.Spec); err != nil {
		return err
	}
	return nil
}

// portError returns ": " and the error of a failed port, or "".
func portError(p api.Port) string {
	if e := str(p.Error); e != "" {
		return ": " + cleanText(e, 512)
	}
	return ""
}

// warnFailedPorts adds a warning for each port of sb that the daemon could
// not open.
func (a *applier) warnFailedPorts(ri *ResultItem, sb *api.Sandbox) {
	if sb.Ports == nil {
		return
	}
	for _, p := range *sb.Ports {
		if p.State != nil && *p.State == api.PortStateFailed {
			a.warn(ri, "sandbox "+cleanText(sb.Name, 128)+" cannot open the published port "+portText(p)+portError(p))
		}
	}
}

// transient tells if a state changes by itself.
func transient(s api.SandboxState) bool {
	return s == api.SandboxStateCreating || s == api.SandboxStateStarting || s == api.SandboxStateStopping || s == api.SandboxStateRemoving
}

// settle waits until the state of sb does not change by itself.
func (a *applier) settle(ctx context.Context, key string, sb *api.Sandbox) (*api.Sandbox, error) {
	delay := 100 * time.Millisecond
	if transient(sb.State) {
		a.out.Progress(key, "Waiting for sandbox "+cleanText(sb.Name, 128)+", which is in the state "+cleanText(string(sb.State), 32))
	}
	for transient(sb.State) {
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
		delay = min(delay*2, 2*time.Second)
		nsb, err := a.c.GetSandbox(ctx, sb.Name)
		if err != nil {
			return nil, err
		}
		sb = nsb
	}
	return sb, nil
}

// start starts a sandbox and returns it. The agent does not start, because the
// setup lines come first (startAgent).
func (a *applier) start(ctx context.Context, key, name string) (*api.Sandbox, error) {
	op, err := a.c.StartSandboxNoAgent(ctx, name)
	if err != nil {
		return nil, err
	}
	if op, err = a.wait(ctx, key, op); err != nil {
		return nil, err
	}
	if op.Sandbox != nil {
		return op.Sandbox, nil
	}
	return a.c.GetSandbox(ctx, name)
}

// stop stops a sandbox and returns it. It returns nil when the daemon removed
// the sandbox after its stop (auto_remove).
func (a *applier) stop(ctx context.Context, name string) (*api.Sandbox, error) {
	op, err := a.c.StopSandbox(ctx, name, nil)
	if err != nil {
		return nil, err
	}
	if op, err = a.c.Wait(ctx, op.Id); err != nil {
		return nil, err
	}
	if op.Sandbox != nil {
		return op.Sandbox, nil
	}
	sb, err := a.c.GetSandbox(ctx, name)
	if client.IsNotFound(err) {
		return nil, nil
	}
	return sb, err
}

// remove removes a sandbox and its disk, also when it runs. It adds the
// warnings of the daemon to ri, for example about commits that the remove
// deleted.
func (a *applier) remove(ctx context.Context, name string, ri *ResultItem) error {
	op, err := a.c.RemoveSandbox(ctx, name, true)
	if err != nil {
		return err
	}
	op, err = a.c.Wait(ctx, op.Id)
	if err == nil && op.Sandbox != nil && op.Sandbox.Warnings != nil {
		for _, w := range *op.Sandbox.Warnings {
			a.warn(ri, cleanText(w, 1024))
		}
	}
	return err
}

// Down stops the sandboxes of the entries keys of f, or removes them with
// o.Remove. With no keys, it works on all entries. It finds each sandbox
// by its labels, else by the name of the entry. A missing sandbox is not
// an error. A removal also removes the MCP server definitions with the
// source env of the sandbox. A stop keeps them and their approval. Before
// a removal, it asks one time for all sandboxes, unless o.Yes is set.
// When the user answers no, Down changes nothing and returns ErrDeclined.
func Down(ctx context.Context, c *client.Client, f *File, keys []string, o DownOptions) (*Result, error) {
	specs, err := f.selectSpecs(keys)
	if err != nil {
		return nil, err
	}
	a := &applier{c: c, o: ApplyOptions{Prompter: o.Prompter, Yes: o.Yes}, out: outputOf(o.Output)}
	res := &Result{Items: []ResultItem{}}
	var errs []error
	// The results have the order of the file.
	order := map[string]int{}
	for i, s := range specs {
		order[s.Key] = i
	}
	found := map[string]*api.Sandbox{}
	var names []string
	for _, s := range specs {
		sb, err := findDown(ctx, c, f, s)
		if err != nil {
			res.Items = append(res.Items, ResultItem{Key: s.Key, Action: ResultFailed, Error: cleanText(err.Error(), 2048)})
			errs = append(errs, fmt.Errorf("%s: %w", s.Key, err))
			continue
		}
		if sb == nil {
			res.Items = append(res.Items, ResultItem{Key: s.Key, Action: ResultMissing})
			continue
		}
		found[s.Key] = sb
		names = append(names, cleanText(sb.Name, 128))
	}
	if o.Remove && len(names) > 0 {
		lost, err := a.lostCheckpoints(ctx, slices.Collect(maps.Values(found))...)
		if err != nil {
			return res, err
		}
		ok, err := a.confirm(ctx, fmt.Sprintf("Remove the sandboxes %s and their disks? The changes in them are lost.%s", strings.Join(names, ", "), lost))
		if err != nil {
			return res, err
		}
		if !ok {
			return res, ErrDeclined
		}
	}
	// Stop or remove some at the same time: each one can take seconds.
	type downResult struct {
		ri  ResultItem
		err error
	}
	a.out = &lockedOutput{out: a.out}
	specs = slices.DeleteFunc(slices.Clone(specs), func(s *Spec) bool { return found[s.Key] == nil })
	parallel.Results(specs, parallel.Limit, func(s *Spec) downResult {
		sb := found[s.Key]
		ri := ResultItem{Key: s.Key, Name: sb.Name, State: string(sb.State), Sandbox: sb}
		if err := ctx.Err(); err != nil {
			// The user stopped the command before the work for this entry.
			return downResult{ri, err}
		}
		err := a.down(ctx, &ri, o.Remove)
		return downResult{ri, err}
	}, func(s *Spec, r downResult) {
		if r.err != nil {
			r.ri.Action = ResultFailed
			r.ri.Error = cleanText(r.err.Error(), 2048)
			errs = append(errs, fmt.Errorf("%s: %w", s.Key, r.err))
		}
		res.Items = append(res.Items, r.ri)
	})
	sortItems(res.Items, order)
	return res, errors.Join(errs...)
}

// lockedOutput makes an Output safe for use by more than one goroutine.
type lockedOutput struct {
	mu  sync.Mutex
	out Output
}

func (o *lockedOutput) Progress(key, msg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.out.Progress(key, msg)
}

func (o *lockedOutput) Warn(key, msg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.out.Warn(key, msg)
}

func (o *lockedOutput) SetupOutput(key string) (stdout, stderr io.Writer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.out.SetupOutput(key)
}

// down stops or removes the sandbox of ri.
func (a *applier) down(ctx context.Context, ri *ResultItem, remove bool) error {
	sb, err := a.settle(ctx, ri.Key, ri.Sandbox)
	if err != nil {
		return err
	}
	if remove {
		a.out.Progress(ri.Key, "Removing sandbox "+cleanText(sb.Name, 128))
		if err := a.remove(ctx, sb.Name, ri); err != nil {
			return err
		}
		ri.Action, ri.State, ri.Sandbox = ResultRemoved, "", nil
		a.removeMCP(ctx, ri.Key, sb.Name, ri)
		return nil
	}
	if sb.State != api.SandboxStateRunning {
		ri.Action, ri.State, ri.Sandbox = ResultUnchanged, string(sb.State), sb
		return nil
	}
	a.out.Progress(ri.Key, "Stopping sandbox "+cleanText(sb.Name, 128))
	if sb, err = a.stop(ctx, sb.Name); err != nil {
		return err
	}
	if sb == nil {
		ri.Action, ri.State, ri.Sandbox = ResultRemoved, "", nil
		return nil
	}
	ri.Action, ri.State, ri.Sandbox = ResultStopped, string(sb.State), sb
	return nil
}

// FindSandbox finds the sandbox of the entry key of f: by its labels, else by
// the name of the entry. It returns nil when the entry has no sandbox.
func FindSandbox(ctx context.Context, c *client.Client, f *File, key string) (*api.Sandbox, error) {
	specs, err := f.selectSpecs([]string{key})
	if err != nil {
		return nil, err
	}
	return findDown(ctx, c, f, specs[0])
}

// findDown finds the sandbox of an entry for Down: by its labels, else by
// the name of the entry. A sandbox with the name that belongs to another
// entry, or that has another agent, is an error.
func findDown(ctx context.Context, c *client.Client, f *File, s *Spec) (*api.Sandbox, error) {
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{LabelFile + "=" + f.Path, LabelKey + "=" + s.Key}})
	if err != nil {
		return nil, err
	}
	switch {
	case len(list) == 1:
		return &list[0], nil
	case len(list) > 1:
		return nil, fmt.Errorf("more than one sandbox has the labels of this entry: %s", names(list))
	case s.Name == "":
		return nil, nil
	}
	sb, err := c.GetSandbox(ctx, s.Name)
	if client.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if o := envOwner(sb); o != "" {
		return nil, fmt.Errorf("sandbox %s belongs to %s", cleanText(sb.Name, 128), o)
	}
	if sb.Agent != s.agentOf() {
		return nil, fmt.Errorf("sandbox %s exists for the agent %s, not %s", cleanText(sb.Name, 128), cleanText(sb.Agent, 64), s.agentOf())
	}
	return sb, nil
}

// sortItems sorts result items by the order of their keys.
func sortItems(items []ResultItem, order map[string]int) {
	slices.SortStableFunc(items, func(x, y ResultItem) int { return order[x.Key] - order[y.Key] })
}
