package tray

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "write the golden icons in testdata")

// TestRenderGolden compares the pixels of the icons with the golden PNG
// files in testdata. Run "go test -run TestRenderGolden -update" after a
// change of the icon, and look at the new files.
func TestRenderGolden(t *testing.T) {
	cases := []struct {
		name     string
		running  int
		pending  int
		dark     bool
		template bool
	}{
		{"idle-light", 0, 0, false, false},
		{"idle-dark", 0, 0, true, false},
		{"run1-light", 1, 0, false, false},
		{"run3-pending-light", 3, 2, false, false},
		{"run7-pending-dark", 7, 1, true, false},
		{"run12-pending-dark", 12, 5, true, false},
		{"template", 4, 0, false, true},
		{"template-pending", 4, 1, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			if tc.template {
				data = RenderTemplate(tc.pending)
			} else {
				data = Render(tc.running, tc.pending, tc.dark)
			}
			got, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if b := got.Bounds(); b.Dx() != IconSize || b.Dy() != IconSize {
				t.Fatalf("the icon is %v", b)
			}
			file := filepath.Join("testdata", "icon-"+tc.name+".png")
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, data, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			f, err := os.Open(file)
			if err != nil {
				t.Fatalf("no golden icon (run go test -update): %v", err)
			}
			defer f.Close()
			want, err := png.Decode(f)
			if err != nil {
				t.Fatal(err)
			}
			if diff := pixelDiff(got, want); diff != "" {
				t.Errorf("the icon differs from %s: %s", file, diff)
			}
		})
	}
}

func pixelDiff(a, b image.Image) string {
	if a.Bounds() != b.Bounds() {
		return fmt.Sprintf("bounds %v and %v", a.Bounds(), b.Bounds())
	}
	n := 0
	first := ""
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			r1, g1, b1, a1 := a.At(x, y).RGBA()
			r2, g2, b2, a2 := b.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				if n == 0 {
					first = fmt.Sprintf("first at (%d,%d)", x, y)
				}
				n++
			}
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d pixels, %s", n, first)
}

func TestRenderParts(t *testing.T) {
	decode := func(data []byte) image.Image {
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	// The badge shows only when approvals wait.
	plain := decode(Render(1, 0, false))
	badge := decode(Render(1, 1, false))
	// The point is above the box, inside the badge.
	if _, _, _, a := plain.At(badgeX, badgeY-3).RGBA(); a != 0 {
		t.Error("the icon with no approvals has a badge")
	}
	if r, g, b, _ := badge.At(badgeX, badgeY-3).RGBA(); r>>8 != uint32(badgeColour.R) || g>>8 != uint32(badgeColour.G) || b>>8 != uint32(badgeColour.B) {
		t.Error("the icon with approvals has no orange badge")
	}
	// Counts over 9 show "9+".
	if !bytes.Equal(Render(10, 0, false), Render(99, 0, false)) {
		t.Error("10 and 99 give different icons")
	}
	if bytes.Equal(Render(1, 0, false), Render(2, 0, false)) {
		t.Error("1 and 2 give the same icon")
	}
	if bytes.Equal(Render(1, 0, false), Render(1, 0, true)) {
		t.Error("the dark icon is the light icon")
	}
	for n, want := range map[int]string{-1: "", 0: "", 1: "1", 9: "9", 10: "9+", 1000: "9+"} {
		if got := CountText(n); got != want {
			t.Errorf("CountText(%d) = %q, want %q", n, got, want)
		}
	}
}
