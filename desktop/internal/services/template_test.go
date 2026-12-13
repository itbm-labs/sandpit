package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm/sandpit/pkg/api"
)

func TestBuildArgs(t *testing.T) {
	dir := t.TempDir()
	df := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(df, []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := newBuilds(nil, nopEmitter{}, "")

	good := []struct {
		req  BuildRequest
		want []string
	}{
		{BuildRequest{Context: dir}, []string{"--no-input", "template", "build", "--", dir}},
		{
			BuildRequest{Context: dir, Dockerfile: df, Tag: "my-tpl:1", BuildArgs: []string{"A=1", "B_2=x=y", "EMPTY="}},
			[]string{"--no-input", "template", "build", "--tag=my-tpl:1", "--file=" + df, "--build-arg=A=1", "--build-arg=B_2=x=y", "--build-arg=EMPTY=", "--", dir},
		},
		{BuildRequest{Official: "claude-code"}, []string{"--no-input", "template", "build", "--official=claude-code"}},
		{BuildRequest{Official: "codex", Tag: "ghcr.io/me/codex:2"}, []string{"--no-input", "template", "build", "--official=codex", "--tag=ghcr.io/me/codex:2"}},
	}
	for _, c := range good {
		got, err := b.buildArgs(c.req)
		if err != nil {
			t.Errorf("buildArgs(%+v): %v", c.req, err)
			continue
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("buildArgs(%+v) = %q, want %q", c.req, got, c.want)
		}
	}

	bad := []BuildRequest{
		{},
		{Context: "relative/dir"},
		{Context: dir + "/../x"},
		{Context: "--help"},
		{Context: filepath.Join(dir, "nope")},
		{Context: df},
		{Context: dir, Dockerfile: dir},
		{Context: dir, Dockerfile: "Dockerfile"},
		{Context: dir, Tag: "--official=x"},
		{Context: dir, Tag: "Bad Tag"},
		{Context: dir, Tag: "a\nb"},
		{Context: dir, BuildArgs: []string{"NOVALUE"}},
		{Context: dir, BuildArgs: []string{"--x=1"}},
		{Context: dir, BuildArgs: []string{"1A=1"}},
		{Context: dir, BuildArgs: []string{"A=line\nbreak"}},
		{Context: dir, BuildArgs: make([]string, maxBuildArgs+1)},
		{Official: "nope"},
		{Official: "claude-code", Context: dir},
		{Official: "claude-code", Dockerfile: df},
	}
	for _, req := range bad {
		if got, err := b.buildArgs(req); errCode(err) != CodeInvalid {
			t.Errorf("buildArgs(%+v) = %q, %v; want invalid_argument", req, got, err)
		}
	}
}

func TestBuildRun(t *testing.T) {
	e := newEnv(t)
	proc := newFakeProcess()
	var gotArgs []string
	e.cli.start = func(args []string, line func(string)) (Process, error) {
		gotArgs = args
		go func() {
			line("Step 1/2 : FROM scratch")
			line("\x1b[31mred\x1b[0m text")
			line("progress 10%\rprogress 100%")
			line("bad\x00byte")
			proc.end(0)
		}()
		return proc, nil
	}
	ctx := context.Background()
	id, err := e.set.Template.Build(ctx, BuildRequest{Official: "claude-code", Tag: "mine:1"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(gotArgs, "--official=claude-code") {
		t.Fatalf("args = %q", gotArgs)
	}
	waitFor(t, "the end of the build", func() bool {
		evs := e.emitter.buildEvents(id)
		return len(evs) > 0 && evs[len(evs)-1].Done
	})
	var lines []string
	evs := e.emitter.buildEvents(id)
	for _, ev := range evs {
		lines = append(lines, ev.Lines...)
	}
	want := []string{"Step 1/2 : FROM scratch", "red text", "progress 100%", "bad byte"}
	if !slices.Equal(lines, want) {
		t.Errorf("event lines = %q, want %q", lines, want)
	}
	last := evs[len(evs)-1]
	if last.ExitCode != 0 || last.Error != "" {
		t.Errorf("last event = %+v", last)
	}
	log, err := e.set.Template.BuildLog(ctx, id)
	if err != nil || !slices.Equal(log.Lines, want) || !log.Info.Done {
		t.Fatalf("BuildLog = %+v, %v", log, err)
	}
	if list := e.set.Template.Builds(ctx); len(list) != 1 || list[0].ID != id {
		t.Fatalf("Builds = %+v", list)
	}
	if _, err := e.set.Template.BuildLog(ctx, "build-99"); errCode(err) != CodeNotFound {
		t.Fatalf("BuildLog of an unknown build = %v", err)
	}
	// Cancel of a finished build does nothing.
	if err := e.set.Template.CancelBuild(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestBuildCancelAndLimit(t *testing.T) {
	e := newEnv(t)
	var procs []*fakeProcess
	e.cli.start = func(args []string, line func(string)) (Process, error) {
		p := newFakeProcess()
		procs = append(procs, p)
		return p, nil
	}
	ctx := context.Background()
	var ids []string
	for range MaxBuilds {
		id, err := e.set.Template.Build(ctx, BuildRequest{Official: "claude-code"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := e.set.Template.Build(ctx, BuildRequest{Official: "claude-code"}); errCode(err) != CodeConflict {
		t.Fatalf("a build over the limit = %v", err)
	}
	if err := e.set.Template.CancelBuild(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	if procs[0].interrupts() != 1 {
		t.Fatalf("interrupts = %d", procs[0].interrupts())
	}
	waitFor(t, "the end of the cancelled build", func() bool {
		evs := e.emitter.buildEvents(ids[0])
		return len(evs) > 0 && evs[len(evs)-1].Done
	})
	evs := e.emitter.buildEvents(ids[0])
	if last := evs[len(evs)-1]; last.Error != "the build was cancelled" || last.ExitCode != 130 {
		t.Errorf("last event = %+v", last)
	}
	if log, _ := e.set.Template.BuildLog(ctx, ids[0]); !log.Info.Cancelled {
		t.Errorf("info = %+v", log.Info)
	}
	// A slot is free again.
	if _, err := e.set.Template.Build(ctx, BuildRequest{Official: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if err := e.set.Template.CancelBuild(ctx, "build-99"); errCode(err) != CodeNotFound {
		t.Fatalf("CancelBuild of an unknown build = %v", err)
	}
	// ServiceShutdown stops all builds.
	if err := e.set.Template.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}
	for i, p := range procs {
		if p.interrupts() != 1 {
			t.Errorf("process %d: interrupts = %d", i, p.interrupts())
		}
	}
}

func TestBuildNoCLI(t *testing.T) {
	e := newEnv(t)
	_, err := e.set.Template.Build(context.Background(), BuildRequest{Official: "claude-code"})
	if errCode(err) != CodeUnavailable {
		t.Fatalf("Build with no CLI = %v", err)
	}
	list := e.set.Template.Builds(context.Background())
	if len(list) != 1 || !list[0].Done || list[0].Error == "" {
		t.Fatalf("Builds = %+v", list)
	}
}

func TestBuildLineLimit(t *testing.T) {
	b := newBuilds(nil, nopEmitter{}, "")
	x := &build{info: BuildInfo{ID: "build-1"}}
	b.m[x.info.ID] = x
	check := func(n int) {
		t.Helper()
		log, err := b.log(x.info.ID)
		if err != nil {
			t.Fatal(err)
		}
		drop := max(n-MaxBuildLines, 0)
		if len(log.Lines) != min(n, MaxBuildLines) || log.Dropped != drop || log.Lines[0] != fmt.Sprint(drop) ||
			log.Lines[len(log.Lines)-1] != fmt.Sprint(n-1) {
			t.Fatalf("after %d lines: lines = %d, dropped = %d, first = %q", n, len(log.Lines), log.Dropped, log.Lines[0])
		}
		if len(x.lines) >= 2*MaxBuildLines {
			t.Fatalf("after %d lines, the build keeps %d lines", n, len(x.lines))
		}
	}
	n := 0
	for _, upTo := range []int{10, MaxBuildLines + 5, 2*MaxBuildLines + 7, 5*MaxBuildLines + 1} {
		for ; n < upTo; n++ {
			b.addLine(x, fmt.Sprint(n))
		}
		check(n)
	}
	b.addLine(x, strings.Repeat("x", 10000))
	if l := x.lines[len(x.lines)-1]; len(l) > maxBuildLine+3 {
		t.Fatalf("a long line has %d bytes", len(l))
	}
}

func TestBuildPrune(t *testing.T) {
	e := newEnv(t)
	e.cli.start = func(args []string, line func(string)) (Process, error) {
		p := newFakeProcess()
		p.end(1)
		return p, nil
	}
	ctx := context.Background()
	for range maxFinishedBuilds + 5 {
		id, err := e.set.Template.Build(ctx, BuildRequest{Official: "claude-code"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the end of "+id, func() bool {
			l, err := e.set.Template.BuildLog(ctx, id)
			return err != nil || l.Info.Done
		})
	}
	if n := len(e.set.Template.Builds(ctx)); n != maxFinishedBuilds {
		t.Fatalf("Builds has %d builds, want %d", n, maxFinishedBuilds)
	}
}

func TestCleanLine(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                       "plain",
		"\x1b[1;32mgreen\x1b[0m":      "green",
		"\x1b]0;title\x07after":       "after",
		"\x1b]8;;https://x\x1b\\link": "link",
		"a\rb\rc":                     "c",
		"done\r":                      "done",
		"tab\there":                   "tab here",
		"rtl\u202eevil":               "rtl evil",
	} {
		if got := cleanLine(in); got != want {
			t.Errorf("cleanLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTemplateService(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op, err := e.set.Template.Pull(ctx, "ghcr.io/sandpit/claude-code:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	list, err := e.set.Template.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if err := e.set.Template.Remove(ctx, list[0].Id); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"", "a\nb", strings.Repeat("a", 1025)} {
		if _, err := e.set.Template.Pull(ctx, ref); errCode(err) != CodeInvalid {
			t.Errorf("Pull(%q) = %v", ref, err)
		}
	}
	// The fake daemon checks a save as the daemon does.
	if _, err := e.set.Template.Save(ctx, api.TemplateSave{}); errCode(err) != CodeInvalid {
		t.Errorf("Save = %v", err)
	}
	if _, err := e.set.Template.Save(ctx, api.TemplateSave{Sandbox: "nosuch", Ref: "my-template:1"}); errCode(err) != CodeNotFound {
		t.Errorf("Save of an unknown sandbox = %v", err)
	}
}

// slowEmitter holds each event with lines for a while before it keeps it,
// as a slow front end would.
type slowEmitter struct {
	fakeEmitter
	taken chan struct{}
	once  sync.Once
}

func (s *slowEmitter) Emit(name string, data any) {
	if ev, ok := data.(BuildEvent); ok && !ev.Done {
		s.once.Do(func() { close(s.taken) })
		time.Sleep(300 * time.Millisecond)
	}
	s.fakeEmitter.Emit(name, data)
}

func TestBuildDoneEventIsLast(t *testing.T) {
	em := &slowEmitter{taken: make(chan struct{})}
	e := newEnv(t, func(d *Deps) { d.Emitter = em })
	proc := newFakeProcess()
	e.cli.start = func(args []string, line func(string)) (Process, error) {
		line("first line")
		return proc, nil
	}
	id, err := e.set.Template.Build(context.Background(), BuildRequest{Official: "claude-code"})
	if err != nil {
		t.Fatal(err)
	}
	// The process ends while the flush loop sends the first line.
	<-em.taken
	proc.end(0)
	waitFor(t, "the end of the build", func() bool {
		evs := em.buildEvents(id)
		return len(evs) > 0 && slices.ContainsFunc(evs, func(ev BuildEvent) bool { return ev.Done })
	})
	time.Sleep(400 * time.Millisecond)
	evs := em.buildEvents(id)
	if len(evs) == 0 || !evs[len(evs)-1].Done {
		t.Fatalf("events = %+v; want the Done event last", evs)
	}
	var lines []string
	for _, ev := range evs {
		lines = append(lines, ev.Lines...)
	}
	if !slices.Equal(lines, []string{"first line"}) {
		t.Errorf("lines = %q", lines)
	}
}
