package hostclip

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const img = pngMagic + "data"

func find(goos string, env map[string]string, programs ...string) *Clipboard {
	return Find(func(k string) string { return env[k] }, func(n string) (string, error) {
		if slices.Contains(programs, n) {
			return "/bin/" + n, nil
		}
		return "", exec.ErrNotFound
	}, goos)
}

func TestFind(t *testing.T) {
	for name, tt := range map[string]struct {
		goos     string
		env      map[string]string
		programs []string
		want     string
	}{
		"macos":      {"darwin", nil, []string{"pbcopy", "osascript"}, "/usr/bin/env LC_ALL=en_US.UTF-8 pbcopy"},
		"wayland":    {"linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, []string{"wl-copy", "wl-paste", "xclip"}, "wl-copy --type text/plain;charset=utf-8"},
		"x11":        {"linux", map[string]string{"DISPLAY": ":0"}, []string{"wl-copy", "wl-paste", "xclip"}, "xclip -selection clipboard -i"},
		"windows":    {"windows", nil, []string{"powershell.exe"}, "powershell.exe"},
		"no screen":  {"linux", nil, []string{"xclip"}, ""},
		"no program": {"linux", map[string]string{"DISPLAY": ":0"}, nil, ""},
		"ssh":        {"darwin", map[string]string{"SSH_CONNECTION": "192.0.2.1 1 192.0.2.2 22"}, []string{"pbcopy", "osascript"}, ""},
	} {
		c := find(tt.goos, tt.env, tt.programs...)
		if got := c != nil; got != (tt.want != "") || got && !strings.HasPrefix(strings.Join(c.write, " "), tt.want) {
			t.Errorf("%s: %+v, want %q", name, c, tt.want)
		}
	}
}

func TestReadImage(t *testing.T) {
	mac := find("darwin", nil, "pbcopy", "osascript")
	win := find("windows", nil, "powershell.exe")
	x11 := find("linux", map[string]string{"DISPLAY": ":0"}, "xclip")
	for name, tt := range map[string]struct {
		c            *Clipboard
		types, image string
		want         error
	}{
		"macos":        {mac, "«class PNGf», 12, TIFF picture, 100", "«data PNGf" + strings.ToUpper(hex.EncodeToString([]byte(img))) + "»\n", nil},
		"macos text":   {mac, "string, 12", "", ErrNoImage},
		"windows":      {win, "", base64.StdEncoding.EncodeToString([]byte(img)) + "\r\n", nil},
		"windows text": {win, "", "", ErrNoImage},
		"x11":          {x11, "TARGETS\nimage/png\n", img, nil},
		"x11 text":     {x11, "TARGETS\nUTF8_STRING\n", "", ErrNoImage},
		"no png":       {x11, "image/png\n", "GIF89a", ErrNoImage},
	} {
		c := *tt.c
		c.run = func(_ context.Context, _ []byte, _ int, argv ...string) ([]byte, error) {
			if slices.Equal(argv, c.types) {
				return []byte(tt.types), nil
			}
			return []byte(tt.image), nil
		}
		data, err := c.ReadImage(t.Context())
		if !errors.Is(err, tt.want) || tt.want == nil && string(data) != img {
			t.Errorf("%s: %q, %v, want %v", name, data, err, tt.want)
		}
	}
}

func TestRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test needs cat")
	}
	if out, err := run(t.Context(), []byte("text"), 4, "cat"); err != nil || string(out) != "text" {
		t.Errorf("%q, %v", out, err)
	}
	if _, err := run(t.Context(), []byte("text"), 3, "cat"); err == nil {
		t.Error("run gave more than the limit")
	}
}
