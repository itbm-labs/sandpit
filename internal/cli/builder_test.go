package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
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

// wantEmpty fails the test when a build of h left a temporary folder: in
// the folder of the image archives, or in the temporary folder tmp.
func wantEmpty(t *testing.T, h *harness, tmp string) {
	t.Helper()
	ents, err := os.ReadDir(h.paths.BuildsDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		t.Errorf("the folder %s stays", e.Name())
	}
	// The fake daemon has its socket in a folder of tmp.
	if ents, err = os.ReadDir(tmp); err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "sandpit-") {
			t.Errorf("the temporary folder %s stays", e.Name())
		}
	}
}

// builderName returns the name of the one builder sandbox that the CLI
// released.
func builderName(t *testing.T, h *harness) string {
	t.Helper()
	rel := h.srv.BuilderReleases()
	if len(rel) != 1 {
		t.Fatalf("releases %+v, want one", rel)
	}
	return rel[0].Sandbox
}

// wantReleased checks that the CLI released one builder sandbox, and that no
// other sandbox stays than kept builders that no build uses.
func wantReleased(t *testing.T, h *harness) {
	t.Helper()
	if rel := h.srv.BuilderReleases(); len(rel) != 1 || rel[0].Keep {
		t.Errorf("releases %+v, want one", rel)
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, sb := range h.srv.Sandboxes {
		if sb.Builder == nil || sb.Builder.InUse {
			t.Errorf("sandbox %s stays (builder %+v)", sb.Name, sb.Builder)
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

	name := builderName(t, h)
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
	wantEmpty(t, h, tmp)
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
	pulls := len(mh.srv.Pulls)
	mh.srv.Unlock()
	if len(imports) != 1 || imports[0].Tag != "my-tools:1" || pulls != 0 {
		t.Fatalf("imports %+v, %d pulls", imports, pulls)
	}
	wantReleased(t, mh.harness)
	// The build files went from this computer to the builder.
	mh.srv.Lock()
	puts := append([]clienttest.PutFiles(nil), mh.srv.Puts...)
	mh.srv.Unlock()
	if len(puts) != 1 || !strings.Contains(strings.Join(tarNames(t, puts[0].Tar), ","), "main.go=package main") {
		t.Errorf("puts %+v", puts)
	}
	wantEmpty(t, mh.harness, tmp)
	if !strings.HasPrefix(mh.out(), "Built my-tools:1 (template ") {
		t.Errorf("stdout = %q", mh.out())
	}
}

// A build of an official Dockerfile on a remote host works the same way.
// The CLI cannot read the template store of the server, so the build
// downloads the base image.
func TestBuilderRemoteOfficial(t *testing.T) {
	tmp := tempDir(t)
	mh := newMappedHarness(t)
	base := officialtemplates.DefaultBaseImage()
	b, _ := officialHost(t, mh.harness, base, "my-claude:1")
	mh.mustRun(0, "template", "build", "--official", "claude-code", "-t", "my-claude:1")
	if !strings.Contains(mh.errs(), "The build downloads the base image "+base+" again: the template store is on the server") {
		t.Errorf("stderr = %q", mh.errs())
	}
	if cmds := b.commands(); len(cmds) != 2 || cmds[1][8] != "docker-image://"+base {
		t.Errorf("commands = %q", cmds)
	}
	if imports := mh.srv.Imports(); len(imports) != 1 || imports[0].Tag != "my-claude:1" {
		t.Fatalf("imports %+v", imports)
	}
	// The CLI asked the daemon for its settings, and read no settings
	// file.
	if n := len(mh.srv.RequestsTo("GET", "/v1/system/settings")); n == 0 {
		t.Errorf("no settings request")
	}
	wantEmpty(t, mh.harness, tmp)
}

// The CLI checks the free disk space for the image archive: before the
// build, and for the size of the archive before the copy.
func TestBuilderDiskSpace(t *testing.T) {
	for name, tc := range map[string]struct {
		free      func(archive int64) int64
		err       error
		code      int
		builders  int
		want, not string
	}{
		"no space before the build": {free: func(int64) int64 { return archiveMargin - 1 }, code: 125,
			want: ": 256.0 MiB free, 256.0 MiB needed\nHint: Free some disk space, then run the command again."},
		"no space for the archive": {free: func(n int64) int64 { return archiveMargin + n - 1 }, code: 125, builders: 1,
			want: "Error: not enough free disk space for the image archive of the build in "},
		"exact": {free: func(n int64) int64 { return archiveMargin + n }, builders: 1,
			want: "Warning: "},
		"less than the base template": {free: func(int64) int64 { return archiveMargin + 1<<30 }, builders: 1,
			want: " has 1.2 GiB of free disk space. The archive of an image that starts from " + officialtemplates.BuilderImage("") + " can need 4.0 GiB there.\n"},
		"enough":    {free: func(int64) int64 { return 1 << 40 }, builders: 1, not: "disk space"},
		"not known": {free: func(int64) int64 { return 0 }, err: errors.New("statfs failed"), builders: 1, not: "disk space"},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := tempDir(t)
			h := newHarness(t)
			buildSetup(t, h)
			setBuiltImage(t, h, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
			h.srv.Lock()
			h.srv.Templates = []api.Template{{Id: "0ba5e0000001", Ref: officialtemplates.BuilderImage(""), Digest: "sha256:" + strings.Repeat("cd", 32), SizeBytes: 4 << 30}}
			h.srv.Unlock()
			hdr, err := tar.NewReader(bytes.NewReader(builtArchive(t, h))).Next()
			if err != nil {
				t.Fatal(err)
			}
			h.diskFree = func(dir string) (int64, error) {
				if !strings.HasPrefix(dir, h.paths.BuildsDir()) {
					t.Errorf("a check of %s", dir)
				}
				return tc.free(hdr.Size), tc.err
			}
			h.mustRun(tc.code, "template", "build", "-t", "my-tools:1", "app")
			if !strings.Contains(h.errs(), tc.want) || tc.not != "" && strings.Contains(h.errs(), tc.not) {
				t.Errorf("stderr = %q", h.errs())
			}
			if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != tc.builders {
				t.Errorf("%d builder sandboxes", n)
			}
			if n := len(h.srv.Imports()); (n == 1) != (tc.code == 0) {
				t.Errorf("%d imports", n)
			}
			if tc.builders > 0 {
				wantReleased(t, h)
			}
			wantEmpty(t, h, tmp)
		})
	}
}

// A build removes the archive folders that a stopped CLI left a day ago. It
// keeps the folder of a build that runs, and all other files.
func TestBuilderStaleArchives(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	dir := h.paths.BuildsDir()
	mk := func(name string, age time.Duration) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "image.tar"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, running, other := mk("build-1", 25*time.Hour), mk("build-2", time.Hour), mk("mine", 48*time.Hour)
	got, err := a.archiveDir()
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(got); err != nil || filepath.Dir(got) != dir || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Errorf("archive folder %s: %v, %v", got, fi, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the old folder stays: %v", err)
	}
	for _, p := range []string{running, other} {
		if _, err := os.Stat(filepath.Join(p, "image.tar")); err != nil {
			t.Error(err)
		}
	}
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
			wantReleased(t, h)
			wantEmpty(t, h, tmp)
		})
	}
}

// A failed import fails the build, and the CLI still releases the builder
// sandbox and removes the temporary folder.
func TestBuilderImportFails(t *testing.T) {
	tmp := tempDir(t)
	mh := newMappedHarness(t)
	buildSetup(t, mh.harness)
	setBuiltImage(t, mh.harness, `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`)
	mh.srv.SetFailImport(&api.Error{Code: "internal", Message: "the template store is full"})
	if code := mh.run("template", "build", "-t", "my-tools:1", "app"); code == 0 || !strings.Contains(mh.errs(), "the template store is full") {
		t.Errorf("exit %d, stderr %q", code, mh.errs())
	}
	wantReleased(t, mh.harness)
	wantEmpty(t, mh.harness, tmp)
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
			wantReleased(t, h)
			wantEmpty(t, h, tmp)
		})
	}
}

// A command that nohup started ignores the hangup, and signalContext does not
// change this.
func TestContextSignalsNohup(t *testing.T) {
	if sigHup == nil || sigHup == sigTerm {
		t.Skip("this system has no hangup signal")
	}
	a := newApp(Deps{})
	if !slices.Contains(a.cancelSignals(), sigHup) {
		t.Error("the hangup does not end a context")
	}
	signal.Ignore(sigHup)
	// Reset does not end an Ignore, but Notify does.
	defer func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, sigHup)
		signal.Stop(c)
	}()
	if got := a.cancelSignals(); slices.Contains(got, sigHup) {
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
		{name: "no flag", job: buildJob{noKeepFlag: true}, hint: func(n string) string { return daemonHint + n }, want: "Run the command again."},
		{name: "another command", job: buildJob{noKeepFlag: true, keepCmd: []string{"sandpit", "kit", "build", "--keep", "./a kit"}},
			hint: func(n string) string { return daemonHint + n },
			want: "Run the command again. To keep the builder sandbox and look for the cause, run: sandpit kit build --keep './a kit'"},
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
			job.base, job.tag = officialtemplates.BuilderImage(""), "my-tools:1"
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The wait ends when the client polls the operation of the import.
	go func() {
		for ctx.Err() == nil {
			h.srv.Lock()
			polls := slices.ContainsFunc(h.srv.Requests, func(r clienttest.Request) bool {
				return r.Method == "GET" && strings.HasPrefix(r.Path, "/v1/operations/")
			})
			h.srv.Unlock()
			if polls {
				cancel()
			}
			time.Sleep(time.Millisecond)
		}
	}()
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
	missing := "no such file"
	if runtime.GOOS == "windows" {
		missing = "cannot find the file"
	}
	if _, err := a.importImage(context.Background(), c, dir+"/nosuch.tar", "x:1"); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("missing: %v", err)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/templates/import")); n != 0 {
		t.Errorf("%d import requests", n)
	}
}
