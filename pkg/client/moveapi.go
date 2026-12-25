package client

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the calls that move a sandbox or a template between
// daemons: the import of a template from a tar stream, and the export and
// the import of a sandbox as a move bundle (the format sandpit-move/1).
// A bundle and an image stream are untrusted data for the daemon that
// reads them: it checks each name, size and digest.
//
// ImportTemplate and ImportSandbox send no Idempotency-Key, and they do
// not send the request again after a network error, because the body is a
// stream that the client reads only once.

// ImportTemplateOptions configure ImportTemplate.
type ImportTemplateOptions struct {
	// Format is the format of the stream: docker-archive (the output of
	// docker save) or oci-layout (an OCI image layout in a tar stream). It
	// is required.
	Format api.ImportTemplateParamsFormat
	// Tag is the reference of the new template, for example
	// "my-template:1". Empty means the reference in the stream.
	Tag string
}

// ImportTemplate starts the operation that reads an image from a tar
// stream and keeps it as a template (the kind template.import). The client
// sends r as the request body (application/x-tar). Use Wait to wait for
// the template, and CancelOperation to stop the import.
func (c *Client) ImportTemplate(ctx context.Context, r io.Reader, o ImportTemplateOptions) (*api.Operation, error) {
	if !o.Format.Valid() {
		return nil, fmt.Errorf("the template import format must be %s or %s, not %q",
			api.ImportTemplateParamsFormatDockerArchive, api.ImportTemplateParamsFormatOciLayout, o.Format)
	}
	params := &api.ImportTemplateParams{Format: o.Format}
	if o.Tag != "" {
		params.Tag = &o.Tag
	}
	resp, err := c.api.ImportTemplateWithBodyWithResponse(ctx, params, "application/x-tar", r)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
}

// ExportManifest gets the move manifest of a sandbox: the first member of
// the bundle of ExportSandbox. Send it to CheckImport on the target daemon
// before you move the sandbox. The manifest has the names of secrets,
// never their values.
func (c *Client) ExportManifest(ctx context.Context, id string) (*api.SandboxBundleManifest, error) {
	resp, err := c.api.GetSandboxExportManifestWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// ExportOptions configure ExportSandbox.
type ExportOptions struct {
	// NoTemplate leaves the template of the sandbox out of the bundle. Use
	// it when the target daemon has the template.
	NoTemplate bool
	// Disk is the form of the disk: rootfs-layer or disk-image. Empty
	// means the default of the backend.
	Disk api.ExportSandboxParamsDisk
}

// ExportSandbox returns a stopped sandbox as a move bundle: a tar stream
// in the format sandpit-move/1. The caller must close the stream. A
// sandbox that is not stopped gives an *Error with the code conflict. The
// bundle never has secret values. The daemon sends the bundle as it reads
// the disk, so an error in the middle breaks the connection, and a read of
// the stream returns an error. Do not import a bundle whose read failed.
func (c *Client) ExportSandbox(ctx context.Context, id string, o ExportOptions) (io.ReadCloser, error) {
	params := &api.ExportSandboxParams{}
	if o.NoTemplate {
		f := false
		params.Template = &f
	}
	if o.Disk != "" {
		d := o.Disk
		params.Disk = &d
	}
	resp, err := c.api.ExportSandbox(ctx, id, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// CheckImport checks a move manifest against this daemon, and tells what
// an import would do. It changes nothing. Each problem of the plan stops
// the import.
func (c *Client) CheckImport(ctx context.Context, req api.SandboxImportCheck) (*api.SandboxImportPlan, error) {
	return withRetry(ctx, func(key string) (*api.SandboxImportPlan, error) {
		resp, err := c.api.CheckSandboxImportWithResponse(ctx, &api.CheckSandboxImportParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// ImportOptions configure ImportSandbox. An empty field means the value
// of the manifest.
type ImportOptions struct {
	// Name is the name of the new sandbox.
	Name string
	// Workspace is the absolute path of the workspace on the host of the
	// daemon.
	Workspace string
	// Backend is the backend of the new sandbox.
	Backend string
	// DropMounts leaves out the extra mounts of the sandbox.
	DropMounts bool
	// AllowSensitive accepts a workspace or a mount that is the home folder
	// of the user, that holds it, or that has keys or logins.
	AllowSensitive bool
	// Start starts the sandbox after the import.
	Start bool
}

// ImportSandbox starts the operation that makes a sandbox from a move
// bundle (the kind sandbox.import). The client sends r as the request body
// (application/x-tar). Secrets do not move: set them again on this host.
// Use Wait to wait for the sandbox, and CancelOperation to stop the
// import.
func (c *Client) ImportSandbox(ctx context.Context, r io.Reader, o ImportOptions) (*api.Operation, error) {
	params := &api.ImportSandboxParams{}
	if o.Name != "" {
		params.Name = &o.Name
	}
	if o.Workspace != "" {
		params.Workspace = &o.Workspace
	}
	if o.Backend != "" {
		params.Backend = &o.Backend
	}
	if o.DropMounts {
		params.DropMounts = &o.DropMounts
	}
	if o.AllowSensitive {
		params.AllowSensitiveFolders = &o.AllowSensitive
	}
	if o.Start {
		params.Start = &o.Start
	}
	resp, err := c.api.ImportSandboxWithBodyWithResponse(ctx, params, "application/x-tar", r)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON202, resp.HTTPResponse, resp.Body)
}
