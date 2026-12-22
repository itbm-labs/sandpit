package guestproto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// The guest network over vsock.
//
// A VMM with no network device that sends all traffic to the gateway
// carries the Ethernet frames of the guest over vsock. The BootConfig then
// has NetConfig.Transport NetTransportVsock. sandpit-init then makes a TAP
// device, configures it, and listens on vsock port NetVsockPort. The
// helper connects to the port and gives the frames to its network stack.
//
// On the connection, each frame is a 2-byte big-endian length and an
// Ethernet frame of 14 to MaxNetFrame bytes. A frame of another length
// ends the connection. The frames come from the guest and are untrusted.
// WriteNetFrame writes one frame, and ReadNetFrame reads one frame.

// NetTransportVsock is the NetConfig.Transport value for Ethernet frames
// over vsock. The empty transport is a virtio-net card.
const NetTransportVsock = "vsock"

// NetVsockPort is the vsock port of the guest network.
const NetVsockPort = VsockPort + 1

// MaxNetFrame is the largest Ethernet frame on the vsock connection: the
// MTU of the guest link (netconf.MTU) and the 14-byte Ethernet header.
// This package does not import netconf, so a test checks the value.
const MaxNetFrame = 1514

// minNetFrame is the shortest Ethernet frame on the vsock connection: the
// 14-byte Ethernet header with no payload.
const minNetFrame = 14

// netFrameHeader is the size of the length before each frame.
const netFrameHeader = 2

// ErrNetFrameLength tells that a frame on a vsock network connection has a
// length that is not 14 to MaxNetFrame bytes. After this error, the data
// on the connection is not in step with the frames, so close the
// connection.
var ErrNetFrameLength = fmt.Errorf("the network frame length is not %d to %d bytes", minNetFrame, MaxNetFrame)

// errNetFrameBuffer tells that the buffer of ReadNetFrame is too small.
var errNetFrameBuffer = errors.New("the network frame is larger than the read buffer")

// netFramePool holds the buffers of WriteNetFrame, so that a write of a
// frame does not allocate memory.
var netFramePool = sync.Pool{New: func() any { return new([netFrameHeader + MaxNetFrame]byte) }}

// WriteNetFrame writes one Ethernet frame on a vsock network connection:
// the 2-byte big-endian length, then the frame. It writes the two parts
// with one call of w.Write. A frame shorter than 14 bytes or longer than
// MaxNetFrame gives an error that wraps ErrNetFrameLength, and
// WriteNetFrame then writes nothing. After a write error, the connection
// is not in step with the frames, so close it.
func WriteNetFrame(w io.Writer, frame []byte) error {
	n := len(frame)
	if n < minNetFrame || n > MaxNetFrame {
		return fmt.Errorf("write: %w (%d bytes)", ErrNetFrameLength, n)
	}
	b := netFramePool.Get().(*[netFrameHeader + MaxNetFrame]byte)
	defer netFramePool.Put(b)
	binary.BigEndian.PutUint16(b[:netFrameHeader], uint16(n))
	copy(b[netFrameHeader:], frame)
	_, err := w.Write(b[:netFrameHeader+n])
	return err
}

// ReadNetFrame reads one Ethernet frame from a vsock network connection
// into buf, and returns the length of the frame. The frame comes from the
// other side of the connection and is untrusted.
//
// When the data ends before a frame, ReadNetFrame returns io.EOF. When the
// data ends in a frame, it returns io.ErrUnexpectedEOF. A length that is
// not 14 to MaxNetFrame gives an error that wraps ErrNetFrameLength, and
// ReadNetFrame then reads no more data. A frame that is longer than buf
// also gives an error, so use a buffer of MaxNetFrame bytes. After an
// error, close the connection.
func ReadNetFrame(r io.Reader, buf []byte) (int, error) {
	if len(buf) < minNetFrame {
		return 0, errNetFrameBuffer
	}
	// The length goes into buf first, so that a read allocates no memory.
	if _, err := io.ReadFull(r, buf[:netFrameHeader]); err != nil {
		return 0, err
	}
	n := int(binary.BigEndian.Uint16(buf[:netFrameHeader]))
	if n < minNetFrame || n > MaxNetFrame {
		return 0, fmt.Errorf("read: %w (%d bytes)", ErrNetFrameLength, n)
	}
	if n > len(buf) {
		return 0, errNetFrameBuffer
	}
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, err
	}
	return n, nil
}
