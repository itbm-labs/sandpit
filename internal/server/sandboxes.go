package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Limits of sandbox requests.
const (
	// maxStopTimeout is the longest stop timeout.
	maxStopTimeout = 24 * time.Hour
	// maxTarBody is the largest tar stream for PUT files. The guest disk
	// limit normally stops a copy first.
	maxTarBody = 1 << 40
	// maxTermSize is the largest terminal width or height.
	maxTermSize = 1 << 16
)

// background returns a context for the start of a long operation. The
// operation runs after the response, so it must not end with the request.
func background(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

// writeOperation writes 202 and the operation.
func (s *server) writeOperation(w http.ResponseWriter, op *sandbox.Operation) {
	w.Header().Set("Location", "/v1/operations/"+url.PathEscape(op.ID))
	writeJSON(w, http.StatusAccepted, s.apiOperation(op))
}

func (s *server) ListSandboxes(w http.ResponseWriter, r *http.Request, params api.ListSandboxesParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	f := sandbox.ListFilter{Workspace: deref(params.Workspace), Agent: deref(params.Agent), Usage: deref(params.Usage)}
	// A label filter that is not valid gives an error, never the list of
	// all sandboxes.
	labels, none, err := labelFilter(params.Label)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	f.Labels = labels
	if f.Workspace != "" {
		if !filepath.IsAbs(f.Workspace) {
			s.writeError(w, r, invalid("the workspace filter must be an absolute path"))
			return
		}
		f.Workspace = filepath.Clean(f.Workspace)
	}
	// Check all the filters before the answer for a filter that matches
	// no sandbox.
	if none {
		writeJSON(w, http.StatusOK, []api.Sandbox{})
		return
	}
	list := m.List(r.Context(), f)
	// The helpers parameter is in mcp.go.
	list = s.filterHelpers(params, list)
	out := make([]api.Sandbox, 0, len(list))
	for _, sb := range list {
		if sb != nil {
			out = append(out, apiSandbox(sb))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) CreateSandbox(w http.ResponseWriter, r *http.Request, _ api.CreateSandboxParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.SandboxCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	req, err := createRequest(body)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The scope check of the token is first (tokens.go). Then the kits
	// (sandboxkit.go) and the MCP gateway (mcp.go).
	if e := s.authorizeCreate(r, &body); e != nil {
		s.writeError(w, r, e)
		return
	}
	if e := s.createKitOptions(r, &body, &req); e != nil {
		s.writeError(w, r, e)
		return
	}
	s.createMCPOptions(&body, &req)
	createBuilderOptions(&body, &req)
	if req.Worktree != "" {
		req.WorktreeAllowed = worktreeCheck(r)
	}
	op, err := m.Create(background(r), req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// labelExample is the hint for a label filter that is not correct.
const labelExample = "Give each label as key=value, for example label=io.sandpit.env.key=web."

// labelFilter reads the label parameters of a list request: each one is
// key=value, and a sandbox must have all of them. A key that is given
// again with another value matches no sandbox: then none is true. No
// parameters give a nil filter.
func labelFilter(list *[]string) (filter map[string]string, none bool, err error) {
	if list == nil {
		return nil, false, nil
	}
	if len(*list) > sandbox.MaxLabels {
		return nil, false, invalid("too many label filters: %d (the limit is %d)", len(*list), sandbox.MaxLabels)
	}
	filter = make(map[string]string, len(*list))
	for _, item := range *list {
		k, v, ok := strings.Cut(item, "=")
		if !ok || k == "" {
			return nil, false, invalid("a label filter must be key=value").withHint(labelExample)
		}
		if old, seen := filter[k]; seen && old != v {
			none = true
		}
		filter[k] = v
	}
	// The same rules as for the labels of a sandbox: a filter that breaks
	// them could match no sandbox.
	if err := sandbox.CheckLabels(filter); err != nil {
		return nil, false, err
	}
	return filter, none, nil
}

// createRequest checks a create body and converts it. The manager checks
// the rest, for example the agent name and the mounts.
func createRequest(b api.SandboxCreate) (sandbox.CreateRequest, error) {
	req := sandbox.CreateRequest{
		Agent:     strings.TrimSpace(b.Agent),
		Name:      deref(b.Name),
		Workspace: deref(b.Workspace),
		Mode:      sandbox.Mode(deref(b.Mode)),
		Template:  deref(b.Template),
		Backend:   deref(b.Backend),
		Shadows:   deref(b.Shadows),
		Worktree:  deref(b.Worktree),
		Env:       deref(b.Env),
		AgentArgs: deref(b.AgentArgs),
		Labels:    deref(b.Labels),
		Workdir:   deref(b.Workdir),
		Pull:      sandbox.PullPolicy(deref(b.Pull)),
		Start:     true,

		AllowNetwork: deref(b.AllowNetwork),
		DenyNetwork:  deref(b.DenyNetwork),
	}
	if b.Start != nil {
		req.Start = *b.Start
	}
	if req.Agent == "" {
		return req, invalid("agent is required").withHint(`Give an agent, for example {"agent": "claude"}.`)
	}
	// The manager checks the labels again. The check here gives the error
	// before any other work.
	if err := sandbox.CheckLabels(req.Labels); err != nil {
		return req, err
	}
	switch req.Mode {
	case "", sandbox.ModeDirect, sandbox.ModeMountless, sandbox.ModeClone, sandbox.ModeReview:
	default:
		return req, invalid("mode must be direct, mountless, clone or review, not %q", req.Mode)
	}
	if req.Workspace != "" {
		if !filepath.IsAbs(req.Workspace) {
			return req, invalid("workspace must be an absolute host path")
		}
		req.Workspace = filepath.Clean(req.Workspace)
	}
	if res := b.Resources; res != nil {
		req.Resources = backend.Resources{
			CPUs:        deref(res.Cpus),
			MemoryBytes: deref(res.MemoryBytes),
			DiskBytes:   deref(res.DiskBytes),
		}
		if req.Resources.CPUs < 0 || req.Resources.MemoryBytes < 0 || req.Resources.DiskBytes < 0 {
			return req, invalid("resources must not be negative")
		}
	}
	for i, mt := range deref(b.Mounts) {
		if !filepath.IsAbs(mt.Source) {
			return req, invalid("mounts[%d].source must be an absolute host path", i)
		}
		if !path.IsAbs(mt.Destination) {
			return req, invalid("mounts[%d].destination must be an absolute guest path", i)
		}
		req.Mounts = append(req.Mounts, backend.Mount{Source: mt.Source, Destination: mt.Destination, ReadOnly: deref(mt.ReadOnly)})
	}
	if err := checkEnv(req.Env); err != nil {
		return req, err
	}
	if n := len(deref(b.Ports)); n > portfwd.MaxMappings {
		return req, invalid("too many ports: %d (the limit is %d)", n, portfwd.MaxMappings)
	}
	for i, p := range deref(b.Ports) {
		mp, err := portMapping(p)
		if err != nil {
			return req, atField(portAPIError(err), fmt.Sprintf("ports[%d]", i))
		}
		req.Ports = append(req.Ports, mp)
	}
	if a := b.SshAgent; a != nil {
		cfg := sandbox.SSHAgentConfig{Enabled: deref(a.Enabled), Keys: deref(a.Keys)}
		if a.Confirm != nil {
			cfg.Confirm = ptr(*a.Confirm)
		}
		// The error has the code invalid_argument and a hint.
		if _, err := cfg.Check(); err != nil {
			return req, err
		}
		req.SSHAgent = &cfg
	}
	if d := b.Display; d != nil {
		// The manager checks the size: the error has the code
		// invalid_argument and a hint.
		req.Display = display.Size{Width: d.Width, Height: d.Height}
		if req.Display.IsZero() {
			return req, invalid("display needs a width and a height").
				withHint(fmt.Sprintf("Give a size from %dx%d to %dx%d, for example %s.",
					display.MinWidth, display.MinHeight, display.MaxWidth, display.MaxHeight, display.Default()))
		}
	}
	return req, nil
}

// checkEnv checks environment variable names.
func checkEnv(env map[string]string) error {
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return invalid("environment variable name %q is not valid", k)
		}
		if strings.ContainsRune(v, 0) {
			return invalid("the value of environment variable %s has a NUL byte", k)
		}
	}
	return nil
}

func (s *server) GetSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	sb, err := m.Get(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiSandbox(sb))
}

func (s *server) DeleteSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.DeleteSandboxParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	op, err := m.Remove(background(r), id, deref(params.Force))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

func (s *server) StartSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.StartSandboxParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	op, err := m.Start(background(r), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

func (s *server) StopSandbox(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.StopSandboxParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	timeout := 10 * time.Second
	if params.Timeout != nil {
		if *params.Timeout < 0 {
			s.writeError(w, r, invalid("timeout must not be negative"))
			return
		}
		// Compare before the multiplication, which can overflow.
		if int64(*params.Timeout) > int64(maxStopTimeout/time.Second) {
			timeout = maxStopTimeout
		} else {
			timeout = time.Duration(*params.Timeout) * time.Second
		}
	}
	op, err := m.Stop(background(r), id, timeout)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeOperation(w, op)
}

// maxOperationWait is the longest wait of GetOperation, in seconds.
const maxOperationWait = 60

func (s *server) GetOperation(w http.ResponseWriter, r *http.Request, id string, params api.GetOperationParams) {
	wait, revision := deref(params.Wait), deref(params.Revision)
	if wait < 0 || wait > maxOperationWait {
		s.writeError(w, r, invalid("wait must be 0 to %d seconds", maxOperationWait))
		return
	}
	if revision < 0 {
		s.writeError(w, r, invalid("revision must not be negative"))
		return
	}
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	// The wait ends early when the client goes away, when the daemon stops
	// and when the token of the client is revoked.
	op, err := m.WaitOperation(r.Context(), id, revision, time.Duration(wait)*time.Second)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if op == nil {
		s.writeError(w, r, notFound("operation %s not found", id))
		return
	}
	out := s.apiOperation(op)
	s.redactOperation(r, &out)
	writeJSON(w, http.StatusOK, out)
}

func (s *server) CreateExec(w http.ResponseWriter, r *http.Request, id api.SandboxID, _ api.CreateExecParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.ExecCreate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	req := sandbox.ExecRequest{
		Agent:   deref(body.Agent),
		Cmd:     deref(body.Cmd),
		Env:     deref(body.Env),
		Workdir: deref(body.Workdir),
		User:    deref(body.User),
		TTY:     deref(body.Tty),
		Stdin:   deref(body.Stdin),
		Rows:    deref(body.Rows),
		Cols:    deref(body.Cols),
		Detach:  deref(body.Detach),
	}
	switch {
	case !req.Agent && len(req.Cmd) == 0:
		s.writeError(w, r, invalid("cmd is required unless agent is true").withHint(`For example {"cmd": ["bash"], "tty": true, "stdin": true}.`))
		return
	case !req.Agent && req.Cmd[0] == "":
		s.writeError(w, r, invalid("the command name is empty"))
		return
	case req.Rows < 0 || req.Cols < 0 || req.Rows >= maxTermSize || req.Cols >= maxTermSize:
		s.writeError(w, r, invalid("rows and cols must be from 0 to %d", maxTermSize-1))
		return
	case req.Workdir != "" && !path.IsAbs(req.Workdir):
		s.writeError(w, r, invalid("workdir must be an absolute guest path"))
		return
	}
	if err := checkEnv(req.Env); err != nil {
		s.writeError(w, r, err)
		return
	}
	x, err := m.Exec(r.Context(), id, req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, apiExec(x))
}

func (s *server) GetExec(w http.ResponseWriter, r *http.Request, id string) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	x, err := m.GetExec(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiExec(x))
}

// guestPath checks an absolute path in the sandbox.
func guestPath(p string) error {
	switch {
	case p == "":
		return invalid("path is required")
	case !path.IsAbs(p):
		return invalid("path must be an absolute path in the sandbox, not %q", p)
	case strings.ContainsRune(p, 0):
		return invalid("path has a NUL byte")
	case len(p) > 4096:
		return invalid("path is longer than 4096 bytes")
	}
	return nil
}

func (s *server) GetFiles(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.GetFilesParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	if err := guestPath(params.Path); err != nil {
		s.writeError(w, r, err)
		return
	}
	rc, err := m.CopyFrom(r.Context(), id, params.Path, deref(params.FollowLinks))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	defer rc.Close()
	h := w.Header()
	h.Set("Content-Type", "application/x-tar")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, rc); err != nil {
		if r.Context().Err() == nil {
			s.log.Warn("copy from a sandbox stopped", "sandbox", id, "error", err)
		}
		// The status is sent. Break the connection, so that the client
		// does not take a cut stream for a complete one.
		panic(http.ErrAbortHandler)
	}
}

func (s *server) PutFiles(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.PutFilesParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	if err := guestPath(params.Path); err != nil {
		s.writeError(w, r, err)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/x-tar" && mt != "application/octet-stream") {
			s.writeError(w, r, newError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid,
				"the request body must be a tar stream (Content-Type: application/x-tar)"))
			return
		}
	}
	body := http.MaxBytesReader(w, r.Body, maxTarBody)
	if err := m.CopyTo(r.Context(), id, params.Path, body); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.writeError(w, r, newError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid, "the tar stream is too large"))
			return
		}
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Published ports.

// maxPort is the largest TCP port.
const maxPort = 65535

// portExample is the hint for a publish body that is not correct.
const portExample = `Give the ports, for example {"host_port": 8080, "guest_port": 3000}.`

func (s *server) ListPorts(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	ports, err := m.Ports(r.Context(), id)
	if err != nil {
		s.writeError(w, r, portAPIError(err))
		return
	}
	out := make([]api.Port, 0, len(ports))
	for _, p := range ports {
		out = append(out, apiPort(p))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) PublishPort(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.Port
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	mp, err := portMapping(body)
	if err != nil {
		s.writeError(w, r, portAPIError(err))
		return
	}
	if e := s.authorizePublish(r, &body); e != nil {
		s.writeError(w, r, e)
		return
	}
	st, err := m.PublishPort(r.Context(), id, mp)
	if err != nil {
		s.writeError(w, r, portAPIError(err))
		return
	}
	// An identical publish also gives 201 (see api/openapi.yaml).
	writeJSON(w, http.StatusCreated, apiPort(st))
}

func (s *server) UnpublishPort(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.UnpublishPortParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	if params.HostPort < 1 || params.HostPort > maxPort {
		s.writeError(w, r, invalid("host_port must be from 1 to %d, not %d", maxPort, params.HostPort))
		return
	}
	var hostIP *netip.Addr
	if params.HostIp != nil {
		if *params.HostIp == "" {
			s.writeError(w, r, invalid("host_ip is empty").
				withHint("Give an IP address, for example host_ip=127.0.0.1. To remove the port on all host addresses, leave out host_ip."))
			return
		}
		ip, err := portfwd.ParseHostIP(*params.HostIp)
		if err != nil {
			s.writeError(w, r, portAPIError(err))
			return
		}
		hostIP = &ip
	}
	if _, err := m.UnpublishPort(r.Context(), id, hostIP, uint16(params.HostPort)); err != nil {
		s.writeError(w, r, portAPIError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// portMapping checks the body of a publish and converts it. It ignores the
// read-only fields. A missing or empty host_ip gives 127.0.0.1. The host
// port 0 stays 0: the manager then selects a free host port. The manager
// checks the rest, for example the conflicts.
func portMapping(b api.Port) (portfwd.Mapping, error) {
	if b.HostPort < 0 || b.HostPort > maxPort {
		return portfwd.Mapping{}, invalid("host_port must be from 0 to %d, not %d", maxPort, b.HostPort).withHint(portExample)
	}
	if b.GuestPort < 1 || b.GuestPort > maxPort {
		return portfwd.Mapping{}, invalid("guest_port must be from 1 to %d, not %d", maxPort, b.GuestPort).withHint(portExample)
	}
	m := portfwd.Mapping{HostPort: uint16(b.HostPort), GuestPort: uint16(b.GuestPort)}
	if b.Protocol != nil {
		m.Protocol = string(*b.Protocol)
	}
	if b.HostIp != nil {
		ip, err := portfwd.ParseHostIP(*b.HostIp)
		if err != nil {
			return portfwd.Mapping{}, err
		}
		m.HostIP = ip
	}
	free := m.HostPort == 0
	if free {
		m.HostPort = 1 // for the check of the other fields
	}
	m, err := m.Validate()
	if free {
		m.HostPort = 0
	}
	return m, err
}

// atField adds the name of the request field to the message of an API
// error. Other errors stay as they are.
func atField(err error, field string) error {
	var ae *apiError
	if !errors.As(err, &ae) {
		return err
	}
	e := *ae
	e.Message = field + ": " + e.Message
	return &e
}

// portAPIError maps an error of package portfwd to an API error:
// ErrInvalid gives 400, ErrForbidden 403 and ErrConflict 409, with the
// hint of the error. ErrClosed gives 500. Other errors stay as they are,
// and writeError maps them: a listen error with no kind (an errno that
// portfwd does not know) gives 500. The manager converts its own errors to
// *sandbox.Error, which also stay as they are. The messages of portfwd
// hold addresses and ports only, never data of a connection.
func portAPIError(err error) error {
	var se *sandbox.Error
	var ae *apiError
	if err == nil || errors.As(err, &se) || errors.As(err, &ae) {
		return err
	}
	hint := ""
	var pe *portfwd.Error
	if errors.As(err, &pe) {
		hint = pe.Hint
	}
	switch {
	case errors.Is(err, portfwd.ErrInvalid):
		return invalid("%s", err.Error()).withHint(hint)
	case errors.Is(err, portfwd.ErrForbidden):
		return forbidden("%s", err.Error()).withHint(hint)
	case errors.Is(err, portfwd.ErrConflict):
		return conflict("%s", err.Error()).withHint(hint)
	case errors.Is(err, portfwd.ErrClosed):
		return newError(http.StatusInternalServerError, sandbox.CodeInternal, "%s", err.Error()).
			withHint("The sandbox stops. Try again when it runs or is stopped.")
	}
	return err
}
