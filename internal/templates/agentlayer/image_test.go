package agentlayer

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"golang.org/x/sys/cpu"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// node is a file, a folder or a link in a layer.
type node struct {
	typ      byte
	mode     int64
	uid, gid int
	link     string
	sum      string
}

func (n node) String() string {
	return fmt.Sprintf("type %c, mode %04o, owner %d:%d, link %q, SHA-256 %.12s", n.typ, n.mode, n.uid, n.gid, n.link, n.sum)
}

// readNodes adds the entries of the layer r to nodes. A hard link gets the
// content of its target, because the two builds can have the name and the
// link the other way round.
func readNodes(nodes map[string]node, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(path.Clean("/"+h.Name), "/")
		dir, base := path.Split(name)
		if base == ".wh..wh..opq" {
			for n := range nodes {
				if strings.HasPrefix(n, dir) {
					delete(nodes, n)
				}
			}
			continue
		}
		if gone, ok := strings.CutPrefix(base, ".wh."); ok {
			for n := range nodes {
				if n == dir+gone || strings.HasPrefix(n, dir+gone+"/") {
					delete(nodes, n)
				}
			}
			continue
		}
		n := node{typ: h.Typeflag, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid}
		switch h.Typeflag {
		case tar.TypeReg:
			sum := sha256.New()
			if _, err := io.Copy(sum, tr); err != nil {
				return err
			}
			n.sum = hex.EncodeToString(sum.Sum(nil))
		case tar.TypeLink:
			t, ok := nodes[strings.TrimPrefix(path.Clean("/"+h.Linkname), "/")]
			if !ok {
				return fmt.Errorf("the target of the link %s is not in the layer", name)
			}
			n = t
		case tar.TypeSymlink:
			n.link, n.mode = h.Linkname, 0
		}
		nodes[name] = n
	}
}

// geminiModules is the folder with the dependencies of Gemini CLI.
const geminiModules = "usr/local/lib/node_modules/@google/gemini-cli/node_modules/"

// leftovers are the folders that a build with a Dockerfile makes in the
// image, and that the layer does not have because no agent uses them. The
// key "" is for all the templates.
var leftovers = map[string][]string{
	// The logs of npm, and the files of the version checks.
	"": {"root/", "tmp/"},
	"gemini": {
		// The headers that keytar needs only for a build from its source.
		geminiModules + "node-addon-api/",
		// A copy of prebuilds/linux-*/keytar.node, which keytar also finds.
		geminiModules + "@github/keytar/build/",
		// Gemini CLI uses @lydell/node-pty. npm keeps node-pty only when a
		// compiler is there.
		geminiModules + "node-pty/",
		// The files that Python writes for the node-gyp of npm, when npm
		// compiles node-pty.
		"usr/local/lib/node_modules/npm/",
	},
}

// emptyFolders are the places where the download of an agent has folders
// with no file. The layer does not have these folders.
var emptyFolders = map[string]string{
	"cursor":   "usr/local/lib/cursor-agent/",
	"opencode": "usr/local/lib/node_modules/opencode-ai/",
}

// TestDockerfileImage compares the layer of each official template with the
// image that Docker builds from its Dockerfile: the files, their modes and
// owners, and the config. The daemon makes the layer without the
// Dockerfile, so the two must stay the same.
//
// SANDPIT_AGENT_IMAGES names the images, as NAME=FILE with commas between
// them. FILE is a Docker archive of the target NAME of
// templates/docker-bake.hcl, for this computer. The test downloads the
// files of the agents.
func TestDockerfileImage(t *testing.T) {
	list := os.Getenv("SANDPIT_AGENT_IMAGES")
	if list == "" {
		t.Skip("SANDPIT_AGENT_IMAGES names no image")
	}
	for _, s := range strings.Split(list, ",") {
		name, file, ok := strings.Cut(s, "=")
		tp, known := officialtemplates.Lookup(name)
		if !ok || !known {
			t.Fatalf("SANDPIT_AGENT_IMAGES: %q is not NAME=FILE of an official template", s)
		}
		t.Run(name, func(t *testing.T) {
			img, err := tarball.ImageFromPath(file, nil)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := img.ConfigFile()
			if err != nil {
				t.Fatal(err)
			}
			l, err := tp.Layer(officialtemplates.Platform{Arch: cfg.Architecture, AVX2: cpu.X86.HasAVX2})
			if err != nil {
				t.Fatal(err)
			}
			compareConfig(t, cfg, l)
			want, err := agentNodes(img, cfg, tp)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]node{}
			pr, pw := io.Pipe()
			go func() { pw.CloseWithError(New(nil).Write(context.Background(), l, pw, nil)) }()
			if err := readNodes(got, pr); err != nil {
				t.Fatal(err)
			}
			dropEmptyFolders(want, emptyFolders[name])
			compareNodes(t, got, want, append(leftovers[""], leftovers[name]...))
		})
	}
}

var argLine = regexp.MustCompile(`(?m)^ARG [A-Za-z0-9_]+`)

// agentNodes returns the files of the layers that the Dockerfile of tp adds
// to its base image. The history of the image tells where they start: the
// first build argument of the Dockerfile is the first line after the base.
// The base can have the same argument, so the last such line counts.
func agentNodes(img v1.Image, cfg *v1.ConfigFile, tp officialtemplates.Template) (map[string]node, error) {
	fl, err := tp.Files()
	if err != nil {
		return nil, err
	}
	_, text, _ := strings.Cut(string(fl[tp.Dockerfile()]), "\nFROM ")
	line := argLine.FindString(text)
	if line == "" {
		return nil, errors.New("the Dockerfile has no ARG after FROM")
	}
	first, n, layers := -1, 0, 0
	for i, h := range cfg.History {
		if arg, _, _ := strings.Cut(h.CreatedBy, "="); arg == line {
			first, n = i, layers
		}
		if !h.EmptyLayer {
			layers++
		}
	}
	if first < 0 {
		return nil, fmt.Errorf("the history of the image has no line %s", line)
	}
	for _, h := range cfg.History[first:] {
		// The daemon does not change these parts of the config.
		for _, op := range []string{"ENV ", "ENTRYPOINT ", "CMD ", "EXPOSE ", "VOLUME ", "STOPSIGNAL "} {
			if strings.HasPrefix(h.CreatedBy, op) {
				return nil, fmt.Errorf("the Dockerfile has the line %q, which the layer does not know", h.CreatedBy)
			}
		}
	}
	all, err := img.Layers()
	if err != nil {
		return nil, err
	}
	nodes := map[string]node{}
	for _, l := range all[n:] {
		r, err := l.Uncompressed()
		if err != nil {
			return nil, err
		}
		err = readNodes(nodes, r)
		r.Close()
		if err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

func compareConfig(t *testing.T, cfg *v1.ConfigFile, l *officialtemplates.Layer) {
	t.Helper()
	c := cfg.Config
	if c.User != l.Config.User || c.WorkingDir != l.Config.Workdir || !slices.Equal(c.Shell, l.Config.Shell) {
		t.Errorf("the image has the user %q, the folder %q and the shell %q; the layer has %q, %q and %q",
			c.User, c.WorkingDir, c.Shell, l.Config.User, l.Config.Workdir, l.Config.Shell)
	}
	for k, v := range l.Config.Labels {
		if c.Labels[k] != v {
			t.Errorf("label %s: the image has %q, the layer %q", k, c.Labels[k], v)
		}
	}
}

// dropEmptyFolders removes the folders below prefix that have no file in
// them.
func dropEmptyFolders(nodes map[string]node, prefix string) {
	if prefix == "" {
		return
	}
	used := map[string]bool{}
	for n, v := range nodes {
		for d := path.Dir(n); v.typ != tar.TypeDir && d != "."; d = path.Dir(d) {
			used[d] = true
		}
	}
	for n, v := range nodes {
		if v.typ == tar.TypeDir && !used[n] && strings.HasPrefix(n, prefix) {
			delete(nodes, n)
		}
	}
}

// compareNodes reports each difference between the layer got and the files
// want of the image. ignore are prefixes of files that only the image has.
func compareNodes(t *testing.T, got, want map[string]node, ignore []string) {
	t.Helper()
	names := map[string]bool{}
	for n := range got {
		names[n] = true
	}
	for n := range want {
		names[n] = true
	}
	bad := 0
	for _, n := range slices.Sorted(maps.Keys(names)) {
		g, inLayer := got[n]
		w, inImage := want[n]
		switch {
		case inLayer && inImage && g == w:
			continue
		case !inLayer && (baseDirs[n] || slices.ContainsFunc(ignore, func(p string) bool { return strings.HasPrefix(n+"/", p) })):
			continue
		case !inLayer:
			t.Errorf("%s is only in the image: %s", n, w)
		case !inImage:
			t.Errorf("%s is only in the layer: %s", n, g)
		default:
			t.Errorf("%s:\n  image: %s\n  layer: %s", n, w, g)
		}
		if bad++; bad == 40 {
			t.Fatal("there are more differences")
		}
	}
	if len(got) == 0 {
		t.Error("the layer is empty")
	}
}

func TestDropEmptyFolders(t *testing.T) {
	dir, file := node{typ: tar.TypeDir}, node{typ: tar.TypeReg}
	nodes := map[string]node{"a": dir, "a/b": dir, "a/b/f": file, "a/c": dir, "a/c/d": dir, "x": dir, "x/e": dir}
	dropEmptyFolders(nodes, "a/")
	if got := slices.Sorted(maps.Keys(nodes)); !slices.Equal(got, []string{"a", "a/b", "a/b/f", "x", "x/e"}) {
		t.Errorf("the folders are %q", got)
	}
}
