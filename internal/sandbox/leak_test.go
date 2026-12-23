package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// lockedBuffer is a bytes.Buffer that is safe for concurrent writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.b.Bytes())
}

// TestNoSecretInLogsOrEvents runs a full life cycle, a failed start and a
// failed command, and checks that no secret value and no private user value
// is in a log line, an event or an operation.
func TestNoSecretInLogsOrEvents(t *testing.T) {
	var logs lockedBuffer
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ch, unsubscribe := te.bus.Subscribe(events.Filter{})
	defer unsubscribe()
	var (
		emu sync.Mutex
		evs []events.Event
		got = make(chan struct{})
	)
	go func() {
		defer close(got)
		for ev := range ch {
			emu.Lock()
			evs = append(evs, ev)
			emu.Unlock()
		}
	}()

	const (
		globalSecret = "sk-ant-global-secret-4711"
		scopeSecret  = "ghp_scope_secret_4712"
		userValue    = "private-user-value-4713"
		argValue     = "private-agent-arg-4714"
	)
	if err := te.sec.Set(secrets.ScopeGlobal, "anthropic", []byte(globalSecret)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sb := te.create(CreateRequest{
		Agent:     "claude",
		Workspace: workspaceDir(t, "leak"),
		Start:     true,
		Env:       map[string]string{"MY_TOKEN": userValue},
		AgentArgs: []string{"--token", argValue},
	})
	if err := te.sec.Set(sb.Name, "github", []byte(scopeSecret)); err != nil {
		t.Fatal(err)
	}
	var ops []*Operation
	x, err := te.m.Exec(ctx, sb.Name, ExecRequest{Cmd: []string{"echo", "hi"}, Env: map[string]string{"X": userValue}, Detach: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.GetExec(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	ops = append(ops, te.mustOp(te.m.Stop(ctx, sb.Name, 0)))

	// A failed start.
	te.drv.mu.Lock()
	te.drv.startErr = errorString("boom")
	te.drv.mu.Unlock()
	op, err := te.m.Start(ctx, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	ops = append(ops, te.wait(op))
	te.drv.mu.Lock()
	te.drv.startErr = nil
	te.drv.mu.Unlock()
	ops = append(ops, te.mustOp(te.m.Start(ctx, sb.Name)))
	ops = append(ops, te.mustOp(te.m.Remove(ctx, sb.Name, true)))

	// Wait for the last events, then stop the subscription.
	eventually(t, "the removed event", func() bool {
		emu.Lock()
		defer emu.Unlock()
		for _, ev := range evs {
			if b, _ := json.Marshal(ev.Data); bytes.Contains(b, []byte(`"removed"`)) {
				return true
			}
		}
		return false
	})
	time.Sleep(50 * time.Millisecond)
	unsubscribe()
	<-got

	all := [][]byte{logs.Bytes()}
	emu.Lock()
	for _, ev := range evs {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b)
	}
	emu.Unlock()
	for _, op := range ops {
		b, err := json.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b)
	}
	if len(all) < 5 || !bytes.Contains(all[0], []byte(sb.Name)) {
		t.Fatalf("too few records: %d, logs %s", len(all), all[0])
	}
	if ops[1].State != OpFailed || ops[1].Err == nil {
		t.Fatalf("the start did not fail: %+v", ops[1])
	}
	for _, b := range all {
		for _, v := range []string{globalSecret, scopeSecret, userValue, argValue} {
			if bytes.Contains(b, []byte(v)) {
				t.Errorf("a record has the private value %q: %s", v, b)
			}
		}
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }
