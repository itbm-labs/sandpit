package sinks

import (
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// An error in one sink of the settings disables only this sink.
func TestSpecsProblems(t *testing.T) {
	jsonl := func(name, path string) config.EventSink {
		return config.EventSink{Name: name, Type: config.SinkJSONL, Path: path}
	}
	user := []config.EventSink{
		jsonl("good", absPath("/tmp/a")),
		jsonl("no-path", ""),
		jsonl("good", absPath("/tmp/b")),
		{Name: "broken", LoadError: "line 4: cannot unmarshal"},
	}
	specs, replaced := Specs(user, nil)
	if len(specs) != 4 || replaced != nil {
		t.Fatalf("specs %+v, replaced %v", specs, replaced)
	}
	for i, want := range []string{"", "path", "name of an earlier sink", "line 4"} {
		if got := specs[i].Problem; (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("sink %d: problem %q, want %q", i, got, want)
		}
	}
}

func TestManagerProblems(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	bad := jsonlSpec("a")
	bad.Path = absPath("/second")
	bad.Problem = "another sink has the same name"
	m.Apply([]Spec{jsonlSpec("a"), bad})
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "the record", func() bool { return len(fs.sender("a").records()) == 1 })
	st := m.Status()
	if len(st) != 2 || st[0].State != StateOK || st[1].State != StateDisabled || st[1].LastError != "The sink is not valid: another sink has the same name" {
		t.Fatalf("status %+v", st)
	}

	// Another reload with the same problem does not start the good sink
	// again.
	m.Apply([]Spec{jsonlSpec("a"), bad})
	if n, st := fs.made("a"), m.Status(); n != 1 || len(st) != 2 || st[0].Delivered != 1 {
		t.Errorf("%d senders, status %+v", n, st)
	}

	// After the correction, the sink runs.
	bad.Name, bad.Problem = "b", ""
	m.Apply([]Spec{jsonlSpec("a"), bad})
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "the record of sink b", func() bool { return len(fs.sender("b").records()) == 1 })
	if st := m.Status(); len(st) != 2 || st[1].State != StateOK {
		t.Errorf("status %+v", st)
	}
	m.Apply(nil)
	if st := m.Status(); len(st) != 0 {
		t.Errorf("status %+v", st)
	}
}
