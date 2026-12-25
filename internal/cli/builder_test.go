package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The builder tests use the fake runner of templates_test.go: the fake
// builder sandbox runs the commands, and the fake has the image archive at
// /tmp/image.tar of the builder (setBuiltImage).

// tempDir points the temporary folder of the CLI to a new folder and
// returns it, so that a test can check that the CLI removes its files.
func tempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("TMPDIR", d)
	return d
}

// wantEmpty fails the test when the folder d has a temporary folder of
// the builder. (The fake daemon has its socket in a folder there too.)
func wantEmpty(t *testing.T, d string) {
	t.Helper()
	ents, err := os.ReadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "sandpit-build-") {
			t.Errorf("the temporary folder %s stays", e.Name())
		}
	}
}

// builtArchive returns the image archive that the fake builder makes.
func builtArchive(t *testing.T, h *harness) []byte {
	t.Helper()
	h.srv.Lock()
	defer h.srv.Unlock()
	return h.srv.Files["*:/tmp/image.tar"]
}

// Local daemon: the CLI copies the image out of the builder sandbox to a
// temporary folder, sends it with a template import and removes the
// folder.
func TestBuilderLocalCopyOut(t *testing.T) {
	tmp := tempDir(t)
	h := newHarness(t)
	buildSetup(t, h)
	setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	h.mustRun(0, "template", "build", "-t", "my-tools:1", "app")

	var create api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &create)
	name := *create.Name
	gets := h.srv.RequestsTo("GET", "/v1/sandboxes/"+name+"/files")
	if len(gets) != 1 || !strings.Contains(gets[0].Query, "path=%2Ftmp%2Fimage.tar") {
		t.Errorf("copy-out requests %+v", gets)
	}
	imports := h.srv.Imports()
	if len(imports) != 1 || imports[0].Format != api.ImportTemplateParamsFormatDockerArchive || imports[0].Tag != "my-tools:1" || imports[0].Ref != "docker.io/library/my-tools:1" {
		t.Fatalf("imports %+v", imports)
	}
	// The import body is the archive of the builder: the fake keeps the
	// tar of the copy-out, whose one file is the archive.
	var archive []byte
	for _, n := range tarNames(t, builtArchive(t, h)) {
		if v, ok := strings.CutPrefix(n, "image.tar="); ok {
			archive = []byte(v)
		}
	}
	if int64(len(archive)) != imports[0].Bytes {
		t.Errorf("import of %d bytes, archive of %d bytes", imports[0].Bytes, len(archive))
	}
	wantEmpty(t, tmp)
	if strings.Contains(h.errs(), "server") {
		t.Errorf("stderr = %q", h.errs())
	}
	if !strings.Contains(h.errs(), "Importing my-tools:1 (") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// Remote daemon: the same steps, through the API only. The image goes
// from the server to this computer and back.
func TestBuilderRemoteImport(t *testing.T) {
	tmp := tempDir(t)
	mh := newMappedHarness(t)
	buildSetup(t, mh.harness)
	setBuiltImage(t, mh.harness, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	mh.mustRun(0, "template", "build", "-t", "my-tools:1", "app")
	for _, want := range []string{
		"Copying the image from the server to this computer...\n",
		"This computer sends the image to the server.\n",
	} {
		if !strings.Contains(mh.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, mh.errs())
		}
	}
	imports := mh.srv.Imports()
	mh.srv.Lock()
	pulls, left := len(mh.srv.Pulls), len(mh.srv.Sandboxes)
	mh.srv.Unlock()
	if len(imports) != 1 || imports[0].Tag != "my-tools:1" || pulls != 0 || left != 0 {
		t.Fatalf("imports %+v, %d pulls, %d sandboxes", imports, pulls, left)
	}
	// The build files went from this computer to the builder.
	mh.srv.Lock()
	puts := append([]clienttest.PutFiles(nil), mh.srv.Puts...)
	mh.srv.Unlock()
	if len(puts) != 1 || !strings.Contains(strings.Join(tarNames(t, puts[0].Tar), ","), "main.go=package main") {
		t.Errorf("puts %+v", puts)
	}
	wantEmpty(t, tmp)
	if !strings.HasPrefix(mh.out(), "Built my-tools:1 (template ") {
		t.Errorf("stdout = %q", mh.out())
	}
}

// The first use of an official agent template on a remote host builds it
// the same way. The CLI cannot read the template store of the server, so
// the build downloads the base image.
func TestBuilderRemoteFirstUse(t *testing.T) {
	tmp := tempDir(t)
	mh := newMappedHarness(t)
	base := officialtemplates.DefaultBaseImage()
	ref := mustOfficialRef(t, "claude-code", base)
	b, _ := firstUse(t, mh.harness, base, ref)
	mh.mustRun(0, "create", "claude", "--name", "c1", "--no-start")
	if !strings.Contains(mh.errs(), "The build downloads the base image "+base+" again: the template store is on the server") {
		t.Errorf("stderr = %q", mh.errs())
	}
	if cmds := b.commands(); len(cmds) != 2 || cmds[1][8] != "docker-image://"+base {
		t.Errorf("commands = %q", cmds)
	}
	if imports := mh.srv.Imports(); len(imports) != 1 || imports[0].Tag != ref {
		t.Fatalf("imports %+v", imports)
	}
	// The CLI asked the daemon for its settings, and read no settings
	// file.
	if n := len(mh.srv.RequestsTo("GET", "/v1/system/settings")); n == 0 {
		t.Errorf("no settings request")
	}
	wantEmpty(t, tmp)
}

// The builder sandbox is not trusted: a link or a folder at the path of
// the archive is not an image.
func TestBuilderCopyOutNotFile(t *testing.T) {
	for name, archive := range map[string][]ent{
		"link":   {{name: "image.tar", typ: '2', link: "/etc/passwd"}},
		"folder": {{name: "image.tar/", typ: '5'}, {name: "image.tar/x", body: "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := tempDir(t)
			h := newHarness(t)
			buildSetup(t, h)
			h.srv.Lock()
			h.srv.Files["*:/tmp/image.tar"] = tarOf(t, archive...)
			h.srv.Unlock()
			if code := h.run("template", "build", "-t", "my-tools:1", "app"); code == 0 {
				t.Fatalf("exit 0, stderr %q", h.errs())
			}
			if n := len(h.srv.Imports()); n != 0 {
				t.Errorf("%d imports", n)
			}
			h.srv.Lock()
			left := len(h.srv.Sandboxes)
			h.srv.Unlock()
			if left != 0 {
				t.Errorf("the builder sandbox stays")
			}
			wantEmpty(t, tmp)
		})
	}
}

// A failed import fails the build, and the CLI still removes the builder
// sandbox and the temporary folder.
func TestBuilderImportFails(t *testing.T) {
	tmp := tempDir(t)
	mh := newMappedHarness(t)
	buildSetup(t, mh.harness)
	setBuiltImage(t, mh.harness, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	mh.srv.SetFailImport(&api.Error{Code: "internal", Message: "the template store is full"})
	if code := mh.run("template", "build", "-t", "my-tools:1", "app"); code == 0 || !strings.Contains(mh.errs(), "the template store is full") {
		t.Errorf("exit %d, stderr %q", code, mh.errs())
	}
	mh.srv.Lock()
	left := len(mh.srv.Sandboxes)
	mh.srv.Unlock()
	if left != 0 {
		t.Errorf("the builder sandbox stays")
	}
	wantEmpty(t, tmp)
}

// A signal stops the build: Ctrl-C, or the hangup when the user closes the
// terminal. The builder sandbox and the temporary folder do not stay.
func TestBuilderSignal(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, sigTerm, sigHup} {
		if sig == nil {
			continue // Not a signal of this system.
		}
		t.Run(signalName(sig), func(t *testing.T) {
			tmp := tempDir(t)
			h := newHarness(t)
			buildSetup(t, h)
			started := make(chan struct{})
			h.srv.Lock()
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
				close(started)
				<-x.Ctx.Done()
				return 1
			}
			h.srv.Unlock()
			done := make(chan int, 1)
			go func() { done <- h.run("template", "build", "-t", "my-tools:1", "app") }()
			<-started
			if !h.signal(sig) {
				t.Error("the build does not handle the signal")
				h.signal(os.Interrupt)
			}
			if code := <-done; code != signalExit(sig) {
				t.Errorf("exit %d, want %d; stderr %q", code, signalExit(sig), h.errs())
			}
			h.srv.Lock()
			for _, sb := range h.srv.Sandboxes {
				t.Errorf("the sandbox %s stays", sb.Name)
			}
			h.srv.Unlock()
			wantEmpty(t, tmp)
		})
	}
}

// A command that nohup started ignores the hangup, and signalContext does not
// change this.
func TestContextSignalsNohup(t *testing.T) {
	if sigHup == nil || sigHup == sigTerm {
		t.Skip("this system has no hangup signal")
	}
	if !slices.Contains(contextSignals(), sigHup) {
		t.Error("the hangup does not end a context")
	}
	signal.Ignore(sigHup)
	defer signal.Reset(sigHup)
	if got := contextSignals(); slices.Contains(got, sigHup) {
		t.Errorf("signals %v with an ignored hangup", got)
	}
}

// The hint of a failed build does not name the builder sandbox that the CLI
// removed. With --keep, or when the CLI cannot remove the sandbox, the hint
// of the daemon is still correct.
func TestBuilderHint(t *testing.T) {
	const daemonHint = "Check the sandbox: sandpit inspect "
	for _, tc := range []struct {
		name string
		job  buildJob
		// hint makes the hint of the daemon from the name of the builder.
		hint func(name string) string
		// lost makes the sandbox stay: its remove fails.
		lost bool
		want string
	}{
		{name: "the same command", hint: func(n string) string { return daemonHint + n },
			want: "Run the command again. Use --keep to keep the builder sandbox and look for the cause."},
		{name: "a command with no --keep", job: buildJob{keepCmd: "sandpit template build --official codex --keep"},
			hint: func(n string) string { return daemonHint + n },
			want: "Run the command again. To keep the builder sandbox and look for the cause, run: sandpit template build --official codex --keep"},
		{name: "keep", job: buildJob{keep: true}, hint: func(n string) string { return daemonHint + n }, want: daemonHint + "NAME"},
		{name: "the remove fails", hint: func(n string) string { return daemonHint + n }, lost: true, want: daemonHint + "NAME"},
		{name: "another hint", hint: func(string) string { return "Free some disk space." }, want: "Free some disk space."},
		{name: "no hint", hint: func(string) string { return "" }, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			buildSetup(t, h)
			c, err := client.New(h.srv.Host(), client.WithPollInterval(2*time.Millisecond, 10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			a := newApp(h.deps())
			var name string
			job := tc.job
			job.base, job.tag = defaultBaseTemplate, "my-tools:1"
			job.prepare = func(_ context.Context, _ *client.Client, n string, _ *api.Sandbox) ([]string, error) {
				name = n
				if tc.lost {
					h.srv.Close()
				}
				return nil, fmt.Errorf("prepare the builder: %w", &client.Error{Status: 500, Code: client.CodeInternal,
					Message: "cannot reach the guest agent of sandbox " + n, Hint: tc.hint(n)})
			}
			_, err = a.runBuildJob(context.Background(), c, job)
			if err == nil || name == "" {
				t.Fatalf("error %v, builder %q", err, name)
			}
			// A command can add its own text.
			code, msg, hint := classify(fmt.Errorf("the first use: %w", err))
			if code != exitSandpit || msg != "the first use: prepare the builder: cannot reach the guest agent of sandbox "+name {
				t.Errorf("exit %d, message %q", code, msg)
			}
			if want := strings.ReplaceAll(tc.want, "NAME", name); hint != want {
				t.Errorf("hint %q, want %q", hint, want)
			}
		})
	}
}

// When the wait ends (Ctrl-C), importStream cancels the import on the
// daemon.
func TestBuilderImportCancel(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.OpPolls = 1 << 20
	h.srv.Unlock()
	c, err := client.New(h.srv.Host(), client.WithPollInterval(2*time.Millisecond, 10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	a := newApp(h.deps())
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	archive := tarOf(t, ent{name: "manifest.json", body: `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`})
	_, err = a.importStream(ctx, c, bytes.NewReader(archive), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive})
	if err == nil || ctx.Err() == nil {
		t.Fatalf("error %v", err)
	}
	h.srv.Lock()
	var dels int
	for _, r := range h.srv.Requests {
		if r.Method == "DELETE" && strings.HasPrefix(r.Path, "/v1/operations/") {
			dels++
		}
	}
	h.srv.Unlock()
	if dels != 1 {
		t.Errorf("%d cancel requests", dels)
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, tm := range h.srv.Templates {
		if strings.Contains(tm.Ref, "my-tools") {
			t.Errorf("the cancelled import made the template %s", tm.Ref)
		}
	}
}

// copyOutFile and importImage check the file on this computer.
func TestImportImageNotFile(t *testing.T) {
	h := newHarness(t)
	c, err := client.New(h.srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	a := newApp(h.deps())
	dir := t.TempDir()
	if _, err := a.importImage(context.Background(), c, dir, "x:1"); err == nil || !strings.Contains(err.Error(), "is not a file") {
		t.Errorf("folder: %v", err)
	}
	if _, err := a.importImage(context.Background(), c, dir+"/nosuch.tar", "x:1"); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("missing: %v", err)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/templates/import")); n != 0 {
		t.Errorf("%d import requests", n)
	}
}
