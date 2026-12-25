package sandbox

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	goruntime "runtime"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"golang.org/x/sys/cpu"

	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/workspace"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The official agent templates are not published. The daemon makes each one
// on the host at its first use: it downloads the base image and the pinned
// files of the agent, and adds one layer with these files to the base image
// (templates.Store.Derive and package agentlayer). It runs no program of
// the agent and needs no Docker. The daemon never pulls a reference with an
// official name: the registry host of the name does not resolve.
//
// The name of a template is a hash of what goes into it. So the daemon
// makes only the templates of its own version, on the base image of the
// settings or a base template (basetemplates.go), with the pinned version of
// the agent or a version that this computer used before (agentversions.go).

// layerMaker writes the layer of an official agent template.
// agentlayer.Maker implements it.
type layerMaker interface {
	Write(ctx context.Context, l *officialtemplates.Layer, w io.Writer, progress func(string)) error
}

// officialTemplate returns the official agent template with the name ref and
// its base image: the template with the pinned version of the agent, or with
// one of the record of the agent versions. ok is false when the daemon
// cannot make a template with this name.
func (m *manager) officialTemplate(ref string) (_ officialtemplates.Template, base string, ok bool) {
	name, _, _ := officialtemplates.ParseRef(ref)
	tp, ok := officialtemplates.Lookup(name)
	if !ok {
		return officialtemplates.Template{}, "", false
	}
	all := m.versions.All(tp)
	for _, base := range baseImages(m.settings()) {
		for _, t := range all {
			if t.HasRef(ref, base) {
				return t, base, true
			}
		}
	}
	return officialtemplates.Template{}, "", false
}

// checkOfficial returns an error when ref is the name of an official agent
// template that the template store does not have and that the daemon cannot
// make: a name of another Sandpit version or of another base image. A
// reference that is not an official name gives nil.
func (m *manager) checkOfficial(ref string) *Error {
	if _, _, ok := officialtemplates.ParseRef(ref); !ok || m.hasTemplate(ref) {
		return nil
	}
	if _, _, ok := m.officialTemplate(ref); ok {
		return nil
	}
	return officialStale(ref)
}

// checkOfficialWorktree is checkOfficial for a create with the worktree
// branch of the repository repo. It runs before git makes the worktree, so
// that a refused create leaves no worktree and no branch. When the worktree
// exists, a sandbox for it can exist too, so it returns nil: create then
// checks the template after the reuse lookup. It also returns nil for a
// branch name that makeWorktree refuses, so that the user gets that error.
func (m *manager) checkOfficialWorktree(ref string, repo workspace.Info, branch string) *Error {
	xerr := m.checkOfficial(ref)
	if xerr == nil || !plausibleBranch(branch) {
		return nil
	}
	if fi, err := os.Stat(predictWorktree(repo, branch)); err == nil && fi.IsDir() {
		return nil
	}
	return xerr
}

// officialStale returns the error for the name ref of an official agent
// template of another Sandpit version or base image.
func officialStale(ref string) *Error {
	name, _, _ := officialtemplates.ParseRef(ref)
	tp, _ := officialtemplates.Lookup(name)
	return newError(CodeNotFound,
		fmt.Sprintf("Use the %s template of this Sandpit version: remove the template reference, or get the template with sandpit template build --official %s", tp.Name, tp.Name),
		"the official template %s is not on this host; the name is not the one of this Sandpit version and base image", cleanText(ref, 256))
}

// hasTemplate tells if the template store has the template ref.
func (m *manager) hasTemplate(ref string) bool {
	if m.tpl == nil {
		return false
	}
	_, err := m.tpl.Get(ref)
	return err == nil
}

// makeOfficial makes the official agent template tp on the base image base
// and puts it into the template store. When the store has the template, it
// returns it. With refresh, it looks for a new base image first. ref is the
// name of tp on base (officialTemplate). officialError maps the error.
func (m *manager) makeOfficial(ctx context.Context, tp officialtemplates.Template, ref, base string, refresh bool, opts templates.PullOptions, progress func(string)) (*templates.Template, error) {
	l, err := tp.Layer(officialtemplates.Platform{Arch: goruntime.GOARCH, AVX2: cpu.X86.HasAVX2})
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot make the official template %s: %s", tp.Name, cleanText(err.Error(), maxErrText))
	}
	return m.tpl.Derive(ctx, templates.DeriveOptions{
		Base: base, BaseDigest: basePin(base), Ref: ref, Key: l.Key(), Title: "the " + tp.Name + " layer",
		Layer: func(ctx context.Context, w io.Writer, progress func(string)) error {
			return m.layers.Write(ctx, l, w, progress)
		},
		Config: func(c *v1.Config) {
			c.User, c.WorkingDir, c.Shell = l.Config.User, l.Config.Workdir, l.Config.Shell
			maps.Copy(c.Labels, l.Config.Labels)
		},
		CreatedBy: "sandpit official template " + tp.Name,
		Refresh:   refresh, Artefacts: opts,
	}, progress)
}

// fetchText returns the progress text of a pull of ref: the daemon makes an
// official agent template and pulls each other one.
func fetchText(ref string) string {
	if _, _, ok := officialtemplates.ParseRef(ref); ok {
		return "making the template " + ref
	}
	return "pulling the template " + ref
}

// officialError maps an error of makeOfficial.
func officialError(tp officialtemplates.Template, base string, err error) error {
	var xerr *Error
	if errors.As(err, &xerr) && (xerr.Code == CodeNotImplemented || xerr.Code == CodeInternal) {
		// The error of a host with no backend (NoBackendError), or of
		// makeOfficial.
		return xerr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	retry := "sandpit template build --official " + tp.Name
	if isDiskFull(err) {
		return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
			"not enough free disk space to make the official template %s: %s", tp.Name, cleanText(err.Error(), maxErrText))
	}
	var le *agentlayer.Error
	if !errors.As(err, &le) {
		// The base image: the registry gives the same errors as for a pull.
		e := pullError(base, err)
		e.Message = fmt.Sprintf("cannot make the official template %s: %s", tp.Name, cleanText(err.Error(), maxErrText))
		switch e.Code {
		case CodeNotFound:
			e.Hint = "The registry does not have the base image " + base + ". Check the setting templates.base_image."
			if basePin(base) != "" {
				e.Hint = goneHint(base)
			}
		case CodeUnavailable:
			e.Hint = "Check that this computer can connect to the registry of the base image " + base + ". Then try again: " + retry
		}
		return e
	}
	hint := downloadHint(le, "try again: "+retry)
	other := !isPinned(tp)
	switch le.Reason {
	case agentlayer.ReasonStatus:
		if le.Status == http.StatusNotFound || le.Status == http.StatusGone {
			hint = "The vendor does not have this version any more. Upgrade Sandpit."
			if other {
				hint = "The vendor does not have this version any more. Use another version: " + pinnedCommand(tp)
			}
		}
	case agentlayer.ReasonChecksum:
		hint = "A proxy or a filter in the network can change a download. Try again in another network: " + retry
	case agentlayer.ReasonContent:
		hint = "This is an error in Sandpit. Tell the Sandpit project about it."
		if other {
			hint = "This version of Sandpit cannot use this version of the agent. Upgrade Sandpit, or use the version that Sandpit was tested with: " + pinnedCommand(tp)
		}
	}
	return newError(CodeUnavailable, hint, "cannot make the official template %s: %s", tp.Name, cleanText(le.Error(), maxErrText))
}

// downloadHint returns the hint for a failed download of a vendor. retry is
// the text of the last step, for example "try again: sandpit run codex".
func downloadHint(le *agentlayer.Error, retry string) string {
	switch le.Reason {
	case agentlayer.ReasonNetwork:
		var ce *tls.CertificateVerificationError
		if errors.As(le, &ce) {
			// Many company proxies make their own certificates. The daemon
			// reads the trusted certificates only when it starts.
			return "This computer does not trust the certificate of " + le.Host + ". When a proxy or a firewall in your network makes its own certificates, add its CA certificate to the trusted certificates of this computer. Start the daemon again, then " + retry
		}
		return fmt.Sprintf("Check that this computer can connect to %s. Behind a proxy, set HTTPS_PROXY for the daemon (see docs/troubleshooting.md). Then %s", le.Host, retry)
	case agentlayer.ReasonRedirect:
		return "Upgrade Sandpit. If you have the newest version, tell the Sandpit project about this error."
	}
	return "Check the network, then " + retry
}
