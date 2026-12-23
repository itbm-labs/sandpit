package mcpserve

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// The file tools: file_read and file_write.

// Limits of the file tools.
const (
	defaultReadBytes = 256 << 10
	maxReadBytes     = 4 << 20
	maxWriteBytes    = 4 << 20
	maxGuestPath     = 4096
	// maxTarSkip is the largest number of global header entries before
	// the file entry of a tar stream.
	maxTarSkip = 8
)

func init() {
	// file_read changes nothing, but it needs the run scope: the daemon
	// gives the files of a sandbox (getFiles) only to the run scope,
	// because they can hold the content of the host workspace.
	register("file_read", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "file_read",
			Description: "Read a file in a sandbox. The path is an absolute path in the sandbox. " +
				"With encoding text, the file must be UTF-8 text. Use encoding base64 for other files.",
			Annotations: readOnly("Read a file"),
		}, s.fileRead)
	})
	register("file_write", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "file_write",
			Description: "Write a file in a sandbox, at most 4 MiB. The path is an absolute path in the sandbox. " +
				"The call replaces a file that exists. The owner of the file is the agent user.",
			Annotations: changes("Write a file", true, true),
		}, s.fileWrite)
	})
}

type fileReadIn struct {
	Name     string `json:"name" jsonschema:"The name or the ID of the sandbox."`
	Path     string `json:"path" jsonschema:"The absolute path of the file in the sandbox."`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"The largest number of bytes to read, at most 4194304. The default is 262144."`
	Encoding string `json:"encoding,omitempty" jsonschema:"text or base64. The default is text."`
}

type fileReadOut struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Encoding  string `json:"encoding"`
	Size      int64  `json:"size" jsonschema:"The size of the file in bytes."`
	Truncated bool   `json:"truncated,omitempty" jsonschema:"True when the file is larger than max_bytes, so the content is only its start."`
	Mode      string `json:"mode" jsonschema:"The permission bits in octal, for example 0644."`
	ModTime   string `json:"mod_time,omitempty"`
	Replaced  int    `json:"replaced,omitempty" jsonschema:"The number of control characters that the text has as U+FFFD."`
}

func (s *Server) fileRead(ctx context.Context, in fileReadIn) (fileReadOut, error) {
	if err := checkName(in.Name); err != nil {
		return fileReadOut{}, err
	}
	p, err := checkGuestPath(in.Path)
	if err != nil {
		return fileReadOut{}, err
	}
	limit := int64(defaultReadBytes)
	switch {
	case in.MaxBytes < 0 || in.MaxBytes > maxReadBytes:
		return fileReadOut{}, toolError("max_bytes must be from 1 to %d", maxReadBytes)
	case in.MaxBytes > 0:
		limit = int64(in.MaxBytes)
	}
	enc, err := checkEncoding(in.Encoding)
	if err != nil {
		return fileReadOut{}, err
	}
	// The read stops after the first entry: cancel the rest of the
	// stream.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rc, err := s.c.CopyFrom(ctx, in.Name, p, true)
	if err != nil {
		return fileReadOut{}, err
	}
	defer rc.Close()
	f, err := readOneFile(rc, limit)
	if err != nil {
		return fileReadOut{}, toolError("cannot read %s: %v", cleanText(p, 512), err)
	}
	out := fileReadOut{
		Path:      cleanText(p, maxGuestPath),
		Encoding:  enc,
		Size:      f.size,
		Truncated: f.truncated,
		Mode:      fmt.Sprintf("%04o", f.mode&0o7777),
		ModTime:   timeText(&f.modTime),
	}
	if enc == "base64" {
		out.Content = base64.StdEncoding.EncodeToString(f.data)
		return out, nil
	}
	text, replaced, ok := cleanFileText(f.data, f.truncated)
	if !ok {
		return fileReadOut{}, toolError("%s is not UTF-8 text: read it with encoding base64", cleanText(p, 512))
	}
	out.Content, out.Replaced = text, replaced
	return out, nil
}

// oneFile is the file of a tar stream that readOneFile read.
type oneFile struct {
	data      []byte
	size      int64
	mode      int64
	modTime   time.Time
	truncated bool
}

// readOneFile reads the first file of a tar stream from the guest, and at
// most limit bytes of its content. It skips at most maxTarSkip global
// headers. The first other entry must be a regular file. The stream is
// untrusted: the size in the header can be wrong, so the content must
// have at least the bytes that the header and the limit give.
func readOneFile(r io.Reader, limit int64) (oneFile, error) {
	if limit <= 0 {
		return oneFile{}, errors.New("the read limit must be positive")
	}
	tr := tar.NewReader(r)
	for skipped := 0; ; skipped++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return oneFile{}, errors.New("no such file")
		}
		if err != nil {
			return oneFile{}, fmt.Errorf("bad tar stream from the sandbox: %s", cleanErr(err))
		}
		switch hdr.Typeflag {
		case tar.TypeXGlobalHeader:
			if skipped >= maxTarSkip {
				return oneFile{}, errors.New("bad tar stream from the sandbox: too many global headers")
			}
			continue
		case tar.TypeReg:
		case tar.TypeDir:
			return oneFile{}, errors.New("it is a folder")
		case tar.TypeSymlink:
			return oneFile{}, errors.New("it is a symbolic link that the sandbox cannot follow")
		default:
			return oneFile{}, errors.New("it is not a regular file")
		}
		if hdr.Size < 0 {
			return oneFile{}, errors.New("bad tar stream from the sandbox: bad size")
		}
		want := min(hdr.Size, limit)
		data, err := io.ReadAll(io.LimitReader(tr, want))
		if err != nil {
			return oneFile{}, fmt.Errorf("bad tar stream from the sandbox: %s", cleanErr(err))
		}
		if int64(len(data)) < want {
			return oneFile{}, errors.New("bad tar stream from the sandbox: the file data ends early")
		}
		return oneFile{
			data:      data,
			size:      hdr.Size,
			mode:      hdr.Mode,
			modTime:   hdr.ModTime,
			truncated: hdr.Size > limit,
		}, nil
	}
}

type fileWriteIn struct {
	Name     string `json:"name" jsonschema:"The name or the ID of the sandbox."`
	Path     string `json:"path" jsonschema:"The absolute path of the file in the sandbox."`
	Content  string `json:"content" jsonschema:"The content of the file, at most 4 MiB after decoding."`
	Encoding string `json:"encoding,omitempty" jsonschema:"text or base64. The default is text."`
	Mode     string `json:"mode,omitempty" jsonschema:"The permission bits in octal, for example 0644 or 0755. The default is 0644."`
	Parents  bool   `json:"parents,omitempty" jsonschema:"Make the missing parent folders. Without parents, the folder of the file must exist."`
}

type fileWriteOut struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes" jsonschema:"The number of bytes written."`
	Mode  string `json:"mode"`
}

func (s *Server) fileWrite(ctx context.Context, in fileWriteIn) (fileWriteOut, error) {
	if err := checkName(in.Name); err != nil {
		return fileWriteOut{}, err
	}
	p, err := checkGuestPath(in.Path)
	if err != nil {
		return fileWriteOut{}, err
	}
	if p == "/" {
		return fileWriteOut{}, toolError("path must name a file, not the root folder")
	}
	enc, err := checkEncoding(in.Encoding)
	if err != nil {
		return fileWriteOut{}, err
	}
	mode := int64(0o644)
	if in.Mode != "" {
		mode, err = parseMode(in.Mode)
		if err != nil {
			return fileWriteOut{}, err
		}
	}
	data := []byte(in.Content)
	if enc == "base64" {
		if base64.StdEncoding.DecodedLen(len(in.Content)) > maxWriteBytes+3 {
			return fileWriteOut{}, toolError("content has more than %d bytes", maxWriteBytes)
		}
		if data, err = base64.StdEncoding.DecodeString(in.Content); err != nil {
			return fileWriteOut{}, toolError("content is not valid base64")
		}
	}
	if len(data) > maxWriteBytes {
		return fileWriteOut{}, toolError("content has more than %d bytes", maxWriteBytes)
	}
	// A folder at the path stays: the guest would replace an empty folder
	// with the file.
	switch hdr, err := s.c.Stat(ctx, in.Name, p, false); {
	case err == nil && hdr.Typeflag == tar.TypeDir:
		return fileWriteOut{}, toolError("%s is a folder", cleanText(p, 512))
	case err != nil && !client.IsNotFound(err):
		return fileWriteOut{}, err
	}
	into, name := path.Dir(p), path.Base(p)
	if in.Parents {
		// The guest makes the missing parents of an entry, relative to
		// the folder of the copy.
		into, name = "/", strings.TrimPrefix(p, "/")
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Mode:     mode,
		Size:     int64(len(data)),
		ModTime:  time.Now().UTC().Truncate(time.Second),
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fileWriteOut{}, toolError("cannot write the tar stream: %v", cleanErr(err))
	}
	if _, err := tw.Write(data); err != nil {
		return fileWriteOut{}, toolError("cannot write the tar stream: %v", cleanErr(err))
	}
	if err := tw.Close(); err != nil {
		return fileWriteOut{}, toolError("cannot write the tar stream: %v", cleanErr(err))
	}
	if err := s.c.CopyTo(ctx, in.Name, into, &buf); err != nil {
		if client.IsNotFound(err) && !in.Parents {
			return fileWriteOut{}, fmt.Errorf("%w (set parents to make the missing folders)", err)
		}
		return fileWriteOut{}, err
	}
	return fileWriteOut{Path: cleanText(p, maxGuestPath), Bytes: len(data), Mode: fmt.Sprintf("%04o", mode)}, nil
}

// checkGuestPath checks an absolute path in the sandbox and returns it
// clean.
func checkGuestPath(p string) (string, error) {
	switch {
	case p == "":
		return "", toolError("path is required: give an absolute path in the sandbox")
	case !strings.HasPrefix(p, "/"):
		return "", toolError("path must be an absolute path in the sandbox")
	case len(p) > maxGuestPath:
		return "", toolError("path is longer than %d bytes", maxGuestPath)
	case strings.IndexByte(p, 0) >= 0:
		return "", toolError("path has a NUL byte")
	}
	return path.Clean(p), nil
}

// checkEncoding checks an encoding argument and returns it with the
// default.
func checkEncoding(enc string) (string, error) {
	switch enc {
	case "", "text":
		return "text", nil
	case "base64":
		return "base64", nil
	}
	return "", toolError("encoding must be text or base64")
}

// parseMode reads permission bits in octal: "644", "0644" or "0o644".
func parseMode(s string) (int64, error) {
	t := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0o"), "0O")
	v, err := strconv.ParseInt(t, 8, 64)
	if err != nil || t == "" || v < 0 || v > 0o777 {
		return 0, toolError("mode must be permission bits in octal, from 0000 to 0777, for example 0644")
	}
	return v, nil
}
