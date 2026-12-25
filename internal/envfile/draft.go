package envfile

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/devcontainer"
)

// Schema is the JSON schema of the file, for editors.
//
//go:embed sandpit.schema.json
var Schema []byte

// SchemaURL is the address of Schema.
const SchemaURL = "https://raw.githubusercontent.com/itbm-labs/sandpit/main/internal/envfile/sandpit.schema.json"

// Found is what Draft found in a project.
type Found struct {
	// Tools are the languages and the package managers, for example
	// "Node.js (pnpm)".
	Tools []string
	// Services are the services of a compose file.
	Services []string
	// Devcontainer is the path of a devcontainer.json file, relative to the
	// project, or "".
	Devcontainer string

	hosts []string
	// full are the languages that only the base template full has.
	full    []string
	setup   []string
	shadows []string
	ports   []int
	compose string
}

// maxProjectFile is the largest file that Draft reads.
const maxProjectFile = 1 << 20

// projectFile reads a small regular file of the project. An agent can write
// in the project, so a pipe or a large file counts as no file.
func projectFile(dir, name string) []byte {
	p := filepath.Join(dir, name)
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxProjectFile+1))
	if err != nil || len(b) > maxProjectFile {
		return nil
	}
	return b
}

// firstFile returns the first of names that is a file in dir, or "".
func firstFile(dir string, names ...string) string {
	for _, n := range names {
		if fi, err := os.Stat(filepath.Join(dir, n)); err == nil && fi.Mode().IsRegular() {
			return n
		}
	}
	return ""
}

func (f *Found) tool(name string, hosts []string, setup ...string) {
	f.Tools = append(f.Tools, name)
	f.setup = append(f.setup, setup...)
	for _, h := range hosts {
		if !slices.Contains(f.hosts, h) {
			f.hosts = append(f.hosts, h)
		}
	}
}

// fullTool is tool for a language that only the base template full has. With
// another template, the setup lines of the language fail.
func (f *Found) fullTool(language, name string, hosts []string, setup ...string) {
	f.tool(name, hosts, setup...)
	f.full = append(f.full, language)
}

// Look looks at the project in the folder dir. It reads only the names and the
// content of known files, and runs nothing.
func Look(dir string) *Found {
	f := &Found{}
	f.node(dir)
	if firstFile(dir, "go.mod") != "" {
		f.fullTool("Go", "Go", []string{"proxy.golang.org", "sum.golang.org"}, "go mod download")
	}
	pypi := []string{"pypi.org", "files.pythonhosted.org"}
	// A shadow makes an empty .venv on the host when there is none. Poetry and
	// Pipenv on the host then no longer use their environment, which is in the
	// home folder. So .venv gets a shadow only when it is there, or when the
	// project keeps its environment in it.
	fi, err := os.Lstat(filepath.Join(dir, ".venv"))
	noVenv := errors.Is(err, fs.ErrNotExist)
	venv := err == nil && fi.IsDir()
	switch {
	case firstFile(dir, "uv.lock") != "":
		f.tool("Python (uv)", pypi, "uv sync")
		venv = venv || noVenv
	case firstFile(dir, "poetry.lock") != "":
		// The templates have no Poetry. "uv tool run" finds the program also
		// when the folder of the uv tools is not in the PATH.
		f.tool("Python (Poetry)", pypi, "uv tool install poetry", "uv tool run poetry install")
		venv = venv || noVenv && strings.Contains(string(projectFile(dir, "poetry.toml")), "in-project")
	case firstFile(dir, "requirements.txt") != "":
		f.tool("Python (pip)", pypi, "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt")
		venv = venv || noVenv
	case firstFile(dir, "pyproject.toml", "setup.py", "Pipfile") != "":
		f.tool("Python", pypi)
	}
	if venv && firstFile(dir, "uv.lock", "poetry.lock", "requirements.txt", "pyproject.toml", "setup.py", "Pipfile") != "" {
		// The programs in the virtual environment of the host do not run in the
		// sandbox, and a setup line can replace them.
		f.shadows = append(f.shadows, ".venv")
	}
	if firstFile(dir, "Cargo.toml") != "" {
		f.fullTool("Rust", "Rust (Cargo)", []string{"index.crates.io", "static.crates.io"}, "cargo fetch")
	}
	if firstFile(dir, "Gemfile") != "" {
		f.fullTool("Ruby", "Ruby (Bundler)", []string{"rubygems.org"}, "bundle install")
	}
	if firstFile(dir, "composer.json") != "" {
		f.fullTool("PHP", "PHP (Composer)", []string{"repo.packagist.org", "api.github.com"}, "composer install")
	}
	maven := []string{"repo.maven.apache.org"}
	switch {
	case firstFile(dir, "pom.xml") != "":
		f.fullTool("Java", "Java (Maven)", maven)
	case firstFile(dir, "build.gradle", "build.gradle.kts") != "":
		f.fullTool("Java", "Java (Gradle)", append(maven, "plugins.gradle.org", "services.gradle.org"))
	}
	f.composeFile(dir)
	if p, err := devcontainer.Find(dir); err == nil {
		if rel, err := filepath.Rel(dir, p); err == nil {
			// The name of a folder can have a line break, and Draft writes the
			// path in a comment.
			f.Devcontainer = cleanText(filepath.ToSlash(rel), 256)
		}
	}
	return f
}

// packageVersionRe is the form of a version of a package manager. An agent can
// write package.json, so no other text goes into a setup line.
var packageVersionRe = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}(-[0-9A-Za-z.-]{1,64})?$`)

// node looks for a Node.js project and its package manager.
func (f *Found) node(dir string) {
	b := projectFile(dir, "package.json")
	if b == nil {
		return
	}
	var pkg struct {
		PackageManager string `json:"packageManager"`
	}
	_ = json.Unmarshal(b, &pkg)
	manager, version, _ := strings.Cut(pkg.PackageManager, "@")
	// A hash can come after the version.
	version, _, _ = strings.Cut(version, "+")
	if !slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, manager) {
		manager, version = map[string]string{"pnpm-lock.yaml": "pnpm", "yarn.lock": "yarn", "bun.lock": "bun", "bun.lockb": "bun"}[firstFile(dir, "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb")], ""
	}
	if !packageVersionRe.MatchString(version) {
		version = ""
	}
	// The templates have only npm, so the setup installs another package
	// manager first.
	global := func(pkg string) string {
		if version != "" {
			pkg += "@" + version
		}
		return "npm install -g " + pkg
	}
	var lines []string
	switch manager {
	case "pnpm":
		lines = []string{global("pnpm"), "pnpm install --frozen-lockfile"}
	case "bun":
		lines = []string{global("bun"), "bun install --frozen-lockfile"}
	case "yarn":
		// The npm package yarn has only the versions 1.
		if version != "" && !strings.HasPrefix(version, "1.") || version == "" && firstFile(dir, ".yarnrc.yml") != "" {
			lines = []string{global("@yarnpkg/cli-dist"), "yarn install --immutable"}
		} else {
			lines = []string{global("yarn"), "yarn install --frozen-lockfile"}
		}
	default:
		manager, lines = "npm", []string{"npm ci"}
		if firstFile(dir, "package-lock.json", "npm-shrinkwrap.json") == "" {
			lines = []string{"npm install"}
		}
	}
	hosts := []string{"registry.npmjs.org"}
	if manager == "yarn" {
		hosts = append(hosts, "registry.yarnpkg.com")
	}
	f.tool("Node.js ("+manager+")", hosts, lines...)
	// A shadow of a symbolic link fails.
	if fi, err := os.Lstat(filepath.Join(dir, "node_modules")); errors.Is(err, fs.ErrNotExist) || err == nil && fi.IsDir() {
		f.shadows = append(f.shadows, "node_modules")
	}
	if manager == "pnpm" {
		// pnpm puts its store on the file system of the project.
		f.shadows = append(f.shadows, ".pnpm-store")
	}
}

var composePortRe = regexp.MustCompile(`^(?:[0-9.]+:)?([0-9]{1,5}):([0-9]{1,5})(?:/tcp)?$`)

// composeFile looks for the services and the ports of a compose file.
func (f *Found) composeFile(dir string) {
	name := firstFile(dir, "compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml")
	if name == "" {
		return
	}
	var doc struct {
		Services map[string]struct {
			Ports []yaml.Node `yaml:"ports"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal(projectFile(dir, name), &doc) != nil {
		return
	}
	f.compose = name
	for _, s := range sortedKeys(doc.Services) {
		if len(f.Services) == 16 {
			break
		}
		f.Services = append(f.Services, cleanText(s, 64))
		for _, p := range doc.Services[s].Ports {
			text := p.Value
			if p.Kind == yaml.MappingNode {
				var long struct {
					Published string `yaml:"published"`
					Target    string `yaml:"target"`
				}
				if p.Decode(&long) == nil {
					text = long.Published + ":" + long.Target
				}
			}
			m := composePortRe.FindStringSubmatch(text)
			if m == nil {
				continue
			}
			n, err := strconv.Atoi(m[1])
			if err == nil && n > 0 && n < 65536 && len(f.ports) < 16 && !slices.Contains(f.ports, n) {
				f.ports = append(f.ports, n)
			}
		}
	}
}

// Draft returns a commented environment file for the project with one sandbox
// for the agent. The file opens nothing to the network: the hosts of the
// package managers are comments, with the reason. The ports get only the
// loopback address of the host.
func (f *Found) Draft(agent string) []byte {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# yaml-language-server: $schema=%s", SchemaURL)
	line("#")
	line("# The sandboxes of this project. Commands:")
	line("#   sandpit env up            make and start the sandboxes")
	line("#   sandpit env exec KEY CMD  run a command in a sandbox")
	line("#   sandpit env down          stop the sandboxes")
	line("#")
	line("# Put your own changes in sandpit.local.yaml, and add that file to .gitignore.")
	line("# This file must not have a secret value: use secrets.")
	line("version: 1")
	line("")
	line("sandboxes:")
	line("  dev:")
	line("    agent: %s", agent)
	services := func() {
		line("    # %s (%s).", f.compose, strings.Join(f.Services, ", "))
		line("    # Start the services with: sandpit env exec dev -- docker compose up -d")
	}
	// An agent of the user has its own template.
	_, builtin := agents.Lookup(agent)
	switch {
	case f.Devcontainer != "":
		line("")
		line("    # The project has %s. It gives the image, the", f.Devcontainer)
		line("    # variables, the ports and the commands of the sandbox.")
		line("    devcontainer: true")
	case len(f.full) > 0 && builtin:
		line("")
		line("    # The template full has the tools for %s. The default template", strings.Join(f.full, ", "))
		line("    # does not have them, and is smaller.")
		if f.compose != "" {
			line("    # The template full also has a Docker Engine in the sandbox, for")
			services()
		}
		line("    template: full")
	case f.compose != "" && builtin:
		line("")
		line("    # The template docker has a Docker Engine in the sandbox, for")
		services()
		line("    template: docker")
	}
	if len(f.shadows) > 0 {
		line("")
		line("    # These folders stay on the disk of the sandbox, because their files can")
		line("    # be different from the ones of the host.")
		line("    shadows: [%s]", strings.Join(f.shadows, ", "))
	}
	if len(f.ports) > 0 && f.Devcontainer == "" {
		line("")
		line("    # The ports of %s. Only this computer can connect to them.", f.compose)
		line("    ports:")
		for _, p := range f.ports {
			line("      - \"%d:%d\"", p, p)
		}
	} else if f.Devcontainer == "" {
		line("")
		line("    # To open a port of the sandbox on this computer, remove the \"#\":")
		line("    # ports: [\"8080:8080\"]")
	}
	line("")
	line("    # Hosts that the sandbox can connect to, in addition to the ones that")
	line("    # your network policy allows (sandpit policy ls).")
	if len(f.hosts) > 0 {
		line("    # The package managers of this project use these hosts. Remove the \"#\"")
		line("    # when a download is blocked:")
	}
	line("    # network:")
	line("    #   allow:")
	hosts := f.hosts
	if len(hosts) == 0 {
		hosts = []string{"api.example.com"}
	}
	for _, h := range hosts {
		line("    #     - %s", h)
	}
	if len(f.setup) > 0 && f.Devcontainer == "" {
		line("")
		line("    # These lines run one time in the sandbox, after the create.")
		line("    setup:")
		for _, s := range f.setup {
			line("      - %s", s)
		}
	} else {
		line("")
		line("    # Lines that run one time in the sandbox, after the create:")
		line("    # setup: [\"make deps\"]")
	}
	return []byte(b.String())
}
