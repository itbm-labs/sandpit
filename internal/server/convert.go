package server

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// apiSandbox converts a sandbox to the API model. The model has no
// environment, agent arguments or credential placeholders.
func apiSandbox(sb *sandbox.Sandbox) api.Sandbox {
	out := api.Sandbox{
		Id:          sb.ID,
		Name:        sb.Name,
		Agent:       sb.Agent,
		Workspace:   ptrIf(sb.Workspace),
		Mode:        api.WorkspaceMode(sb.Mode),
		Backend:     sb.Backend,
		Template:    api.TemplateRef{Ref: sb.Template.Ref, Digest: ptrIf(sb.Template.Digest), Base: ptrIf(sb.Template.Base)},
		State:       api.SandboxState(sb.State),
		Error:       ptrIf(sb.Error),
		Resources:   apiResources(sb.Resources),
		Mounts:      apiMounts(sb.Mounts),
		Shadows:     slicePtr(sb.Shadows),
		Workdir:     ptrIf(sb.WorkFolder()),
		CreatedAt:   sb.CreatedAt,
		StartedAt:   timePtr(sb.StartedAt),
		Limited:     slicePtr(sb.Limited),
		Warnings:    slicePtr(sb.Warnings),
		Services:    slicePtr(sb.Services),
		AgentArgs:   slicePtr(sb.AgentArgs),
		AgentConfig: sb.AgentConfig,

		AgentChanged: ptrIf(sb.AgentChanged),
		Ask:          ptrIf(sb.Ask),
		Model:        apiModel(sb.Model),
	}
	out.ShadowFiles = slicePtr(sandbox.ShadowFilesOf(sb.Shadows, sb.ShadowFiles))
	if sb.State == sandbox.StateError && sb.Repair != "" {
		// In another state, an operation runs that completes the sandbox.
		out.Repair = ptr(api.SandboxRepair(sb.Repair))
	}
	if sb.NoPersonal {
		out.Personal = ptr(false)
	}
	out.StopReason = ptrIf(sb.StopReason)
	if n := sb.DiskStop; n > 0 && sb.State == sandbox.StateRunning {
		out.DiskStopBytes = &n
	}
	out.HistoryGap = ptrIf(sb.HistoryGap)
	du := sb.DiskUsage
	out.DiskUsageBytes = &du
	if sb.CPUUsage > 0 {
		cu := sb.CPUUsage
		out.CpuUsageNs = &cu
	}
	if sb.MemoryUsage > 0 {
		mu := sb.MemoryUsage
		out.MemoryUsageBytes = &mu
	}
	if k := sb.MemoryKill; k != nil {
		out.MemoryKill = &api.MemoryKill{Reason: k.Reason, Count: k.Count, At: k.At.UTC()}
	}
	if a := sb.AgentSession; a != nil {
		out.AgentSession = &api.AgentSession{ExecId: a.ID, Running: a.Running, ExitCode: copyInt(a.ExitCode)}
	}
	out.AgentStatus = apiAgentStatus(sb.AgentStatus)
	if len(sb.PortStatus) > 0 {
		ports := make([]api.Port, 0, len(sb.PortStatus))
		for _, p := range sb.PortStatus {
			ports = append(ports, apiPort(p))
		}
		out.Ports = &ports
	}
	if len(sb.Listening) > 0 {
		ls := make([]api.ListeningPort, 0, len(sb.Listening))
		for _, l := range sb.Listening {
			ls = append(ls, api.ListeningPort{GuestPort: int(l.GuestPort), Process: ptrIf(l.Process), Agent: ptrIf(l.Agent), Published: l.Published})
		}
		out.ListeningPorts = &ls
	}
	out.SshAgent = apiSSHAgent(sb.SSHAgent)
	if !sb.Display.IsZero() {
		out.Display = &api.DisplaySize{Width: sb.Display.Width, Height: sb.Display.Height}
	}
	if sb.Clone != nil {
		out.Clone = apiCloneInfo(sb.Clone)
	}
	if wt := sb.Worktree; wt != nil {
		out.Worktree = &api.WorktreeInfo{Repository: wt.Repo, Branch: wt.Branch, NewBranch: wt.NewBranch}
	}
	if c := sb.CopiedFiles; c != nil {
		out.CopiedFiles = &api.CopiedFiles{Count: c.Count, Names: append([]string{}, c.Names...)}
	}
	out.SharedWith = slicePtr(sb.SharedWith)
	out.Guard = apiGuardInfo(sb.Guard)
	if sb.Mode == sandbox.ModeReview {
		out.Review = apiReviewInfo(sb.Review)
	}
	if len(sb.Labels) > 0 {
		l := maps.Clone(sb.Labels)
		out.Labels = &l
	}
	if f := sb.ForkedFrom; f != nil {
		out.ForkedFrom = &api.ForkSource{Id: f.ID, Name: f.Name, Checkpoint: ptrIf(f.Checkpoint)}
	}
	out.Checkpoints = ptrIf(sb.Checkpoints)
	if len(sb.Accounts) > 0 {
		out.Accounts = ptr(maps.Clone(sb.Accounts))
	}
	fillSandboxLifecycle(&out, sb)
	fillSandboxKit(&out, sb)
	fillSandboxHelper(&out, sb)
	fillSandboxCaches(&out, sb)
	fillSandboxBuilder(&out, sb)
	return out
}

// apiCloneInfo converts the clone of a sandbox in clone mode. The numbers
// are set only after a check, so that a client can tell "no commits" from
// "not known". The names of the branches and the note come from the guest.
func apiCloneInfo(c *sandbox.CloneState) *api.CloneInfo {
	out := &api.CloneInfo{Source: c.Source, Remote: c.Remote, Path: c.Path, Ready: c.Ready, Origin: ptrIf(c.Origin), Note: ptrIf(c.Note)}
	if !c.Ready {
		return out
	}
	unknown := c.Unknown()
	out.Unchecked = &unknown
	if c.CheckedAt.IsZero() {
		return out
	}
	out.CheckedAt = timePtr(c.CheckedAt)
	unfetched, unmerged, files, stashes := c.UnfetchedCommits, c.UnmergedCommits, c.UncommittedFiles, c.Stashes
	out.UnfetchedCommits, out.UnmergedCommits, out.UncommittedFiles, out.Stashes = &unfetched, &unmerged, &files, &stashes
	out.Branch, out.Head = ptrIf(c.Branch), ptrIf(c.Head)
	if len(c.Branches) > 0 {
		list := make([]api.CloneBranch, 0, len(c.Branches))
		for _, b := range c.Branches {
			list = append(list, api.CloneBranch{Name: b.Name, Commit: b.Commit})
		}
		out.Branches = &list
	}
	return out
}

// fillSandboxLifecycle sets the use of the sandbox, its lifecycle settings,
// and the settings that wait for its next start.
func fillSandboxLifecycle(out *api.Sandbox, sb *sandbox.Sandbox) {
	if sb.State == sandbox.StateRunning {
		out.NetworkReceivedBytes, out.NetworkSentBytes = ptr(sb.NetReceived), ptr(sb.NetSent)
	}
	out.LastUsedAt = timePtr(sb.LastUsedAt)
	policy := api.RestartPolicy(sb.RestartPolicy)
	if policy == "" {
		policy = api.RestartNo
	}
	out.RestartPolicy = &policy
	out.IdleTimeoutSeconds = ptrIf(int64(sb.IdleTimeout / time.Second))
	out.AutoRemove = ptrIf(sb.AutoRemove)
	p := sb.Pending
	if p == nil {
		return
	}
	out.Pending = &api.SandboxPending{Env: slicePtr(p.EnvNames)}
	out.Pending.Resources = changedResources(sb.Resources, p.Resources)
	if !slices.Equal(p.Mounts, sb.Mounts) {
		out.Pending.Mounts = ptr(apiMounts(p.Mounts))
	}
	files := sandbox.ShadowFilesOf(p.Shadows, p.ShadowFiles)
	if !slices.Equal(p.Shadows, sb.Shadows) || !slices.Equal(files, sandbox.ShadowFilesOf(sb.Shadows, sb.ShadowFiles)) {
		out.Pending.Shadows = ptr(append([]string{}, p.Shadows...))
		out.Pending.ShadowFiles = slicePtr(files)
	}
}

// changedResources returns the limits of next that are not the same in now,
// or nil when all are the same.
func changedResources(now, next backend.Resources) *api.Resources {
	if now == next {
		return nil
	}
	out := &api.Resources{}
	if next.CPUs != now.CPUs {
		out.Cpus = ptr(next.CPUs)
	}
	if next.MemoryBytes != now.MemoryBytes {
		out.MemoryBytes = ptr(next.MemoryBytes)
	}
	if next.DiskBytes != now.DiskBytes {
		out.DiskBytes = ptr(next.DiskBytes)
	}
	return out
}

// apiReviewInfo converts the summary of the review state of a sandbox in
// review mode. A sandbox with no summary yet has no pending changes.
func apiReviewInfo(st *review.State) *api.ReviewInfo {
	files := st.Files()
	out := &api.ReviewInfo{Files: &files}
	if st != nil {
		out.Pending = max(st.Pending, 0)
		out.CheckedAt = timePtr(st.CheckedAt)
		out.AppliedAt = timePtr(st.AppliedAt)
		unchecked := st.Unchecked
		out.Unchecked = &unchecked
	}
	return out
}

// apiReviewDiff converts the changes of a sandbox in review or clone mode.
// name and workspace are the sandbox name and the host workspace. With stat, each
// change that is not binary has line counts. The paths and the link
// targets come from the guest: the API sends them as data.
func apiReviewDiff(name, workspace string, d *review.Diff, stat bool) api.ReviewDiff {
	out := api.ReviewDiff{Sandbox: name, Workspace: workspace, Changes: []api.ReviewChange{}}
	if d == nil {
		return out
	}
	if c := d.Clone; c != nil {
		out.Clone = &api.CloneDiff{Base: c.Base, Head: c.Head, Branch: ptrIf(c.Branch), Commits: c.Commits, Uncommitted: c.Uncommitted}
	} else {
		// These fields are always set in review mode, so that a client can
		// tell this daemon from an older one, which has all the changes in the
		// list.
		out.Git, out.Ignored = apiGitChanges(d.Git), apiIgnoredChanges(d.Ignored)
	}
	for i := range d.Changes {
		c := apiReviewChange(&d.Changes[i], stat)
		if d.Clone != nil {
			// Git does not give the sizes, and 0 would say "empty".
			for _, side := range []*api.ReviewSide{c.Old, c.New} {
				if side != nil {
					side.Size = nil
				}
			}
		}
		out.Changes = append(out.Changes, c)
	}
	t := d.Totals()
	out.Totals = api.ReviewTotals{
		Files:        t.Files,
		Added:        t.Added,
		Modified:     t.Modified,
		Deleted:      t.Deleted,
		TypeChanged:  t.TypeChanged,
		Conflicts:    t.Conflicts,
		Refused:      t.Refused,
		LinesAdded:   t.LinesAdded,
		LinesDeleted: t.LinesDeleted,
	}
	out.Truncated = ptrIf(d.Truncated)
	out.Hidden = ptrIf(max(d.Hidden, 0))
	out.Warnings = slicePtr(d.Warnings)
	return out
}

func apiGitChanges(g review.GitChanges) *api.ReviewGitChanges {
	return &api.ReviewGitChanges{Changes: g.Changes, Commits: g.Commits, CommitsUnknown: g.CommitsUnknown, Stash: g.Stash}
}

func apiIgnoredChanges(c review.IgnoredChanges) *api.ReviewIgnoredChanges {
	out := &api.ReviewIgnoredChanges{Changes: c.Changes, Paths: make([]api.ReviewIgnoredPath, 0, len(c.Paths)), MorePaths: c.MorePaths}
	for _, p := range c.Paths {
		out.Paths = append(out.Paths, api.ReviewIgnoredPath{Path: p.Path, Changes: p.Changes})
	}
	return out
}

func apiReviewChange(c *review.Change, stat bool) api.ReviewChange {
	out := api.ReviewChange{
		Path:      c.Path,
		Kind:      api.ReviewChangeKind(c.Kind),
		Old:       apiReviewSide(c.Old),
		New:       apiReviewSide(c.New),
		Binary:    ptrIf(c.Binary),
		Conflict:  ptrIf(c.Conflict),
		Refused:   ptrIf(c.Refused),
		Notes:     slicePtr(c.Notes),
		OldDigest: ptrIf(c.OldDigest),
		NewDigest: ptrIf(c.NewDigest),
	}
	if stat && !c.Binary {
		out.LinesAdded = ptr(max(c.LinesAdded, 0))
		out.LinesDeleted = ptr(max(c.LinesDeleted, 0))
	}
	return out
}

// apiReviewSide converts one side of a change. A symbolic link has no
// mode, and only a file has a size.
func apiReviewSide(s *review.Side) *api.ReviewSide {
	if s == nil {
		return nil
	}
	out := &api.ReviewSide{Type: api.ReviewSideType(s.Type), Sha256: ptrIf(s.SHA256)}
	switch s.Type {
	case review.TypeSymlink:
		out.Link = ptr(s.Link)
	case review.TypeFile:
		out.Size = ptr(max(s.Size, 0))
		out.Mode = ptr(int(review.UnixMode(s.Mode)))
	default:
		out.Mode = ptr(int(review.UnixMode(s.Mode)))
	}
	return out
}

// apiReviewApplyResult converts the result of an apply or a discard.
func apiReviewApplyResult(res *review.ApplyResult) api.ReviewApplyResult {
	out := api.ReviewApplyResult{
		Items:      make([]api.ReviewApplyItem, 0, len(res.Items)),
		DryRun:     res.DryRun,
		Applied:    res.Applied,
		Refused:    res.Refused,
		Conflicts:  res.Conflicts,
		Checkpoint: ptrIf(res.Checkpoint),

		CheckpointWarning: ptrIf(res.CheckpointWarning),
		Git:               apiGitChanges(res.Git),
		Ignored:           apiIgnoredChanges(res.Ignored),
	}
	for _, it := range res.Items {
		out.Items = append(out.Items, api.ReviewApplyItem{
			Path:   it.Path,
			Action: api.ReviewApplyItemAction(it.Action),
			Status: api.ReviewApplyItemStatus(it.Status),
			Reason: ptrIf(it.Reason),

			MergeConflicts: ptrIf(it.MergeConflicts),
		})
	}
	return out
}

// apiSSHAgent converts the SSH agent forwarding of a sandbox to the API
// model. Forwarding that is off gives only enabled=false.
func apiSSHAgent(c *sandbox.SSHAgentConfig) *api.SSHAgentConfig {
	if c == nil || !c.Enabled {
		return &api.SSHAgentConfig{Enabled: ptr(false)}
	}
	keys := append([]string{}, c.Keys...)
	return &api.SSHAgentConfig{Enabled: ptr(true), Keys: &keys, Confirm: ptr(c.Confirms())}
}

// apiAddress converts the API socket of the daemon (paths.Paths.Socket) to
// the form of SystemInfo.api_address, which a client can give as its host:
// npipe:////./pipe/NAME for a named pipe on Windows, else unix:// and the
// path of the Unix socket.
func apiAddress(socket string) string {
	if len(socket) > len(paths.PipePrefix) && strings.EqualFold(socket[:len(paths.PipePrefix)], paths.PipePrefix) {
		return "npipe:////./pipe/" + socket[len(paths.PipePrefix):]
	}
	return "unix://" + socket
}

// apiSSHAgentInfo converts the state of the SSH agent of the host to the
// API model. It has public data only.
func apiSSHAgentInfo(info sshagent.Info) *api.SSHAgentInfo {
	out := &api.SSHAgentInfo{
		Available: info.Available,
		Socket:    ptrIf(info.Socket),
		Source:    ptrIf(info.Source),
		Error:     ptrIf(info.Error),
	}
	if len(info.Keys) > 0 {
		keys := make([]api.SSHKey, 0, len(info.Keys))
		for _, k := range info.Keys {
			keys = append(keys, api.SSHKey{Fingerprint: ptrIf(k.Fingerprint), Type: ptrIf(k.Type), Comment: ptrIf(k.Comment)})
		}
		out.Keys = &keys
	}
	return out
}

// apiMirrorInfo converts the registry mirror of the daemon to the API
// model: the mirror settings, the address of the mirror in the guest and
// the size of its cache.
func apiMirrorInfo(s config.Settings, url string, usage int64) *api.MirrorInfo {
	return &api.MirrorInfo{
		Enabled:         s.MirrorEnabled(),
		Url:             url,
		Bytes:           usage,
		MaxBytes:        s.MirrorMaxBytes(),
		HostCredentials: s.MirrorHostCredentials(),
	}
}

// apiPort converts a published port and its live state to the API model.
// The host address is always set. For the state failed, error tells why,
// and ends with the hint of the manager when there is one.
func apiPort(p sandbox.PortStatus) api.Port {
	proto := api.PortProtocol(p.Protocol)
	if proto == "" {
		proto = api.PortProtocolTcp
	}
	state := api.PortState(p.State)
	msg := p.Error
	if msg != "" && p.Hint != "" {
		msg = strings.TrimSuffix(msg, ".") + ". " + p.Hint
	}
	return api.Port{
		HostIp:      ptr(p.HostAddr().Addr().String()),
		HostPort:    int(p.HostPort),
		GuestPort:   int(p.GuestPort),
		Protocol:    &proto,
		Sandbox:     ptrIf(p.Sandbox),
		State:       ptrIf(state),
		Error:       ptrIf(msg),
		CreatedAt:   timePtr(p.CreatedAt),
		Connections: ptr(max(p.Connections, 0)),
		Auto:        ptrIf(p.Auto),
	}
}

func apiResources(r backend.Resources) api.Resources {
	return api.Resources{Cpus: ptr(r.CPUs), MemoryBytes: ptr(r.MemoryBytes), DiskBytes: ptr(r.DiskBytes)}
}

func apiMounts(ms []backend.Mount) []api.Mount {
	out := make([]api.Mount, 0, len(ms))
	for _, m := range ms {
		out = append(out, api.Mount{Source: m.Source, Destination: m.Destination, ReadOnly: ptr(m.ReadOnly), Review: ptrIf(m.Review)})
	}
	return out
}

func copyInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func apiExec(x *sandbox.Exec) api.Exec {
	out := api.Exec{
		Id:        x.ID,
		SandboxId: x.SandboxID,
		Cmd:       nonNil(append([]string(nil), x.Cmd...)),
		Tty:       x.TTY,
		Running:   x.Running,
		ExitCode:  copyInt(x.ExitCode),
		CreatedAt: x.CreatedAt,
	}
	if x.Agent {
		started, resumed, conversation := x.Started, x.Resumed, x.Conversation
		out.Started, out.Resumed, out.Conversation = &started, &resumed, &conversation
		out.PromptConversation = ptrIf(x.PromptConversation)
	}
	return out
}

func apiSandboxError(e *sandbox.Error) api.Error {
	out := api.Error{Code: e.Code, Message: e.Message, Hint: ptrIf(e.Hint), Reason: ptrIf(errorReason(e))}
	if _, ok := statusForCode(e.Code); !ok {
		out.Code = sandbox.CodeInternal
	}
	return out
}

// apiOperation converts an operation to the API model.
func (s *server) apiOperation(op *sandbox.Operation) api.Operation {
	out := api.Operation{
		Id:         op.ID,
		Kind:       api.OperationKind(op.Kind),
		Target:     ptrIf(op.Target),
		State:      api.OperationState(op.State),
		Progress:   ptrIf(op.Progress),
		Revision:   ptrIf(op.Revision),
		CreatedAt:  op.CreatedAt,
		FinishedAt: timePtr(op.FinishedAt),
		Checkpoint: apiCheckpoint(op.Checkpoint),
		Branch:     apiBranch(op.Branch),
		Warnings:   slicePtr(op.Warnings),
		Reused:     op.Reused,
	}
	if op.Err != nil {
		e := apiSandboxError(op.Err)
		out.Error = &e
	}
	if op.Sandbox != nil {
		sb := apiSandbox(op.Sandbox)
		out.Sandbox = &sb
	}
	if op.Login != nil {
		out.Login = apiSecretLogin(op.Login)
		if op.Kind == sandbox.OpSecretLogin && op.State == sandbox.OpSucceeded {
			out.Login.Sandboxes = apiCredentialSandboxes(op.Sandboxes)
		}
	}
	if d := op.Download; d != nil {
		out.Download = &api.Download{DoneBytes: d.DoneBytes, TotalBytes: d.TotalBytes}
	}
	if t := op.Template; t != nil {
		info := sandbox.TemplateInfo{Template: t, Agent: t.Config.Labels[templates.LabelAgentName]}
		if s.mgr != nil {
			for _, ti := range s.mgr.Templates() {
				if ti.Template != nil && ti.ID == t.ID {
					info.InUse, info.Agent, info.Space = ti.InUse, ti.Agent, ti.Space
					break
				}
			}
		}
		at := apiTemplate(info)
		out.Template = &at
	}
	return out
}

// saveRequest converts the request body of SaveTemplate.
func saveRequest(body api.TemplateSave) sandbox.SaveRequest {
	req := sandbox.SaveRequest{
		Sandbox:          strings.TrimSpace(body.Sandbox),
		Ref:              strings.TrimSpace(body.Ref),
		Stop:             deref(body.Stop),
		IncludeWorkspace: deref(body.IncludeWorkspace),
	}
	if body.Exclude != nil {
		req.Exclude = append([]string(nil), (*body.Exclude)...)
	}
	return req
}

// apiSecretLogin converts the OAuth login of a secret.login operation to
// the API model. The model has no token. Its authorize URL has the state
// value of the login, because the user must open it.
func apiSecretLogin(l *oauth.HostLogin) *api.SecretLogin {
	return &api.SecretLogin{
		Method:          api.SecretLoginMethod(l.Method),
		Scope:           l.Scope,
		Service:         l.Service,
		AuthorizeUrl:    ptrIf(l.AuthorizeURL),
		RedirectUri:     ptrIf(l.RedirectURI),
		UserCode:        ptrIf(l.UserCode),
		VerificationUri: ptrIf(l.VerificationURI),
		ExpiresAt:       timePtr(l.ExpiresAt),
		AccountEmail:    ptrIf(l.AccountEmail),
	}
}

// apiCredentialSandboxes converts the sandboxes of a credential push to the
// API model. The list is never nil, so that a client can see that the daemon
// gives a credential to running sandboxes: an earlier version has no list.
func apiCredentialSandboxes(list []sandbox.CredentialSandbox) *[]api.CredentialSandbox {
	out := make([]api.CredentialSandbox, len(list))
	for i, s := range list {
		out[i] = api.CredentialSandbox{Name: s.Name, Restart: api.CredentialSandboxRestart(s.Restart)}
	}
	return &out
}

// apiSecretOAuth converts an OAuth record to the API model. The model has
// no token.
func apiSecretOAuth(t oauth.Token) *api.SecretOAuth {
	origin := api.SecretOAuthOriginHost
	if t.Origin == oauth.OriginSandbox {
		origin = api.SecretOAuthOriginSandbox
	}
	return &api.SecretOAuth{
		Provider:     t.Provider,
		ExpiresAt:    timePtr(t.ExpiresAt),
		RefreshedAt:  timePtr(t.RefreshedAt),
		AccountEmail: ptrIf(t.Account.Email),
		Origin:       origin,
		NeedsLogin:   t.NeedsLogin,
	}
}

// apiLoginMethods returns the methods of the OAuth logins on the host of a
// service, or nil when the service has no OAuth provider.
func apiLoginMethods(svc credentials.Service) *[]api.SecretLoginMethod {
	if svc.OAuth == "" {
		return nil
	}
	p, ok := oauth.LookupProvider(svc.OAuth)
	if !ok {
		return nil
	}
	var out []api.SecretLoginMethod
	for _, m := range p.LoginMethods() {
		out = append(out, api.SecretLoginMethod(m))
	}
	return slicePtr(out)
}

func apiTemplate(ti sandbox.TemplateInfo) api.Template {
	t := ti.Template
	var labels *map[string]string
	if len(t.Config.Labels) > 0 {
		l := maps.Clone(t.Config.Labels)
		labels = &l
	}
	out := api.Template{
		Id:           t.ID,
		Ref:          t.Ref,
		Refs:         slicePtr(t.Refs),
		Digest:       t.Digest,
		SizeBytes:    t.SizeBytes,
		PulledAt:     t.PulledAt,
		Agent:        ptrIf(ti.Agent),
		AgentVersion: ptrIf(templates.AgentVersion(t.Config.Labels)),
		Workdir:      ptrIf(t.Config.Workdir),
		Labels:       labels,
		InUse:        ti.InUse,
		SignedBy:     slicePtr(t.SignedBy),
	}
	// Only a template with a base disk has base_disk_bytes.
	if t.BaseDisk != "" {
		n := t.BaseDiskBytes
		out.BaseDiskBytes = &n
	}
	// The space is zero for a template that a removal took since the list.
	if n := ti.Space.Bytes; n > 0 {
		shared := ti.Space.Shared()
		out.DiskBytes, out.SharedBytes = &n, &shared
		if len(ti.Space.Shares) > 0 {
			shares := make([]api.TemplateShare, 0, len(ti.Space.Shares))
			for _, sh := range ti.Space.Shares {
				shares = append(shares, api.TemplateShare{Id: sh.ID, Bytes: sh.Bytes})
			}
			out.Shares = &shares
		}
	}
	return out
}

// backendKinds are the isolation types of the built-in backends.
var backendKinds = map[string]api.BackendInfoKind{
	"gvisor":  api.BackendInfoKindGvisor,
	"libkrun": api.BackendInfoKindMicrovm,
	"openvmm": api.BackendInfoKindMicrovm,
	"vz":      api.BackendInfoKindMicrovm,
}

// apiBackendKind returns the isolation type of the backend name for
// BackendInfo.kind, or nil for a backend of unknown type. A backend that
// is not built in can be a driver plug-in (plugins.go).
func apiBackendKind(name string) *api.BackendInfoKind {
	k, ok := backendKinds[name]
	if !ok {
		if k, ok = pluginBackendKind(name); !ok {
			return nil
		}
	}
	return &k
}

func apiRule(r policy.Rule) api.PolicyRule {
	out := api.PolicyRule{
		Id:       r.ID,
		Decision: api.RuleDecision(r.Action),
		Kind:     api.RuleKind(r.Kind),
		Hosts:    nonNil(append([]string(nil), r.Hosts...)),
		Groups:   slicePtr(r.Groups),
		Methods:  slicePtr(r.Methods),
		Paths:    slicePtr(r.Paths),
		Sandbox:  ptrIf(r.Sandbox),
		Source:   api.PolicyRuleSource(r.Source),
	}
	if r.Locked {
		out.Locked = ptr(true)
	}
	fillRuleExtras(&out, r)
	return out
}

// apiApproval converts an approval to the API model. The kind is network
// when the approval has none. A signature approval has an empty host and a
// port of 0, and its key and purpose are in ssh.
func apiApproval(p approvals.Pending) api.Approval {
	kind := api.ApprovalKind(p.Kind)
	if kind == "" {
		kind = api.ApprovalKindNetwork
	}
	out := api.Approval{
		Id:        p.ID,
		Kind:      &kind,
		Sandbox:   p.Sandbox,
		Host:      p.Host,
		Ip:        ptrIf(p.IP),
		Port:      int(p.Port),
		Warning:   ptrIf(p.Warning),
		State:     api.ApprovalState(p.State),
		CreatedAt: p.CreatedAt,
		ExpiresAt: p.ExpiresAt,
	}
	if p.PathType != "" {
		pt := api.PathType(p.PathType)
		out.PathType = &pt
	}
	if pi := p.Process; pi != nil {
		out.Process = &api.ProcessInfo{Pid: ptrIf(pi.PID), Command: ptrIf(pi.Command), User: ptrIf(pi.User)}
	}
	if sg := p.SSH; sg != nil {
		out.Ssh = &api.SSHSignRequest{
			KeyFingerprint: ptrIf(sg.KeyFingerprint),
			KeyType:        ptrIf(sg.KeyType),
			KeyComment:     ptrIf(sg.KeyComment),
			Purpose:        ptrIf(sg.Purpose),
			User:           ptrIf(sg.User),
			Namespace:      ptrIf(sg.Namespace),
			ServerHostKey:  ptrIf(sg.ServerHostKey),
		}
	}
	if b := p.Browser; b != nil {
		// The URL is the full URL that the daemon opens after an allow. The
		// user must see it to decide.
		out.Browser = &api.BrowserApproval{Url: b.URL, Host: b.Host, Path: b.Path, Login: b.Login}
	}
	fillApprovalKit(&out, p)
	return out
}

func apiNetworkLogInfo(st audit.Status) *api.NetworkLogInfo {
	out := &api.NetworkLogInfo{Lost: st.Lost, Failing: st.Failing}
	if st.Lost > 0 {
		out.Error = ptrIf(st.Error)
		out.LastLostAt = ptr(st.LastLost)
	}
	return out
}

func apiRecord(r audit.Record) api.NetworkRecord {
	out := api.NetworkRecord{
		Time:          r.Time,
		Sandbox:       r.Sandbox,
		Host:          r.Host,
		Ip:            ptrIf(r.IP),
		Port:          int(r.Port),
		PathType:      api.PathType(r.PathType),
		Decision:      api.NetworkRecordDecision(r.Decision),
		RuleId:        r.RuleID,
		Reason:        ptrIf(r.Reason),
		Kind:          ptrIf(r.Kind),
		BytesSent:     ptr(r.BytesSent),
		BytesReceived: ptr(r.BytesReceived),
		DurationMs:    ptr(r.DurationMS),
		Method:        ptrIf(r.Method),
		Path:          ptrIf(r.Path),
		Status:        ptrIf(r.Status),
		Count:         ptrIf(r.Count),
		Since:         ptrIf(r.Since),
	}
	fillRecordMCP(&out, r)
	return out
}
