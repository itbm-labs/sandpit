package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

func shareHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Templates = []api.Template{{Id: "aabbccddeeff", Ref: "docker.io/library/my-tools:1", Digest: "sha256:" + strings.Repeat("a", 64)}}
	h.srv.Unlock()
	return h
}

func TestTemplateExport(t *testing.T) {
	h := shareHarness(t)
	h.mustRun(0, "template", "export", "aabbccddeeff", "-o", "out.tar")
	file := filepath.Join(h.wd, "out.tar")
	if b, err := os.ReadFile(file); err != nil || string(b) != "archive of aabbccddeeff" {
		t.Errorf("archive %q, %v", b, err)
	}
	if !strings.HasPrefix(h.out(), "Exported aabbccddeeff to "+file+" (") {
		t.Errorf("stdout %q", h.out())
	}
	h.mustRun(0, "template", "export", "aabbccddeeff", "-o", "-")
	if h.out() != "archive of aabbccddeeff" {
		t.Errorf("stdout %q", h.out())
	}

	// An error leaves the old file, and no part of a new one.
	h.srv.Lock()
	h.srv.FailExport = &api.Error{Code: "conflict", Message: "the template my-tools:1 has secret material: /root/.npmrc"}
	h.srv.Unlock()
	if code := h.run("template", "export", "aabbccddeeff", "-o", "out.tar"); code == 0 || !strings.Contains(h.errs(), "secret material") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	if b, _ := os.ReadFile(file); string(b) != "archive of aabbccddeeff" {
		t.Errorf("the old archive changed: %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(h.wd, ".out.tar*")); len(m) != 0 {
		t.Errorf("temporary files stay: %q", m)
	}

	h.srv.Lock()
	h.srv.FailExport = nil
	h.srv.Unlock()
	h.term.isTerm = true
	for want, args := range map[string][]string{
		"-o FILE":                       {"aabbccddeeff"},
		"does not write an archive to":  {"aabbccddeeff", "-o", "-"},
		"not found":                     {"nothing:1", "-o", "x.tar"},
		"cannot write":                  {"aabbccddeeff", "-o", "no/such/folder/x.tar"},
		"is not a file":                 {"aabbccddeeff", "-o", "."},
		"one template reference or ID.": {},
	} {
		if code := h.run(append([]string{"template", "export"}, args...)...); code == 0 || !strings.Contains(h.errs(), strings.TrimSuffix(want, ".")) {
			t.Errorf("%q: exit %d, stderr %q, want %q", args, code, h.errs(), want)
		}
	}
}

func TestTemplateLoad(t *testing.T) {
	h := shareHarness(t)
	for name, tc := range map[string]struct {
		ents   []ent
		data   []byte
		args   []string
		format api.ImportTemplateParamsFormat
		want   string
	}{
		"Docker archive": {ents: []ent{{name: "index.json", body: "{}"}, {name: "manifest.json", body: `[{"Config":"c.json","RepoTags":["my-tools:1"],"Layers":[]}]`}},
			format: api.ImportTemplateParamsFormatDockerArchive},
		"OCI layout":     {data: kitLayoutTar(t), args: []string{"--tag", "x:1"}, format: api.ImportTemplateParamsFormatOciLayout},
		"no image":       {ents: []ent{{name: "readme", body: "x"}}, want: "the file has no image"},
		"no name":        {ents: []ent{{name: "manifest.json", body: `[{"Config":"c.json","Layers":[]}]`}}, want: "does not name the image"},
		"not an archive": {want: "not a tar archive"},
		"bad tag":        {ents: []ent{{name: "index.json"}}, args: []string{"--tag", "A B"}, want: "bad --tag"},
	} {
		data := []byte(strings.Repeat("text ", 300))
		switch {
		case tc.ents != nil:
			data = tarOf(t, tc.ents...)
		case tc.data != nil:
			data = tc.data
		}
		if err := os.WriteFile(filepath.Join(h.wd, "in.tar"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		before := len(h.srv.Imports())
		code := h.run(append([]string{"template", "load", "in.tar"}, tc.args...)...)
		imports := h.srv.Imports()[before:]
		if tc.want != "" {
			if code == 0 || !strings.Contains(h.errs(), tc.want) || len(imports) != 0 {
				t.Errorf("%s: exit %d, stderr %q, %d imports, want %q", name, code, h.errs(), len(imports), tc.want)
			}
			continue
		}
		if code != 0 || len(imports) != 1 || imports[0].Format != tc.format || !strings.HasPrefix(h.out(), "Loaded ") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, imports %+v", name, code, h.out(), h.errs(), imports)
		}
	}
}

func TestTemplatePush(t *testing.T) {
	h := shareHarness(t)
	h.mustRun(0, "template", "push", "aabbccddeeff", "ghcr.io/acme/my-tools:1")
	if want := []clienttest.Push{{Template: "aabbccddeeff", Destination: "ghcr.io/acme/my-tools:1"}}; !slices.Equal(h.srv.Pushes(), want) {
		t.Errorf("pushes %+v", h.srv.Pushes())
	}
	if !strings.HasPrefix(h.out(), "Pushed ghcr.io/acme/my-tools:1 (sha256:aaaa") {
		t.Errorf("stdout %q", h.out())
	}
	h.srv.Lock()
	h.srv.FailExport = &api.Error{Code: "forbidden", Message: "cannot push the template", Hint: ptr("docker login ghcr.io")}
	h.srv.Unlock()
	if code := h.run("template", "push", "aabbccddeeff", "ghcr.io/acme/my-tools:1"); code == 0 || !strings.Contains(h.errs(), "Hint: docker login ghcr.io") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}

	// Ctrl-C cancels the push on the daemon.
	h.srv.Lock()
	h.srv.FailExport = nil
	h.srv.OpPolls = 1 << 20
	h.srv.Unlock()
	code := make(chan int, 1)
	go func() { code <- h.run("template", "push", "aabbccddeeff", "ghcr.io/acme/my-tools:2") }()
	waitUntil(t, "the third push", func() bool { return len(h.srv.Pushes()) == 3 && strings.Contains(h.errs(), "Pushing ") })
	h.signal(os.Interrupt)
	if c := <-code; c == 0 {
		t.Error("a cancelled push: exit 0")
	}
	cancels := 0
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, r := range h.srv.Requests {
		if strings.HasPrefix(r.Path, "/v1/operations/") && r.Method == "DELETE" {
			cancels++
		}
	}
	if cancels != 1 {
		t.Errorf("%d cancel requests", cancels)
	}
}
