package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Approvals.

func (s *server) ListApprovals(w http.ResponseWriter, r *http.Request) {
	list := s.opts.Approvals.List()
	out := make([]api.Approval, 0, len(list))
	for _, p := range list {
		a := apiApproval(p)
		s.redactApproval(r, &a)
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) AnswerApproval(w http.ResponseWriter, r *http.Request, id string) {
	var body api.ApprovalAnswer
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	// A kit approval has its own answer (kitgrants.go).
	if s.answerKitApproval(w, r, id, body) {
		return
	}
	a := approvals.Answer{Decision: policy.Action(body.Decision), Scope: approvals.ScopeOnce}
	switch a.Decision {
	case policy.Allow, policy.Deny:
	default:
		s.writeError(w, r, invalid("decision must be allow or deny, not %q", body.Decision))
		return
	}
	if body.Scope != nil {
		a.Scope = string(*body.Scope)
	}
	switch a.Scope {
	case approvals.ScopeOnce, approvals.ScopeSandbox, approvals.ScopeAlways:
	default:
		s.writeError(w, r, invalid("scope must be once, sandbox or always, not %q", a.Scope))
		return
	}
	if a.Decision == policy.Deny && a.Scope != approvals.ScopeOnce {
		// A deny adds no rule, so a lasting scope would promise a block
		// that does not exist.
		switch s.approvalKind(id) {
		case approvals.KindSSHSign:
			s.writeError(w, r, invalid("a deny answers this signature only, so its scope must be once, not %q", a.Scope).
				withHint("The next signature with this key asks again."))
			return
		case approvals.KindBrowser:
			s.writeError(w, r, invalid("a deny answers this URL only, so its scope must be once, not %q", a.Scope).
				withHint("The next URL to this host from the sandbox asks again."))
			return
		}
		s.writeError(w, r, invalid("a deny answers this connection only, so its scope must be once, not %q", a.Scope).
			withHint("To block the host for longer, add a rule: sandpit policy deny network HOST"))
		return
	}
	if a.Decision == policy.Allow && a.Scope != approvals.ScopeOnce {
		// One snapshot of the list: approvals come and go while the guest
		// opens connections.
		list := s.opts.Approvals.List()
		i := slices.IndexFunc(list, func(p approvals.Pending) bool { return p.ID == id })
		if i < 0 {
			s.writeError(w, r, notFound("approval %s not found; it can be answered or expired", id))
			return
		}
		switch list[i].Kind {
		case approvals.KindSSHSign:
			// A signature answer adds no rule. "sandbox" keeps a grant for
			// the key until the sandbox stops, and nothing lasts longer.
			if a.Scope == approvals.ScopeAlways {
				s.writeError(w, r, invalid("an ssh-sign approval takes the scope once or sandbox, not always").
					withHint(`To allow this key until the sandbox stops, answer with the scope "sandbox".`))
				return
			}
		case approvals.KindBrowser:
			// A browser answer adds no rule. "sandbox" allows the host of
			// the URL until the sandbox stops, and nothing lasts longer.
			if a.Scope == approvals.ScopeAlways {
				s.writeError(w, r, invalid("a browser approval takes the scope once or sandbox, not always").
					withHint(`To allow URLs to this host until the sandbox stops, answer with the scope "sandbox".`))
				return
			}
		default:
			// The port check applies to network approvals only.
			if list[i].Port == 0 {
				s.writeError(w, r, invalid("this approval has no port, so a rule would allow all ports").
					withHint(`Answer with the scope "once".`))
				return
			}
		}
	}
	p, err := s.opts.Approvals.Answer(id, a)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("approval answered", "id", id, "kind", p.Kind, "decision", string(a.Decision), "scope", a.Scope)
	writeJSON(w, http.StatusOK, apiApproval(p))
}

// approvalKind returns the kind of the approval that waits with this ID,
// or "" when no approval with this ID waits.
func (s *server) approvalKind(id string) string {
	for _, p := range s.opts.Approvals.List() {
		if p.ID == id {
			return p.Kind
		}
	}
	return ""
}

// Templates.

func (s *server) ListTemplates(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	list := m.Templates()
	out := make([]api.Template, 0, len(list))
	for _, t := range list {
		if t.Template != nil {
			out = append(out, apiTemplate(t))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) PullTemplate(w http.ResponseWriter, r *http.Request, _ api.PullTemplateParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.TemplatePull
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	ref := strings.TrimSpace(body.Ref)
	if agent := strings.TrimSpace(deref(body.Agent)); agent != "" {
		op, err := m.MakeAgentTemplate(background(r), agent, ref)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		s.writeOperation(w, op)
		return
	}
	if ref == "" {
		s.writeError(w, r, invalid("ref is required").withHint(`For example {"ref": "ghcr.io/itbm-labs/sandpit/base:1-docker"}.`))
		return
	}
	if _, err := templates.NormaliseRef(ref); err != nil {
		s.writeError(w, r, invalid("%s", err.Error()))
		return
	}
	if e := s.authorizePull(r, ref); e != nil {
		s.writeError(w, r, e)
		return
	}
	op, err := m.PullTemplate(background(r), ref)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

func (s *server) DeleteTemplate(w http.ResponseWriter, r *http.Request, id string) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveTemplate(id); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("template removed", "template", id)
	w.WriteHeader(http.StatusNoContent)
}

// PruneTemplates implements api.ServerInterface.
func (s *server) PruneTemplates(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.TemplatePrune
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	res, err := m.PruneTemplates(r.Context(), sandbox.TemplatePrune{All: deref(body.All), DryRun: deref(body.DryRun)})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.TemplatePruneResult{Templates: make([]api.Template, 0, len(res.Templates)), LeftoverBytes: res.LeftoverBytes, FreedBytes: res.FreedBytes}
	for _, t := range res.Templates {
		out.Templates = append(out.Templates, apiTemplate(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// Events.

// sseEvent is the data of one server-sent event: an api.Event.
type sseEvent struct {
	Seq     int64           `json:"seq"`
	Time    time.Time       `json:"time"`
	Type    string          `json:"type"`
	Sandbox string          `json:"sandbox,omitempty"`
	Data    json.RawMessage `json:"data"`
}

// oneLine removes line breaks, which end an SSE field.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
}

// writeSSE writes one event.
func writeSSE(w io.Writer, e events.Event) error {
	data, err := json.Marshal(e.Data)
	if err != nil || string(data) == "null" {
		data = []byte("{}")
	}
	b, err := json.Marshal(sseEvent{Seq: e.Seq, Time: e.Time, Type: e.Type, Sandbox: e.Sandbox, Data: data})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, oneLine(e.Type), b)
	return err
}

func (s *server) GetEvents(w http.ResponseWriter, r *http.Request, params api.GetEventsParams) {
	if params.Format != nil {
		switch *params.Format {
		case api.GetEventsParamsFormatSandpit:
		case api.GetEventsParamsFormatOcsf:
			// The OCSF stream is in ocsf.go.
			s.streamEventsOCSF(w, r, params)
			return
		default:
			s.writeError(w, r, invalid("format must be sandpit or ocsf, not %q", *params.Format))
			return
		}
	}
	var after int64
	if v := strings.TrimSpace(deref(params.LastEventID)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, r, invalid("Last-Event-ID must be a sequence number"))
			return
		}
		after = n
	}
	var types []string
	for _, t := range strings.Split(deref(params.Types), ",") {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	// A client on another computer does not show the notifications on this
	// desktop, and a token must not turn them off here.
	if deref(params.ShowsNotifications) && s.opts.Notifications != nil && transportOf(r) == TransportLocal {
		defer s.opts.Notifications.AddApp()()
	}
	ctx := r.Context()
	f := events.Filter{Types: types, Sandbox: s.sandboxName(ctx, deref(params.Sandbox)), AfterSeq: after}
	ch, unsubscribe := s.opts.Bus.Subscribe(f)
	defer func() { unsubscribe() }()
	s.streams.Add(1)
	defer s.streams.Add(-1)

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	write := func(fn func() error) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		if err := fn(); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write(func() error { _, err := io.WriteString(w, ": sandpitd event stream\n\n"); return err }) {
		return
	}
	// The bus copies the replay into the buffer of the channel and drops
	// what does not fit. When the buffer is full, send it, and subscribe
	// again after the last event sent, until the replay fits.
	for after > 0 && cap(ch) > 0 && len(ch) == cap(ch) {
		last := f.AfterSeq
		for n := len(ch); n > 0; n-- {
			e, ok := <-ch
			if !ok {
				return
			}
			last = e.Seq
			if !s.redactEvent(r, &e) {
				continue
			}
			if !write(func() error { return writeSSE(w, e) }) {
				return
			}
		}
		unsubscribe()
		f.AfterSeq = last
		ch, unsubscribe = s.opts.Bus.Subscribe(f)
	}
	tick := time.NewTicker(s.keepAlive)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !write(func() error { _, err := io.WriteString(w, ": keep-alive\n\n"); return err }) {
				return
			}
		case e, ok := <-ch:
			if !ok {
				return
			}
			if !s.redactEvent(r, &e) {
				continue
			}
			if !write(func() error { return writeSSE(w, e) }) {
				return
			}
		}
	}
}

// System.

func (s *server) GetHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, api.Health{Status: "ok"})
}

// backendChecks runs the availability check of each backend.
func (s *server) backendChecks(ctx context.Context) []api.BackendInfo {
	check := s.opts.CheckBackend
	if check == nil {
		check = func(ctx context.Context, n string) backend.Check { return s.opts.Drivers[n].Check(ctx) }
	}
	names := make([]string, 0, len(s.opts.Drivers))
	for n, d := range s.opts.Drivers {
		if d != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make([]api.BackendInfo, len(names))
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := check(ctx, n)
			bi := api.BackendInfo{Name: n, Kind: apiBackendKind(n), Available: c.Available, Reason: ptrIf(c.Reason), Limited: slicePtr(c.Limited)}
			if len(c.Details) > 0 {
				d := make(map[string]string, len(c.Details))
				for k, v := range c.Details {
					d[k] = v
				}
				bi.Details = &d
			}
			out[i] = bi
		}()
	}
	wg.Wait()
	return out
}

// sshInfoTimeout limits the probe of the SSH agent of the host for the
// system information. A slow agent must not hold the answer.
// sshInfoGrace is the extra time for a probe that does not stop at the
// end of its context. The sum stays below the 3 s time limit of sandpit
// doctor and sandpit version.
const (
	sshInfoTimeout = 2 * time.Second
	sshInfoGrace   = 500 * time.Millisecond
)

// sshAgentInfo probes the SSH agent of the host with the ssh_agent.socket
// setting. It returns in sshInfoTimeout plus sshInfoGrace or less.
func (s *server) sshAgentInfo(ctx context.Context) sshagent.Info {
	done := make(chan sshagent.Info, 1)
	go func() {
		pctx, cancel := context.WithTimeout(ctx, sshInfoTimeout)
		defer cancel()
		done <- sshagent.Probe(pctx, s.opts.Settings.Get().SSHAgent.Socket)
	}()
	wait := time.NewTimer(sshInfoTimeout + sshInfoGrace)
	defer wait.Stop()
	select {
	case info := <-done:
		return info
	case <-wait.C:
		return sshagent.Info{Error: "the SSH agent of the host did not answer in time"}
	}
}

// userSID returns the SID of the user of the daemon on Windows, where
// os/user gives the SID as the user ID. It returns "" when the user cannot
// be read. The user of a process does not change, so the value is read
// one time.
var userSID = sync.OnceValue(func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Uid
})

func (s *server) GetSystemInfo(w http.ResponseWriter, r *http.Request) {
	p := s.opts.Paths
	// The probe runs while the backends are checked.
	sshInfo := make(chan sshagent.Info, 1)
	go func() { sshInfo <- s.sshAgentInfo(r.Context()) }()
	info := api.SystemInfo{
		Version:        version.Version,
		Commit:         ptrIf(version.Commit),
		Os:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		Pid:            ptr(os.Getpid()),
		Backends:       s.backendChecks(r.Context()),
		Preset:         api.Preset(s.opts.Policy.Preset()),
		Approvals:      s.approvalSettings(),
		SecretStore:    s.opts.Secrets.Backend(),
		DefaultBackend: "",
		Paths: map[string]string{
			"config":     p.ConfigDir,
			"data":       p.DataDir,
			"state":      p.StateDir,
			"runtime":    p.RuntimeDir,
			"socket":     p.Socket(),
			"policy":     p.PolicyFile(),
			"settings":   p.SettingsFile(),
			"ca_cert":    p.CACertFile(),
			"audit_log":  p.AuditLog(),
			"daemon_log": p.DaemonLog(),
			"templates":  p.TemplatesDir(),
			"sandboxes":  p.SandboxesDir(),
		},
	}
	// Windows has no user IDs: the user of a process is its SID.
	if runtime.GOOS == "windows" {
		info.UserSid = ptrIf(userSID())
	} else {
		info.Uid = ptr(os.Getuid())
	}
	info.Features = ptr([]string{
		api.FeatureOfficialTemplates, api.FeatureAgentVersions, api.FeatureBaseTemplates,
		api.FeatureAgentRun, api.FeatureSensitiveFolders, api.FeatureAgentConfig,
		api.FeatureUpdateLabels, api.FeatureBaseImage, api.FeaturePersonal,
		api.FeaturePackageCaches,
	})
	info.ApiAddress = ptr(apiAddress(p.Socket()))
	// The backend auto uses the checks above, which the manager keeps.
	if s.opts.DefaultBackend != nil {
		info.DefaultBackend = s.opts.DefaultBackend()
	}
	if s.mgr != nil {
		info.SandboxesTotal, info.SandboxesRunning = s.mgr.Counts()
	}
	info.SshAgent = apiSSHAgentInfo(<-sshInfo)
	info.Mirror = s.mirrorInfo()
	info.NetworkLog = apiNetworkLogInfo(s.opts.Audit.Status())
	s.fillSystemInfoRemote(&info, r)
	s.fillSystemInfoKits(&info)
	s.fillSystemInfoMCP(&info)
	s.fillSystemInfoOrg(&info)
	s.fillSystemInfoNotifications(&info, r)
	info.LogLevel = ptrIf(s.logLevel())
	info.SettingsError = ptrIf(s.settingsFileError())
	info.SettingsRestartKeys = slicePtr(s.restartKeys())
	writeJSON(w, http.StatusOK, info)
}

func (s *server) GetDiskUsage(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	tb, usage := m.DiskUsage(r.Context())
	out := api.DiskUsage{TemplatesBytes: tb, Sandboxes: make([]api.SandboxUsage, 0, len(usage)), TotalBytes: tb}
	for _, u := range usage {
		su := api.SandboxUsage{Id: u.ID, Name: u.Name, Bytes: u.Bytes, LimitBytes: ptrIf(u.Limit), LastUsedAt: timePtr(u.LastUsedAt), CheckpointBytes: ptrIf(u.CheckpointBytes)}
		if u.State != "" {
			su.State = ptr(api.SandboxState(u.State))
		}
		out.Sandboxes = append(out.Sandboxes, su)
		out.TotalBytes += u.Bytes + u.CheckpointBytes
	}
	tpls := []api.Template{}
	for _, t := range m.Templates() {
		tpls = append(tpls, apiTemplate(t))
	}
	out.Templates = &tpls
	if n, ok := m.TemplateLeftovers(); ok {
		out.LeftoverBytes = &n
	}
	if vm, ok := m.(volumeManager); ok {
		list, err := vm.Volumes(r.Context(), sandbox.VolumeFilter{})
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		vols := []api.VolumeUsage{}
		for _, v := range list {
			// A tmpfs volume uses no disk, and -1 is not known.
			if !v.Tmpfs && v.UsedBytes >= 0 {
				vols = append(vols, api.VolumeUsage{Name: v.Name, Sandbox: v.Sandbox, Bytes: v.UsedBytes})
				out.TotalBytes += v.UsedBytes
			}
		}
		out.Volumes = &vols
	}
	// The cache of the registry mirror is in the data folder too.
	if mb := s.mirrorBytes(); mb != nil {
		out.MirrorBytes = mb
		out.TotalBytes += *mb
	}
	if cm, ok := m.(cacheManager); ok {
		n := cm.PackageCacheUsage(r.Context())
		out.PackageCacheBytes = ptrIf(n)
		out.TotalBytes += n
	}
	if s.opts.Tasks != nil {
		n := s.opts.Tasks.Usage()
		out.TaskBytes = ptrIf(n)
		out.TotalBytes += n
	}
	if bb := s.buildCacheBytes(r.Context()); bb != nil {
		out.BuildCacheBytes = bb
		out.TotalBytes += *bb
	}
	writeJSON(w, http.StatusOK, out)
}
