//go:build e2e

package e2e

import (
	"os"
	"strings"
	"testing"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// baseTools are the commands of each base template. A command of slim is
// also in docker and full, and a command of docker is also in full.
var baseTools = map[string][]string{
	officialtemplates.BaseSlim: {
		"bash", "curl", "gh", "git", "gpg", "ip", "jq", "less", "make", "node", "npm", "npx", "pip", "ps", "python",
		"python3", "rg", "sandpit-add-docker", "ssh", "sudo", "unzip", "uv", "uvx", "xz",
	},
	officialtemplates.BaseDocker: {"containerd", "docker", "dockerd", "iptables", "iptables-legacy"},
	officialtemplates.BaseFull: {
		"bundle", "cargo", "cargo-clippy", "composer", "gcc", "go", "java", "mariadb", "mvn", "php", "playwright",
		"psql", "redis-cli", "ruby", "rustc", "rustfmt", "rustup", "sqlite3", "valkey-server", "xauth", "xdotool", "Xtigervnc",
	},
}

// echoImage is the image of the container of TestBaseTemplates. The test
// makes it in the sandbox from the echo command of Debian and its
// libraries, so that the test pulls no image from a registry.
const echoImage = "sandpit-e2e/echo:1"

const makeEchoImageScript = `set -e
dir=$(mktemp -d)
for f in /usr/bin/echo $(ldd /usr/bin/echo | grep -o '/[^ ]*'); do
  mkdir -p "$dir${f%/*}"
  cp -L "$f" "$dir$f"
done
tar -C "$dir" -c . | docker import - ` + echoImage + `
rm -rf "$dir"
`

// TestBaseTemplates checks the base templates of SANDPIT_E2E_BASE_TEMPLATES
// (see TestMain): the commands of each one, the user, the message of the
// docker command in slim, a container in docker and full, and the display
// in full. The test does not need the network in the sandboxes.
func TestBaseTemplates(t *testing.T) {
	const env = "SANDPIT_E2E_BASE_TEMPLATES"
	refs, err := parseTemplateRefs(os.Getenv(env))
	if err != nil {
		t.Fatalf("%s: %v", env, err)
	}
	for name := range refs {
		if _, ok := officialtemplates.LookupBase(name); !ok {
			t.Fatalf("%s: %q is not a base template: use %s", env, name, strings.Join(officialtemplates.BaseNames(), ", "))
		}
	}
	if len(refs) == 0 {
		t.Skipf("the test needs the base templates: set %s=slim=REF,docker=REF,full=REF", env)
	}
	d := Shared(t)
	var tools []string
	for _, name := range officialtemplates.BaseNames() {
		tools = append(tools, baseTools[name]...)
		want := append([]string(nil), tools...)
		t.Run(name, func(t *testing.T) {
			ref := refs[name]
			if ref == "" {
				t.Skipf("%s does not name %s", env, name)
			}
			d.PullTemplateRef(t, ref)
			checkBaseTemplate(t, d, name, ref, want)
		})
	}
}

func checkBaseTemplate(t *testing.T, d *Daemon, name, ref string, tools []string) {
	t.Helper()
	sb := d.Create(t, "shell", "--template", ref, "--name", UniqueName("base-"+name), "--mode", "mountless")
	if missing := d.Sh(t, sb.Name, `for c in `+strings.Join(tools, " ")+`; do command -v "$c" >/dev/null || echo "$c"; done`); missing != "" {
		t.Errorf("the template has no %s", strings.Join(strings.Fields(missing), ", "))
	}
	// The versions prove that the main tools start.
	d.Sh(t, sb.Name, "set -e; git --version; gh --version; node --version; npm --version; python3 --version; uv --version")
	if out := d.Sh(t, sb.Name, `id -un; id -Gn; sudo -n id -un; printf '%s\n' "$HOME"`); !strings.HasPrefix(out, "agent\n") ||
		!strings.Contains(out, "docker") || !strings.HasSuffix(out, "\nroot\n/home/agent\n") {
		t.Errorf("the user, its groups, the sudo user and the home are:\n%s", out)
	}

	if name == officialtemplates.BaseSlim {
		r := d.Exec(t, sb.Name, "docker", "ps")
		if r.Code != 127 {
			t.Errorf("docker in slim gave the exit code %d, want 127: %s", r.Code, r)
		}
		for _, want := range []string{"no Docker Engine", "sudo sandpit-add-docker", "--template docker"} {
			if !strings.Contains(r.Stderr, want) {
				t.Errorf("the message of docker in slim does not have %q:\n%s", want, r.Stderr)
			}
		}
		return
	}

	d.Sh(t, sb.Name, "set -e; docker --version; docker buildx version; docker compose version; "+makeEchoImageScript)
	if out := d.Sh(t, sb.Name, "docker run --rm "+echoImage+" /usr/bin/echo hello-from-a-container"); strings.TrimSpace(out) != "hello-from-a-container" {
		t.Errorf("docker run printed %q", out)
	}
	if name != officialtemplates.BaseFull {
		return
	}
	d.Sh(t, sb.Name, "set -e; go version; php --version; ruby --version; java -version; rustc --version; playwright --version")
	d.Sh(t, sb.Name, "set -e; sudo -n service postgresql start; for i in $(seq 1 30); do psql -Atc 'select 1' && exit 0; sleep 1; done; exit 1")
	// The guest agent starts Xvnc of the template, and create does not wait
	// for it.
	disp := d.Create(t, "shell", "--template", ref, "--name", UniqueName("base-disp"), "--mode", "mountless", "--display=800x600")
	if out := d.Sh(t, disp.Name, "for i in $(seq 1 60); do xdotool getdisplaygeometry 2>/dev/null && exit 0; sleep 0.5; done; cat /var/log/sandpit-display.log >&2; exit 1"); strings.TrimSpace(out) != "800 600" {
		t.Errorf("the display has the size %q, want 800 600", out)
	}
}
