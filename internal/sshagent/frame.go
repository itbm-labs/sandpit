package sshagent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// MaxFrame is the largest agent message that Serve reads from the guest.
// A real sign request is much smaller.
const MaxFrame = 256 << 10

// Agent message numbers (PROTOCOL.agent of OpenSSH). Serve answers all
// other numbers with msgFailure.
const (
	msgFailure           = 5
	msgSuccess           = 6
	msgRequestIdentities = 11
	msgIdentitiesAnswer  = 12
	msgSignRequest       = 13
	msgSignResponse      = 14
	msgExtension         = 27
	msgExtensionFailure  = 28
)

// Sizes of the wire format.
const (
	frameHeaderLen = 4
	flagsLen       = 4
	// maxListKeys limits the keys in one list answer to the guest.
	maxListKeys = 1024
)

// ErrFrameTooLarge is returned by Serve for an agent message that is larger
// than MaxFrame.
var ErrFrameTooLarge = errors.New("an SSH agent message from the guest is larger than 256 KiB")

// errEmptyFrame is returned by Serve for an agent message of length 0.
var errEmptyFrame = errors.New("an SSH agent message from the guest is empty")

// Serve reads agent requests from rw and answers them with a, until rw
// gives an error or the end of the data. It returns nil at the end of the
// data. To stop Serve, close rw.
//
// Serve passes only list, sign and extension requests to a. It answers all
// other requests (add, remove, lock, unlock, smartcard and protocol 1
// requests, and unknown messages) with SSH_AGENT_FAILURE and does not pass
// them to a. A message that is larger than MaxFrame stops Serve with
// ErrFrameTooLarge: the stream cannot continue after it.
func Serve(rw io.ReadWriter, a agent.ExtendedAgent) error {
	for {
		msg, err := readFrame(rw)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := writeFrame(rw, handle(a, msg)); err != nil {
			return err
		}
	}
}

// readFrame reads one agent message: a uint32 length, then the message. It
// returns io.EOF only at the end of the data before a new message.
func readFrame(r io.Reader) ([]byte, error) {
	var hdr [frameHeaderLen]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if err == io.ErrUnexpectedEOF {
			return nil, fmt.Errorf("read an SSH agent message: %w", err)
		}
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	switch {
	case n == 0:
		return nil, errEmptyFrame
	case n > MaxFrame:
		return nil, ErrFrameTooLarge
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(r, msg); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("read an SSH agent message: %w", err)
	}
	return msg, nil
}

// writeFrame writes one agent message with one Write call.
func writeFrame(w io.Writer, msg []byte) error {
	b := make([]byte, frameHeaderLen+len(msg))
	binary.BigEndian.PutUint32(b, uint32(len(msg)))
	copy(b[frameHeaderLen:], msg)
	_, err := w.Write(b)
	return err
}

// handle answers one agent message. msg is not empty.
func handle(a agent.ExtendedAgent, msg []byte) []byte {
	switch msg[0] {
	case msgRequestIdentities:
		return handleList(a)
	case msgSignRequest:
		return handleSign(a, msg[1:])
	case msgExtension:
		return handleExtension(a, msg[1:])
	}
	return []byte{msgFailure}
}

func handleList(a agent.ExtendedAgent) []byte {
	keys, err := a.List()
	if err != nil || len(keys) > maxListKeys {
		return []byte{msgFailure}
	}
	out := []byte{msgIdentitiesAnswer}
	out = binary.BigEndian.AppendUint32(out, uint32(len(keys)))
	for _, k := range keys {
		out = appendString(out, k.Blob)
		out = appendString(out, []byte(k.Comment))
	}
	return out
}

// handleSign answers SSH_AGENTC_SIGN_REQUEST:
//
//	string key blob
//	string data
//	uint32 flags
func handleSign(a agent.ExtendedAgent, body []byte) []byte {
	blob, rest, ok := readString(body)
	if !ok {
		return []byte{msgFailure}
	}
	data, rest, ok := readString(rest)
	if !ok || len(rest) != flagsLen {
		return []byte{msgFailure}
	}
	flags := binary.BigEndian.Uint32(rest)
	format, _, ok := readString(blob)
	if !ok || len(format) == 0 {
		return []byte{msgFailure}
	}
	// The key stays a blob: the Filter compares it with the blobs of the
	// host agent, so the guest key is never parsed.
	key := &agent.Key{Format: string(format), Blob: blob}
	sig, err := a.SignWithFlags(key, data, agent.SignatureFlags(flags))
	if err != nil {
		return []byte{msgFailure}
	}
	return appendString([]byte{msgSignResponse}, ssh.Marshal(sig))
}

// handleExtension answers SSH_AGENTC_EXTENSION:
//
//	string extension type
//	byte[] contents
func handleExtension(a agent.ExtendedAgent, body []byte) []byte {
	name, contents, ok := readString(body)
	if !ok {
		return []byte{msgFailure}
	}
	res, err := a.Extension(string(name), contents)
	switch {
	case errors.Is(err, agent.ErrExtensionUnsupported):
		return []byte{msgFailure}
	case err != nil:
		return []byte{msgExtensionFailure}
	case len(res) == 0:
		return []byte{msgSuccess}
	}
	return res
}

// appendString appends an SSH wire string.
func appendString(b, s []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}
