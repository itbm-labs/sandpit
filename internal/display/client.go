package display

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
)

// The client part of the RFB protocol after the handshake. Tests use it
// to read the screen of a sandbox. It asks for 32-bit true-colour pixels
// and the Raw encoding only.

// maxName is the longest desktop name that ReadServerInit reads.
const maxName = 4 << 10

// maxCutText is the longest ServerCutText message that Snapshot skips.
const maxCutText = 1 << 20

// PixelFormat is the pixel format of a ServerInit or SetPixelFormat
// message.
type PixelFormat struct {
	BitsPerPixel uint8
	Depth        uint8
	BigEndian    bool
	TrueColour   bool
	RedMax       uint16
	GreenMax     uint16
	BlueMax      uint16
	RedShift     uint8
	GreenShift   uint8
	BlueShift    uint8
}

// ServerInit is the ServerInit message of a VNC server.
type ServerInit struct {
	Width, Height int
	Format        PixelFormat
	// Name is the desktop name, cleaned.
	Name string
}

// rgb32 is the pixel format that Snapshot asks for: 32 bits, little
// endian, true colour, 8 bits for each colour.
var rgb32 = PixelFormat{
	BitsPerPixel: 32, Depth: 24, TrueColour: true,
	RedMax: 255, GreenMax: 255, BlueMax: 255,
	RedShift: 16, GreenShift: 8, BlueShift: 0,
}

// ClientInit sends the ClientInit message and reads the ServerInit
// message. shared asks the server to keep the other viewers.
func ClientInit(rw io.ReadWriter, shared bool) (ServerInit, error) {
	flag := byte(0)
	if shared {
		flag = 1
	}
	if _, err := rw.Write([]byte{flag}); err != nil {
		return ServerInit{}, err
	}
	var b [24]byte
	if _, err := io.ReadFull(rw, b[:]); err != nil {
		return ServerInit{}, err
	}
	si := ServerInit{
		Width:  int(binary.BigEndian.Uint16(b[0:2])),
		Height: int(binary.BigEndian.Uint16(b[2:4])),
		Format: readPixelFormat(b[4:20]),
	}
	n := binary.BigEndian.Uint32(b[20:24])
	if n > maxName {
		return ServerInit{}, fmt.Errorf("%w: the desktop name has %d bytes; the limit is %d", ErrProtocol, n, maxName)
	}
	name := make([]byte, n)
	if _, err := io.ReadFull(rw, name); err != nil {
		return ServerInit{}, err
	}
	si.Name = cleanReason(string(name))
	if si.Width == 0 || si.Height == 0 {
		return ServerInit{}, fmt.Errorf("%w: the screen size is 0", ErrProtocol)
	}
	return si, nil
}

func readPixelFormat(b []byte) PixelFormat {
	return PixelFormat{
		BitsPerPixel: b[0],
		Depth:        b[1],
		BigEndian:    b[2] != 0,
		TrueColour:   b[3] != 0,
		RedMax:       binary.BigEndian.Uint16(b[4:6]),
		GreenMax:     binary.BigEndian.Uint16(b[6:8]),
		BlueMax:      binary.BigEndian.Uint16(b[8:10]),
		RedShift:     b[10],
		GreenShift:   b[11],
		BlueShift:    b[12],
	}
}

func (f PixelFormat) bytes() []byte {
	b := make([]byte, 16)
	b[0], b[1] = f.BitsPerPixel, f.Depth
	if f.BigEndian {
		b[2] = 1
	}
	if f.TrueColour {
		b[3] = 1
	}
	binary.BigEndian.PutUint16(b[4:6], f.RedMax)
	binary.BigEndian.PutUint16(b[6:8], f.GreenMax)
	binary.BigEndian.PutUint16(b[8:10], f.BlueMax)
	b[10], b[11], b[12] = f.RedShift, f.GreenShift, f.BlueShift
	return b
}

// Snapshot asks for the full screen and returns it. It sends
// SetPixelFormat (32-bit true colour), SetEncodings (Raw only) and a
// FramebufferUpdateRequest, then reads messages until a FramebufferUpdate
// comes. It skips Bell, SetColourMapEntries and ServerCutText messages.
// The screen is the size of si.
func Snapshot(rw io.ReadWriter, si ServerInit) (*image.RGBA, error) {
	if si.Width <= 0 || si.Height <= 0 || si.Width > MaxWidth || si.Height > MaxHeight {
		return nil, fmt.Errorf("%w: the screen size %dx%d is out of the limits", ErrProtocol, si.Width, si.Height)
	}
	msg := make([]byte, 0, 20+8+10)
	msg = append(msg, 0, 0, 0, 0)
	msg = append(msg, rgb32.bytes()...)
	// SetEncodings: one encoding, Raw (0).
	msg = append(msg, 2, 0, 0, 1, 0, 0, 0, 0)
	// FramebufferUpdateRequest: not incremental, the full screen.
	req := []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(req[6:8], uint16(si.Width))
	binary.BigEndian.PutUint16(req[8:10], uint16(si.Height))
	msg = append(msg, req...)
	if _, err := rw.Write(msg); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, si.Width, si.Height))
	for {
		var t [1]byte
		if _, err := io.ReadFull(rw, t[:]); err != nil {
			return nil, err
		}
		switch t[0] {
		case 0:
			if err := readUpdate(rw, img); err != nil {
				return nil, err
			}
			return img, nil
		case 1:
			if err := skipColourMap(rw); err != nil {
				return nil, err
			}
		case 2:
			// Bell has no data.
		case 3:
			if err := skipCutText(rw); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%w: unknown server message %d", ErrProtocol, t[0])
		}
	}
}

// readUpdate reads the rest of a FramebufferUpdate message into img.
func readUpdate(r io.Reader, img *image.RGBA) error {
	var h [3]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	n := int(binary.BigEndian.Uint16(h[1:3]))
	bounds := img.Bounds()
	for i := 0; i < n; i++ {
		var rh [12]byte
		if _, err := io.ReadFull(r, rh[:]); err != nil {
			return err
		}
		x := int(binary.BigEndian.Uint16(rh[0:2]))
		y := int(binary.BigEndian.Uint16(rh[2:4]))
		w := int(binary.BigEndian.Uint16(rh[4:6]))
		hh := int(binary.BigEndian.Uint16(rh[6:8]))
		enc := int32(binary.BigEndian.Uint32(rh[8:12]))
		if enc != 0 {
			return fmt.Errorf("%w: encoding %d was not asked for", ErrProtocol, enc)
		}
		if x+w > bounds.Dx() || y+hh > bounds.Dy() {
			return fmt.Errorf("%w: a rectangle is outside the screen", ErrProtocol)
		}
		row := make([]byte, w*4)
		for yy := 0; yy < hh; yy++ {
			if _, err := io.ReadFull(r, row); err != nil {
				return err
			}
			for xx := 0; xx < w; xx++ {
				p := row[xx*4 : xx*4+4]
				// Little endian: blue, green, red, unused.
				img.SetRGBA(x+xx, y+yy, color.RGBA{R: p[2], G: p[1], B: p[0], A: 255})
			}
		}
	}
	return nil
}

func skipColourMap(r io.Reader) error {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	n := int64(binary.BigEndian.Uint16(h[3:5]))
	_, err := io.CopyN(io.Discard, r, n*6)
	return err
}

func skipCutText(r io.Reader) error {
	var h [7]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(h[3:7])
	if n > maxCutText {
		return errors.New("the clipboard text of the server is too long")
	}
	_, err := io.CopyN(io.Discard, r, int64(n))
	return err
}
