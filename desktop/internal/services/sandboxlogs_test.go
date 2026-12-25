package services

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestSandboxLogs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sb := e.srv.AddSandbox(api.Sandbox{Name: "shop", Agent: "claude"})
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	e.srv.Lock()
	e.srv.Logs = map[string][]api.SandboxLogEntry{sb.Id: {
		{Source: api.LogSourceAgent, Message: "one", Time: &at},
		{Source: api.LogSourceHelper, Message: "started"},
		{Source: api.LogSourceAgent, Message: "two\x1b[2J", Time: &at},
		{Source: api.LogSourceAgent, Message: strings.Repeat("x", 10_000), Time: &at},
	}}
	e.srv.Unlock()

	got, err := e.set.Sandbox.Logs(ctx, sb.Id, "", 2)
	if err != nil || len(got.Lines) != 3 || !got.Cut {
		t.Fatalf("Logs = %+v, %v", got, err)
	}
	if got.Lines[0].Message != "started" || got.Lines[1].Message != "two [2J" || len(got.Lines[2].Message) > maxSandboxLogLine+3 {
		t.Errorf("the lines %+v", got.Lines)
	}
	if got, err = e.set.Sandbox.Logs(ctx, sb.Id, "helper", 5); err != nil || len(got.Lines) != 1 || got.Cut {
		t.Errorf("the helper: %+v, %v", got, err)
	}
	if _, err = e.set.Sandbox.Logs(ctx, sb.Id, "kernel", 5); errCode(err) != CodeInvalid {
		t.Errorf("an unknown source: %v", err)
	}
	if _, err = e.set.Sandbox.Logs(ctx, sb.Id, "", 0); errCode(err) != CodeInvalid {
		t.Errorf("no lines: %v", err)
	}

	e.dialogs.pick = filepath.Join(t.TempDir(), "x.log")
	if p, err := e.set.Sandbox.SaveLogs(ctx, sb.Id, ""); err != nil || p != e.dialogs.pick {
		t.Fatalf("SaveLogs = %q, %v", p, err)
	}
	b, _ := os.ReadFile(e.dialogs.pick)
	if s := string(b); strings.Count(s, "\n") != 4 || !strings.Contains(s, "[agent] one\n- [helper] started\n") {
		t.Errorf("the file has %.200q", s)
	}
	if e.dialogs.names[0] != "shop.log" {
		t.Errorf("the name of the file is %q", e.dialogs.names[0])
	}

	old := &client.Error{Status: 404, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/sandboxes/x/logs"}
	if err := logsError(old); errCode(err) != CodeNotImplemented {
		t.Errorf("an old daemon: %v", err)
	}
	if n := fileName("../a b\u202e", "z"); n != "ab" {
		t.Errorf("fileName = %q", n)
	}
}

func TestSettingKeys(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	list, err := e.set.System.Settings(ctx)
	if err != nil || len(list) != len(appSettings) {
		t.Fatalf("Settings = %+v, %v", list, err)
	}
	list, err = e.set.System.ChangeSettings(ctx, []api.SettingValue{
		{Key: "history.max_size", Values: []string{"2GiB"}},
		{Key: "notifications.events", Values: []string{"[]"}},
	})
	if err != nil || list[1].Text != "2GiB" || list[1].Source != api.SettingSourceFile || list[5].Text != "" {
		t.Errorf("ChangeSettings = %+v, %v", list, err)
	}
	for _, tt := range []struct {
		set  []api.SettingValue
		code string
	}{
		{nil, CodeInvalid},
		{[]api.SettingValue{{Key: "hooks.notify", Values: []string{"/bin/sh"}}}, CodeForbidden},
		{[]api.SettingValue{{Key: "history.max_age"}}, CodeInvalid},
		{[]api.SettingValue{{Key: "history.max_age", Values: []string{"a\nb"}}}, CodeInvalid},
		{[]api.SettingValue{{Key: "history.max_age", Values: []string{"soon"}}}, CodeInvalid},
	} {
		if _, err := e.set.System.ChangeSettings(ctx, tt.set); errCode(err) != tt.code {
			t.Errorf("ChangeSettings(%v) = %v, want %s", tt.set, err, tt.code)
		}
	}
}
