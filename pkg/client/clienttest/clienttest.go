// Package clienttest has a fake sandpitd for tests of API clients.
//
// The fake serves the API of api/openapi.yaml on a Unix socket, with data
// in memory. It records each request. It does not run sandboxes: a command
// session runs the ExecFunc of the server.
//
// Use New in a test. Give Host to client.New or to the CLI.
//
// Each feature of the daemon that has its own file in package server has
// a file of the same name in this package, for example kits.go or mcp.go.
// The endpoints of a feature that the daemon does not have yet answer 501
// not_implemented with the text of the daemon. The shared endpoints in
// this file call hooks in these feature files, for example
// createKitOptions in CreateSandbox, so that a feature changes only its
// own file. A hook that has no work yet changes nothing.
package clienttest

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Request is a request that the fake received.
type Request struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// PutFiles is the record of one PUT /v1/sandboxes/{id}/files.
type PutFiles struct {
	Sandbox string
	Path    string
	Tar     []byte
}

// pullBytes is the size of the download of each template pull of the fake.
const pullBytes = 48 << 20

// Server is a fake sandpitd. Change its fields only under Lock and Unlock,
// or before the first request.
type Server struct {
	// Socket is the path of the Unix socket.
	Socket string

	mu sync.Mutex
	// Sandboxes by ID.
	Sandboxes map[string]*api.Sandbox
	// Operations by ID.
	Operations map[string]*api.Operation
	// OpPolls is the number of GET /v1/operations polls before an operation
	// finishes. The default is 1.
	OpPolls int
	opSeen  map[string]int
	opDone  map[string]func(*api.Operation)
	// opPulls holds the IDs of the operations that show a download.
	opPulls map[string]bool
	// opLayers holds the official templates whose agent layer an operation adds
	// to a base image. The operation shows it after the download.
	opLayers map[string]string
	// opReuses holds the IDs of the creates that use a sandbox that existed.
	opReuses map[string]bool
	// CloneCheck, if set, changes the sandbox of a clone check. When it
	// returns a text, the check fails with it.
	CloneCheck func(sb *api.Sandbox) (failure string)
	// GuardAlerts are the alerts of the workspace guards, the newest first,
	// and GuardDiffs their changes by ID. NewGuardAlerts are the IDs that the
	// next check of the guards returns.
	GuardAlerts    []api.GuardAlert
	GuardDiffs     map[string]string
	NewGuardAlerts []string
	// OnCreate, if set, changes the sandbox of a create request that the fake
	// accepted, for example its copied files.
	OnCreate func(req api.SandboxCreate, sb *api.Sandbox)
	// WorktreeRefusal, if set, is the message of the conflict for each
	// DELETE of a sandbox with its worktree.
	WorktreeRefusal string
	// RemovedWorktrees records the workspaces of the sandboxes that a DELETE
	// removed with their worktrees. The fake deletes no folder.
	RemovedWorktrees []string
	// FailCreate, if set, makes create operations fail with this error.
	FailCreate *api.Error
	// RefuseCreate, if set, is the answer to each create request. The HTTP
	// status comes from the code, as in the daemon.
	RefuseCreate *api.Error
	// StrictCreate makes a create follow more rules of the daemon (see
	// create.go): it refuses an official agent template that the daemon
	// cannot make, it uses the sandbox that exists for the same agent, folder
	// and mode, and it makes or downloads a template that is not in
	// Templates.
	StrictCreate bool
	// KitsNeedGrant makes a create and a recreate with kits fail with the
	// reason kit_approval_required when no stored grant covers the kits,
	// as in a daemon with the approvals off.
	KitsNeedGrant bool
	// FailRemove makes the remove operations of the sandboxes with these
	// names fail with these errors.
	FailRemove map[string]*api.Error
	// NoCreateCancel makes the fake an older daemon, which cannot cancel a
	// create.
	NoCreateCancel bool
	// NoPullCancel makes the fake an older daemon, which cannot cancel a
	// template pull.
	NoPullCancel bool
	// NoUpdate makes the fake an older daemon, which has no call to change
	// the settings of a sandbox, none to restart it and none for its logs.
	// It refuses a create with one of these settings (lifecycle.go).
	NoUpdate bool
	// Logs has the log entries of each sandbox, by its ID or its name.
	Logs map[string][]api.SandboxLogEntry
	// LogFollow, when it is not nil, gives the entries that a call of the
	// logs with follow gets after Logs. The call ends when it is closed.
	LogFollow chan api.SandboxLogEntry
	// CreateWarnings are more warnings of each new sandbox.
	CreateWarnings []string
	// FailLogin, if set, makes the OAuth logins on the host fail with this
	// error at their end. See login.go for the login rules.
	FailLogin *api.Error
	// FailPublish, if set, makes POST /v1/sandboxes/{id}/ports of a sandbox
	// that exists fail with this error. The HTTP status comes from the
	// code, as in the daemon. See ports.go for the port rules.
	FailPublish *api.Error
	// UnknownFields are the fields of the body that POST /v1/sandboxes
	// refuses, as a daemon of an earlier version does.
	UnknownFields []string
	// Execs by ID.
	Execs map[string]*Exec
	// ExecFunc runs a command session. The default is DefaultExec.
	ExecFunc func(x *ExecIO) int
	// Files holds tar streams for GET /v1/sandboxes/{id}/files, by
	// "<sandbox name>:<path>". The key "*:<path>" matches all sandboxes.
	Files map[string][]byte
	// Puts records PUT /v1/sandboxes/{id}/files.
	Puts []PutFiles
	// Policy settings.
	Policy api.Policy
	// Rules are the policy rules.
	Rules []api.PolicyRule
	// RuleWarnings are the warnings in the answers of POST /v1/policy/rules.
	RuleWarnings []string
	// NoGroups makes the fake a daemon that has no groups of hosts (see
	// policygroups.go).
	NoGroups bool
	// RefuseRuleKind is a kind of a rule that the fake refuses, as a daemon
	// with a rule of the other decision for the same hosts does.
	RefuseRuleKind api.RuleKind
	// PortDial connects to a port of a sandbox for GET
	// /v1/sandboxes/{id}/guest-ports/{port}/connect (see portconnect.go).
	PortDial func(sandbox string, port int) (PortStream, error)
	// NoPortConnect makes the fake a daemon that does not know this call.
	NoPortConnect bool
	// ReloadResult, if set, is the answer of POST /v1/system/reload.
	ReloadResult *api.ReloadResult
	// CheckResult, if set, is the answer of POST /v1/policy/check.
	CheckResult *api.PolicyCheckResult
	// LogRecords are the network decision records.
	LogRecords []api.NetworkRecord
	// Connections are the open connections.
	Connections []api.NetworkConnection
	// SecretValues hold the secret values by "<scope>/<name>". The fake
	// never returns them in an answer.
	SecretValues map[string]string
	// Secrets hold the secret entries by "<scope>/<name>".
	Secrets map[string]api.Secret
	// FailSecrets, if set, makes GET /v1/secrets fail with this error. The
	// HTTP status comes from the code, as in the daemon.
	FailSecrets *api.Error
	// CustomSecrets hold the definitions of the custom secrets by
	// "<scope>/<name>", in the form that the fake keeps: the guest
	// variables and the prefix are always set.
	CustomSecrets map[string]api.CustomSecretSpec
	// SecretWarnings, HelperStates and Verifications give what the fake
	// answers for a secret, by "<scope>/<name>": the warnings of a new
	// value, the state after the first run of a credential helper, and the
	// result of a check. With no entry, there is no warning and no state,
	// and a check is not implemented.
	SecretWarnings map[string][]string
	HelperStates   map[string]api.SecretStatus
	Verifications  map[string]api.SecretVerification
	// SecretErrors has the message of the error 400 of PutSecret for a key
	// "scope/name": the daemon refuses the value.
	SecretErrors map[string]string
	// NoDryRun makes the fake a daemon that does not know the parameter
	// dry_run of a secret PUT.
	NoDryRun bool
	// OldSecrets makes the fake a daemon that is older than the accounts, the
	// check of a secret, the change of a definition with its value kept, and
	// custom secrets with more hosts or other places.
	OldSecrets bool
	// Services are the built-in services.
	Services []api.Service
	// CredentialSandboxes are the running sandboxes that use each secret
	// that a client sets. Nil makes the fake a daemon of an earlier version,
	// whose answers have no list.
	CredentialSandboxes []api.CredentialSandbox
	// Approvals are the approvals that wait.
	Approvals []api.Approval
	// Answers records the answers of approvals by ID.
	Answers map[string]api.ApprovalAnswer
	// Templates on the host.
	Templates []api.Template
	// Pulls records the references of template pulls. A pull of an agent
	// template adds "<agent>@<base>" (MakeAgentTemplate). A pull shows a
	// download of pullBytes while it runs.
	Pulls []string
	// PullWarnings are the warnings of the template pull and the agent
	// update operations.
	PullWarnings []string
	// FailPull, if set, makes the template pull operations fail with this
	// error at their end.
	FailPull *api.Error
	// PullDigest is the digest of the templates that a pull adds. Empty
	// gives a fixed digest.
	PullDigest string
	// Agents has the versions of the built-in agents of GET /v1/agents (see
	// agents.go).
	Agents []api.AgentInfo
	// AgentNewest and AgentCheckErrors are the answers of the vendors for a
	// check, by agent name.
	AgentNewest, AgentCheckErrors map[string]string
	// AgentUpdates records the agent updates that the fake accepted.
	AgentUpdates []AgentUpdate
	// FailUpdate, if set, makes the agent update operations fail with this
	// error at their end.
	FailUpdate *api.Error
	// NoDownload makes the fake a daemon of an old version: a pull does not
	// show its download.
	NoDownload bool
	// NoReused makes the fake a daemon of an old version: the operation of
	// a create does not tell if the sandbox existed before.
	NoReused bool
	// Saves records the template saves that the fake accepted (see
	// templatesave.go).
	Saves []api.TemplateSave
	// FailSave, if set, makes the template save operations fail with this
	// error at their end.
	FailSave *api.Error
	// LoseBuilder makes the next use of a kept builder sandbox fail (see
	// builder.go).
	LoseBuilder bool
	// FailExport, if set, makes the export and the push of a template fail
	// with this error.
	FailExport *api.Error
	builders   builderState
	// SensitiveFolders are the host folders that a create request must
	// accept with allow_sensitive_folders, with the text of the error.
	SensitiveFolders map[string]string
	// Conversation tells that the agent of each sandbox has an earlier
	// conversation. PromptConversation tells that it has one that only a
	// prompt can continue.
	Conversation, PromptConversation bool
	// Info is the answer of GET /v1/system/info.
	Info api.SystemInfo
	// LeftoverBytes is the size of the files of pulls that stopped. A prune
	// of the templates sets it to 0.
	LeftoverBytes int64
	// MirrorBytes is the size of the cache of the registry mirror (see
	// mirror.go).
	MirrorBytes int64
	// TaskBytes is the size of the logs and the results of the tasks in the
	// disk usage. With 0, the disk usage does not have it.
	TaskBytes int64
	// NoMirror makes the fake a daemon with no registry mirror (see
	// mirror.go).
	NoMirror bool
	// mirrorClears counts the clears of the mirror cache.
	mirrorClears int
	// Settings are the daemon settings of GET and PUT
	// /v1/system/settings.
	Settings api.DaemonSettings
	// FailSettings, if set, makes PUT /v1/system/settings with good values
	// fail with this error. The HTTP status comes from the code, as in the
	// daemon. For example, the daemon answers conflict when the settings
	// file has an error.
	FailSettings *api.Error
	// EditSettings, if set, changes the answer of GET
	// /v1/system/settings/keys, for example the source of a setting.
	EditSettings func(*api.SettingsList)
	// RemoteClient makes PATCH /v1/system/settings/keys answer as for a
	// client on another computer (host_only).
	RemoteClient bool
	// CPUUsage holds the CPU time in nanoseconds of running sandboxes, by
	// sandbox ID or name. The fake sets cpu_usage_ns from it in GET
	// /v1/sandboxes/{id}, and in GET /v1/sandboxes with usage=true, as the
	// daemon does. A sandbox that has cpu_usage_ns keeps its value.
	CPUUsage map[string]int64
	// Models are the models of each model provider that runs (see
	// model.go).
	Models map[string][]api.ModelInfo
	// NoModels makes the fake an older daemon, which does not know model
	// servers and ask (see model.go).
	NoModels bool
	// Requests records all requests.
	Requests []Request
	// reviews holds the review mode data of sandboxes by name or ID (see
	// SetReview in review.go).
	reviews map[string]*reviewData
	// logins holds the OAuth logins on the host (login.go).
	logins loginState
	// checkpoints holds the checkpoints (checkpoints.go).
	checkpoints checkpointState
	// tasks holds the tasks and the result of a branch (tasks.go).
	tasks taskState
	// packageCaches are the package caches (caches.go).
	packageCaches []api.PackageCache

	// DropEventsAfter closes an event stream after this number of events,
	// once for each value. Zero turns it off.
	DropEventsAfter int
	// LastEventIDs records the Last-Event-ID header of each event request.
	LastEventIDs []string
	events       []api.Event
	seq          int64
	eventSubs    map[chan struct{}]struct{}
	// showStreams is the result of NotificationStreams.
	showStreams int
	// history holds the conversations of AddHistory.
	history []fakeConversation
	// usageReport, usageQuery and budgets belong to usage.go.
	usageReport api.UsageReport
	usageItems  map[api.UsageGroup][]api.UsageItem
	// sandboxDays has the days of a sandbox, by its ID.
	sandboxDays map[string][]api.UsageItem
	usageQuery  api.GetUsageParams
	budgets     map[string]api.BudgetStatus
	idSeq       int

	srv *http.Server
	ln  net.Listener
	// host is the result of Host.
	host string
	dir  string
	// settingsDir has the settings file of ChangeSettings when Settings.File
	// is not a real file (settingskeys.go).
	settingsDir string
}

// New starts a fake daemon on a Unix socket in a new temporary folder. It
// stops the daemon at the end of the test.
func New(t testing.TB) *Server {
	t.Helper()
	s, err := Start()
	if err != nil {
		t.Fatalf("start fake daemon: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

// Start starts a fake daemon. Call Close at the end.
func Start() (*Server, error) {
	// The path of a Unix socket must be short, so use a short folder in the
	// temporary folder, not t.TempDir.
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		return nil, err
	}
	s, err := StartAt(filepath.Join(dir, "d.sock"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	s.dir = dir
	return s, nil
}

// StartAt starts a fake daemon on a socket path. The path must be shorter
// than 108 bytes. On Windows, it can also be a named pipe (\\.\pipe\NAME).
// Close removes the socket.
func StartAt(socket string) (*Server, error) {
	s := &Server{
		Socket:       socket,
		Sandboxes:    map[string]*api.Sandbox{},
		Operations:   map[string]*api.Operation{},
		OpPolls:      1,
		opSeen:       map[string]int{},
		opDone:       map[string]func(*api.Operation){},
		opPulls:      map[string]bool{},
		opLayers:     map[string]string{},
		opReuses:     map[string]bool{},
		Execs:        map[string]*Exec{},
		Files:        map[string][]byte{},
		SecretValues: map[string]string{},
		Secrets:      map[string]api.Secret{},
		Answers:      map[string]api.ApprovalAnswer{},
		eventSubs:    map[chan struct{}]struct{}{},
		Policy: api.Policy{
			Default:       api.Balanced,
			PresetVersion: "2026.11",
			Approvals:     api.ApprovalSettings{Enabled: false, TimeoutSeconds: 30},
		},
		Services: []api.Service{
			{Name: "anthropic", Env: []string{"ANTHROPIC_API_KEY"}, Hosts: []string{"api.anthropic.com"}, Injection: ptr("anthropic"),
				LoginMethods: &[]api.SecretLoginMethod{api.SecretLoginMethodBrowser, api.SecretLoginMethodManual}},
			{Name: "openai", Env: []string{"OPENAI_API_KEY"}, Hosts: []string{"api.openai.com"}, Injection: ptr("bearer"),
				LoginMethods: &[]api.SecretLoginMethod{api.SecretLoginMethodBrowser, api.SecretLoginMethodDevice}},
			{Name: "github", Env: []string{"GH_TOKEN", "GITHUB_TOKEN"}, Hosts: []string{"api.github.com", "github.com"}, Injection: ptr("bearer")},
		},
		Info: api.SystemInfo{
			Version:        "0.1.0-fake",
			Os:             "linux",
			Arch:           "amd64",
			Backends:       []api.BackendInfo{{Name: "gvisor", Available: true}},
			DefaultBackend: "gvisor",
			Paths:          map[string]string{"socket": "/run/sandpit/sandpitd.sock"},
			Preset:         api.Balanced,
			Approvals:      api.ApprovalSettings{TimeoutSeconds: 30},
			SecretStore:    "file",
			Features: &[]string{api.FeatureOfficialTemplates, api.FeatureAgentVersions, api.FeatureBaseTemplates,
				api.FeatureAgentRun, api.FeatureSensitiveFolders, api.FeatureAgentConfig,
				api.FeatureUpdateLabels, api.FeatureBaseImage, api.FeaturePersonal, api.FeaturePackageCaches},
		},
		Agents:   defaultAgents(),
		Settings: defaultSettings(),
		CPUUsage: map[string]int64{},
	}
	s.CustomSecrets = map[string]api.CustomSecretSpec{}
	ln, err := Listen(s.Socket)
	if err != nil {
		return nil, err
	}
	var pipe net.Listener
	host := pipeHost(s.Socket)
	s.ln, s.host = ln, host
	if host == "" {
		s.host = "unix://" + s.Socket
		if pipe, host, err = listenPipe(s.Socket); err != nil {
			ln.Close()
			return nil, err
		}
	}
	h := api.HandlerWithOptions(s, api.StdHTTPServerOptions{
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		},
	})
	// The record is first, so that it also has the requests that the
	// authentication (tokens.go) refuses.
	s.srv = &http.Server{Handler: s.record(s.authenticate(h)), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	if pipe != nil {
		s.host = host
		go func() { _ = s.srv.Serve(pipe) }()
	}
	return s, nil
}

// Host returns the host value for client.New: "unix://<socket>". On Windows,
// it is the named pipe of the fake, because the daemon has a named pipe there.
func (s *Server) Host() string { return s.host }

// Close stops the server and removes the socket folder.
func (s *Server) Close() {
	s.mu.Lock()
	for ch := range s.eventSubs {
		close(ch)
		delete(s.eventSubs, ch)
	}
	s.mu.Unlock()
	_ = s.srv.Close()
	_ = os.Remove(s.Socket)
	if s.dir != "" {
		_ = os.RemoveAll(s.dir)
	}
	s.mu.Lock()
	dir := s.settingsDir
	s.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

// Lock locks the server data.
func (s *Server) Lock() { s.mu.Lock() }

// Unlock unlocks the server data.
func (s *Server) Unlock() { s.mu.Unlock() }

// RequestsTo returns the recorded requests with this method and path.
func (s *Server) RequestsTo(method, path string) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Request
	for _, r := range s.Requests {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (s *Server) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Body != nil && r.Header.Get("Content-Type") != "application/x-tar" {
			// The record keeps the first 1 MiB of the body. The handler
			// reads all of it, because some bodies are larger (an apply
			// body can have 8 MiB).
			body, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
		}
		s.mu.Lock()
		s.Requests = append(s.Requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
		s.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func ptr[T any](v T) *T { return &v }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg, hint string) {
	e := api.Error{Code: code, Message: msg}
	if hint != "" {
		e.Hint = &hint
	}
	writeJSON(w, status, e)
}

// writeAPIError writes e with the HTTP status of its code, as the daemon
// does: for example 401 for unauthenticated and 403 for forbidden. The
// answer keeps the hint and the reason of e.
func writeAPIError(w http.ResponseWriter, e *api.Error) {
	status := statusOf(e.Code)
	if e.Code == "unauthenticated" {
		status = http.StatusUnauthorized
		w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit"`)
	}
	writeJSON(w, status, e)
}

func (s *Server) nextID(prefix string) string {
	s.idSeq++
	return fmt.Sprintf("%s%04d", prefix, s.idSeq)
}

// AddSandbox adds a sandbox with defaults for the fields that are empty.
func (s *Server) AddSandbox(sb api.Sandbox) *api.Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addSandbox(sb)
}

// SetState sets the state of a sandbox, as another client of the daemon or
// an end of the sandbox does.
func (s *Server) SetState(name string, state api.SandboxState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sb := s.find(name); sb != nil {
		sb.State = state
	}
}

func (s *Server) addSandbox(sb api.Sandbox) *api.Sandbox {
	if sb.Id == "" {
		sb.Id = fmt.Sprintf("%012x", len(s.Sandboxes)+0xabc000)
	}
	if sb.Mode == "" {
		sb.Mode = api.Direct
	}
	if sb.Backend == "" {
		sb.Backend = "gvisor"
	}
	if sb.State == "" {
		sb.State = api.SandboxStateRunning
	}
	if sb.Template.Ref == "" {
		sb.Template.Ref = "ghcr.io/itbm-labs/sandpit/" + sb.Agent + ":1"
	}
	if sb.Mounts == nil {
		sb.Mounts = []api.Mount{}
	}
	if sb.CreatedAt.IsZero() {
		sb.CreatedAt = time.Now().UTC()
	}
	c := sb
	s.Sandboxes[sb.Id] = &c
	return &c
}

func (s *Server) find(key string) *api.Sandbox {
	if sb, ok := s.Sandboxes[key]; ok {
		return sb
	}
	for _, sb := range s.Sandboxes {
		if sb.Name == key {
			return sb
		}
	}
	return nil
}

func notFound(w http.ResponseWriter, what, key string) {
	writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("%s %q not found", what, key), "")
}

// newOp makes an operation. done runs when the operation finishes.
func (s *Server) newOp(kind api.OperationKind, target string, done func(*api.Operation)) *api.Operation {
	op := &api.Operation{
		Id:        s.nextID("op-"),
		Kind:      kind,
		Target:    &target,
		State:     api.OperationStatePending,
		CreatedAt: time.Now().UTC(),
	}
	s.Operations[op.Id] = op
	s.opDone[op.Id] = done
	return op
}

// Publish adds an event to the event stream.
func (s *Server) Publish(typ, sandbox string, data map[string]any) api.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publish(typ, sandbox, data)
}

func (s *Server) publish(typ, sandbox string, data map[string]any) api.Event {
	s.seq++
	ev := api.Event{Seq: s.seq, Time: time.Now().UTC(), Type: typ, Data: data}
	if sandbox != "" {
		ev.Sandbox = &sandbox
	}
	s.events = append(s.events, ev)
	for ch := range s.eventSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return ev
}

// ---- Sandboxes ----

// ListSandboxes implements api.ServerInterface. As in the daemon, each
// label parameter is key=value, and a sandbox must have all of them. With
// usage=true, the fake sets cpu_usage_ns of the running sandboxes from
// CPUUsage. The list never has agent_session: only GET /v1/sandboxes/{id}
// asks the guest agent.
func (s *Server) ListSandboxes(w http.ResponseWriter, _ *http.Request, params api.ListSandboxesParams) {
	var filter [][2]string
	if params.Label != nil {
		if len(*params.Label) > maxLabels {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("too many label filters: %d (the limit is %d)", len(*params.Label), maxLabels), "")
			return
		}
		for _, item := range *params.Label {
			k, v, ok := strings.Cut(item, "=")
			if !ok || k == "" {
				writeError(w, http.StatusBadRequest, "invalid_argument", "a label filter must be key=value",
					"Give each label as key=value, for example label=io.sandpit.env.key=web.")
				return
			}
			if msg := checkLabel(k, v); msg != "" {
				writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
				return
			}
			filter = append(filter, [2]string{k, v})
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.Sandbox{}
	for _, sb := range s.Sandboxes {
		if params.Workspace != nil && (sb.Workspace == nil || !sameFolder(*sb.Workspace, *params.Workspace)) {
			continue
		}
		if params.Agent != nil && sb.Agent != *params.Agent {
			continue
		}
		if !hasLabels(sb, filter) {
			continue
		}
		item := *sb
		if params.Usage != nil && *params.Usage {
			item = s.withCPUUsage(sb)
		}
		item.AgentSession = nil
		out = append(out, item)
	}
	// The helpers parameter is in mcp.go.
	out = s.filterHelpers(params, out)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

// Label limits of the daemon (sandbox.CheckLabels).
const (
	maxLabels     = 32
	maxLabelKey   = 128
	maxLabelValue = 512
)

// checkLabel checks a label with the rules of the daemon, and returns an
// error message or "".
func checkLabel(k, v string) string {
	ok := k != "" && len(k) <= maxLabelKey
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	for i := 0; ok && i < len(k); i++ {
		c := k[i]
		edge := i == 0 || i == len(k)-1
		ok = alnum(c) || !edge && (c == '.' || c == '_' || c == '/' || c == '-')
	}
	switch {
	case !ok:
		return fmt.Sprintf("bad label key %q", k)
	case len(v) > maxLabelValue:
		return fmt.Sprintf("the value of the label %s is longer than %d bytes", k, maxLabelValue)
	case !utf8.ValidString(v) || strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0:
		return fmt.Sprintf("the value of the label %s is not printable text", k)
	}
	return ""
}

// hasLabels tells if a sandbox has all the labels of a filter.
func hasLabels(sb *api.Sandbox, filter [][2]string) bool {
	for _, l := range filter {
		if sb.Labels == nil {
			return false
		}
		if v, ok := (*sb.Labels)[l[0]]; !ok || v != l[1] {
			return false
		}
	}
	return true
}

// cloneSourceDir is the guest path of the workspace of a sandbox in clone
// mode, as in the daemon.
const cloneSourceDir = "/run/sandbox/source"

// isHostAbs tells if p is an absolute path of the host. A slash path is
// one also on Windows, so that the tests of a remote daemon work there.
func isHostAbs(p string) bool { return strings.HasPrefix(p, "/") || filepath.IsAbs(p) }

// guestPath returns the path at which a sandbox sees the host folder p, as
// in the daemon: p on Linux and macOS, and /c/src for C:\src on Windows.
func guestPath(p string) string {
	if g, err := workspace.GuestPathFor(runtime.GOOS, p); err == nil {
		return g
	}
	return filepath.ToSlash(filepath.Clean(p))
}

// realPath returns p with no symbolic links when p exists, else the clean
// path.
func realPath(p string) string {
	if r, err := realpath.Eval(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// sameFolder tells if two host paths are the same folder, as the daemon
// does for the workspace filter: the same path, or the same real path.
func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := realpath.Eval(a)
	rb, err2 := realpath.Eval(b)
	return err1 == nil && err2 == nil && ra == rb
}

// incompleteCreate tells if the create of the sandbox did not end.
func incompleteCreate(sb *api.Sandbox) bool {
	return sb.Repair != nil && *sb.Repair == api.SandboxRepairCreate
}

// CreateSandbox implements api.ServerInterface.
func (s *Server) CreateSandbox(w http.ResponseWriter, r *http.Request, _ api.CreateSandboxParams) {
	var (
		raw json.RawMessage
		req api.SandboxCreate
	)
	err := json.NewDecoder(r.Body).Decode(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &req)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	if f := lifecycleField(&req); s.NoUpdate && f != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("bad JSON body: unknown field %q", f), "")
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	s.mu.Lock()
	unknown := slices.Clone(s.UnknownFields)
	s.mu.Unlock()
	for _, f := range unknown {
		if _, ok := fields[f]; ok {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("bad JSON body: unknown field %q", f), "")
			return
		}
	}
	if req.Agent == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "agent is required", "")
		return
	}
	s.mu.Lock()
	refuse := s.RefuseCreate
	s.mu.Unlock()
	if refuse != nil {
		writeAPIError(w, refuse)
		return
	}
	var labels *map[string]string
	if req.Labels != nil && len(*req.Labels) > 0 {
		if len(*req.Labels) > maxLabels {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("too many labels: %d (the limit is %d)", len(*req.Labels), maxLabels), "")
			return
		}
		for _, k := range slices.Sorted(maps.Keys(*req.Labels)) {
			if msg := checkLabel(k, (*req.Labels)[k]); msg != "" {
				writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
				return
			}
		}
		l := maps.Clone(*req.Labels)
		labels = &l
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reuseModel(w, &req) {
		return
	}
	name := req.Agent + "-sandbox"
	if req.Name != nil {
		name = *req.Name
	} else if req.Workspace != nil {
		name = req.Agent + "-" + filepath.Base(*req.Workspace)
	}
	old := s.find(name)
	// As in the daemon, a create makes a sandbox complete whose create did
	// not end. The sandbox keeps its ID.
	incomplete := old != nil && incompleteCreate(old)
	if !s.StrictCreate && old != nil && !incomplete && old.Agent == req.Agent && old.Kit == nil && req.Kits == nil {
		// As in the daemon, a create uses a sandbox that exists. The rules
		// of StrictCreate for this are below.
		writeJSON(w, http.StatusAccepted, s.reuseOp(old, req.Start == nil || *req.Start))
		return
	}
	sb := api.Sandbox{
		Name:      name,
		Agent:     req.Agent,
		Workspace: req.Workspace,
		Mode:      api.Direct,
		State:     api.SandboxStateCreating,
		Shadows:   req.Shadows,
		Warnings:  &[]string{},
		Labels:    labels,
		AgentArgs: req.AgentArgs,
	}
	if req.Mode != nil {
		sb.Mode = *req.Mode
	} else if req.Workspace == nil {
		sb.Mode = api.Mountless
	}
	if req.Workspace != nil && sb.Mode != api.Mountless {
		// As in the daemon, the first mount is the workspace, with its
		// real path as the source.
		ws := api.Mount{Source: realPath(*req.Workspace), Destination: guestPath(*req.Workspace)}
		switch sb.Mode {
		case api.Review:
			ws.ReadOnly, ws.Review = ptr(true), ptr(true)
		case api.Clone:
			ws.Destination, ws.ReadOnly = cloneSourceDir, ptr(true)
		}
		sb.Mounts = append(sb.Mounts, ws)
	}
	if req.Mounts != nil {
		// As in the daemon, the source of a mount is its real path, and a
		// create request cannot set the review flag of a mount.
		for _, mt := range *req.Mounts {
			mt.Source = realPath(mt.Source)
			mt.Review = nil
			sb.Mounts = append(sb.Mounts, mt)
		}
	}
	if sb.Mode == api.Review {
		// As in the daemon, a sandbox in review mode has a review summary.
		sb.Review = &api.ReviewInfo{Files: ptr(0)}
	}
	if req.Resources != nil {
		sb.Resources = *req.Resources
	}
	if req.Template != nil {
		sb.Template.Ref = *req.Template
		if b, ok := officialtemplates.LookupBase(*req.Template); ok {
			sb.Template = api.TemplateRef{Ref: b.Ref, Base: &b.Name}
		}
	}
	if req.Backend != nil {
		sb.Backend = *req.Backend
	}
	s.createLifecycle(&req, &sb)
	if d := deref(req.Workdir); d != "" {
		// As in the daemon, a relative folder starts at the workspace.
		if !path.IsAbs(d) && req.Workspace != nil {
			d = path.Join(guestPath(*req.Workspace), d)
		}
		sb.Workdir = &d
	}
	if req.Workspace != nil && strings.Contains(*req.Workspace, "warn") {
		sb.Warnings = &[]string{"the workspace has a file with more than one hard link"}
	}
	*sb.Warnings = append(*sb.Warnings, s.CreateWarnings...)
	sb.AgentConfig = ptr(deref(s.Settings.AgentConfig) == "share")
	if req.AgentConfig != nil {
		sb.AgentConfig = ptr(*req.AgentConfig)
	}
	if req.Personal != nil && !*req.Personal {
		sb.Personal = ptr(false)
	}
	// The kits are in sandboxkit.go, and the MCP gateway in mcp.go.
	if e := s.createKitOptions(&req, &sb); e != nil {
		writeAPIError(w, e)
		return
	}
	s.createMCPOptions(&req, &sb)
	createCacheOptions(&req, &sb)
	if e := s.createDisplayOptions(&req, &sb); e != nil {
		writeAPIError(w, e)
		return
	}
	if e := s.createModelOptions(&req, &sb); e != nil {
		writeAPIError(w, e)
		return
	}
	if req.AllowSensitiveFolders == nil || !*req.AllowSensitiveFolders {
		for _, mt := range sb.Mounts {
			for dir, text := range s.SensitiveFolders {
				if !sameFolder(dir, mt.Source) {
					continue
				}
				writeAPIError(w, &api.Error{Code: "forbidden", Message: text, Reason: ptr("sensitive_folder"), Hint: ptr("Use a project folder.")})
				return
			}
		}
	}
	if req.StartAgent != nil && !s.hasFeatureLocked(api.FeatureAgentRun) ||
		req.AgentConfig != nil && !s.hasFeatureLocked(api.FeatureAgentConfig) ||
		req.Personal != nil && !s.hasFeatureLocked(api.FeaturePersonal) {
		// An old daemon refuses a field that it does not know.
		writeError(w, http.StatusBadRequest, "invalid_argument", "unknown field", "")
		return
	}
	// The builder sandboxes are in builder.go.
	if s.builderLocked(w, &req, &sb) {
		return
	}
	start := req.Start == nil || *req.Start
	var pull *api.Template
	var build *officialtemplates.Template
	if s.StrictCreate {
		var e *api.Error
		if build, e = s.strictCreate(&sb, req.Template, req.Name == nil); e != nil {
			writeAPIError(w, e)
			return
		}
		old = s.sameSandbox(&sb, req.Name)
		incomplete = old != nil && incompleteCreate(old)
		if old != nil && !incomplete {
			writeJSON(w, http.StatusAccepted, s.reuseOp(old, start))
			return
		}
		pull = s.missingTemplate(sb.Template.Ref)
	}
	if incomplete {
		sb.Id, sb.Name = old.Id, old.Name
	}
	if s.OnCreate != nil {
		s.OnCreate(req, &sb)
	}
	created := s.addSandbox(sb)
	if req.Builder != nil {
		s.builders.leases[created.Id] = req.Builder.LeaseId
	}
	for _, p := range deref(req.Ports) {
		if _, err := s.publishLocked(created, p); err != nil {
			delete(s.Sandboxes, created.Id)
			writePortError(w, err)
			return
		}
	}
	if e := s.createRulesLocked(created, &req); e != nil {
		delete(s.Sandboxes, created.Id)
		writeAPIError(w, e)
		return
	}
	fail := s.FailCreate
	if e := s.kitGrantError(req.Agent, deref(req.Kits)); e != nil {
		// The daemon removes the sandbox of a create that fails.
		delete(s.Sandboxes, created.Id)
		op := s.newOp(api.OperationKindSandboxCreate, created.Id, func(op *api.Operation) {
			op.State = api.OperationStateFailed
			op.Error = e
		})
		writeJSON(w, http.StatusAccepted, op)
		return
	}
	op := s.newOp(api.OperationKindSandboxCreate, created.Id, func(op *api.Operation) {
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			created.State = api.SandboxStateError
			if s.StrictCreate {
				delete(s.Sandboxes, created.Id)
			}
			return
		}
		if pull != nil {
			s.Templates = append(s.Templates, *pull)
		}
		if start {
			created.State = api.SandboxStateRunning
		} else if created.State == api.SandboxStateCreating {
			created.State = api.SandboxStateStopped
		}
		s.setPortStatesLocked(created)
		op.Sandbox = opSandbox(created)
	})
	if pull != nil {
		s.showPull(op, build)
	}
	if !s.NoReused {
		op.Reused = ptr(false)
	}
	writeJSON(w, http.StatusAccepted, op)
}

// createRulesLocked adds the network rules of a create request, one rule for
// each host. The caller holds s.mu.
func (s *Server) createRulesLocked(sb *api.Sandbox, req *api.SandboxCreate) *api.Error {
	for _, l := range []struct {
		decision api.RuleDecision
		hosts    []string
	}{{api.RuleDecisionDeny, deref(req.DenyNetwork)}, {api.RuleDecisionAllow, deref(req.AllowNetwork)}} {
		for _, h := range l.hosts {
			rule := api.PolicyRule{Id: s.nextID("r-"), Decision: l.decision, Kind: api.Network, Hosts: []string{h}, Sandbox: &sb.Name, Source: api.PolicyRuleSourceUser}
			if e := s.refuseLocked(policyChange{Add: &rule}); e != nil {
				return e
			}
			s.Rules = append(s.Rules, rule)
		}
	}
	return nil
}

// opSandbox returns a copy of sb for an operation. As in the daemon, it has
// no agent arguments, because these can hold values that the user wants to
// keep private.
func opSandbox(sb *api.Sandbox) *api.Sandbox {
	c := *sb
	c.AgentArgs = nil
	return &c
}

// GetSandbox implements api.ServerInterface. As in the daemon, a sandbox
// that an operation changes has its ID.
func (s *Server) GetSandbox(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	c := s.withCPUUsage(sb)
	if c.State == api.SandboxStateCreating || c.State == api.SandboxStateStarting || c.State == api.SandboxStateStopping {
		for _, op := range s.Operations {
			if op.FinishedAt == nil && op.Target != nil && *op.Target == c.Id {
				c.Operation = &op.Id
			}
		}
	}
	writeJSON(w, http.StatusOK, c)
}

// withCPUUsage returns a copy of a sandbox. When the sandbox runs and has
// no cpu_usage_ns, the copy gets the value of CPUUsage for its ID or name.
func (s *Server) withCPUUsage(sb *api.Sandbox) api.Sandbox {
	c := *sb
	if c.State != api.SandboxStateRunning || c.CpuUsageNs != nil {
		return c
	}
	if v, ok := s.CPUUsage[c.Id]; ok {
		c.CpuUsageNs = ptr(v)
	} else if v, ok := s.CPUUsage[c.Name]; ok {
		c.CpuUsageNs = ptr(v)
	}
	return c
}

// DeleteSandbox implements api.ServerInterface.
func (s *Server) DeleteSandbox(w http.ResponseWriter, _ *http.Request, id string, params api.DeleteSandboxParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	force := params.Force != nil && *params.Force
	if sb.State == api.SandboxStateRunning && !force {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is running", sb.Name), "sandpit rm -f "+sb.Name)
		return
	}
	if deref(params.Worktree) {
		if s.WorktreeRefusal != "" {
			writeError(w, http.StatusConflict, "conflict", s.WorktreeRefusal, "")
			return
		}
		s.RemovedWorktrees = append(s.RemovedWorktrees, deref(sb.Workspace))
	}
	sid := sb.Id
	fail := s.FailRemove[sb.Name]
	if force && fail == nil {
		s.stopCreate(sid)
	}
	op := s.newOp(api.OperationKindSandboxRemove, sid, func(op *api.Operation) {
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		if gone := s.Sandboxes[sid]; gone != nil {
			s.portEventsLocked(gone, portRemoved)
		}
		delete(s.Sandboxes, sid)
	})
	writeJSON(w, http.StatusAccepted, op)
}

// StartSandbox implements api.ServerInterface.
func (s *Server) StartSandbox(w http.ResponseWriter, _ *http.Request, id string, _ api.StartSandboxParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	op := s.newOp(api.OperationKindSandboxStart, sb.Id, func(op *api.Operation) {
		sb.State = api.SandboxStateRunning
		s.setPortStatesLocked(sb)
		op.Sandbox = opSandbox(sb)
	})
	writeJSON(w, http.StatusAccepted, op)
}

// StopSandbox implements api.ServerInterface.
func (s *Server) StopSandbox(w http.ResponseWriter, _ *http.Request, id string, _ api.StopSandboxParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	op := s.newOp(api.OperationKindSandboxStop, sb.Id, func(op *api.Operation) {
		if s.autoRemoveLocked(sb) {
			return
		}
		sb.State = api.SandboxStateStopped
		s.setPortStatesLocked(sb)
		op.Sandbox = opSandbox(sb)
	})
	writeJSON(w, http.StatusAccepted, op)
}

// CheckSandboxClone implements api.ServerInterface. It calls CloneCheck, when
// it is set, to change the sandbox.
func (s *Server) CheckSandboxClone(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	switch {
	case sb == nil:
		notFound(w, "sandbox", id)
		return
	case sb.Clone == nil:
		writeError(w, http.StatusBadRequest, "invalid_argument", "sandbox "+sb.Name+" is not in clone mode", "")
		return
	}
	if s.CloneCheck != nil {
		if msg := s.CloneCheck(sb); msg != "" {
			writeError(w, http.StatusInternalServerError, "internal", msg, "")
			return
		}
	}
	writeJSON(w, http.StatusOK, sb)
}

// GetOperation implements api.ServerInterface. An operation finishes after
// OpPolls polls. A manual OAuth login finishes only after its code (see
// login.go). It does not wait and gives no revision, as a daemon that does
// not know the parameter wait.
func (s *Server) GetOperation(w http.ResponseWriter, _ *http.Request, id string, _ api.GetOperationParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.Operations[id]
	if !ok {
		notFound(w, "operation", id)
		return
	}
	if (op.State == api.OperationStatePending || op.State == api.OperationStateRunning) && !s.loginWaits(op) {
		s.opSeen[id]++
		if s.opSeen[id] > s.OpPolls {
			op.State = api.OperationStateSucceeded
			if done := s.opDone[id]; done != nil {
				done(op)
			}
			now := time.Now().UTC()
			op.FinishedAt = &now
			op.Download = nil
		} else {
			op.State = api.OperationStateRunning
			s.showProgress(op)
		}
	}
	writeJSON(w, http.StatusOK, op)
}

// showProgress sets the progress of an operation that runs. A download comes
// first. Its last poll has all its bytes. An operation that makes an official
// agent template then shows the layer of the agent in at least one poll. The
// caller holds the lock.
func (s *Server) showProgress(op *api.Operation) {
	seen, polls := s.opSeen[op.Id], s.OpPolls
	op.Progress, op.Download = ptr(fmt.Sprintf("step %d", seen)), nil
	layer := s.opLayers[op.Id]
	pull := s.opPulls[op.Id] || op.Kind == api.OperationKindTemplatePull && layer == ""
	if pull && layer != "" {
		polls--
	}
	switch {
	case pull && seen <= polls:
		if !s.NoDownload {
			op.Progress = ptr("downloading layer 2/2 (32 B)")
			op.Download = &api.Download{DoneBytes: pullBytes * int64(seen) / int64(polls), TotalBytes: pullBytes}
		}
	case layer != "":
		op.Progress = ptr("downloading " + layer + " (32 B)")
	}
}

// ---- Files ----

// GetFiles implements api.ServerInterface. It sends Files["<name>:<path>"]
// of a running sandbox.
func (s *Server) GetFiles(w http.ResponseWriter, _ *http.Request, id string, params api.GetFilesParams) {
	s.mu.Lock()
	sb := s.find(id)
	var data []byte
	ok, runs := false, false
	if sb != nil {
		runs = sb.State == api.SandboxStateRunning
		data, ok = s.Files[sb.Name+":"+params.Path]
		if !ok {
			data, ok = s.Files["*:"+params.Path]
		}
	}
	s.mu.Unlock()
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	if !runs {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is not running", sb.Name), "sandpit start "+sb.Name)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", params.Path+": no such file or folder", "")
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// PutFiles implements api.ServerInterface. It records the stream in Puts.
func (s *Server) PutFiles(w http.ResponseWriter, r *http.Request, id string, params api.PutFilesParams) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	if _, err := tar.NewReader(bytes.NewReader(data)).Next(); err != nil && err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad tar stream: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	if sb.State != api.SandboxStateRunning {
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is not running", sb.Name), "sandpit start "+sb.Name)
		return
	}
	s.Puts = append(s.Puts, PutFiles{Sandbox: sb.Name, Path: params.Path, Tar: data})
	w.WriteHeader(http.StatusNoContent)
}

// ---- Policy ----

// GetPolicy implements api.ServerInterface.
func (s *Server) GetPolicy(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.Policy)
}

// UpdatePolicy implements api.ServerInterface.
func (s *Server) UpdatePolicy(w http.ResponseWriter, r *http.Request) {
	var u api.PolicyUpdate
	if err := json.NewDecoder(r.Body).Decode(&u); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.Default != nil && !u.Default.Valid() {
		writeError(w, http.StatusBadRequest, "invalid_argument", "unknown preset", "")
		return
	}
	// The organisation policy is in org.go.
	if e := s.refuseLocked(policyChange{Update: &u}); e != nil {
		writeAPIError(w, e)
		return
	}
	if u.Default != nil {
		s.Policy.Default = *u.Default
	}
	if u.Approvals != nil {
		s.Policy.Approvals = *u.Approvals
	}
	writeJSON(w, http.StatusOK, s.Policy)
}

// ListPolicyRules implements api.ServerInterface.
func (s *Server) ListPolicyRules(w http.ResponseWriter, _ *http.Request, params api.ListPolicyRulesParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.PolicyRule{}
	for _, r := range s.Rules {
		if params.Sandbox != nil && r.Sandbox != nil && *r.Sandbox != *params.Sandbox {
			continue
		}
		if r.Source == api.PolicyRuleSourcePreset && (params.IncludePreset == nil || !*params.IncludePreset) {
			continue
		}
		out = append(out, r)
	}
	writeJSON(w, http.StatusOK, out)
}

// CreatePolicyRule implements api.ServerInterface.
func (s *Server) CreatePolicyRule(w http.ResponseWriter, r *http.Request, _ api.CreatePolicyRuleParams) {
	var c api.PolicyRuleCreate
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	if !c.Decision.Valid() || !c.Kind.Valid() || (c.Source != nil && !c.Source.Valid()) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad rule", "")
		return
	}
	source := api.PolicyRuleSourceUser
	if c.Source != nil && *c.Source == api.PolicyRuleCreateSourceEnv {
		// As in the daemon, a rule of an environment file needs a sandbox.
		if c.Sandbox == nil || *c.Sandbox == "" {
			writeError(w, http.StatusBadRequest, "invalid_argument", "a rule with the source env must have a sandbox", "")
			return
		}
		source = api.PolicyRuleSourceEnv
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hosts, e := s.checkRuleKind(c)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	rule := api.PolicyRule{
		Id:       s.nextID("r-"),
		Decision: c.Decision,
		Kind:     c.Kind,
		Hosts:    hosts,
		Groups:   c.Groups,
		Methods:  c.Methods,
		Paths:    c.Paths,
		Sandbox:  c.Sandbox,
		Source:   source,
	}
	if e := s.refuseLocked(policyChange{Add: &rule}); e != nil {
		writeAPIError(w, e)
		return
	}
	var warnings *[]string
	if len(s.RuleWarnings) > 0 {
		warnings = &s.RuleWarnings
	}
	if same := s.sameRule(rule); same != nil {
		// As in the daemon, there is no second rule.
		rule = *same
		rule.Existed, rule.Warnings = ptr(true), warnings
		writeJSON(w, http.StatusCreated, rule)
		return
	}
	s.Rules = append(s.Rules, rule)
	rule.Warnings = warnings
	writeJSON(w, http.StatusCreated, rule)
}

// DeletePolicyRules implements api.ServerInterface.
func (s *Server) DeletePolicyRules(w http.ResponseWriter, _ *http.Request, params api.DeletePolicyRulesParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keep, removed []api.PolicyRule
	found := false
	for _, r := range s.Rules {
		drop := false
		switch {
		case params.Id != nil:
			drop = r.Id == *params.Id
		case params.Sandbox != nil:
			drop = r.Sandbox != nil && *r.Sandbox == *params.Sandbox && r.Source != api.PolicyRuleSourcePreset
		default:
			drop = (r.Sandbox == nil || *r.Sandbox == "") && r.Source != api.PolicyRuleSourcePreset
		}
		if drop {
			found = true
			removed = append(removed, r)
			continue
		}
		keep = append(keep, r)
	}
	if params.Id != nil && !found {
		notFound(w, "rule", *params.Id)
		return
	}
	if e := s.refuseLocked(policyChange{Remove: removed}); e != nil {
		writeAPIError(w, e)
		return
	}
	s.Rules = keep
	w.WriteHeader(http.StatusNoContent)
}

// CheckPolicy implements api.ServerInterface. It returns CheckResult, or an
// allow when a rule names the host, else a deny.
func (s *Server) CheckPolicy(w http.ResponseWriter, r *http.Request) {
	var req api.PolicyCheckRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.CheckResult != nil {
		res := *s.CheckResult
		s.fillPolicyCheckOrg(&res)
		writeJSON(w, http.StatusOK, res)
		return
	}
	host := ""
	if req.Host != nil {
		host = *req.Host
	}
	port := 443
	if req.Port != nil {
		port = *req.Port
	}
	res := api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionDeny, RuleId: "preset:default-deny", Reason: "no rule allows the host", Host: host, Port: port}
	for i, rule := range s.Rules {
		if rule.Sandbox != nil && (req.Sandbox == nil || *req.Sandbox != *rule.Sandbox) {
			continue
		}
		for _, h := range rule.Hosts {
			if h == host {
				res.Decision = api.PolicyCheckResultDecision(rule.Decision)
				res.RuleId = rule.Id
				res.Rule = &s.Rules[i]
				res.Reason = "a rule matches"
			}
		}
	}
	// The part of the organisation policy is in org.go.
	s.fillPolicyCheckOrg(&res)
	writeJSON(w, http.StatusOK, res)
}

// GetPolicyLog implements api.ServerInterface.
func (s *Server) GetPolicyLog(w http.ResponseWriter, _ *http.Request, params api.GetPolicyLogParams) {
	match, err := logMatch(params.Host, params.Rule)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.NetworkRecord{}
	for _, rec := range s.LogRecords {
		if !match(rec) {
			continue
		}
		if params.Sandbox != nil && rec.Sandbox != *params.Sandbox {
			continue
		}
		if params.Decision != nil && string(rec.Decision) != string(*params.Decision) {
			continue
		}
		if params.Since != nil && rec.Time.Before(*params.Since) {
			continue
		}
		out = append(out, rec)
	}
	// As in the daemon, 0 is the default, and the newest records win.
	limit := 100
	if params.Limit != nil && *params.Limit > 0 {
		limit = min(*params.Limit, 10000)
	}
	writeJSON(w, http.StatusOK, out[max(0, len(out)-limit):])
}

// ListPolicyConnections implements api.ServerInterface.
func (s *Server) ListPolicyConnections(w http.ResponseWriter, _ *http.Request, params api.ListPolicyConnectionsParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.NetworkConnection{}
	for _, c := range s.Connections {
		if params.Sandbox == nil || c.Sandbox == *params.Sandbox {
			out = append(out, c)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- Secrets ----

// ListSecrets implements api.ServerInterface. It never returns a value.
func (s *Server) ListSecrets(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.FailSecrets != nil {
		writeAPIError(w, s.FailSecrets)
		return
	}
	out := []api.Secret{}
	for _, sec := range s.Secrets {
		out = append(out, sec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Scope+out[i].Name < out[j].Scope+out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

// customPrefix is the default start of the placeholder of a custom
// secret, as in the daemon.
const customPrefix = "sandpit-cs-"

// minCustomValue is the shortest value of a custom secret, as in the
// daemon.
const minCustomValue = 8

// oldSecretBody writes the error of an old daemon (OldSecrets) for a secret
// PUT that it does not know. It returns false when the old daemon knows it.
func (s *Server) oldSecretBody(w http.ResponseWriter, scope string, v api.SecretValue) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.OldSecrets {
		return false
	}
	field := ""
	switch {
	case v.KeepValue != nil:
		field = "keep_value"
	case v.Custom != nil && v.Custom.Hosts != nil:
		field = "hosts"
	case v.Custom != nil && v.Custom.Places != nil:
		field = "places"
	}
	switch {
	case field != "":
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("bad JSON body: unknown field %q", field), "")
	case v.Value == "":
		return false // The common check of the value.
	default:
		return s.oldSecretScope(w, scope)
	}
	return true
}

// oldSecretScope writes the error of an old daemon (OldSecrets) for the scope
// of an account.
func (s *Server) oldSecretScope(w http.ResponseWriter, scope string) bool {
	if !s.OldSecrets || !strings.HasPrefix(scope, "account_") {
		return false
	}
	writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("no sandbox %q: the scope must be global or the name of a sandbox", scope), "")
	return true
}

// PutSecret implements api.ServerInterface. A body with a custom definition
// makes or replaces the definition. A body with no definition sets the
// secret of a service, or changes only the value of a custom secret whose
// definition exists. The checks of the definition are simpler than the
// checks of the daemon.
func (s *Server) PutSecret(w http.ResponseWriter, r *http.Request, scope, name string, params api.PutSecretParams) {
	var v api.SecretValue
	err := json.NewDecoder(r.Body).Decode(&v)
	if s.oldSecretBody(w, scope, v) {
		return
	}
	dryRun := params.DryRun != nil && *params.DryRun && !s.NoDryRun && !s.OldSecrets
	keep := v.KeepValue != nil && *v.KeepValue && v.Custom != nil
	if err != nil || v.Value == "" && !dryRun && !keep {
		writeError(w, http.StatusBadRequest, "invalid_argument", "value is required and must not be empty", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if keep {
		old, ok := s.SecretValues[scope+"/"+name]
		if !ok {
			notFound(w, "secret", scope+"/"+name)
			return
		}
		v.Value = old
		if def, ok := s.CustomSecrets[scope+"/"+name]; ok {
			if v.Custom.Host == nil && v.Custom.Hosts == nil {
				v.Custom.Hosts = def.Hosts
			}
			if v.Custom.Places == nil {
				v.Custom.Places = def.Places
			}
			if v.Custom.Env == nil {
				v.Custom.Env = def.Env
			}
			if v.Custom.Prefix == nil {
				v.Custom.Prefix = def.Prefix
			}
		}
	}
	noCheck := dryRun && v.Value == ""
	if noCheck {
		v.Value = "a value for the checks"
	}
	// A secret from a credential helper is in helpers.go.
	if e := s.refuseHelperSecret(scope, name); e != nil {
		writeAPIError(w, e)
		return
	}
	if msg := s.SecretErrors[scope+"/"+name]; msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
		return
	}
	known := false
	var hosts, env []string
	var places *[]api.SecretPlace
	for _, svc := range s.Services {
		if svc.Name == name {
			known, hosts, env = true, svc.Hosts, svc.Env
		}
	}
	k := scope + "/" + name
	now := time.Now().UTC()
	switch {
	case v.Custom != nil:
		spec, msg := checkCustom(name, v.Value, *v.Custom, known)
		if msg != "" {
			writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
			return
		}
		for ok, o := range s.CustomSecrets {
			if ok == k || !strings.HasPrefix(ok, scope+"/") {
				continue
			}
			for _, e := range *spec.Env {
				if slices.Contains(customEnv(o), e) {
					writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the guest variable %s is already a variable of another custom secret in the scope %s", e, scope), "")
					return
				}
			}
		}
		if s.CustomSecrets == nil {
			s.CustomSecrets = map[string]api.CustomSecretSpec{}
		}
		if !dryRun {
			s.CustomSecrets[k] = spec
		}
		hosts, env, places = customHosts(spec), slices.Clone(*spec.Env), spec.Places
	case known:
	default:
		spec, ok := s.CustomSecrets[k]
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_argument",
				fmt.Sprintf("unknown service %q, and the scope %s has no custom secret with this name", name, scope),
				"sandpit services, or define the custom secret with: sandpit secret set-custom "+name+" --host HOST")
			return
		}
		if len(strings.TrimSpace(v.Value)) < minCustomValue {
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the value of a custom secret must have at least %d bytes", minCustomValue), "")
			return
		}
		hosts, env, places = customHosts(spec), customEnv(spec), spec.Places
	}
	kind := api.SecretKindService
	if !known {
		kind = api.SecretKindCustom
	}
	sec := api.Secret{Scope: scope, Name: name, Kind: kind, Hosts: &hosts, Places: places, UpdatedAt: &now, Store: ptr(s.Info.SecretStore)}
	if len(env) > 0 {
		sec.Env = &env
	}
	if warnings := s.SecretWarnings[k]; len(warnings) > 0 && !noCheck {
		sec.Warnings = &warnings
	}
	if dryRun {
		writeJSON(w, http.StatusOK, sec)
		return
	}
	s.Secrets[k] = sec
	s.SecretValues[k] = v.Value
	sec.Sandboxes = s.credentialSandboxes()
	writeJSON(w, http.StatusOK, sec)
}

// VerifySecret implements api.ServerInterface. It answers with the entry of
// Verifications, or 501 when there is none.
func (s *Server) VerifySecret(w http.ResponseWriter, r *http.Request, scope, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.OldSecrets {
		writeError(w, http.StatusNotFound, "not_found", "no API endpoint "+r.Method+" "+r.URL.Path, "The API paths start with /v1. See api/openapi.yaml.")
		return
	}
	k := scope + "/" + name
	if _, ok := s.Secrets[k]; !ok {
		notFound(w, "secret", k)
		return
	}
	v, ok := s.Verifications[k]
	if !ok {
		writeError(w, http.StatusNotImplemented, "not_implemented", "Sandpit cannot check the secret "+name, "")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// customHosts returns the hosts of a definition.
func customHosts(spec api.CustomSecretSpec) []string {
	var out []string
	if spec.Host != nil {
		out = append(out, *spec.Host)
	}
	if spec.Hosts != nil {
		out = append(out, *spec.Hosts...)
	}
	return out
}

// credentialSandboxes returns a copy of CredentialSandboxes for an answer.
func (s *Server) credentialSandboxes() *[]api.CredentialSandbox {
	if s.CredentialSandboxes == nil {
		return nil
	}
	return ptr(slices.Clone(s.CredentialSandboxes))
}

// customEnv returns a copy of the guest variables of a definition. A test
// can put a definition with no variables in CustomSecrets.
func customEnv(spec api.CustomSecretSpec) []string {
	if spec.Env == nil {
		return nil
	}
	return slices.Clone(*spec.Env)
}

// checkCustom checks a custom secret definition and its value, and fills
// the defaults. It returns an error text, or "".
func checkCustom(name, value string, spec api.CustomSecretSpec, service bool) (api.CustomSecretSpec, string) {
	hosts := customHosts(spec)
	for i, h := range hosts {
		hosts[i] = strings.ToLower(h)
	}
	switch {
	case service:
		return spec, fmt.Sprintf("%s is a built-in credential service, so it cannot be a custom secret", name)
	case len(hosts) == 0 || slices.ContainsFunc(hosts, func(h string) bool { return h == "" || strings.ContainsAny(h, "/ ") }):
		return spec, "a host of a custom secret must be a host name or an IP address, with an optional :port"
	case len(strings.TrimSpace(value)) < minCustomValue:
		return spec, fmt.Sprintf("the value of a custom secret must have at least %d bytes", minCustomValue)
	}
	out := api.CustomSecretSpec{Hosts: &hosts, Places: spec.Places}
	if out.Places == nil {
		out.Places = &[]api.SecretPlace{api.SecretPlaceHeader}
	}
	var env []string
	if spec.Env != nil {
		for _, e := range *spec.Env {
			if !slices.Contains(env, e) {
				env = append(env, e)
			}
		}
	}
	if len(env) == 0 {
		env = []string{strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToUpper(name))}
	}
	out.Env = &env
	prefix := customPrefix
	if spec.Prefix != nil {
		prefix = *spec.Prefix
	}
	out.Prefix = &prefix
	return out, ""
}

// DeleteSecret implements api.ServerInterface. It also removes the
// definition of a custom secret.
func (s *Server) DeleteSecret(w http.ResponseWriter, _ *http.Request, scope, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.oldSecretScope(w, scope) {
		return
	}
	k := scope + "/" + name
	_, def := s.CustomSecrets[k]
	if _, ok := s.Secrets[k]; !ok && !def {
		notFound(w, "secret", k)
		return
	}
	delete(s.CustomSecrets, k)
	delete(s.Secrets, k)
	delete(s.SecretValues, k)
	w.WriteHeader(http.StatusNoContent)
}

// ListServices implements api.ServerInterface.
func (s *Server) ListServices(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.Services)
}

// ---- Approvals ----

// ListApprovals implements api.ServerInterface.
func (s *Server) ListApprovals(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.Approval{}
	out = append(out, s.Approvals...)
	writeJSON(w, http.StatusOK, out)
}

// AnswerApproval implements api.ServerInterface.
func (s *Server) AnswerApproval(w http.ResponseWriter, r *http.Request, id string) {
	var a api.ApprovalAnswer
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A kit approval has its own answer (kitgrants.go).
	if s.answerKitApproval(w, id, a) {
		return
	}
	for i, ap := range s.Approvals {
		if ap.Id != id {
			continue
		}
		s.Answers[id] = a
		if a.Decision == api.ApprovalAnswerDecisionAllow {
			ap.State = api.ApprovalStateAllowed
		} else {
			ap.State = api.ApprovalStateDenied
		}
		s.Approvals = append(s.Approvals[:i], s.Approvals[i+1:]...)
		writeJSON(w, http.StatusOK, ap)
		return
	}
	notFound(w, "approval", id)
}

// ---- Templates ----

// ListTemplates implements api.ServerInterface.
func (s *Server) ListTemplates(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.Template{}
	out = append(out, s.Templates...)
	writeJSON(w, http.StatusOK, out)
}

// PullTemplate implements api.ServerInterface. A docker-archive reference
// must name a file that exists when the request comes. As for the daemon,
// the template of an archive with one tagged image gets the first tag as
// its reference. A pull with an agent makes its template (pullAgent).
func (s *Server) PullTemplate(w http.ResponseWriter, r *http.Request, _ api.PullTemplateParams) {
	var p api.TemplatePull
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil || (p.Ref == "" && p.Agent == nil) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "ref is required", "")
		return
	}
	if p.Agent != nil {
		s.pullAgent(w, *p.Agent, p.Ref)
		return
	}
	ref := p.Ref
	if b, ok := officialtemplates.LookupBase(p.Ref); ok {
		ref = b.Ref
	}
	if f, ok := strings.CutPrefix(p.Ref, "docker-archive:"); ok {
		if _, err := os.Stat(f); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "cannot read "+f, "")
			return
		}
		if tags, err := imageref.ArchiveTags(f); err == nil && len(tags) == 1 && len(tags[0]) > 0 {
			if n, err := imageref.Normalise(tags[0][0]); err == nil {
				ref = n
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Pulls = append(s.Pulls, p.Ref)
	tpl := api.Template{Id: fmt.Sprintf("%012d", len(s.Templates)+1), Ref: ref, Digest: "sha256:" + strings.Repeat("ab", 32), SizeBytes: 1 << 20, PulledAt: time.Now().UTC()}
	if s.PullDigest != "" {
		tpl.Digest = s.PullDigest
	}
	s.pullOp(w, p.Ref, tpl)
}

// pullOp answers with a template pull operation that adds the template tpl
// at its end. The caller holds the lock.
func (s *Server) pullOp(w http.ResponseWriter, target string, tpl api.Template) *api.Operation {
	fail, warnings := s.FailPull, s.PullWarnings
	op := s.newOp(api.OperationKindTemplatePull, target, func(op *api.Operation) {
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		s.Templates = append(s.Templates, tpl)
		op.Template = &tpl
		if len(warnings) > 0 {
			op.Warnings = &warnings
		}
	})
	s.opPulls[op.Id] = true
	writeJSON(w, http.StatusAccepted, op)
	return op
}

// DeleteTemplate implements api.ServerInterface.
func (s *Server) DeleteTemplate(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.Templates {
		if t.Id == id || t.Ref == id || t.Digest == id {
			if t.InUse {
				writeError(w, http.StatusConflict, "conflict", "template is in use", "")
				return
			}
			s.Templates = append(s.Templates[:i], s.Templates[i+1:]...)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	notFound(w, "template", id)
}

// PruneTemplates implements api.ServerInterface. Each template that is not
// InUse has a reference, so only all removes it.
func (s *Server) PruneTemplates(w http.ResponseWriter, r *http.Request) {
	var body api.TemplatePrune
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noUpdate(w, r, http.StatusMethodNotAllowed) {
		return
	}
	res := api.TemplatePruneResult{Templates: []api.Template{}, LeftoverBytes: s.LeftoverBytes, FreedBytes: s.LeftoverBytes}
	var keep []api.Template
	for _, t := range s.Templates {
		if t.InUse || body.All == nil || !*body.All {
			keep = append(keep, t)
			continue
		}
		res.Templates = append(res.Templates, t)
		res.FreedBytes += t.SizeBytes
	}
	if body.DryRun == nil || !*body.DryRun {
		s.Templates, s.LeftoverBytes = keep, 0
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- Events ----

// GetEvents implements api.ServerInterface. It replays the events after
// Last-Event-ID, then sends new events. As in the daemon, format=ocsf
// gives the stream of ocsf.go, and another format gives 400.
func (s *Server) GetEvents(w http.ResponseWriter, r *http.Request, params api.GetEventsParams) {
	if params.Format != nil {
		switch *params.Format {
		case api.GetEventsParamsFormatSandpit:
		case api.GetEventsParamsFormatOcsf:
			s.streamEventsOCSF(w, r, params)
			return
		default:
			writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("format must be sandpit or ocsf, not %q", *params.Format), "")
			return
		}
	}
	var after int64
	if params.LastEventID != nil {
		after, _ = strconv.ParseInt(*params.LastEventID, 10, 64)
	}
	var types []string
	if params.Types != nil && *params.Types != "" {
		types = strings.Split(*params.Types, ",")
	}
	match := func(ev api.Event) bool {
		if params.Sandbox != nil && (ev.Sandbox == nil || *ev.Sandbox != *params.Sandbox) {
			return false
		}
		if len(types) == 0 {
			return true
		}
		for _, t := range types {
			if t == ev.Type {
				return true
			}
		}
		return false
	}
	notify := make(chan struct{}, 1)
	s.mu.Lock()
	id := ""
	if params.LastEventID != nil {
		id = *params.LastEventID
	}
	s.LastEventIDs = append(s.LastEventIDs, id)
	drop := s.DropEventsAfter
	s.DropEventsAfter = 0
	s.eventSubs[notify] = struct{}{}
	shows := params.ShowsNotifications != nil && *params.ShowsNotifications
	if shows {
		s.showStreams++
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.eventSubs, notify)
		if shows {
			s.showStreams--
		}
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	_, _ = io.WriteString(w, ": hello\n\n")
	if fl != nil {
		fl.Flush()
	}
	sent := 0
	for {
		s.mu.Lock()
		var batch []api.Event
		for _, ev := range s.events {
			if ev.Seq > after && match(ev) {
				batch = append(batch, ev)
			}
		}
		s.mu.Unlock()
		for _, ev := range batch {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, b)
			after = ev.Seq
			sent++
			if fl != nil {
				fl.Flush()
			}
			if drop > 0 && sent >= drop {
				// Close the connection to test reconnects.
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						conn.Close()
					}
				}
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-notify:
			if !ok {
				return
			}
		}
	}
}

// ---- System ----

// GetSystemInfo implements api.ServerInterface.
func (s *Server) GetSystemInfo(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info := s.Info
	info.Mirror = s.mirrorInfoLocked()
	info.SandboxesTotal = len(s.Sandboxes)
	for _, sb := range s.Sandboxes {
		if sb.State == api.SandboxStateRunning {
			info.SandboxesRunning++
		}
	}
	// The fields of the features are in tokens.go, sandboxkit.go, mcp.go
	// and org.go.
	s.fillSystemInfoRemote(&info, r)
	s.fillSystemInfoKits(&info)
	s.fillSystemInfoMCP(&info)
	s.fillSystemInfoOrg(&info)
	writeJSON(w, http.StatusOK, info)
}

// GetHealth implements api.ServerInterface.
func (s *Server) GetHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, api.Health{Status: api.Ok})
}

// GetDiskUsage implements api.ServerInterface.
func (s *Server) GetDiskUsage(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	du := api.DiskUsage{TemplatesBytes: 3 << 30, Sandboxes: []api.SandboxUsage{}}
	du.TotalBytes = du.TemplatesBytes
	du.BuildCacheBytes = ptr(int64(0))
	for _, sb := range s.Sandboxes {
		if sb.Builder != nil {
			*du.BuildCacheBytes += BuilderBytes
			du.TotalBytes += BuilderBytes
			continue
		}
		u := api.SandboxUsage{Id: sb.Id, Name: sb.Name, Bytes: 1 << 20}
		if !s.NoUpdate {
			u.State, u.LastUsedAt, u.LimitBytes = &sb.State, sb.LastUsedAt, sb.Resources.DiskBytes
		}
		if n := len(s.checkpoints.lists[sb.Id]); n > 0 {
			u.CheckpointBytes = ptr(int64(n) << 20)
			du.TotalBytes += *u.CheckpointBytes
		}
		du.Sandboxes = append(du.Sandboxes, u)
		du.TotalBytes += 1 << 20
	}
	if !s.NoUpdate {
		tpls, vols := slices.Clone(s.Templates), []api.VolumeUsage{}
		for _, v := range s.volumeList("", "") {
			if v.UsedBytes != nil && v.Storage == api.VolumeStorageBlock {
				vols = append(vols, api.VolumeUsage{Name: v.Name, Sandbox: v.Sandbox, Bytes: *v.UsedBytes})
			}
		}
		du.Templates, du.Volumes, du.LeftoverBytes = &tpls, &vols, ptr(s.LeftoverBytes)
		du.TemplatesBytes += s.LeftoverBytes
		du.TotalBytes += s.LeftoverBytes
		for _, v := range vols {
			du.TotalBytes += v.Bytes
		}
	}
	if !s.NoMirror {
		du.MirrorBytes = ptr(s.MirrorBytes)
		du.TotalBytes += s.MirrorBytes
	}
	if s.TaskBytes > 0 {
		du.TaskBytes = ptr(s.TaskBytes)
		du.TotalBytes += s.TaskBytes
	}
	if len(s.packageCaches) > 0 {
		n := int64(0)
		for _, c := range s.packageCaches {
			n += deref(c.SizeBytes)
		}
		du.PackageCacheBytes = &n
		du.TotalBytes += n
	}
	writeJSON(w, http.StatusOK, du)
}

// GetDaemonProfile implements api.ServerInterface. The answer is not a real
// profile: "profile KIND SECONDS".
func (s *Server) GetDaemonProfile(w http.ResponseWriter, _ *http.Request, params api.GetDaemonProfileParams) {
	kind, seconds := api.ProfileCPU, 30
	if params.Kind != nil {
		kind = *params.Kind
	}
	if params.Seconds != nil {
		seconds = *params.Seconds
	}
	if !kind.Valid() || seconds < 1 || seconds > 120 {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the profile request is not valid", "")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = fmt.Fprintf(w, "profile %s %d", kind, seconds)
}

var _ api.ServerInterface = (*Server)(nil)
