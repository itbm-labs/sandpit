//go:build desktope2e && linux

package e2e

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The screen of the Xvfb server: large enough for the main window
// (1200x800) with a margin.
const (
	screenWidth  = 1280
	screenHeight = 860
)

// shotsEnv names the folder for the screenshots.
const shotsEnv = "SANDPIT_DESKTOP_E2E_SHOTS"

var display struct {
	once  sync.Once
	cmd   *exec.Cmd
	name  string
	fbdir string
	err   error
}

// needDisplay starts the Xvfb server of the run at the first call, and
// returns the value of DISPLAY.
func needDisplay(t testing.TB) string {
	t.Helper()
	if _, err := exec.LookPath("Xvfb"); err != nil {
		missing(t, "Xvfb is not installed")
	}
	display.once.Do(func() { display.err = startDisplay() })
	if display.err != nil {
		t.Fatalf("start Xvfb: %v", display.err)
	}
	return display.name
}

// startDisplay starts Xvfb. Xvfb writes the number of its display to a
// pipe (-displayfd), and keeps its screen in a file in XWD format
// (-fbdir), which screenshot reads. The screen has no mouse pointer
// (-nocursor), so the screenshots do not show one.
func startDisplay() error {
	dir, err := os.MkdirTemp("", "sandpit-desktop-e2e-x-")
	if err != nil {
		return err
	}
	display.fbdir = dir
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command("Xvfb", "-displayfd", "3", "-screen", "0", fmt.Sprintf("%dx%dx24", screenWidth, screenHeight),
		"-fbdir", dir, "-nolisten", "tcp", "-noreset", "-nocursor")
	cmd.ExtraFiles = []*os.File{w}
	logf, err := os.Create(filepath.Join(dir, "xvfb.log"))
	if err != nil {
		w.Close()
		return err
	}
	defer logf.Close()
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		w.Close()
		return err
	}
	w.Close()
	display.cmd = cmd
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(r).ReadString('\n')
		line <- strings.TrimSpace(s)
	}()
	select {
	case n := <-line:
		if n == "" {
			log, _ := os.ReadFile(filepath.Join(dir, "xvfb.log"))
			return fmt.Errorf("Xvfb gave no display number; its log:\n%s", log)
		}
		display.name = ":" + n
	case <-time.After(30 * time.Second):
		return errors.New("Xvfb did not start in 30 s")
	}
	return nil
}

// stopDisplay stops the Xvfb server.
func stopDisplay() {
	if display.cmd != nil && display.cmd.Process != nil {
		_ = display.cmd.Process.Kill()
		_ = display.cmd.Wait()
	}
	if display.fbdir != "" {
		_ = os.RemoveAll(display.fbdir)
	}
}

// screen returns the image of the screen now.
func screen() (*image.RGBA, error) {
	if display.fbdir == "" {
		return nil, errors.New("Xvfb does not run")
	}
	data, err := os.ReadFile(filepath.Join(display.fbdir, "Xvfb_screen0"))
	if err != nil {
		return nil, err
	}
	return readXWD(data)
}

// screenshot writes the area of a window to SANDPIT_DESKTOP_E2E_SHOTS/
// name.png. It does nothing when that variable is not set.
func screenshot(t testing.TB, a *App, window, name string) {
	t.Helper()
	dir := os.Getenv(shotsEnv)
	if dir == "" {
		return
	}
	// The web view draws a change of the page a short time after it.
	time.Sleep(500 * time.Millisecond)
	img, err := screen()
	if err != nil {
		t.Errorf("screenshot %s: %v", name, err)
		return
	}
	r := img.Bounds()
	if a != nil && a.hook != nil {
		if g, err := a.hook.Window(window); err == nil && g.Width > 0 && g.Height > 0 {
			r = image.Rect(g.X, g.Y, g.X+g.Width, g.Y+g.Height).Intersect(img.Bounds())
		}
	}
	if err := writePNG(filepath.Join(dir, name+".png"), img.SubImage(r)); err != nil {
		t.Errorf("screenshot %s: %v", name, err)
		return
	}
	t.Logf("screenshot: %s", filepath.Join(dir, name+".png"))
}

// writePNG writes an image as a PNG file with the best compression.
func writePNG(path string, img image.Image) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// The limits of readXWD.
const (
	xwdHeaderSize = 100
	xwdMaxSide    = 16384
	xwdMaxColours = 1 << 16
	xwdColourSize = 12
)

// readXWD reads an image in the XWD format of Xvfb: version 7, ZPixmap,
// 32 bits for each pixel, with the colour masks of a TrueColor visual.
func readXWD(data []byte) (*image.RGBA, error) {
	if len(data) < xwdHeaderSize {
		return nil, errors.New("xwd: the file is shorter than its header")
	}
	var h [25]uint32
	for i := range h {
		h[i] = binary.BigEndian.Uint32(data[i*4:])
	}
	headerSize, version, format, width, height := h[0], h[1], h[2], h[4], h[5]
	byteOrder, bpp, bytesPerLine := h[7], h[11], h[12]
	masks := [3]uint32{h[14], h[15], h[16]}
	ncolours := h[19]
	switch {
	case version != 7:
		return nil, fmt.Errorf("xwd: version %d, want 7", version)
	case format != 2:
		return nil, fmt.Errorf("xwd: format %d, want 2 (ZPixmap)", format)
	case bpp != 32:
		return nil, fmt.Errorf("xwd: %d bits for each pixel, want 32", bpp)
	case headerSize < xwdHeaderSize || uint64(headerSize) > uint64(len(data)):
		return nil, fmt.Errorf("xwd: bad header size %d", headerSize)
	case width == 0 || height == 0 || width > xwdMaxSide || height > xwdMaxSide:
		return nil, fmt.Errorf("xwd: bad size %dx%d", width, height)
	case uint64(bytesPerLine) < uint64(width)*4:
		return nil, fmt.Errorf("xwd: %d bytes for each line is less than the width", bytesPerLine)
	case ncolours > xwdMaxColours:
		return nil, fmt.Errorf("xwd: %d colours", ncolours)
	case byteOrder > 1:
		return nil, fmt.Errorf("xwd: bad byte order %d", byteOrder)
	}
	for _, m := range masks {
		if m == 0 {
			return nil, errors.New("xwd: a colour mask is zero")
		}
	}
	start := uint64(headerSize) + uint64(ncolours)*xwdColourSize
	end := start + uint64(bytesPerLine)*uint64(height)
	if end > uint64(len(data)) {
		return nil, fmt.Errorf("xwd: the file has %d bytes, want %d", len(data), end)
	}
	order := binary.ByteOrder(binary.LittleEndian)
	if byteOrder == 1 {
		order = binary.BigEndian
	}
	img := image.NewRGBA(image.Rect(0, 0, int(width), int(height)))
	for y := 0; y < int(height); y++ {
		line := data[start+uint64(y)*uint64(bytesPerLine):]
		for x := 0; x < int(width); x++ {
			p := order.Uint32(line[x*4:])
			img.SetRGBA(x, y, color.RGBA{
				R: channel(p, masks[0]),
				G: channel(p, masks[1]),
				B: channel(p, masks[2]),
				A: 0xff,
			})
		}
	}
	return img, nil
}

// channel returns the 8-bit value of the bits of p in mask.
func channel(p, mask uint32) uint8 {
	shift := bits.TrailingZeros32(mask)
	width := bits.OnesCount32(mask)
	v := (p & mask) >> shift
	switch {
	case width == 8:
		return uint8(v)
	case width > 8:
		return uint8(v >> (width - 8))
	}
	max := uint32(1)<<width - 1
	return uint8(v * 255 / max)
}
