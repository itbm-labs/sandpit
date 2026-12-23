package client

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// CopyFrom returns a tar stream of path in a sandbox. The top entry has the
// base name of path. The caller must close the stream.
//
// The stream comes from the guest, so it is untrusted, and nothing makes
// the guest keep to one top entry. Write it to the host only with
// ExtractTar, and set ExtractOptions.Rename to the expected top name (the
// base name of path, a new name, or "." for the contents). With an empty
// Rename, the stream can write any name in the target folder.
func (c *Client) CopyFrom(ctx context.Context, sandbox, path string, followLinks bool) (io.ReadCloser, error) {
	params := &api.GetFilesParams{Path: path}
	if followLinks {
		params.FollowLinks = &followLinks
	}
	resp, err := c.api.GetFiles(ctx, sandbox, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// CopyTo sends a tar stream to a sandbox. The guest extracts it into the
// folder path.
func (c *Client) CopyTo(ctx context.Context, sandbox, path string, tarStream io.Reader) error {
	resp, err := c.api.PutFilesWithBody(ctx, sandbox, &api.PutFilesParams{Path: path}, "application/x-tar", tarStream)
	if err != nil {
		return c.transportErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readError(resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return nil
}

// Stat returns the tar header of path in a sandbox, with no file data. It
// reads only the first entry of the tar stream. It returns an *Error with
// the code not_found when path does not exist.
func (c *Client) Stat(ctx context.Context, sandbox, path string, followLinks bool) (*tar.Header, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rc, err := c.CopyFrom(ctx, sandbox, path, followLinks)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, &Error{Status: http.StatusNotFound, Code: CodeNotFound, Message: fmt.Sprintf("%s: no such file or folder in the sandbox", path)}
		}
		if err != nil {
			return nil, fmt.Errorf("read the tar stream from the sandbox: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		return hdr, nil
	}
}
