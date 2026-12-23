package sinks

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/ocsf"
)

func TestFormatOCSF(t *testing.T) {
	meta := func() ocsf.Meta { return ocsf.Meta{Hostname: "host1", Version: "1.0.0"} }
	f := FormatOCSF(meta)
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	b, ok := f(events.Event{Seq: 7, Time: now, Type: events.TypeOAuthBrowser, Sandbox: "box", Data: events.OAuthBrowser{
		Sandbox: "box", Decision: events.OAuthBrowserNotOpened, Host: "claude.ai", Path: "/oauth", Login: true,
		URL: "https://claude.ai/oauth?code=secret-code"}})
	if !ok {
		t.Fatal("no record")
	}
	if strings.Contains(string(b), "secret-code") || strings.ContainsAny(string(b), "\r\n") {
		t.Errorf("record %s", b)
	}
	var rec struct {
		ClassUID int `json:"class_uid"`
		Metadata struct {
			Version  string `json:"version"`
			Sequence int64  `json:"sequence"`
		} `json:"metadata"`
		Device struct {
			Hostname string `json:"hostname"`
		} `json:"device"`
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ClassUID != 0 || rec.Metadata.Version != ocsf.Version || rec.Metadata.Sequence != 7 || rec.Device.Hostname != "host1" {
		t.Errorf("record %+v", rec)
	}
	if _, ok := f(events.Event{Type: "secret.type", Data: map[string]string{}}); ok {
		t.Error("a record for an unknown type")
	}
	if _, ok := f(events.Event{Type: events.TypeAlert, Data: "x"}); ok {
		t.Error("a record for bad data")
	}
	if _, ok := FormatOCSF(nil)(events.Event{Type: events.TypeAlert, Time: now, Data: events.Alert{Kind: "k"}}); !ok {
		t.Error("no record with no meta")
	}
	// Package ocsf and this package know the same event types.
	for _, typ := range EventTypes() {
		if !ocsf.KnownType(typ) {
			t.Errorf("ocsf does not know %s", typ)
		}
	}
	for _, typ := range ocsf.EventTypes() {
		if !knownType(typ) {
			t.Errorf("sinks do not know %s", typ)
		}
	}
}

func TestOCSFSink(t *testing.T) {
	bus := events.NewBus(100)
	fs := newFakeSenders()
	m, err := New(Options{
		Bus:     bus,
		Senders: map[string]NewSender{config.SinkJSONL: fs.New},
		Formats: Formats(func() ocsf.Meta { return ocsf.Meta{Hostname: "h"} }),
		timing:  fastTiming(time.Now),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	spec := jsonlSpec("siem", events.TypeNetworkDecision)
	spec.Format = config.SinkFormatOCSF
	m.Apply([]Spec{spec})
	bus.Publish(events.Event{Type: events.TypeNetworkDecision, Sandbox: "box", Data: audit.Record{
		Time: time.Now(), Sandbox: "box", Host: "api.example.com", Port: 443, PathType: audit.PathForward, Decision: "deny", RuleID: "r"}})
	waitFor(t, "the OCSF record", func() bool { return len(fs.sender("siem").records()) == 1 })
	r := fs.sender("siem").records()[0]
	if !strings.HasPrefix(string(r.JSON), `{"class_uid":4001,`) {
		t.Errorf("record %s", r.JSON)
	}
	if st := status(t, m, "siem"); st.State != StateOK {
		t.Errorf("status %+v", st)
	}
}
