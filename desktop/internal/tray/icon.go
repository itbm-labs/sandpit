package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strconv"
)

// IconSize is the width and the height of the tray icon in pixels.
const IconSize = 32

// The colours of the icon.
var (
	sandColour   = color.RGBA{0xe3, 0xb5, 0x5b, 0xff}
	lineLight    = color.RGBA{0x33, 0x33, 0x33, 0xff} // outline on a light panel
	lineDark     = color.RGBA{0xf2, 0xf2, 0xf2, 0xff} // outline on a dark panel
	digitColour  = color.RGBA{0x26, 0x26, 0x26, 0xff}
	badgeColour  = color.RGBA{0xf2, 0x7b, 0x13, 0xff}
	templateLine = color.RGBA{0x00, 0x00, 0x00, 0xff}
)

// glyphs is a 5x7 bitmap font for the digits and "+". Each row is five
// bits, the left pixel in the highest bit.
var glyphs = map[rune][7]uint8{
	'0': {0b01110, 0b10001, 0b10011, 0b10101, 0b11001, 0b10001, 0b01110},
	'1': {0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110},
	'2': {0b01110, 0b10001, 0b00001, 0b00010, 0b00100, 0b01000, 0b11111},
	'3': {0b11111, 0b00010, 0b00100, 0b00010, 0b00001, 0b10001, 0b01110},
	'4': {0b00010, 0b00110, 0b01010, 0b10010, 0b11111, 0b00010, 0b00010},
	'5': {0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110},
	'6': {0b00110, 0b01000, 0b10000, 0b11110, 0b10001, 0b10001, 0b01110},
	'7': {0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b01000, 0b01000},
	'8': {0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110},
	'9': {0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00010, 0b01100},
	'+': {0b00000, 0b00100, 0b00100, 0b11111, 0b00100, 0b00100, 0b00000},
}

// Sizes of the icon parts in pixels.
const (
	glyphScale = 2
	glyphW     = 5 * glyphScale
	glyphH     = 7 * glyphScale
	glyphGap   = 2
	boxTop     = 6
	boxLeft    = 2
	boxRight   = IconSize - 3
	boxBottom  = IconSize - 3
	badgeX     = IconSize - 7
	badgeY     = 6
	badgeR     = 6
)

// CountText returns the text of a count on the icon: "" for zero, the
// number up to 9, and "9+" for more.
func CountText(n int) string {
	switch {
	case n <= 0:
		return ""
	case n > 9:
		return "9+"
	}
	return strconv.Itoa(n)
}

// Render returns the tray icon as a PNG image of IconSize pixels: a box
// of sand with the number of running sandboxes in it (see CountText), and
// an orange dot at the top right when waiting is not zero: approvals or
// agents wait for the user. dark selects a light outline for a dark panel.
// The icon uses no font file.
func Render(running, waiting int, dark bool) []byte {
	img := image.NewRGBA(image.Rect(0, 0, IconSize, IconSize))
	line := lineLight
	if dark {
		line = lineDark
	}
	drawBox(img, line, sandColour)
	drawText(img, CountText(running), digitColour)
	if waiting > 0 {
		drawBadge(img, line, badgeColour)
	}
	return encode(img)
}

// RenderTemplate returns the template icon of macOS: a black outline of
// the box, with a filled dot at the top right when waiting is not zero.
// macOS colours a template icon to match the menu bar, so it has no
// number: the label of the tray shows the number.
func RenderTemplate(waiting int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, IconSize, IconSize))
	drawBox(img, templateLine, color.RGBA{})
	if waiting > 0 {
		drawBadge(img, templateLine, templateLine)
	}
	return encode(img)
}

func encode(img image.Image) []byte {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		// Encoding an in-memory RGBA image cannot fail.
		panic(err)
	}
	return buf.Bytes()
}

// drawBox draws a box with rounded corners, an outline of two pixels and
// a fill.
func drawBox(img *image.RGBA, line, fill color.RGBA) {
	for y := boxTop; y <= boxBottom; y++ {
		for x := boxLeft; x <= boxRight; x++ {
			if corner(x, y) {
				continue
			}
			edge := x < boxLeft+2 || x > boxRight-2 || y < boxTop+2 || y > boxBottom-2 ||
				corner(x-1, y) || corner(x+1, y) || corner(x, y-1) || corner(x, y+1)
			if edge {
				img.SetRGBA(x, y, line)
			} else if fill.A != 0 {
				img.SetRGBA(x, y, fill)
			}
		}
	}
}

// corner tells if a pixel is outside the rounded corners of the box (a
// radius of 3 pixels).
func corner(x, y int) bool {
	const r = 3
	cx, cy := -1, -1
	switch {
	case x < boxLeft+r:
		cx = boxLeft + r
	case x > boxRight-r:
		cx = boxRight - r
	}
	switch {
	case y < boxTop+r:
		cy = boxTop + r
	case y > boxBottom-r:
		cy = boxBottom - r
	}
	if cx < 0 || cy < 0 {
		return x < boxLeft || x > boxRight || y < boxTop || y > boxBottom
	}
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy > r*r+1
}

// drawText draws text with the bitmap font, centred in the box.
func drawText(img *image.RGBA, text string, c color.RGBA) {
	if text == "" {
		return
	}
	n := len([]rune(text))
	w := n*glyphW + (n-1)*glyphGap
	x0 := (IconSize - w) / 2
	y0 := boxTop + (boxBottom-boxTop+1-glyphH)/2
	for i, r := range []rune(text) {
		g, ok := glyphs[r]
		if !ok {
			continue
		}
		gx := x0 + i*(glyphW+glyphGap)
		for row := 0; row < 7; row++ {
			for col := 0; col < 5; col++ {
				if g[row]&(1<<(4-col)) == 0 {
					continue
				}
				for dy := 0; dy < glyphScale; dy++ {
					for dx := 0; dx < glyphScale; dx++ {
						img.SetRGBA(gx+col*glyphScale+dx, y0+row*glyphScale+dy, c)
					}
				}
			}
		}
	}
}

// drawBadge draws a dot with a ring at the top right.
func drawBadge(img *image.RGBA, ring, fill color.RGBA) {
	for y := badgeY - badgeR - 1; y <= badgeY+badgeR+1; y++ {
		for x := badgeX - badgeR - 1; x <= badgeX+badgeR+1; x++ {
			if x < 0 || y < 0 || x >= IconSize || y >= IconSize {
				continue
			}
			dx, dy := x-badgeX, y-badgeY
			d := dx*dx + dy*dy
			switch {
			case d <= (badgeR-1)*(badgeR-1):
				img.SetRGBA(x, y, fill)
			case d <= badgeR*badgeR+1:
				img.SetRGBA(x, y, ring)
			}
		}
	}
}
