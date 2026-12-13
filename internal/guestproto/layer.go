package guestproto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"
)

// Layer export.
//
// An export VM reads the read-write disk of a stopped microVM sandbox and
// writes its changes as one OCI layer. The daemon boots the VM with a
// BootConfig of mode BootModeExport: one disk, no base disk, no shares and
// no network card. The guest agent of an export VM serves only hello,
// health, shutdown and OpLayerExport.
//
//   - OpLayerExport: Request.Exclude gives the guest paths to leave out.
//     After an OK Response frame, the guest writes the tar stream of the
//     layer in FrameLayerData frames (typed frames, see WriteTyped), each
//     with at most MaxLayerData bytes. At the end, it writes one
//     FrameLayerEnd frame with a LayerEnd as JSON. A frame of another type
//     ends the stream with an error.
//
// The layer comes from the guest and is untrusted. The daemon parses it
// again before it makes a template.
//
// The guest writes the stream with a LayerWriter, and the daemon reads it
// with CopyLayerStream. The daemon cleans the paths of Request.Exclude with
// CleanLayerExclude before it sends them, and the guest checks them again
// with CheckLayerExclude.

// Boot mode, operation and feature of the layer export.
const (
	// BootModeExport boots an export VM.
	BootModeExport = "export"
	// OpLayerExport writes the changes of the disk as an OCI layer.
	// Feature: FeatureLayerExport.
	OpLayerExport = "layer.export"
	// FeatureLayerExport is the feature of OpLayerExport. Only an export
	// VM lists it.
	FeatureLayerExport = "layer-export"
)

// Frame types of an OpLayerExport stream.
const (
	// FrameLayerData carries data of the tar stream.
	FrameLayerData byte = 32
	// FrameLayerEnd ends the stream. Its data is a LayerEnd as JSON.
	FrameLayerEnd byte = 33
)

// MaxLayerData is the largest data of a FrameLayerData frame.
const MaxLayerData = 256 << 10

// Limits of the layer export.
const (
	// MaxLayerExclude is the largest number of paths in Request.Exclude of
	// an OpLayerExport request.
	MaxLayerExclude = 1024
	// MaxLayerPath is the longest path in Request.Exclude and in
	// LayerEnd.Skipped, in bytes. It is the same as overlay.MaxPath.
	MaxLayerPath = 4096
	// MaxLayerSkipped is the largest number of paths in LayerEnd.Skipped.
	// It is the same as overlay.MaxSkipped.
	MaxLayerSkipped = 100
	// MaxLayerError is the longest LayerEnd.Error in bytes.
	MaxLayerError = 4096
)

// maxLayerSkippedBytes limits the sum of the lengths of the paths in
// LayerEnd.Skipped. JSON can write a byte as 6 bytes, so with this limit
// and MaxLayerError the end frame always fits in MaxFrame bytes.
const maxLayerSkippedBytes = 64 << 10

// maxLayerExcludeBytes limits the sum of the lengths of the paths in
// Request.Exclude. JSON can write a byte as 6 bytes, so with this limit
// the request always fits in MaxFrame bytes.
const maxLayerExcludeBytes = 128 << 10

// maxLayerCode is the longest LayerEnd.Code in bytes.
const maxLayerCode = 64

// Codes of LayerEnd.Code. They tell the daemon the kind of a failure, so
// that it can give the same error as the gVisor backend.
const (
	// LayerCodeRedirect tells that the upper layer has a redirect or a
	// metacopy attribute (overlay.ErrRedirect).
	LayerCodeRedirect = "redirect"
	// LayerCodeLimit tells that the layer has more entries than the limit
	// of the guest (overlay.ErrLimit).
	LayerCodeLimit = "limit"
)

// LayerEnd is the data of the FrameLayerEnd frame. The data is untrusted.
type LayerEnd struct {
	// OK tells that the guest wrote the whole layer.
	OK bool `json:"ok"`
	// Error tells why the export failed.
	Error string `json:"error,omitempty"`
	// Entries is the number of tar entries of the layer.
	Entries int64 `json:"entries"`
	// Bytes is the number of bytes of the tar stream.
	Bytes int64 `json:"bytes"`
	// Code is the kind of the failure: LayerCodeRedirect, LayerCodeLimit,
	// or empty for another failure. It is empty when OK is set.
	Code string `json:"code,omitempty"`
	// Skipped holds the paths of the entries that a layer cannot hold,
	// relative to the upper layer, for example sockets. It holds at most
	// MaxLayerSkipped paths, each of at most MaxLayerPath bytes.
	Skipped []string `json:"skipped,omitempty"`
}

// layerHeader is the size of the header of a typed frame: the length and
// the type.
const layerHeader = 5

var (
	// ErrLayerLimit tells that the layer stream has more data bytes than
	// the limit of CopyLayerStream.
	ErrLayerLimit = errors.New("the layer is larger than the size limit")
	// ErrLayerExport tells that the end frame of the guest tells a failed
	// export. CopyLayerStream then also returns the LayerEnd, with the
	// reason in LayerEnd.Error and LayerEnd.Code.
	ErrLayerExport = errors.New("the guest could not export the layer")

	// errLayerEnded is the error of a write after LayerWriter.End.
	errLayerEnded = errors.New("the layer stream has ended")
	// errLayerEOF tells that the stream ended before its end frame.
	errLayerEOF = errors.New("the layer stream ended before its end frame")
	// errBadLayerEnd is the error of an end frame that is not a valid
	// LayerEnd. It does not quote the frame.
	errBadLayerEnd = errors.New("the end frame of the layer stream is not valid")
)

// LayerWriter writes the tar stream of an OpLayerExport call as
// FrameLayerData frames. The guest agent uses it. It keeps up to
// MaxLayerData bytes and writes a frame each time that it has MaxLayerData
// bytes, so that small tar writes do not each get a frame. It is not safe
// for concurrent use.
type LayerWriter struct {
	w io.Writer
	// frame holds the header and the data of the next frame.
	frame []byte
	// n is the number of data bytes in frame.
	n int
	// total is the number of data bytes that Write took.
	total int64
	// err is the first write error. Each later call returns it.
	err   error
	ended bool
}

// NewLayerWriter returns a LayerWriter that writes the frames to w.
func NewLayerWriter(w io.Writer) *LayerWriter {
	return &LayerWriter{w: w, frame: make([]byte, layerHeader+MaxLayerData)}
}

// Write keeps the bytes of p for the next frames. It writes each full
// frame to the stream. After a write error or after End, it returns an
// error.
func (lw *LayerWriter) Write(p []byte) (int, error) {
	if lw.err != nil {
		return 0, lw.err
	}
	if lw.ended {
		return 0, errLayerEnded
	}
	written := 0
	for len(p) > 0 {
		c := copy(lw.frame[layerHeader+lw.n:], p)
		lw.n += c
		lw.total += int64(c)
		written += c
		p = p[c:]
		if lw.n == MaxLayerData {
			if err := lw.flush(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

// Flush writes the bytes that the writer keeps as one frame. It writes
// nothing when the writer keeps no bytes.
func (lw *LayerWriter) Flush() error {
	if lw.err != nil {
		return lw.err
	}
	if lw.ended {
		return errLayerEnded
	}
	return lw.flush()
}

func (lw *LayerWriter) flush() error {
	if lw.n == 0 {
		return nil
	}
	binary.BigEndian.PutUint32(lw.frame, uint32(lw.n+1))
	lw.frame[4] = FrameLayerData
	if _, err := lw.w.Write(lw.frame[:layerHeader+lw.n]); err != nil {
		lw.err = err
		return err
	}
	lw.n = 0
	return nil
}

// Bytes returns the number of data bytes that Write took.
func (lw *LayerWriter) Bytes() int64 { return lw.total }

// End writes the bytes that the writer keeps, and then the FrameLayerEnd
// frame with e. It sets e.Bytes to the number of data bytes that Write
// took. It cuts e.Error to MaxLayerError bytes and e.Code to 64 bytes, and
// it leaves out the paths of e.Skipped that do not fit the limits. With
// e.OK, it removes e.Error and e.Code. After End, Write returns an error.
func (lw *LayerWriter) End(e LayerEnd) error {
	if err := lw.Flush(); err != nil {
		return err
	}
	lw.ended = true
	e.Bytes = lw.total
	e.Error = cutUTF8(e.Error, MaxLayerError)
	e.Code = cutUTF8(e.Code, maxLayerCode)
	if e.OK {
		e.Error, e.Code = "", ""
	}
	var skipped []string
	size := 0
	for _, p := range e.Skipped {
		p = strings.ToValidUTF8(p, "�")
		if p == "" || len(p) > MaxLayerPath {
			continue
		}
		if len(skipped) == MaxLayerSkipped || size+len(p) > maxLayerSkippedBytes {
			break
		}
		skipped = append(skipped, p)
		size += len(p)
	}
	e.Skipped = skipped
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := writeTyped(lw.w, FrameLayerEnd, b); err != nil {
		lw.err = err
		return err
	}
	return nil
}

// cutUTF8 makes s valid UTF-8 and cuts it to at most max bytes, at the
// start of a character.
func cutUTF8(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// CopyLayerStream reads the frames of an OpLayerExport stream from r, after
// the OK Response, and writes the data of the tar stream to w. The daemon
// uses it. It returns the LayerEnd of the end frame.
//
// With max greater than zero, the tar stream can have at most max bytes.
// A data frame that goes over the limit stops the copy with an error that
// matches ErrLayerLimit, before the data of that frame goes to w.
//
// CopyLayerStream refuses:
//
//   - a frame of a type that is not FrameLayerData or FrameLayerEnd;
//   - an empty data frame, and a data frame of more than MaxLayerData
//     bytes;
//   - a stream that ends before its end frame;
//   - an end frame that is not valid JSON, or that has a negative count,
//     an error text of more than MaxLayerError bytes, more than
//     MaxLayerSkipped paths or a bad path in LayerEnd.Skipped;
//   - an end frame with OK and an error or a code, and an end frame with OK
//     and a byte count that is not the number of bytes of the stream.
//
// When the end frame tells a failed export, CopyLayerStream returns the
// LayerEnd and ErrLayerExport. The guest text is then in LayerEnd.Error:
// clean it before you show it. When w gives an error, CopyLayerStream
// returns an error that wraps it. With another error, the LayerEnd has
// only the number of bytes that went to w. CopyLayerStream reads nothing
// after the end frame. The errors do not quote the data of the guest.
func CopyLayerStream(r io.Reader, w io.Writer, max int64) (LayerEnd, error) {
	buf := make([]byte, MaxLayerData)
	var total int64
	var hdr [layerHeader]byte
	for {
		if _, err := io.ReadFull(r, hdr[:4]); err != nil {
			return LayerEnd{Bytes: total}, layerReadError(err)
		}
		n := binary.BigEndian.Uint32(hdr[:4])
		if n == 0 {
			return LayerEnd{Bytes: total}, errors.New("the layer stream has an empty frame")
		}
		if n > MaxFrame {
			return LayerEnd{Bytes: total}, fmt.Errorf("the layer stream has a frame of %d bytes; the limit is %d", n, MaxFrame)
		}
		if _, err := io.ReadFull(r, hdr[4:]); err != nil {
			return LayerEnd{Bytes: total}, layerReadError(err)
		}
		size := int64(n) - 1
		switch hdr[4] {
		case FrameLayerData:
			if size == 0 {
				return LayerEnd{Bytes: total}, errors.New("the layer stream has an empty data frame")
			}
			if size > MaxLayerData {
				return LayerEnd{Bytes: total}, fmt.Errorf("the layer stream has a data frame of %d bytes; the limit is %d", size, MaxLayerData)
			}
			if max > 0 && size > max-total {
				return LayerEnd{Bytes: total}, fmt.Errorf("%w of %d bytes", ErrLayerLimit, max)
			}
			data := buf[:size]
			if _, err := io.ReadFull(r, data); err != nil {
				return LayerEnd{Bytes: total}, layerReadError(err)
			}
			if _, err := w.Write(data); err != nil {
				return LayerEnd{Bytes: total}, fmt.Errorf("write the layer: %w", err)
			}
			total += size
		case FrameLayerEnd:
			data := make([]byte, size)
			if _, err := io.ReadFull(r, data); err != nil {
				return LayerEnd{Bytes: total}, layerReadError(err)
			}
			end, err := decodeLayerEnd(data, total)
			if err != nil {
				return LayerEnd{Bytes: total}, err
			}
			if !end.OK {
				return end, ErrLayerExport
			}
			return end, nil
		default:
			return LayerEnd{Bytes: total}, fmt.Errorf("the layer stream has a frame of the unknown type %d", hdr[4])
		}
	}
}

// layerReadError turns the end of the stream into errLayerEOF.
func layerReadError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errLayerEOF
	}
	return fmt.Errorf("read the layer stream: %w", err)
}

// decodeLayerEnd decodes and checks the data of an end frame. total is the
// number of data bytes of the stream.
func decodeLayerEnd(data []byte, total int64) (LayerEnd, error) {
	var end LayerEnd
	if err := json.Unmarshal(data, &end); err != nil {
		return LayerEnd{}, errBadLayerEnd
	}
	switch {
	case end.Entries < 0 || end.Bytes < 0:
		return LayerEnd{}, fmt.Errorf("%w: it has a negative count", errBadLayerEnd)
	case len(end.Error) > MaxLayerError:
		return LayerEnd{}, fmt.Errorf("%w: its error text is longer than %d bytes", errBadLayerEnd, MaxLayerError)
	case len(end.Code) > maxLayerCode:
		return LayerEnd{}, fmt.Errorf("%w: its code is longer than %d bytes", errBadLayerEnd, maxLayerCode)
	case len(end.Skipped) > MaxLayerSkipped:
		return LayerEnd{}, fmt.Errorf("%w: it has more than %d skipped paths", errBadLayerEnd, MaxLayerSkipped)
	case end.OK && (end.Error != "" || end.Code != ""):
		return LayerEnd{}, fmt.Errorf("%w: it tells a success and an error", errBadLayerEnd)
	case end.OK && end.Bytes != total:
		return LayerEnd{}, fmt.Errorf("%w: it tells %d bytes, but the stream had %d", errBadLayerEnd, end.Bytes, total)
	}
	for i, p := range end.Skipped {
		if p == "" || len(p) > MaxLayerPath {
			return LayerEnd{}, fmt.Errorf("%w: skipped path %d is empty or longer than %d bytes", errBadLayerEnd, i, MaxLayerPath)
		}
	}
	return end, nil
}

// CleanLayerExclude cleans the paths of an exclusion list for
// Request.Exclude, as overlay.WalkOptions does: each path gets a leading
// "/" and goes through path.Clean. It then checks the result with
// CheckLayerExclude. The daemon uses it before it sends the request.
func CleanLayerExclude(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, nil
	}
	out := make([]string, len(list))
	for i, p := range list {
		out[i] = path.Clean("/" + p)
	}
	if err := CheckLayerExclude(out); err != nil {
		return nil, err
	}
	return out, nil
}

// CheckLayerExclude checks the paths of Request.Exclude of an
// OpLayerExport request. The list can have at most MaxLayerExclude paths,
// with at most 128 KiB in all, so that the request fits in one frame.
// Each path must be an absolute, clean guest path of at most MaxLayerPath
// bytes, in valid UTF-8 and with no NUL byte. A path cannot be "/": the
// layer would then have no entries. The errors do not quote the paths.
func CheckLayerExclude(list []string) error {
	if len(list) > MaxLayerExclude {
		return fmt.Errorf("the request has %d exclusions; the limit is %d", len(list), MaxLayerExclude)
	}
	size := 0
	for i, p := range list {
		size += len(p)
		switch {
		case size > maxLayerExcludeBytes:
			return fmt.Errorf("the exclusions have more than %d bytes in all", maxLayerExcludeBytes)
		case len(p) > MaxLayerPath:
			return fmt.Errorf("exclusion %d is longer than %d bytes", i, MaxLayerPath)
		case !utf8.ValidString(p) || strings.IndexByte(p, 0) >= 0:
			return fmt.Errorf("exclusion %d is not valid UTF-8 or has a NUL byte", i)
		case !path.IsAbs(p) || path.Clean(p) != p:
			return fmt.Errorf("exclusion %d is not an absolute, clean path", i)
		case p == "/":
			return fmt.Errorf("exclusion %d names the root folder; it must name a path in the upper layer", i)
		}
	}
	return nil
}
