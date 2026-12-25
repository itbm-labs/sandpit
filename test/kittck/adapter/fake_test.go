package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// fakeDaemon is a daemon for the tests. It keeps sandboxes by name and
// records the requests.
type fakeDaemon struct {
	mu        sync.Mutex
	caps      []string
	sandboxes map[string]*api.Sandbox
	kits      map[string]*api.SandboxKit
	volumes   []api.Volume
	mounts    []api.HostMount
	secrets   []api.Secret

	creates   []api.SandboxCreate
	recreates []api.SandboxRecreate
	grants    []api.KitGrantRequest
	removed   []string
	started   []string
	secretOps []string
	// createErr is the error of the next CreateSandbox.
	createErr error
	// waitErr is the error of each Wait.
	waitErr error
	// keepOnError keeps the sandbox of a create that fails.
	keepOnError bool
}

func newFakeDaemon() *fakeDaemon {
	return &fakeDaemon{
		caps:      []string{"sbx@1", "volume@1", "lifecycle@1", "clipboard@1"},
		sandboxes: map[string]*api.Sandbox{},
		kits:      map[string]*api.SandboxKit{},
	}
}

func notFound() error {
	return &client.Error{Status: 404, Code: client.CodeNotFound, Message: "no such sandbox"}
}

func (f *fakeDaemon) SystemInfo(context.Context) (*api.SystemInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	caps := append([]string(nil), f.caps...)
	return &api.SystemInfo{KitCapabilities: &caps}, nil
}

func (f *fakeDaemon) GetSandbox(_ context.Context, id string) (*api.Sandbox, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sb, ok := f.sandboxes[id]
	if !ok {
		return nil, notFound()
	}
	c := *sb
	return &c, nil
}

func (f *fakeDaemon) CreateSandbox(_ context.Context, req api.SandboxCreate) (*api.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, req)
	name := *req.Name
	if f.createErr != nil {
		if f.keepOnError {
			f.sandboxes[name] = &api.Sandbox{Id: "0123456789ab", Name: name, State: api.SandboxStateError}
		}
		return nil, f.createErr
	}
	state := api.SandboxStateStopped
	if req.Start == nil || *req.Start {
		state = api.SandboxStateRunning
	}
	f.sandboxes[name] = &api.Sandbox{Id: fmt.Sprintf("%012x", len(f.creates)), Name: name, State: state}
	return &api.Operation{Id: "op-create"}, nil
}

func (f *fakeDaemon) StartSandbox(_ context.Context, id string) (*api.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sb, ok := f.sandboxes[id]
	if !ok {
		return nil, notFound()
	}
	sb.State = api.SandboxStateRunning
	f.started = append(f.started, id)
	return &api.Operation{Id: "op-start"}, nil
}

func (f *fakeDaemon) RemoveSandbox(_ context.Context, id string, _ bool) (*api.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sandboxes, id)
	f.removed = append(f.removed, id)
	return &api.Operation{Id: "op-rm"}, nil
}

func (f *fakeDaemon) RecreateSandbox(_ context.Context, id string, req api.SandboxRecreate) (*api.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sandboxes[id]; !ok {
		return nil, notFound()
	}
	f.recreates = append(f.recreates, req)
	return &api.Operation{Id: "op-recreate"}, nil
}

func (f *fakeDaemon) Wait(context.Context, string, ...client.WaitOption) (*api.Operation, error) {
	return &api.Operation{}, f.waitErr
}

func (f *fakeDaemon) PutKitGrant(_ context.Context, req api.KitGrantRequest) (*api.KitGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants = append(f.grants, req)
	return &api.KitGrant{}, nil
}

func (f *fakeDaemon) SandboxKit(_ context.Context, id string) (*api.SandboxKit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.kits[id]
	if !ok {
		return nil, notFound()
	}
	return k, nil
}

func (f *fakeDaemon) ListVolumes(_ context.Context, p *api.ListVolumesParams) ([]api.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []api.Volume
	for _, v := range f.volumes {
		if p == nil || p.Sandbox == nil || *p.Sandbox == v.Sandbox {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeDaemon) ListHostMounts(_ context.Context, p *api.ListHostMountsParams) ([]api.HostMount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []api.HostMount
	for _, h := range f.mounts {
		if p == nil || p.Ref == nil || strings.HasPrefix(*p.Ref, h.Identity) {
			out = append(out, h)
		}
	}
	return out, nil
}

func (f *fakeDaemon) ListSecrets(context.Context) ([]api.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]api.Secret(nil), f.secrets...), nil
}

func (f *fakeDaemon) PutSecret(_ context.Context, scope, name, _ string) (*api.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretOps = append(f.secretOps, "put "+scope+"/"+name)
	return &api.Secret{Name: name, Scope: scope, Kind: api.SecretKindCustom}, nil
}

func (f *fakeDaemon) PutCustomSecret(_ context.Context, scope, name, _ string, spec api.CustomSecretSpec) (*api.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secretOps = append(f.secretOps, "custom "+scope+"/"+name+" "+*spec.Host)
	s := api.Secret{Name: name, Scope: scope, Kind: api.SecretKindCustom}
	f.secrets = append(f.secrets, s)
	return &s, nil
}

// fakeCLI records the command lines and answers with a function.
type fakeCLI struct {
	mu     sync.Mutex
	calls  [][]string
	answer func(args []string) (stdout string, code int)
}

func (c *fakeCLI) record(args []string) (string, int) {
	c.mu.Lock()
	c.calls = append(c.calls, append([]string(nil), args...))
	answer := c.answer
	c.mu.Unlock()
	if answer == nil {
		return "", 0
	}
	return answer(args)
}

func (c *fakeCLI) output(_ context.Context, args ...string) ([]byte, error) {
	out, code := c.record(args)
	if code != 0 {
		return nil, &cliError{cmd: cliName(args), code: code, stderr: "fake failure"}
	}
	return []byte(out), nil
}

func (c *fakeCLI) stream(_ context.Context, stdout, _ io.Writer, args ...string) (int, error) {
	out, code := c.record(args)
	_, _ = io.WriteString(stdout, out)
	return code, nil
}

// commands returns the recorded command lines, one string each.
func (c *fakeCLI) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, a := range c.calls {
		out = append(out, strings.Join(a, " "))
	}
	return out
}

// harness runs the adapter with fakes.
type harness struct {
	t      *testing.T
	d      *fakeDaemon
	cli    *fakeCLI
	st     *store
	env    map[string]string
	data   map[string]string
	stdout bytes.Buffer
	stderr bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, d: newFakeDaemon(), cli: &fakeCLI{}, env: map[string]string{}, data: map[string]string{}}
	h.env[envState] = t.TempDir()
	st, err := openStore(h.getenv)
	if err != nil {
		t.Fatal(err)
	}
	h.st = st
	return h
}

func (h *harness) getenv(k string) string { return h.env[k] }

// run runs one command line and returns the exit code.
func (h *harness) run(argv ...string) int {
	h.t.Helper()
	h.stdout.Reset()
	h.stderr.Reset()
	return run(h.t.Context(), argv, &h.stdout, &h.stderr, h.getenv, &deps{
		daemon: h.d,
		cli:    h.cli,
		store:  h.st,
		dataDir: func(id string) (string, error) {
			if d, ok := h.data[id]; ok {
				return d, nil
			}
			return "", fmt.Errorf("no data folder for %s", id)
		},
	})
}

// mustRun runs one command line and fails the test when it does not exit
// with 0.
func (h *harness) mustRun(argv ...string) string {
	h.t.Helper()
	if code := h.run(argv...); code != 0 {
		h.t.Fatalf("%q exited with %d: %s", argv, code, h.stderr.String())
	}
	return h.stdout.String()
}
