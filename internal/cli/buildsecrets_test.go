package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

const testBuildSecret = "npm_abcdefghijklmnop0123"

// A build gets its secrets from the memory of the builder sandbox. The
// output does not show the values.
func TestTemplateBuildSecrets(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	h.env["TOKEN"] = testBuildSecret
	if err := os.WriteFile(filepath.Join(h.wd, "npmrc"), []byte("registry=https://registry.example.com/\n_authToken=file-secret-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.srv.Lock()
	exec := h.srv.ExecFunc
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if x.Cmd[0] == "sh" {
			fmt.Fprint(x.Stdout, "#8 0.1 token is npm_abcdefg")
			fmt.Fprint(x.Stdout, "hijklmnop0123 end\n#8 0.2 _authToken=file-secret-0123456789\n")
		}
		return exec(x)
	}
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "--secret", "id=token,env=TOKEN", "--secret", "id=npm,src=npmrc", "app")

	args := buildArgsOf(t, b)
	if len(args) != 4 || args[0] != "--secret" || !strings.HasPrefix(args[1], "id=token,src=/dev/shm/sandpit-secrets-") || !strings.HasPrefix(args[3], "id=npm,src=/dev/shm/sandpit-secrets-") {
		t.Fatalf("arguments %q", args)
	}
	dir := strings.TrimSuffix(strings.TrimPrefix(args[1], "id=token,src="), "/token")
	var first, last []string
	for _, c := range b.commands() {
		if slices.Contains(c, dir) {
			if first == nil {
				first = c[2:]
			}
			last = c[2:]
		}
		if s := strings.Join(c, " "); strings.Contains(s, testBuildSecret) || strings.Contains(s, "file-secret") {
			t.Errorf("a command has a secret value: %q", c)
		}
	}
	if strings.Join(first, " ") != "mkdir -m 700 "+dir || strings.Join(last, " ") != "rm -rf "+dir {
		t.Errorf("first command %q, last command %q", first, last)
	}
	h.srv.Lock()
	puts := slices.Clone(h.srv.Puts)
	h.srv.Unlock()
	if p := puts[len(puts)-1]; p.Path != dir || !slices.Contains(tarNames(t, p.Tar), "token="+testBuildSecret) {
		t.Errorf("the secrets are not in %s: %+v", dir, puts)
	}
	if strings.Contains(h.errs()+h.out(), testBuildSecret) || strings.Contains(h.errs()+h.out(), "file-secret") {
		t.Errorf("the output shows a secret: %q", h.errs())
	}
	if !strings.Contains(h.errs(), "#8 0.1 token is [secret] end\n#8 0.2 [secret]\n") {
		t.Errorf("stderr %q", h.errs())
	}
}

// layerTar returns a layer with the files.
func layerTar(t *testing.T, files map[string]string) string {
	t.Helper()
	var ents []ent
	for n, b := range files {
		ents = append(ents, ent{name: n, body: b})
	}
	return string(tarOf(t, ents...))
}

// The CLI does not import an image that has the value of a build secret.
func TestTemplateBuildSecretInImage(t *testing.T) {
	const manifest = `[{"Config":"c.json","RepoTags":["sandpit-build:latest"],"Layers":["l.tar"]}]`
	for name, tc := range map[string]struct {
		config, file string
		want         string
	}{
		"layer":  {`{}`, "x " + testBuildSecret + " y", "token in /app/.npmrc"},
		"config": {`{"config":{"Env":["TOKEN=` + testBuildSecret + `"]}}`, "", "token in the image config"},
		"none":   {`{}`, "registry=https://registry.example.com/", ""},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := tempDir(t)
			h := newHarness(t)
			buildSetup(t, h)
			h.env["TOKEN"] = testBuildSecret + "\n"
			archive := tarOf(t, ent{name: "manifest.json", body: manifest}, ent{name: "c.json", body: tc.config},
				ent{name: "l.tar", body: layerTar(t, map[string]string{"app/.npmrc": tc.file})})
			h.srv.Lock()
			h.srv.Files["*:/tmp/image.tar"] = tarOf(t, ent{name: "image.tar", body: string(archive)})
			h.srv.Unlock()
			code := h.run("template", "build", "--secret", "id=token,env=TOKEN", "app")
			imports := len(h.srv.Imports())
			if tc.want == "" {
				if code != 0 || imports != 1 {
					t.Errorf("exit %d, %d imports, stderr %q", code, imports, h.errs())
				}
				return
			}
			if code != exitSandpit || imports != 0 || !strings.Contains(h.errs(), tc.want) || strings.Contains(h.errs(), testBuildSecret) {
				t.Errorf("exit %d, %d imports, stderr %q, want %q", code, imports, h.errs(), tc.want)
			}
			// The disk of the builder has the value too, so the builder goes.
			h.srv.Lock()
			left := len(h.srv.Sandboxes)
			h.srv.Unlock()
			if left != 0 || len(h.srv.BuilderReleases()) != 1 {
				t.Errorf("%d sandboxes stay, releases %+v", left, h.srv.BuilderReleases())
			}
			wantEmpty(t, h, tmp)
		})
	}
}

// A step can write a secret to a layer of the build cache. So a build with
// --secret, also one that fails, leaves no builder for the next build, and
// does not use the kept one.
func TestTemplateBuildSecretNoCache(t *testing.T) {
	h := newHarness(t)
	buildSetup(t, h)
	h.env["TOKEN"] = testBuildSecret
	h.mustRun(0, "template", "build", "app")
	h.srv.Lock()
	exec := h.srv.ExecFunc
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if x.Cmd[0] == "sh" {
			return 1
		}
		return exec(x)
	}
	h.srv.Unlock()
	h.mustRun(exitSandpit, "template", "build", "--secret", "id=token,env=TOKEN", "app")
	h.srv.Lock()
	h.srv.ExecFunc = exec
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "app")
	rel := h.srv.BuilderReleases()
	if len(rel) != 3 || rel[1] == rel[0] || rel[2] != rel[0] {
		t.Errorf("releases %+v, want the kept builder, a temporary one and the kept one", rel)
	}
	var create api.SandboxCreate
	if err := json.Unmarshal(h.srv.RequestsTo("POST", "/v1/sandboxes")[1].Body, &create); err != nil {
		t.Fatal(err)
	}
	if create.Builder == nil || create.Builder.Cache != nil {
		t.Errorf("the build with a secret asks for the cache: %+v", create.Builder)
	}
}

// A blob that the CLI cannot read stops the import: it can have the value.
func TestCheckImageSecretsBadArchive(t *testing.T) {
	a := &app{errOut: &bytes.Buffer{}}
	secrets := buildSecrets{{id: "x", value: []byte(testBuildSecret)}}
	file := filepath.Join(t.TempDir(), "image.tar")
	for name, ents := range map[string][]ent{
		"not a layer": {{name: "l.tar", body: strings.Repeat("no tar", 200)}},
		"not JSON":    {{name: "c.json", body: "{"}},
	} {
		if err := os.WriteFile(file, tarOf(t, ents...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := a.checkImageSecrets(context.Background(), file, secrets); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// The file VERSION of an earlier Docker, and a link, are not blobs.
	if err := os.WriteFile(file, tarOf(t, ent{name: "abc/VERSION", body: "1.0"}, ent{name: "abc/layer.tar", typ: tar.TypeSymlink, link: "../d/layer.tar"}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.checkImageSecrets(context.Background(), file, secrets); err != nil {
		t.Error(err)
	}
}

func TestParseBuildSecretsDefaults(t *testing.T) {
	h := newHarness(t)
	h.env["FROM_ENV"] = "env value"
	h.env["OTHER"] = "other value"
	if err := os.WriteFile(filepath.Join(h.wd, "FROM_FILE"), []byte("file value"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newApp(h.deps())
	got, err := a.parseBuildSecrets(a.templateBuildCmd(), []string{"id=FROM_ENV", "id=FROM_FILE", "id=x,type=env,src=OTHER", "type=file,id=y,source=FROM_FILE"})
	if err != nil {
		t.Fatal(err)
	}
	var vals []string
	for _, s := range got {
		vals = append(vals, s.id+"="+string(s.value))
	}
	if want := "FROM_ENV=env value|FROM_FILE=file value|x=other value|y=file value"; strings.Join(vals, "|") != want {
		t.Errorf("secrets %q, want %q", vals, want)
	}
	h.env["BIG"] = strings.Repeat("x", maxBuildSecret+1)
	if _, err := a.parseBuildSecrets(a.templateBuildCmd(), []string{"id=BIG"}); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a big secret: %v", err)
	}
}

// maskAll writes data to a maskWriter in the parts that end at cuts.
func maskAll(t testing.TB, s buildSecrets, data []byte, cuts ...int) string {
	t.Helper()
	var out bytes.Buffer
	m := s.mask(&out)
	last := 0
	for _, c := range append(cuts, len(data)) {
		if n, err := m.Write(data[last:c]); err != nil || n != c-last {
			t.Fatalf("Write: %d, %v", n, err)
		}
		last = c
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestMaskWriter(t *testing.T) {
	s := buildSecrets{{id: "a", value: []byte("abcabd\n")}, {id: "b", value: []byte("abcabdXYZ")}, {id: "short", value: []byte("abc")}, {id: "c", value: []byte("first line of the key\nsecond line of the key\n")}}
	for in, want := range map[string]string{
		"":                          "",
		"nothing":                   "nothing",
		"abcabcabd":                 "abc[secret]",
		"abcabdXYZabcabdXY":         "[secret][secret]XY",
		"abca":                      "abca",
		"#1 first line of the key":  "#1 [secret]",
		"first line of the key\nse": "[secret]\nse",
		"first line of the key\nsecond line of the key\n": "[secret]\n",
	} {
		for c := 0; c <= len(in); c++ {
			if got := maskAll(t, s, []byte(in), c); got != want {
				t.Errorf("%q cut at %d: %q, want %q", in, c, got, want)
			}
		}
	}
	// The writer holds back nothing that cannot be a value, so the user
	// sees the progress of the build.
	var out bytes.Buffer
	m := s.mask(&out)
	fmt.Fprint(m, "step 1 ab")
	if out.String() != "step 1 " {
		t.Errorf("output %q before the end", out.String())
	}
}

// FuzzMaskWriter checks that the output has no value, for each split of the
// data, and that other data does not change.
func FuzzMaskWriter(f *testing.F) {
	f.Add([]byte("the token is abab-secret here"), []byte("abab-secret"), uint64(1))
	f.Add([]byte("aaaaaaaab"), []byte("aaaab"), uint64(2))
	f.Fuzz(func(t *testing.T, data, value []byte, seed uint64) {
		v := bytes.TrimSpace(value)
		if len(v) < minMaskSecret || bytes.Contains([]byte(secretMask), v) || bytes.ContainsAny(v, "[]") {
			return
		}
		s := buildSecrets{{id: "x", value: value}}
		r := rand.New(rand.NewPCG(seed, 0))
		var cuts []int
		for i := 0; i < len(data); i += 1 + r.IntN(8) {
			cuts = append(cuts, i)
		}
		got := maskAll(t, s, data, cuts...)
		if strings.Contains(got, string(v)) {
			t.Fatalf("the output %q has the value %q", got, v)
		}
		if !bytes.Contains(data, v) && !bytes.ContainsAny(v, "\r\n") && got != string(data) {
			t.Fatalf("the output %q is not the data %q", got, data)
		}
	})
}
