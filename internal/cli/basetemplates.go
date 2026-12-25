package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The base templates slim, docker and full: see package officialtemplates.
// The daemon resolves their short names in the template of a create and of
// a template pull. The CLI resolves them for the builder sandbox.

// baseFlagHelp is the help of --base for the builder sandbox.
const baseFlagHelp = "template of the builder sandbox: docker, full or an image that has Docker (default templates.base_image of the settings, but docker in the place of slim)"

// checkBaseTemplate returns an error when template is the short name of a
// base template and the daemon is too old to know it: that daemon pulls the
// image with that name from Docker Hub.
func (a *app) checkBaseTemplate(ctx context.Context, c *client.Client, template string) error {
	b, ok := officialtemplates.LookupBase(template)
	if !ok {
		return nil
	}
	info, err := c.SystemInfo(ctx)
	if err != nil || slices.Contains(strs(info.Features), api.FeatureBaseTemplates) {
		// The next request gives the error of a daemon that does not
		// answer.
		return nil
	}
	return oldDaemonError(c, info.Version, "does not know the base template "+b.Name+" of this CLI")
}

// officialError returns the error of the CLI for the error err of a create.
// An older daemon does not make the official agent templates. It refuses the
// create, with a hint for the CLI of its own version that does not help the
// user of this CLI.
func (a *app) officialError(ctx context.Context, c *client.Client, err error) error {
	if !client.IsNotFound(err) || !strings.Contains(apiMessage(err), officialtemplates.Registry+"/") {
		return err
	}
	info, ierr := c.SystemInfo(ctx)
	if ierr != nil || slices.Contains(strs(info.Features), api.FeatureOfficialTemplates) {
		return err
	}
	return oldDaemonError(c, info.Version, "cannot make the official templates of this CLI")
}

// oldDaemonError is the error for a daemon with the version v that lacks a
// function of the CLI. what tells what the daemon does not do.
func oldDaemonError(c *client.Client, v, what string) error {
	e := &cmdError{
		msg:  fmt.Sprintf("the daemon has version %s, which %s (version %s)", clean(v), what, version.Version),
		hint: "Start the daemon again, so that it has the version of the CLI: sandpit daemon stop, then sandpit daemon start",
	}
	if c.Remote() {
		e.hint = "Install the Sandpit version of this CLI on the server, and start its daemon again."
	}
	return e
}

// builderTemplate returns the reference of the template of the builder
// sandbox. base is the value of --base, or "" when the user did not give
// it, and setting is templates.base_image of the daemon.
func builderTemplate(cmd *cobra.Command, base, setting string) (string, error) {
	if strings.TrimSpace(base) == "" {
		return officialtemplates.BuilderImage(setting), nil
	}
	ref := officialtemplates.BaseImage(base)
	if b, ok := officialtemplates.BaseByRef(ref); ok && b.Name == officialtemplates.BaseSlim {
		return "", usagef(cmd, "the base template %s has no Docker, so a builder sandbox cannot use it: use --base %s", b.Name, officialtemplates.BaseDocker)
	}
	return ref, nil
}

// lacksBase tells if the sandbox sb starts from a base template that has
// less than the base template with the short name template.
func lacksBase(sb *api.Sandbox, template string) bool {
	b, ok := officialtemplates.LookupBase(template)
	return ok && !officialtemplates.BaseCovers(str(sb.Template.Base), b.Name)
}

// lacksBaseText is the warning of sandpit run for a sandbox that exists and
// that lacks a part of the base template template.
func lacksBaseText(sb *api.Sandbox, template string) string {
	name := clean(sb.Name)
	s := fmt.Sprintf("sandbox %s exists with the base template %s, so --template %s has no effect.", name, clean(str(sb.Template.Base)), strings.TrimSpace(template))
	if strings.TrimSpace(template) == officialtemplates.BaseDocker {
		return s + " To add Docker to it, run: sandpit exec -u root " + name + " -- sandpit-add-docker"
	}
	return s + " Remove it first to change the template: sandpit rm -f " + name
}
