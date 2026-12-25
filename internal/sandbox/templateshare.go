package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// The export and the push of a template. Both give the image to another
// host, so the manager first scans it for secret values, as a template save
// does. An image that a user built or imported had no scan before.

// ExportTemplate writes a template to w as an image archive, which is an OCI
// image layout and also a Docker archive. key is an ID, a digest or a
// reference.
//
// Before the first byte, the manager looks in the whole image for the
// values of all stored secrets, for the placeholders of the sandboxes and
// for the OAuth placeholders. A finding gives CodeConflict. The error names
// at most 20 paths, and never a value. When the manager cannot check the
// image, also because it cannot read a stored secret, it writes nothing.
func (m *Manager) ExportTemplate(ctx context.Context, key string, w io.Writer) error {
	return m.impl.exportTemplate(ctx, key, w)
}

// PushTemplate starts an operation of the kind OpTemplatePush, which copies
// a template to a registry with the registry credentials of the host user.
// dest is the reference in the registry, with the tag "latest" as the
// default. The operation makes the check of ExportTemplate first.
// CancelOperation cancels it.
func (m *Manager) PushTemplate(_ context.Context, key, dest string) (*Operation, error) {
	return m.impl.pushTemplate(key, dest)
}

// sharedTemplate returns the template key for an export or a push. The
// caller holds the template until it calls release.
func (m *manager) sharedTemplate(ctx context.Context, key string) (t *templates.Template, release func(), err error) {
	if m.tpl == nil {
		return nil, nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if strings.TrimSpace(key) == "" {
		return nil, nil, errInvalid("Give a template ID, digest or reference.", "no template")
	}
	t, release, err = m.tpl.Acquire(ctx, key)
	switch {
	case errors.Is(err, templates.ErrNotFound):
		return nil, nil, newError(CodeNotFound, "List the templates with: sandpit template ls", "no template %s", quoteKey(key))
	case err != nil:
		return nil, nil, asError(err, CodeInternal)
	case t.Kit != nil:
		release()
		return nil, nil, errInvalid("Give a template of the list: sandpit template ls", "%s is a kit or the image of a sandbox with kits, not a template", quoteKey(key))
	}
	return t, release, nil
}

// shareScanner makes the scanner of an export: the values of all stored
// secrets of all scopes, and the placeholders. An error means that the
// check is not possible.
func (m *manager) shareScanner() (*savelayer.Scanner, error) {
	var ps scanPatterns
	if m.sec != nil {
		list, err := m.sec.List()
		if err != nil {
			return nil, newError(CodeUnavailable, "Correct the secret store, then try again: sandpit doctor",
				"cannot check the template for secrets, because the secret store does not give its list: %s", cleanText(err.Error(), maxErrText))
		}
		var unread []string
		for _, en := range list {
			v, err := m.sec.Get(en.Scope, en.Name)
			switch {
			case err == nil:
				ps.addSecret(cleanText(en.Name, 64), v)
			case errors.Is(err, secrets.ErrNotFound):
				// The secret is gone.
			default:
				// For example a locked keychain, or a credential helper that
				// does not answer. The image can have the value.
				m.log.Warn("a secret has no value for the check of a template", "scope", en.Scope, "name", en.Name, "err", err)
				unread = append(unread, cleanText(en.Name, 64)+" ("+cleanText(en.Scope, 64)+")")
			}
		}
		if len(unread) > 0 {
			ps.scanner() // It clears the values.
			return nil, newError(CodeUnavailable,
				"Unlock the keychain or the password manager, then try again. If you do not need a secret any more, remove it with: sandpit secret rm",
				"cannot check the template for secrets, because the daemon cannot read the value of: %s", listNames(unread))
		}
	}
	m.addPlaceholders(&ps, "")
	return ps.scanner(), nil
}

// checkShared scans a template before it leaves the host.
func (m *manager) checkShared(ctx context.Context, t *templates.Template, name string, progress func(string)) error {
	sc, err := m.shareScanner()
	if err != nil {
		return err
	}
	res, err := m.tpl.Scan(ctx, t.Digest, sc, progress)
	switch {
	case ctx.Err() != nil:
		return asError(context.Cause(ctx), CodeUnavailable)
	case err != nil:
		return newError(CodeConflict, "Pull or build the template again.", "cannot check the template %s for secrets: %s", name, saveText(sc, err.Error()))
	case len(res.Findings) > 0:
		return newError(CodeConflict, "Build the template again with no secret in it. Give a secret to a build step with: sandpit template build --secret",
			"%s", findingsText("the template "+name, sc, res))
	}
	return nil
}

func (m *manager) exportTemplate(ctx context.Context, key string, w io.Writer) error {
	t, release, err := m.sharedTemplate(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	if err := m.checkShared(ctx, t, cleanText(key, 256), nil); err != nil {
		return err
	}
	if at, err := m.tpl.Get(key); err != nil || at.Digest != t.Digest {
		// The tag moved during the scan.
		return newError(CodeConflict, "Try again.", "the template %s changed during the export", cleanText(key, 256))
	}
	return m.tpl.WriteArchive(ctx, key, w)
}

func (m *manager) pushTemplate(key, dest string) (*Operation, error) {
	norm, err := templates.ParseDestination(dest)
	if err != nil {
		return nil, errInvalid("Give a registry reference, for example ghcr.io/acme/my-template:1.",
			"bad destination %q: %s", cleanText(dest, 256), cleanText(err.Error(), maxErrText))
	}
	// Find the template before the operation, so that a wrong name is an
	// error at once.
	t, release, err := m.sharedTemplate(m.ctx, key)
	if err != nil {
		return nil, err
	}
	release()
	return m.runOp(OpTemplatePush, norm, "", func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		progress := m.progress(opID, "")
		t, release, err := m.sharedTemplate(ctx, t.Digest)
		if err != nil {
			return nil, nil, err
		}
		defer release()
		if err := m.checkShared(ctx, t, cleanText(key, 256), progress); err != nil {
			return nil, nil, err
		}
		progress("pushing to " + norm)
		if err := m.tpl.Push(ctx, t.Digest, norm, progress); err != nil {
			return nil, nil, templatePushError(ctx, norm, err)
		}
		return nil, t, nil
	})
}

// templatePushError maps an error of a template push.
func templatePushError(ctx context.Context, dest string, err error) error {
	if ctx.Err() != nil {
		return asError(context.Cause(ctx), CodeUnavailable)
	}
	msg := fmt.Sprintf("cannot push the template to %s: %s", dest, cleanText(err.Error(), maxErrText))
	var te *transport.Error
	if errors.As(err, &te) && (te.StatusCode == 401 || te.StatusCode == 403 || te.StatusCode == 404) {
		host, _, _ := strings.Cut(dest, "/")
		return &Error{Code: CodeForbidden, Message: msg,
			Hint: "Check the name. Log in on the daemon host with an account that can write to the repository (docker login " + host + "), then try again."}
	}
	return &Error{Code: CodeUnavailable, Message: msg, Hint: "Check the registry and the network, then try again."}
}
