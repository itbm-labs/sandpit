package cli

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file gives the checks of doctor their meaning for this user. A
// missing part of a backend that nobody uses is information. The last check
// tells what new sandboxes are.

// readyID is the ID and the name of the last check.
const readyID = "ready"

// checkIDs are the IDs of the checks that do not follow from their names.
var checkIDs = map[string]string{"/dev/kvm": "kvm"}

// checkID returns the ID of the check with the given name: the name in lower
// case, with a hyphen for each space. Scripts use the ID, so a name can
// change only with an entry in checkIDs. docs/troubleshooting.md has the
// list of the IDs.
func checkID(name string) string {
	if id := checkIDs[name]; id != "" {
		return id
	}
	return strings.ReplaceAll(strings.ToLower(name), " ", "-")
}

// The backends that need the parts of the host, by the ID of the check.
var hostParts = map[string][]string{
	"runsc":           {"gvisor"},
	"newuidmap":       {"gvisor"},
	"newgidmap":       {"gvisor"},
	"subuid":          {"gvisor"},
	"subgid":          {"gvisor"},
	"user-namespaces": {"gvisor", "libkrun"},
	"apparmor-userns": {"gvisor", "libkrun"},
	"kvm":             {"libkrun"},
}

// backendUse tells which backends the user uses.
type backendUse struct {
	// info is the answer of the daemon, or nil when it gave none.
	info *api.SystemInfo
	// next is the backend of a sandbox that selects none. It is "" when it
	// is not known.
	next string
	// sandboxes are the names of the sandboxes of each backend.
	sandboxes map[string][]string
	// guess is true when no daemon confirmed next.
	guess bool
	// remote is true for a daemon on a remote host.
	remote bool
}

// doctorChecks runs the checks, gives each one its meaning for this user and
// adds the check "ready" at the end.
func (a *app) doctorChecks(ctx context.Context) []check {
	a.sysInfo = nil
	checks := a.runChecks(ctx)
	u := a.backendUse(ctx)
	for i := range checks {
		c := &checks[i]
		if c.ID == "" {
			c.ID = checkID(c.Name)
		}
		u.grade(c)
	}
	return append(checks, u.ready(checks))
}

// backendUse finds the backends that the user uses. When no daemon runs, the
// settings and /dev/kvm tell the backend that a daemon selects.
func (a *app) backendUse(ctx context.Context) backendUse {
	u := backendUse{info: a.sysInfo, remote: a.remote()}
	switch {
	case u.info != nil:
		u.next = u.info.DefaultBackend
		u.sandboxes = a.backendSandboxes(ctx)
	case u.remote || a.probes.goos != "linux" && a.probes.goos != "":
		// The daemon has one backend, or its host is another computer.
	default:
		switch u.next = a.settingsBackend(); u.next {
		case "", "auto":
			u.next = "gvisor"
			if a.kvmUsable() {
				u.next, u.guess = "libkrun", true
			}
		case "microvm":
			u.next = "libkrun"
		}
	}
	return u
}

// backendSandboxes returns the names of the sandboxes of each backend. An
// error gives no names: the checks then look only at the new sandboxes.
func (a *app) backendSandboxes(ctx context.Context) map[string][]string {
	cl, err := a.client()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := cl.ListSandboxes(ctx, nil)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, sb := range list {
		if sb.Backend != "" {
			out[sb.Backend] = append(out[sb.Backend], sb.Name)
		}
	}
	return out
}

// uses tells if the user uses one of the backends.
func (u backendUse) uses(backends ...string) bool {
	return u.next == "" || slices.ContainsFunc(backends, func(b string) bool {
		return b == u.next || len(u.sandboxes[b]) > 0
	})
}

// grade changes the status of a check of a part of a backend. A problem of a
// backend that the user does not use is information. A backend that does not
// work and that a sandbox uses is a failure.
func (u backendUse) grade(c *check) {
	backends := hostParts[c.ID]
	if c.backend != "" {
		backends = []string{c.backend}
	}
	if len(backends) == 0 {
		return
	}
	if !u.uses(backends...) {
		if c.Status != checkFail && c.Status != checkWarn {
			return
		}
		c.Status = checkInfo
		c.Message = "not needed, because " + u.reason() + ": " + c.Message
		if c.Hint != "" {
			c.Hint = "Only to use " + backendTitle(backends[0]) + ": " + c.Hint
		}
		return
	}
	names := u.sandboxes[c.backend]
	switch {
	case c.down && c.Status != checkFail && len(names) > 0:
		c.Status = checkFail
		c.Message = strings.TrimSuffix(c.Message, ".") + ". " + someNames(names) + " cannot start."
		c.Hint = "Correct the problems of the backend. Or move the work to a new sandbox with another backend."
	case c.ID == "kvm" && c.Hint != "" && u.info == nil:
		// The settings select libkrun, and no daemon can tell more.
		c.Status = checkFail
	}
}

// someNames names up to three sandboxes and counts the others.
func someNames(names []string) string {
	names = slices.Sorted(slices.Values(names))
	for i, n := range names {
		names[i] = clean(n)
	}
	switch n := len(names); {
	case n == 1:
		return "The sandbox " + names[0]
	case n > 3:
		return "The sandboxes " + strings.Join(names[:3], ", ") + " and " + plural(n-3, "more sandbox")
	default:
		return "The sandboxes " + strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
}

func backendTitle(name string) string {
	if name == "gvisor" {
		return "gVisor"
	}
	return "the " + clean(name) + " backend"
}

// newSandboxes tells what a sandbox that selects no backend is.
func (u backendUse) newSandboxes() string {
	b := api.BackendInfo{Name: u.next}
	if u.info != nil {
		for _, x := range u.info.Backends {
			if x.Name == u.next {
				b = x
			}
		}
	}
	if isMicroVM(b) {
		return "new sandboxes are microVMs (" + clean(b.Name) + ")"
	}
	return "new sandboxes use " + backendTitle(b.Name)
}

// reason tells why a part of another backend is not needed.
func (u backendUse) reason() string {
	if u.guess {
		return "this computer has KVM for the " + u.next + " backend"
	}
	return u.newSandboxes()
}

// ready returns the last check. It tells what new sandboxes are, or why this
// computer cannot start one.
func (u backendUse) ready(checks []check) check {
	c := check{ID: readyID, Name: readyID, Status: checkFail}
	setup := "Correct the checks that failed, or let Sandpit do it: sandpit setup"
	if u.remote {
		setup = "Run sandpit doctor on the server."
	}
	if u.info == nil {
		if slices.ContainsFunc(checks, func(c check) bool { return c.Status == checkFail }) {
			c.Message, c.Hint = "the daemon gave no answer, and a check failed", setup
			return c
		}
		c.Status, c.Message = checkWarn, "the daemon does not run, so doctor cannot test a backend"
		c.Hint = "Start it with: sandpit daemon start. Then run doctor again."
		return c
	}
	if p := u.info.OrgPolicy; p != nil && (p.State == api.OrgPolicyStateInvalid || p.State == api.OrgPolicyStateExpired) {
		c.Message, c.Hint = "the organisation policy is not valid, so the daemon refuses new sandboxes", orgAdminHint
		return c
	}
	if u.next == "" {
		c.Status, c.Message = checkInfo, "the daemon does not tell the backend of new sandboxes"
		return c
	}
	if _, ok := workingBackend(u.info); ok {
		c.Status, c.Message = checkOK, u.newSandboxes()
		return c
	}
	c.Message, c.Hint = "the backend "+clean(u.next)+" of new sandboxes does not work", setup
	for _, b := range u.info.Backends {
		if b.Available {
			c.Hint = "The backend " + clean(b.Name) + " works. To use it, run: sandpit settings set backend auto"
			break
		}
	}
	return c
}

// readyLine returns the last line of the text output.
func readyLine(c check) string {
	if c.Status == checkOK || c.Status == checkInfo {
		return "Ready: " + strings.TrimSuffix(oneLine(c.Message), ".") + "."
	}
	out := "Not ready: " + strings.TrimSuffix(oneLine(c.Message), ".") + "."
	if c.Hint != "" {
		out += " " + oneLine(c.Hint)
	}
	return out
}

// checkSettings checks settings.yaml of this computer. With no file, it has
// no line.
func (a *app) checkSettings() []check {
	p, err := a.d.Paths()
	if err != nil {
		// The daemon check gives this error.
		return nil
	}
	file := p.SettingsFile()
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	c := check{Name: "settings", Status: checkOK, Message: file}
	if _, err := config.Load(file); err != nil {
		c.Status, c.Message = checkFail, "the settings file has an error: "+err.Error()
		c.Hint = "Correct the file with: sandpit settings edit. A daemon that runs keeps the old settings, and a new daemon does not start."
	}
	return []check{c}
}

// checkDaemonSettings checks the settings that the daemon uses.
func (a *app) checkDaemonSettings(cl *client.Client, info *api.SystemInfo) []check {
	var out []check
	if info.SettingsError != nil {
		out = append(out, check{Name: "settings", Status: checkWarn,
			Message: "the daemon uses the settings from before an error: " + strings.TrimSuffix(oneLine(*info.SettingsError), "."),
			Hint:    "Correct the settings file of the daemon. Then run: sandpit daemon reload"})
	}
	if keys := strs(info.SettingsRestartKeys); len(keys) > 0 {
		out = append(out, check{Name: "settings", Status: checkWarn,
			Message: "the daemon uses the old value of: " + clean(strings.Join(keys, ", ")),
			Hint:    "These settings apply after a restart. Run: " + a.restartText(cl)})
	}
	return out
}

// checkOrgPolicy checks the organisation policy of the daemon. With none, it
// has no line.
func checkOrgPolicy(info *api.SystemInfo) []check {
	if info.OrgPolicy == nil {
		return nil
	}
	c := check{Name: "organisation policy"}
	switch st := info.OrgPolicy.State; st {
	case api.OrgPolicyStateNone, "":
		return nil
	case api.OrgPolicyStateActive:
		c.Status, c.Message = checkOK, "active"
		if name := str(info.OrgPolicy.Name); name != "" {
			c.Message += ": " + clean(truncate(name, 80))
		}
	default:
		c.Status, c.Message = checkFail, clean(string(st))+". The daemon refuses new sandboxes and denies all network traffic."
		c.Hint = orgAdminHint
	}
	return []check{c}
}
