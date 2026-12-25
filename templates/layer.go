package officialtemplates

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
)

// The daemon makes the image of an official agent template on the host,
// with no Docker and no builder sandbox: it adds one layer with the files
// of the agent to the base image. A Layer tells the daemon what the layer
// has. It gives the same files, links and image config as the Dockerfile of
// the template. The versions, the checksums, the labels and the
// configuration files come from the Dockerfile and its folder, so that each
// value has one place.
//
// The Dockerfile stays the reference. CI builds it, runs its checks and
// compares the files of the image with the layer (TestDockerfileImage in
// internal/templates/agentlayer). "sandpit template build --official" with
// a build argument also uses it.

// Platform is the platform of a Layer.
type Platform struct {
	// Arch is the Go name of the architecture, "amd64" or "arm64".
	Arch string `json:"arch"`
	// AVX2 tells that the amd64 CPU has the AVX2 instructions. OpenCode has
	// one binary for a CPU with AVX2 and one for a CPU without it.
	AVX2 bool `json:"avx2,omitempty"`
}

// Platforms returns each platform that Layer supports.
func Platforms() []Platform {
	return []Platform{{Arch: "amd64"}, {Arch: "amd64", AVX2: true}, {Arch: "arm64"}}
}

// Format is the format of a Download.
type Format string

const (
	// FormatTarGzip is a gzip-compressed tar archive with one top folder,
	// for example the archive of an npm package. The names in the fields of
	// Download do not have the top folder.
	FormatTarGzip Format = "tar.gz"
	// FormatFlatTarGzip is a gzip-compressed tar archive with no top
	// folder. The names in the fields of Download are the names in the
	// archive.
	FormatFlatTarGzip Format = "flat.tar.gz"
	// FormatFile is one file with no archive.
	FormatFile Format = "file"
)

// Layer is the content of the layer that an official agent template adds
// to its base image, and the change of the image config. All paths in the
// image are absolute.
type Layer struct {
	// Downloads are the files of the vendor, in the order of the layer. A
	// later download never replaces a file of an earlier one.
	Downloads []Download `json:"downloads"`
	// Files are the configuration files of the template folder.
	Files []File `json:"files,omitempty"`
	// Links come after the files.
	Links []Link `json:"links,omitempty"`
	// Config is the change of the image config.
	Config Config `json:"config"`
}

// Download is one file of the vendor of an agent.
type Download struct {
	// Name names the download in messages, for example
	// "@openai/codex 0.172.0".
	Name string `json:"name"`
	// URL is the https URL of the file.
	URL string `json:"url"`
	// Hosts are the hosts, as host:port, that can send the file: the host
	// of URL and the hosts that it redirects to.
	Hosts []string `json:"hosts"`
	// Algorithm and Digest are the pinned checksum of the file: "sha256" or
	// "sha512", and the value in hex digits.
	Algorithm string `json:"algorithm"`
	Digest    string `json:"digest"`
	Format    Format `json:"format"`

	// Dir is the folder in the image that gets the files of an archive.
	// When Pick is set, Dir is empty.
	Dir string `json:"dir,omitempty"`
	// Skip are names in the archive that the layer leaves out.
	Skip []string `json:"skip,omitempty"`
	// Exec are names in the archive that get mode 0755: npm makes the
	// commands of a package executable.
	Exec []string `json:"exec,omitempty"`
	// Need are names in the archive that must exist and have content, for
	// example a licence file that the image must have.
	Need []string `json:"need,omitempty"`

	// Repeats tells that the archive can have a file two times with the
	// same content, and names with a "." element. Some packages of the npm
	// registry are so.
	Repeats bool `json:"repeats,omitempty"`

	// Pick selects single files of an archive, or gives the target of a
	// FormatFile download. Each picked file must exist.
	Pick []Pick `json:"pick,omitempty"`
}

// Pick puts one file of a download at a path in the image.
type Pick struct {
	// Name is the name in the archive. It is empty for FormatFile.
	Name   string `json:"name,omitempty"`
	Target string `json:"target"`
	Mode   int64  `json:"mode"`
}

// File is a file of the template folder.
type File struct {
	Path string `json:"path"`
	Mode int64  `json:"mode"`
	Data []byte `json:"data"`
}

// Link is a link in the image.
type Link struct {
	Path string `json:"path"`
	// Target is the target of the link: for a hard link an absolute path of
	// a file of the layer, for a symbolic link the text of the link.
	Target string `json:"target"`
	Hard   bool   `json:"hard,omitempty"`
}

// Config is the change of the image config: it replaces the user, the
// working folder and the shell of the base, and adds the labels.
type Config struct {
	User    string            `json:"user"`
	Workdir string            `json:"workdir"`
	Shell   []string          `json:"shell"`
	Labels  map[string]string `json:"labels"`
}

const (
	// globalDir is the folder of "npm install --global --prefix /usr/local".
	globalDir = "/usr/local/lib/node_modules"
	binDir    = "/usr/local/bin"
	libDir    = "/usr/local/lib"

	npmHost = "registry.npmjs.org:443"
)

// recipes give the downloads and the links of each template. The files and
// the config come from the Dockerfile.
var recipes = map[string]func(b *layerBuilder){
	"antigravity": func(b *layerBuilder) {
		file := map[string]string{"amd64": "linux-x64/cli_linux_x64", "arm64": "linux-arm/cli_linux_arm64"}[b.p.Arch]
		v, number := b.version("ANTIGRAVITY_CLI_VERSION"), b.number("ANTIGRAVITY_CLI_BUILD")
		// The command agy is a script of the template folder.
		b.file("sha512", "ANTIGRAVITY_CLI_SHA512_"+b.argArch(), Download{Name: "Antigravity CLI " + v,
			URL:    "https://storage.googleapis.com/antigravity-public/antigravity-cli/" + v + "-" + number + "/" + file + ".tar.gz",
			Format: FormatFlatTarGzip, Pick: []Pick{{Name: "antigravity", Target: libDir + "/antigravity/antigravity", Mode: 0o755}}})
	},
	"claude-code": func(b *layerBuilder) {
		v := b.version("CLAUDE_CODE_VERSION")
		pkg := "@anthropic-ai/claude-code"
		native := pkg + "-linux-" + b.npmArch()
		// The install script of the package links the native binary over
		// bin/claude.exe.
		b.npm(npmPackage{name: pkg, version: v, pin: "CLAUDE_CODE_INTEGRITY", skip: []string{"bin/claude.exe"}, need: []string{"LICENSE.md"}})
		b.npm(npmPackage{name: native, version: v, pin: "CLAUDE_CODE_INTEGRITY_" + b.argArch(), parent: pkg,
			exec: []string{"claude"}, need: []string{"claude", "LICENSE.md"}})
		b.hardLink(path.Join(globalDir, pkg, "bin/claude.exe"), path.Join(globalDir, pkg, "node_modules", native, "claude"))
		b.command("claude", pkg, "bin/claude.exe")
	},
	"codex": func(b *layerBuilder) {
		v := b.version("CODEX_VERSION")
		pkg := "@openai/codex"
		// The native package is a version of the package with a suffix. The
		// package names it with an alias.
		alias := pkg + "-linux-" + b.npmArch()
		b.npm(npmPackage{name: pkg, version: v, pin: "CODEX_INTEGRITY", exec: []string{"bin/codex.js"}, need: []string{"bin/codex.js"}})
		b.npm(npmPackage{name: pkg, version: v + "-linux-" + b.npmArch(), pin: "CODEX_INTEGRITY_" + b.argArch(), parent: pkg, folder: alias,
			need: []string{"package.json"}})
		b.command("codex", pkg, "bin/codex.js")
	},
	"copilot": func(b *layerBuilder) {
		v := b.version("COPILOT_VERSION")
		pkg := "@github/copilot"
		b.npm(npmPackage{name: pkg, version: v, pin: "COPILOT_INTEGRITY", exec: []string{"npm-loader.js"}, need: []string{"npm-loader.js", "LICENSE.md"}})
		b.npm(npmPackage{name: "detect-libc", versionArg: "COPILOT_DETECT_LIBC", pin: "COPILOT_DETECT_LIBC_INTEGRITY", parent: pkg})
		// The licence allows redistribution only with LICENSE.md.
		b.npm(npmPackage{name: pkg + "-linux-" + b.npmArch(), version: v, pin: "COPILOT_INTEGRITY_" + b.argArch(), parent: pkg,
			need: []string{"copilot", "LICENSE.md"}})
		// npm also makes the links of the commands of a dependency.
		b.symlink(path.Join(globalDir, pkg, "node_modules/.bin/copilot-linux-"+b.npmArch()), "../@github/copilot-linux-"+b.npmArch()+"/copilot")
		b.command("copilot", pkg, "npm-loader.js")
	},
	"cursor": func(b *layerBuilder) {
		v := b.version("CURSOR_CLI_VERSION")
		// The command cursor-agent is a script of the template folder. The
		// archive has its own Node.js, so its files stay in one folder.
		b.file("sha256", "CURSOR_CLI_SHA256_"+b.argArch(), Download{Name: "Cursor CLI " + v,
			URL:    "https://downloads.cursor.com/lab/" + v + "/linux/" + b.npmArch() + "/agent-cli-package.tar.gz",
			Format: FormatTarGzip, Dir: libDir + "/cursor-agent", Need: []string{"cursor-agent", "node"}})
	},
	"docker-agent": func(b *layerBuilder) {
		file := "docker-agent-linux-" + b.p.Arch
		v := b.version("DOCKER_AGENT_VERSION")
		b.sha256("Docker Agent "+v, "https://github.com/docker/docker-agent/releases/download/"+v+"/"+file, "DOCKER_AGENT_SHA256_"+b.argArch(),
			FormatFile, Pick{Target: binDir + "/docker-agent", Mode: 0o755})
	},
	"droid": func(b *layerBuilder) {
		b.npmProgram("@factory/cli-linux-"+b.npmArch(), "DROID", "droid")
	},
	"gemini": func(b *layerBuilder) {
		pkg := "@google/gemini-cli"
		pty := "@lydell/node-pty"
		b.npm(npmPackage{name: pkg, version: b.version("GEMINI_CLI_VERSION"), pin: "GEMINI_CLI_INTEGRITY", exec: []string{"bundle/gemini.js"}, need: []string{"bundle/gemini.js", "LICENSE"}})
		// The native modules are optional dependencies. Gemini CLI also
		// lists node-pty, which it uses only when @lydell/node-pty is not
		// there and which needs a compiler, so the layer does not have it.
		// @github/keytar needs node-addon-api only to compile the module.
		b.npm(npmPackage{name: "@github/keytar", versionArg: "GEMINI_KEYTAR", pin: "GEMINI_KEYTAR_INTEGRITY", parent: pkg, without: []string{"node-addon-api"}})
		b.npm(npmPackage{name: pty, versionArg: "GEMINI_NODE_PTY", pin: "GEMINI_NODE_PTY_INTEGRITY", parent: pkg})
		b.npm(npmPackage{name: pty + "-linux-" + b.npmArch(), versionArg: "GEMINI_NODE_PTY", pin: "GEMINI_NODE_PTY_INTEGRITY_" + b.argArch(), parent: pkg,
			need: []string{"pty.node"}})
		b.command("gemini", pkg, "bundle/gemini.js")
	},
	"goose": func(b *layerBuilder) {
		b.npmProgram("@aaif/goose-binary-linux-"+b.npmArch(), "GOOSE", "goose")
	},
	"grok": func(b *layerBuilder) {
		arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[b.p.Arch]
		v := b.version("GROK_VERSION")
		b.sha256("Grok Build "+v, "https://x.ai/cli/unified/agent-host-"+v+"-linux-"+arch, "GROK_SHA256_"+b.argArch(),
			FormatFile, Pick{Target: binDir + "/grok", Mode: 0o755})
	},
	"kiro": func(b *layerBuilder) {
		arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[b.p.Arch]
		v := b.version("KIRO_CLI_VERSION")
		doc := "/usr/local/share/doc/kiro-cli"
		b.sha256("Kiro CLI "+v, "https://prod.download.cli.kiro.dev/stable/"+v+"/kirocli-"+arch+"-linux.tar.gz", "KIRO_CLI_SHA256_"+b.argArch(),
			FormatTarGzip,
			Pick{Name: "bin/kiro-cli", Target: binDir + "/kiro-cli", Mode: 0o755},
			Pick{Name: "BUILD-INFO", Target: doc + "/BUILD-INFO", Mode: 0o644},
			Pick{Name: "README", Target: doc + "/README", Mode: 0o644})
	},
	"opencode": func(b *layerBuilder) {
		v := b.version("OPENCODE_VERSION")
		pkg := "opencode-ai"
		native, pin := "opencode-linux-"+b.npmArch(), "OPENCODE_INTEGRITY_"+b.argArch()
		if b.p.Arch == "amd64" && !b.p.AVX2 {
			native, pin = native+"-baseline", pin+"_BASELINE"
		}
		// The install script links the binary of the native package for the
		// CPU over bin/opencode.exe. The image has only this copy.
		b.npm(npmPackage{name: pkg, version: v, pin: "OPENCODE_INTEGRITY", skip: []string{"bin/opencode.exe"}, need: []string{"LICENSE"}})
		b.npm(npmPackage{name: native, version: v, pin: pin, parent: pkg,
			pick: []Pick{{Name: "bin/opencode", Target: path.Join(globalDir, pkg, "bin/opencode.exe"), Mode: 0o755}}})
		b.command("opencode", pkg, "bin/opencode.exe")
	},
	"pi": func(b *layerBuilder) {
		pkg, dir := "@earendil-works/pi-coding-agent", libDir+"/pi"
		bin := b.npmLock(pkg, "PI_VERSION", "PI_INTEGRITY", dir)
		b.symlink(binDir+"/pi", path.Join("../lib/pi", lockModules, pkg, bin["pi"]))
	},
}

// Layer returns the layer of the template for the platform p.
func (t Template) Layer(p Platform) (*Layer, error) {
	fl, err := t.Files()
	if err != nil {
		return nil, err
	}
	l, err := makeLayer(t, p, fl)
	if err != nil {
		return nil, fmt.Errorf("the %s template for %s: %w", t.Name, p.Arch, err)
	}
	return l, nil
}

// makeLayer makes the layer of t from the build inputs fl.
func makeLayer(t Template, p Platform, fl map[string][]byte) (*Layer, error) {
	b, err := t.build(p, fl)
	if err != nil {
		return nil, err
	}
	for _, pin := range b.pins {
		if pin.err != nil {
			return nil, fmt.Errorf("ARG %s: %w", pin.Arg, pin.err)
		}
	}
	for _, c := range b.df.files {
		data, ok := fl[path.Join(path.Dir(t.Dockerfile()), c.source)]
		if !ok {
			return nil, fmt.Errorf("the Dockerfile copies %s, which does not exist", c.source)
		}
		b.l.Files = append(b.l.Files, File{Path: c.target, Mode: c.mode, Data: data})
	}
	b.l.Config = Config{User: b.df.user, Workdir: b.df.workdir, Shell: b.df.shell, Labels: b.df.labels}
	return &b.l, nil
}

// build runs the recipe of t with the build arguments of the Dockerfile and
// of With. It does not check the values of the pins.
func (t Template) build(p Platform, fl map[string][]byte) (*layerBuilder, error) {
	if p.Arch != "amd64" && p.Arch != "arm64" {
		return nil, fmt.Errorf("the architecture %q has no agent packages", p.Arch)
	}
	recipe := recipes[t.Name]
	if recipe == nil {
		return nil, errors.New("no recipe")
	}
	df, err := parseDockerfile(string(fl[t.Dockerfile()]), t.args)
	if err != nil {
		return nil, fmt.Errorf("read the Dockerfile: %w", err)
	}
	b := &layerBuilder{p: p, df: df, hosts: t.Hosts, files: map[string][]byte{}}
	for name, data := range fl {
		if path.Dir(name) == path.Dir(t.Dockerfile()) {
			b.files[path.Base(name)] = data
		}
	}
	recipe(b)
	if b.versionArg == "" {
		b.fail("the recipe has no version")
	}
	if b.err != nil {
		return nil, b.err
	}
	return b, nil
}

// layerBuilder collects the parts of a Layer. It keeps the first error.
type layerBuilder struct {
	p     Platform
	df    *dockerfile
	hosts []string
	// files are the files of the template folder.
	files map[string][]byte
	l     Layer
	pins  []Pin
	// versionArg is the build argument with the version of the agent.
	versionArg string
	// numberArgs are other build arguments that belong to the version, and
	// that are a number.
	numberArgs []string
	err        error
}

func (b *layerBuilder) fail(format string, args ...any) {
	if b.err == nil {
		b.err = fmt.Errorf(format, args...)
	}
}

// arg returns the value of a build argument of the Dockerfile.
func (b *layerBuilder) arg(name string) string {
	v, ok := b.df.args[name]
	if !ok {
		b.fail("the Dockerfile has no ARG %s", name)
	}
	return v
}

// version returns the value of the build argument name, which is the
// version of the agent.
func (b *layerBuilder) version(name string) string {
	b.versionArg = name
	return b.arg(name)
}

// number returns the value of the build argument name, a number that
// belongs to the version of the agent.
func (b *layerBuilder) number(name string) string {
	b.numberArgs = append(b.numberArgs, name)
	return b.arg(name)
}

// npmArch is the architecture in the names of the npm packages.
func (b *layerBuilder) npmArch() string {
	if b.p.Arch == "amd64" {
		return "x64"
	}
	return b.p.Arch
}

// argArch is the architecture in the names of the build arguments.
func (b *layerBuilder) argArch() string { return strings.ToUpper(b.p.Arch) }

// npmPackage is a package of the npm registry.
type npmPackage struct {
	name, version string
	// versionArg is the build argument with the version of a package that
	// has its own versions. It is empty for a package whose version comes
	// from the version of the agent.
	versionArg string
	// pin is the build argument with the integrity value.
	pin string
	// parent is the package that has this one as a dependency. npm puts the
	// dependencies of a global package into its own node_modules folder.
	parent string
	// folder is the name of the package folder when it is not name.
	folder string
	// without are the dependencies of the package that the layer does not
	// have, because the package does not use them at run time.
	without []string

	skip, exec, need []string
	pick             []Pick
}

func (b *layerBuilder) npm(n npmPackage) {
	if n.versionArg != "" {
		n.version = b.arg(n.versionArg)
	}
	pin := Pin{Arg: n.pin, Value: b.arg(n.pin), URL: NPMTarball(n.name, n.version), Package: n.name, Version: n.version, VersionArg: n.versionArg, Without: n.without}
	digest, err := decodeIntegrity(pin.Value)
	pin.err = err
	folder := n.folder
	if folder == "" {
		folder = n.name
	}
	dir := path.Join(globalDir, folder)
	if n.parent != "" {
		dir = path.Join(globalDir, n.parent, "node_modules", folder)
		pin.Parent, pin.Dependency = n.parent, folder
	}
	b.pins = append(b.pins, pin)
	if len(n.pick) > 0 {
		dir = ""
	}
	b.add(Download{
		Name: n.name + " " + n.version, URL: pin.URL,
		Hosts:     []string{npmHost},
		Algorithm: "sha512", Digest: digest, Format: FormatTarGzip,
		Dir: dir, Skip: n.skip, Exec: n.exec, Need: n.need, Pick: n.pick,
	})
}

// npmProgram adds the program bin/NAME of the package pkg, which has the
// program for one architecture. The command NAME is a script of the template
// folder. The names of the build arguments start with arg.
func (b *layerBuilder) npmProgram(pkg, arg, name string) {
	b.npm(npmPackage{name: pkg, version: b.version(arg + "_VERSION"), pin: arg + "_INTEGRITY_" + b.argArch(),
		pick: []Pick{{Name: "bin/" + name, Target: path.Join(libDir, name, name), Mode: 0o755}}})
}

// sha256 adds a download with a SHA-256 value in the build argument pin.
func (b *layerBuilder) sha256(name, url, pin string, f Format, pick ...Pick) {
	b.file("sha256", pin, Download{Name: name, URL: url, Format: f, Pick: pick})
}

// file adds a download that is not in the npm registry. The build argument
// pin has the checksum of the file, in hex digits.
func (b *layerBuilder) file(algorithm, pin string, d Download) {
	d.Hosts, d.Algorithm, d.Digest = b.hosts, algorithm, b.arg(pin)
	bp := Pin{Arg: pin, Value: d.Digest, URL: d.URL, Algorithm: algorithm}
	size := map[string]int{"sha256": 32, "sha512": 64}[algorithm]
	if raw, err := hex.DecodeString(d.Digest); err != nil || len(raw) != size || d.Digest != strings.ToLower(d.Digest) {
		bp.err = fmt.Errorf("not a %s value", algorithm)
	}
	b.pins = append(b.pins, bp)
	b.add(d)
}

func (b *layerBuilder) add(d Download) {
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "https" || !slices.Contains(d.Hosts, u.Host+":443") {
		b.fail("the URL %s is not an https URL of the hosts %q", d.URL, d.Hosts)
	}
	for _, h := range d.Hosts {
		if !slices.Contains(b.hosts, h) {
			b.fail("the host %s is not in the table of the templates", h)
		}
	}
	d.Hosts = slices.Clone(d.Hosts)
	b.l.Downloads = append(b.l.Downloads, d)
}

func (b *layerBuilder) hardLink(p, target string) {
	b.l.Links = append(b.l.Links, Link{Path: p, Target: target, Hard: true})
}

// symlink adds a symbolic link.
func (b *layerBuilder) symlink(p, target string) {
	b.l.Links = append(b.l.Links, Link{Path: p, Target: target})
}

// command adds the link of a command of an npm package, as npm makes it.
func (b *layerBuilder) command(name, pkg, file string) {
	b.symlink(path.Join(binDir, name), path.Join("../lib/node_modules", pkg, file))
}

// NPMTarball returns the URL of the archive of an npm package. The name of
// the archive does not have the scope of the package.
func NPMTarball(name, version string) string {
	return "https://registry.npmjs.org/" + name + "/-/" + path.Base(name) + "-" + version + ".tgz"
}

// decodeIntegrity returns the hex digits of an npm integrity value,
// "sha512-" and the base64 form of the SHA-512 digest.
func decodeIntegrity(s string) (string, error) {
	enc, ok := strings.CutPrefix(s, "sha512-")
	raw, err := base64.StdEncoding.Strict().DecodeString(enc)
	if !ok || err != nil || len(raw) != 64 {
		return "", fmt.Errorf("%q is not a sha512 integrity value", s)
	}
	return hex.EncodeToString(raw), nil
}
