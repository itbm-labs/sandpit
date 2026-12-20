package guestproto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// The clipboard helpers of clipboard@1 (KitConfig.Clipboard).
//
// The guest agent makes the folder KitClipboardDir in the folder of the
// BROWSER shim, with one symbolic link for each name of
// KitClipboardHelpers. Each link goes to a copy or a link of sandpit-init,
// so sandpit-init runs as the helper with that program name. The guest
// agent puts the folder first in the PATH of the hooks, of the workload
// and of each exec.
//
// A helper connects to 127.0.0.1:KitClipboardPort in the guest. The daemon
// listens there with OpPortReverse, and serves the connection itself: it
// does not connect to a host port. The helper writes one request and
// reads one answer. Then the connection ends.
//
//   - The request is a frame (a 4-byte big-endian length and a JSON
//     KitClipboardRequest) of at most MaxKitClipboardHeader bytes. For
//     KitClipboardWrite, exactly KitClipboardRequest.Size bytes of data
//     follow the frame.
//   - The answer is a frame with a JSON KitClipboardAnswer. For a
//     KitClipboardRead that worked, exactly KitClipboardAnswer.Size bytes
//     of data follow the frame.
//
// The data is at most MaxKitClipboardBytes bytes. The request comes from
// the guest and is untrusted: ReadKitClipboardRequest checks it before it
// reads the data.

const (
	// FeatureKitClipboard tells that the guest agent applies
	// KitConfig.Clipboard: it makes the helpers and puts KitClipboardDir
	// first in the PATH.
	FeatureKitClipboard = "kit-clipboard"
	// KitClipboardDir is the folder of the clipboard helpers.
	KitClipboardDir = BrowserSocketDir + "/clipboard"
	// KitClipboardPort is the guest loopback port of the clipboard.
	KitClipboardPort uint16 = 27410
	// KitRegistryPort is the guest loopback port of the kit registry of
	// kit-registry@1. The daemon serves it as KitClipboardPort.
	KitRegistryPort uint16 = 27411
)

// KitClipboardHelpers are the program names of the clipboard helpers.
var KitClipboardHelpers = []string{"wl-copy", "wl-paste", "xclip", "xsel", "pbcopy", "pbpaste", "clip.exe"}

// Operations of a KitClipboardRequest.
const (
	// KitClipboardRead reads the content of one media type.
	KitClipboardRead = "read"
	// KitClipboardWrite replaces the whole clipboard with the data of one
	// media type.
	KitClipboardWrite = "write"
	// KitClipboardTypes lists the media types that the clipboard holds.
	KitClipboardTypes = "types"
	// KitClipboardClear empties the clipboard.
	KitClipboardClear = "clear"
)

// Limits of the clipboard.
const (
	// MaxKitClipboardBytes is the largest clipboard content in bytes. A
	// larger content is absent for a read, and a larger write fails.
	MaxKitClipboardBytes = 8 << 20
	// MaxKitClipboardHeader is the largest request or answer frame in
	// bytes, without the data.
	MaxKitClipboardHeader = 8 << 10
	// MaxKitClipboardType is the longest media type in bytes.
	MaxKitClipboardType = 127
	// MaxKitClipboardTypes is the largest number of types in an answer.
	MaxKitClipboardTypes = 32
	// maxKitClipboardError is the longest error text of an answer.
	maxKitClipboardError = 512
)

// KitClipboardRequest is the request of a clipboard helper.
type KitClipboardRequest struct {
	// Op is KitClipboardRead, KitClipboardWrite, KitClipboardTypes or
	// KitClipboardClear.
	Op string `json:"op"`
	// Type is the media type of a read or a write, for example
	// "text/plain" or "image/png". An X11 target name such as UTF8_STRING
	// is also valid. Empty means text.
	Type string `json:"type,omitempty"`
	// Size is the number of data bytes after the frame of a write.
	Size int64 `json:"size,omitempty"`
}

// KitClipboardAnswer is the answer of the daemon.
type KitClipboardAnswer struct {
	// OK tells that the operation worked.
	OK bool `json:"ok"`
	// Error tells the user why the operation failed. It never holds
	// clipboard content.
	Error string `json:"error,omitempty"`
	// Type is the media type of the data of a read.
	Type string `json:"type,omitempty"`
	// Types are the media types of a KitClipboardTypes answer.
	Types []string `json:"types,omitempty"`
	// Size is the number of data bytes after the frame of a read.
	Size int64 `json:"size,omitempty"`
}

// CheckKitClipboardType checks the syntax of a media type or an X11
// target name: at most MaxKitClipboardType bytes of printable ASCII with
// no space, no "-" at the start (a type goes to the clipboard programs of
// the host as an argument), and a "/" only between two names.
func CheckKitClipboardType(t string) error {
	if t == "" || len(t) > MaxKitClipboardType {
		return fmt.Errorf("the media type has %d bytes; use 1 to %d", len(t), MaxKitClipboardType)
	}
	if t[0] == '-' {
		return errors.New("the media type starts with a hyphen")
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c <= ' ' || c >= 0x7f || c == '"' || c == '\\' {
			return errors.New("the media type has a character that is not valid")
		}
	}
	if strings.Count(t, "/") > 1 || strings.HasPrefix(t, "/") || strings.HasSuffix(t, "/") {
		return errors.New("the media type is not in the form type/subtype")
	}
	return nil
}

// Check checks the request.
func (r KitClipboardRequest) Check() error {
	switch r.Op {
	case KitClipboardRead, KitClipboardTypes, KitClipboardClear:
		if r.Size != 0 {
			return errors.New("the request has data, but its operation takes none")
		}
	case KitClipboardWrite:
		if r.Size < 0 || r.Size > MaxKitClipboardBytes {
			return fmt.Errorf("the content has %d bytes; the limit is %d", r.Size, MaxKitClipboardBytes)
		}
	default:
		return errors.New("the operation is not read, write, types or clear")
	}
	if r.Type != "" {
		if r.Op == KitClipboardTypes || r.Op == KitClipboardClear {
			return errors.New("the request has a media type, but its operation takes none")
		}
		return CheckKitClipboardType(r.Type)
	}
	return nil
}

// Check checks the answer.
func (a KitClipboardAnswer) Check() error {
	if len(a.Error) > maxKitClipboardError || !utf8.ValidString(a.Error) || hasControl(a.Error) {
		return errors.New("the error text is not valid")
	}
	if a.Size < 0 || a.Size > MaxKitClipboardBytes || (!a.OK && a.Size != 0) {
		return fmt.Errorf("the content has %d bytes; the limit is %d", a.Size, MaxKitClipboardBytes)
	}
	if a.Type != "" {
		if err := CheckKitClipboardType(a.Type); err != nil {
			return err
		}
	}
	if len(a.Types) > MaxKitClipboardTypes {
		return fmt.Errorf("the answer has %d media types; the limit is %d", len(a.Types), MaxKitClipboardTypes)
	}
	for _, t := range a.Types {
		if err := CheckKitClipboardType(t); err != nil {
			return err
		}
	}
	return nil
}

// WriteKitClipboardRequest writes the request frame, then data. The
// request must have Size = len(data).
func WriteKitClipboardRequest(w io.Writer, r KitClipboardRequest, data []byte) error {
	if r.Size != int64(len(data)) {
		return errors.New("clipboard request: the size is not the length of the data")
	}
	if err := r.Check(); err != nil {
		return fmt.Errorf("clipboard request: %w", err)
	}
	return writeKitClipboard(w, r, data)
}

// ReadKitClipboardRequest reads and checks one request and its data. It
// checks the size before it reads the data.
func ReadKitClipboardRequest(rd io.Reader) (KitClipboardRequest, []byte, error) {
	var r KitClipboardRequest
	if err := readKitClipboardFrame(rd, &r); err != nil {
		return r, nil, fmt.Errorf("clipboard request: %w", err)
	}
	if err := r.Check(); err != nil {
		return r, nil, fmt.Errorf("clipboard request: %w", err)
	}
	data, err := readKitClipboardData(rd, r.Size)
	if err != nil {
		return r, nil, fmt.Errorf("clipboard request: %w", err)
	}
	return r, data, nil
}

// WriteKitClipboardAnswer writes the answer frame, then data. The answer
// must have Size = len(data).
func WriteKitClipboardAnswer(w io.Writer, a KitClipboardAnswer, data []byte) error {
	if a.Size != int64(len(data)) {
		return errors.New("clipboard answer: the size is not the length of the data")
	}
	if err := a.Check(); err != nil {
		return fmt.Errorf("clipboard answer: %w", err)
	}
	return writeKitClipboard(w, a, data)
}

// ReadKitClipboardAnswer reads and checks one answer and its data.
func ReadKitClipboardAnswer(rd io.Reader) (KitClipboardAnswer, []byte, error) {
	var a KitClipboardAnswer
	if err := readKitClipboardFrame(rd, &a); err != nil {
		return a, nil, fmt.Errorf("clipboard answer: %w", err)
	}
	if err := a.Check(); err != nil {
		return a, nil, fmt.Errorf("clipboard answer: %w", err)
	}
	data, err := readKitClipboardData(rd, a.Size)
	if err != nil {
		return a, nil, fmt.Errorf("clipboard answer: %w", err)
	}
	return a, data, nil
}

// KitClipboardError returns an answer that tells why an operation failed.
// msg must hold no clipboard content.
func KitClipboardError(msg string) KitClipboardAnswer {
	msg = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == utf8.RuneError {
			return ' '
		}
		return r
	}, msg)
	for len(msg) > maxKitClipboardError {
		_, n := utf8.DecodeLastRuneInString(msg)
		msg = msg[:len(msg)-n]
	}
	return KitClipboardAnswer{Error: msg}
}

func writeKitClipboard(w io.Writer, v any, data []byte) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxKitClipboardHeader {
		return fmt.Errorf("the frame has %d bytes; the limit is %d", len(b), MaxKitClipboardHeader)
	}
	buf := make([]byte, 4, 4+len(b)+len(data))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	buf = append(append(buf, b...), data...)
	_, err = w.Write(buf)
	return err
}

func readKitClipboardFrame(r io.Reader, v any) error {
	b, err := readFrameMax(r, MaxKitClipboardHeader)
	if err != nil {
		return err
	}
	if err := decodeObject(b, v); err != nil {
		return fmt.Errorf("the frame is not valid: %w", err)
	}
	return nil
}

func readKitClipboardData(r io.Reader, n int64) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("read the content: %w", err)
	}
	return data, nil
}

// IsKitClipboardHelper tells if name is the program name of a clipboard
// helper.
func IsKitClipboardHelper(name string) bool { return slices.Contains(KitClipboardHelpers, name) }
