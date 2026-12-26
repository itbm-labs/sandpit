package cli

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/settings"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The limits of the logs in a bundle. The tail of a log has the lines of the
// last problem.
const (
	bundleDaemonLines = 2000
	bundleHelperLines = 300
	bundleHelperLogs  = 20
	// maxLogTail is the largest part of one log.
	maxLogTail = 1 << 20
)

// bundleDir is the folder of the files in the bundle.
const bundleDir = "sandpit-diagnostics"

// bundleFile is a file of the diagnostics bundle.
type bundleFile struct {
	Name string `json:"name"`
	Size int    `json:"bytes"`
	// About tells what the file has.
	About string `json:"description"`

	text string
}

// bundleSandbox is a sandbox in the bundle. It has only fields that say
// nothing about the user or the project.
type bundleSandbox struct {
	Name      string            `json:"name"`
	ID        string            `json:"id"`
	State     api.SandboxState  `json:"state"`
	Error     string            `json:"error,omitempty"`
	Agent     string            `json:"agent"`
	Backend   string            `json:"backend"`
	Mode      api.WorkspaceMode `json:"mode"`
	Template  string            `json:"template"`
	Resources api.Resources     `json:"resources"`
	CreatedAt time.Time         `json:"created_at"`
	StartedAt *time.Time        `json:"started_at,omitempty"`
	Mounts    int               `json:"mounts"`
	Ports     int               `json:"ports"`
	Kits      bool              `json:"kits"`
	Limited   []string          `json:"limited,omitempty"`
	Warnings  []string          `json:"warnings,omitempty"`
}

// bundleSystem is the state of this computer and of the daemon.
type bundleSystem struct {
	Host string `json:"host"`
	CPUs int    `json:"cpus"`
	// Environment has the names of the variables that change Sandpit.
	Environment []string      `json:"environment"`
	Remote      bool          `json:"remote"`
	Client      any           `json:"client"`
	Daemon      *bundleDaemon `json:"daemon"`
}

type bundleDaemon struct {
	Version        string             `json:"version"`
	Commit         string             `json:"commit,omitempty"`
	OS             string             `json:"os"`
	Arch           string             `json:"arch"`
	Root           bool               `json:"root"`
	DefaultBackend string             `json:"default_backend"`
	Backends       []api.BackendInfo  `json:"backends"`
	LogLevel       string             `json:"log_level,omitempty"`
	SecretStore    string             `json:"secret_store"`
	Preset         api.Preset         `json:"preset"`
	OrgPolicy      api.OrgPolicyState `json:"organisation_policy,omitempty"`
	Mirror         *api.MirrorInfo    `json:"mirror,omitempty"`
	Sandboxes      int                `json:"sandboxes"`
	Running        int                `json:"running"`
	SettingsError  string             `json:"settings_error,omitempty"`
	RestartKeys    []string           `json:"settings_restart_keys,omitempty"`
}

// checkBundleName checks the file name of a bundle before the work starts.
func checkBundleName(file string) error {
	if !strings.HasSuffix(file, ".tar.gz") && !strings.HasSuffix(file, ".tgz") {
		return &sandpitError{msg: "the name of the bundle must end with .tar.gz or .tgz", hint: "Run: sandpit doctor --bundle sandpit.tar.gz"}
	}
	if _, err := os.Lstat(file); err == nil {
		return &sandpitError{msg: file + " exists", hint: "Remove the file, or give another name."}
	}
	return nil
}

// writeBundle makes the diagnostics bundle and prints the list of its files.
// It sends nothing.
func (a *app) writeBundle(cmd *cobra.Command, file string, asJSON bool) error {
	if err := checkBundleName(file); err != nil {
		return err
	}
	a.infof("Collecting the diagnostics...")
	r := a.newReport(cmd.Context())
	files := a.bundleFiles(cmd, r)
	if err := saveBundle(file, files, time.Now()); err != nil {
		return &sandpitError{msg: "cannot write the bundle: " + err.Error(), hint: "Give another file name with --bundle."}
	}
	if asJSON {
		return a.printJSON(struct {
			Bundle string       `json:"bundle"`
			Files  []bundleFile `json:"files"`
		}{file, files})
	}
	t := newTable(a.out, "FILE", "SIZE", "CONTENT")
	for _, f := range files {
		t.row(f.Name, humanSize(int64(f.Size)), f.About)
	}
	if err := t.flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(a.out, "\nThe bundle is %s. Sandpit sent it to nobody.\n"+
		"Sandpit replaced secrets, your user name, the names of the sandboxes and private paths. Look at the files before you share them:\n"+
		"  tar -xzf %s\n", clean(file), clean(file))
	return err
}

// bundleFiles returns the files of the bundle, with no private data. A part
// that doctor cannot read has the error as its text, because the error helps
// too.
func (a *app) bundleFiles(cmd *cobra.Command, r *report) []bundleFile {
	var files []bundleFile
	add := func(name, about, text string) {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		files = append(files, bundleFile{Name: name, Size: len(text), About: about, text: text})
	}
	add("doctor.txt", "the versions and the result of sandpit doctor", r.versionText()+"\n"+r.doctorText())
	add("doctor.json", "the result of sandpit doctor for programs", r.json(r.cleanChecks()))
	add("system.json", "this computer, the daemon and its backends", r.json(a.bundleSystem(r)))
	add("settings.json", "the settings that are not the default, with no secrets", r.json(a.bundleSettings(cmd)))
	add("sandboxes.json", "the state of each sandbox", r.json(bundleSandboxes(r.sandboxes)))
	if a.remote() {
		add("logs/README.txt", "why there are no logs", "The daemon is on a remote host. Run sandpit doctor --bundle on the server for the logs.")
	} else {
		a.bundleLogs(r, add)
	}
	about := "This archive has the diagnostics of Sandpit for a bug report.\n\n" +
		"The command \"sandpit doctor --bundle\" made it on " + time.Now().UTC().Format(time.DateOnly) + ". It sent the archive to nobody.\n" +
		"It replaced secrets with [hidden], and names and private paths with other texts.\n" +
		"It cannot know each private text. Look at the files before you share them, first at the logs.\n\nFiles:\n"
	for _, f := range files {
		about += "- " + f.Name + ": " + f.About + "\n"
	}
	return append([]bundleFile{{Name: "README.txt", Size: len(about), About: "what the archive has", text: about}}, files...)
}

// json returns v as JSON with no private data. It scrubs each string, and not
// the JSON text: so the result stays valid JSON.
func (r *report) json(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	var x any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if err := d.Decode(&x); err != nil {
		return err.Error()
	}
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false) // People read the file: "<data>" stays as it is.
	e.SetIndent("", "  ")
	if err := e.Encode(r.value(x)); err != nil {
		return err.Error()
	}
	return string(safeJSON(out.Bytes()))
}

func (r *report) value(v any) any {
	switch t := v.(type) {
	case string:
		return r.text(t)
	case []any:
		for i := range t {
			t[i] = r.value(t[i])
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[r.text(k)] = r.value(x)
		}
		return out
	}
	return v
}

// bundleEnv are the variables that change the work of Sandpit. The bundle has
// only the names of those that are set.
var bundleEnv = []string{
	"SANDPIT_HOST", "SANDPIT_CONFIG_DIR", "SANDPIT_DATA_DIR", "SANDPIT_STATE_DIR", "SANDPIT_RUNTIME_DIR", "SANDPIT_TLS_BUNDLE",
	"SANDPIT_HEADERS",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"SSH_CONNECTION", "WSL_DISTRO_NAME",
}

func (a *app) bundleSystem(r *report) bundleSystem {
	var v versionInfo
	v.fill()
	s := bundleSystem{Host: a.hostText(), CPUs: runtime.NumCPU(), Environment: []string{}, Remote: a.remote(), Client: v.Client}
	for _, k := range bundleEnv {
		if a.d.Getenv(k) != "" {
			s.Environment = append(s.Environment, k)
		}
	}
	i := r.info
	if i == nil {
		return s
	}
	s.Daemon = &bundleDaemon{
		Version: i.Version, Commit: str(i.Commit), OS: i.Os, Arch: i.Arch, Root: i.Uid != nil && *i.Uid == 0,
		DefaultBackend: i.DefaultBackend, Backends: i.Backends, SecretStore: i.SecretStore,
		Preset: i.Preset, Mirror: i.Mirror, Sandboxes: i.SandboxesTotal, Running: i.SandboxesRunning,
		SettingsError: str(i.SettingsError), RestartKeys: strs(i.SettingsRestartKeys),
	}
	if i.LogLevel != nil {
		s.Daemon.LogLevel = string(*i.LogLevel)
	}
	if i.OrgPolicy != nil {
		s.Daemon.OrgPolicy = i.OrgPolicy.State
	}
	return s
}

// bundleSettings returns the settings that are not the default. The values
// have no passwords and no tokens.
func (a *app) bundleSettings(cmd *cobra.Command) any {
	type failure struct {
		Error string `json:"error"`
	}
	f, err := a.settingsFile(cmd)
	if err != nil {
		return failure{err.Error()}
	}
	l, err := a.list(cmd.Context(), f)
	if err != nil {
		return failure{err.Error()}
	}
	type setting struct {
		Key    string            `json:"key"`
		Value  any               `json:"value"`
		Source api.SettingSource `json:"source"`
		Note   *string           `json:"note,omitempty"`
	}
	out := []setting{}
	for _, x := range l.all {
		if x.Source == api.SettingSourceDefault {
			continue
		}
		if err := settings.Hide(&x); err != nil {
			return failure{err.Error()}
		}
		out = append(out, setting{x.Key, x.Value, x.Source, x.Note})
	}
	return out
}

func bundleSandboxes(list []api.Sandbox) []bundleSandbox {
	out := []bundleSandbox{}
	for i, sb := range list {
		b := bundleSandbox{Name: sandboxAlias(i), ID: sb.Id, State: sb.State, Error: str(sb.Error), Agent: sb.Agent, Backend: sb.Backend,
			Mode: sb.Mode, Template: "custom", Resources: sb.Resources, CreatedAt: sb.CreatedAt, StartedAt: sb.StartedAt,
			Mounts: len(sb.Mounts), Kits: sb.Kit != nil, Limited: strs(sb.Limited), Warnings: strs(sb.Warnings)}
		if strings.HasPrefix(sb.Template.Ref, "ghcr.io/itbm-labs/sandpit/") {
			b.Template = sb.Template.Ref
		}
		if sb.Ports != nil {
			b.Ports = len(*sb.Ports)
		}
		out = append(out, b)
	}
	return out
}

// bundleLogs adds the last lines of the logs of this computer.
func (a *app) bundleLogs(r *report, add func(name, about, text string)) {
	p, err := a.d.Paths()
	if err != nil {
		add("logs/sandpitd.log", "the last lines of the daemon log", r.text(err.Error()))
		return
	}
	add("logs/sandpitd.log", "the last lines of the daemon log", r.log(p.DaemonLog(), bundleDaemonLines))
	if a.probes.goos == "linux" {
		// The errors of a daemon that does not start.
		if out, err := a.probes.stdout("journalctl", "--user", "-u", "sandpitd", "-n", "300", "--no-pager", "-o", "cat"); err == nil && strings.TrimSpace(out) != "" {
			add("logs/journal.txt", "the last lines of the systemd service", r.text(out))
		}
	}
	// The sandboxes with an error first, then the sandboxes of the last start.
	order := make([]int, len(r.sandboxes))
	for i := range order {
		order[i] = i
	}
	started := func(sb api.Sandbox) time.Time {
		if sb.StartedAt != nil {
			return *sb.StartedAt
		}
		return time.Time{}
	}
	failed := func(sb api.Sandbox) int {
		if sb.State == api.SandboxStateError || str(sb.Error) != "" {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(order, func(x, y int) int {
		sx, sy := r.sandboxes[x], r.sandboxes[y]
		return cmp.Or(failed(sx)-failed(sy), started(sy).Compare(started(sx)))
	})
	n := 0
	for _, i := range order {
		// The ID is a name of a folder: it must not lead out of it.
		id := r.sandboxes[i].Id
		if id == "" || id != filepath.Base(id) || id == ".." {
			continue
		}
		file := filepath.Join(p.SandboxRuntimeDir(id), "vmm.log")
		if _, err := os.Stat(file); err != nil {
			// The sandbox did not run since the start of the computer. The
			// daemon keeps a copy of the log.
			file = filepath.Join(p.SandboxLogDir(id), "helper.log")
			if _, err := os.Stat(file); err != nil {
				continue
			}
		}
		if n++; n > bundleHelperLogs {
			break
		}
		alias := sandboxAlias(i)
		add("logs/"+alias+".log", "the last lines of the helper of "+alias, r.log(file, bundleHelperLines))
	}
}

// log returns the last n lines of a log file with no private data. When a
// private key starts before these lines, the scrubber hides the rest of it.
func (r *report) log(file string, n int) string {
	text, err := logTail(file, n)
	if errors.Is(err, os.ErrNotExist) {
		return "There is no log file."
	}
	if err != nil {
		text = err.Error()
	}
	return r.text(text)
}

// saveBundle writes the archive. Only this user can read it. The archive has
// no name of the user, and a failed write leaves no file.
func saveBundle(file string, files []bundleFile, now time.Time) (err error) {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(file)
		}
	}()
	zw := gzip.NewWriter(f)
	tw := tar.NewWriter(zw)
	for _, x := range files {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: bundleDir + "/" + x.Name, Mode: 0o600, Size: int64(len(x.text)), ModTime: now.Truncate(time.Second)}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, x.text); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), zw.Close())
}
