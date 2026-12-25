package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const (
	// secretName is the custom secret of the credential fixture: the
	// fixture asks for the service kit-tck.
	secretName = "kit-tck"
	// secretHost is the one host of the custom secret. The fixture has no
	// inject host, so the host is a reserved name that no request uses.
	secretHost = "kit-tck.invalid"
	// defaultSkill is the marker skill of the suite.
	defaultSkill = "kit-tck-marker-skill"
	// maxSuiteFile is the largest input file of the suite that the
	// adapter reads (the Docker auth input).
	maxSuiteFile = 1 << 20
	// clipboardDir is the folder of the isolated clipboard in the data
	// folder of a sandbox (see internal/sandbox/kit_clipboard.go).
	clipboardDir = "kit-clipboard"
)

// skillNameRe is a skill name that the adapter puts in the skill store.
var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// kitOptions returns the kit options of a create.
func (a *adapter) kitOptions(name string, o *createOpts) (*api.KitOptions, error) {
	var k api.KitOptions
	if o.OpenURLIsolated {
		t := true
		k.OpenUrlIsolated = &t
	}
	if o.BudgetSet {
		n := o.OpenURLBudget
		k.OpenUrlBudget = &n
	}
	if o.GitIdentityConfig != "" {
		v := o.GitIdentityConfig
		k.GitIdentityConfig = &v
	}
	if o.SSHAgent != "" {
		v := o.SSHAgent
		k.SshAgentSocket = &v
	}
	if o.SSHKnownHosts != "" {
		v := o.SSHKnownHosts
		k.SshKnownHosts = &v
	}
	if o.DockerAuthConfig != "" {
		p, err := a.dockerConfig(name, o.DockerAuthConfig)
		if err != nil {
			return nil, err
		}
		k.DockerAuthConfig = &p
	}
	if o.SkillsHostMode != "" {
		m := api.KitOptionsSkillsHostMode(o.SkillsHostMode)
		k.SkillsHostMode = &m
	}
	store, err := a.skillStore(name, o.SkillsHostStore)
	if err != nil {
		return nil, err
	}
	k.SkillsHostStore = &store
	return &k, nil
}

// skillStore returns the host skill store of a create. With no value, it
// is the shared store of the adapter, with the marker skill of the suite.
// "missing" is a folder of the sandbox that does not exist, and "empty" an
// empty folder of the sandbox. The adapter owns these folders, so it never
// changes the skills of the user.
func (a *adapter) skillStore(name, kind string) (string, error) {
	switch kind {
	case "missing":
		p := filepath.Join(a.st.filesDir(name), "skills-missing")
		if err := os.RemoveAll(p); err != nil {
			return "", err
		}
		return p, nil
	case "empty":
		p := filepath.Join(a.st.filesDir(name), "skills-empty")
		if err := os.MkdirAll(p, 0o755); err != nil {
			return "", err
		}
		return p, nil
	}
	skill := a.getenv(envSkillName)
	if skill == "" {
		skill = defaultSkill
	}
	if !skillNameRe.MatchString(skill) {
		return "", fmt.Errorf("%s is not a valid skill name", envSkillName)
	}
	store := filepath.Join(a.st.dir, "skills")
	dir := filepath.Join(store, skill)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// The store is for sandboxes, so the guest user must read it.
	for _, d := range []string{store, dir} {
		if err := os.Chmod(d, 0o755); err != nil {
			return "", err
		}
	}
	body := "---\nname: " + skill + "\ndescription: Marker skill of the Kit Specification conformance suite.\n---\n\n" +
		"The Sandpit kit-tck adapter put this skill in its skill store, so that a mounted store is not empty. You can delete it.\n"
	p := filepath.Join(dir, "SKILL.md")
	if old, err := os.ReadFile(p); err != nil || string(old) != body {
		if err := writeFileAtomic(p, []byte(body), 0o644); err != nil {
			return "", err
		}
	}
	return store, nil
}

// suiteAuth is the Docker auth input of the suite (create
// --docker-auth-config).
type suiteAuth struct {
	Version  int                        `json:"version"`
	Bindings map[string]suiteAuthBinder `json:"bindings"`
	Routes   map[string]string          `json:"routes"`
	Trust    string                     `json:"trust"`
}

type suiteAuthBinder struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// dockerConfig turns the Docker auth input of the suite into a Docker
// configuration file of the sandbox (kit_options.docker_auth_config), and
// returns its path. Sandpit has no test routes and no per-sandbox trust,
// so the adapter does not use the routes and the trust file of the input.
func (a *adapter) dockerConfig(name, input string) (string, error) {
	f, err := os.Open(input)
	if err != nil {
		return "", fmt.Errorf("cannot read the Docker auth input: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSuiteFile+1))
	if err != nil {
		return "", fmt.Errorf("cannot read the Docker auth input: %w", err)
	}
	if len(data) > maxSuiteFile {
		return "", errors.New("the Docker auth input is too large")
	}
	cfg, err := dockerConfigJSON(data)
	if err != nil {
		return "", err
	}
	dir := a.st.filesDir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "docker-config.json")
	if err := writeFileAtomic(p, cfg, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// dockerConfigJSON returns the Docker configuration file for the suite
// input data. The errors never give a user name or a password.
func dockerConfigJSON(data []byte) ([]byte, error) {
	var in suiteAuth
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, errors.New("the Docker auth input is not valid JSON")
	}
	if in.Version != 1 {
		return nil, fmt.Errorf("the Docker auth input has version %d; the adapter knows version 1", in.Version)
	}
	type auth struct {
		Auth string `json:"auth"`
	}
	out := struct {
		Auths map[string]auth `json:"auths"`
	}{Auths: map[string]auth{}}
	for host, b := range in.Bindings {
		if host == "" || strings.ContainsAny(host, "/ \t\r\n") || termtext.OneLine(host, 0) != host {
			return nil, errors.New("the Docker auth input has a registry name that is not valid")
		}
		if b.Username == "" || strings.Contains(b.Username, ":") {
			return nil, fmt.Errorf("the Docker auth input has a user name that is not valid for %s", host)
		}
		out.Auths[host] = auth{Auth: base64.StdEncoding.EncodeToString([]byte(b.Username + ":" + b.Password))}
	}
	return json.Marshal(out)
}

// bindSecret stores the secret of the suite as the global custom secret
// kit-tck. The first create makes the definition. Each later create changes
// only the value, so the placeholder of the secret stays the same.
func (a *adapter) bindSecret(ctx context.Context) error {
	v := a.getenv(envBoundSecret)
	if v == "" {
		return nil
	}
	list, err := a.d.ListSecrets(ctx)
	if err != nil {
		return err
	}
	for _, s := range list {
		if s.Name == secretName && s.Scope == "global" && s.Kind == api.SecretKindCustom {
			_, err = a.d.PutSecret(ctx, "global", secretName, v)
			return secretErr(err)
		}
	}
	// An older daemon knows only host.
	host := secretHost
	_, err = a.d.PutCustomSecret(ctx, "global", secretName, v, api.CustomSecretSpec{Host: &host})
	return secretErr(err)
}

// secretErr returns an error of a secret call without its text: the SDK
// never puts the value in an error, but a short error is enough.
func secretErr(err error) error {
	if err == nil {
		return nil
	}
	var ce *client.Error
	if errors.As(err, &ce) {
		return fmt.Errorf("cannot store the secret %s of the suite: %s", secretName, ce.Message)
	}
	return fmt.Errorf("cannot store the secret %s of the suite", secretName)
}

// localDataDir returns a function that gives the data folder of a sandbox
// of a local daemon, with the folders of SANDPIT_DATA_DIR and the defaults.
func localDataDir(getenv func(string) string) func(string) (string, error) {
	return func(id string) (string, error) {
		if h := getenv(client.EnvHost); h != "" && client.IsRemoteHost(h) {
			return "", errors.New("an isolated clipboard needs a local daemon")
		}
		p, err := paths.Default()
		if err != nil {
			return "", err
		}
		dir := p.SandboxDataDir(id)
		fi, err := os.Stat(dir)
		if err != nil {
			return "", fmt.Errorf("cannot find the data folder of the sandbox; give the adapter the SANDPIT_DATA_DIR of the daemon: %w", err)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a folder", dir)
		}
		return dir, nil
	}
}

// bindClipboard makes the isolated clipboard folder of the sandbox a link
// to the folder of the suite, then starts the sandbox. The daemon reads
// and writes the files "text" and "image.png" of the folder, which are the
// files of the suite.
func (a *adapter) bindClipboard(ctx context.Context, name, dir string) error {
	sb, err := a.d.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	data, err := a.dataDir(sb.Id)
	if err != nil {
		return err
	}
	link := filepath.Join(data, clipboardDir)
	fi, err := os.Lstat(link)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.IsDir():
		// A folder of the daemon with no content: the sandbox never ran.
		if err := os.Remove(link); err != nil {
			return fmt.Errorf("cannot replace the clipboard folder of the sandbox: %w", err)
		}
	default:
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	if err := os.Symlink(dir, link); err != nil {
		return fmt.Errorf("cannot link the clipboard folder of the sandbox: %w", err)
	}
	op, err := a.d.StartSandbox(ctx, name)
	if err != nil {
		return err
	}
	_, err = a.d.Wait(ctx, op.Id)
	return err
}
