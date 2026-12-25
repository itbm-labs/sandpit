package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"

	"github.com/itbm-labs/sandpit/internal/atomicfile"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/version"
)

// dataLayout is the version of the layout of the data folder. Increase it
// only for a change that an earlier daemon would read wrongly or would
// damage, for example a file that moves to another place. A change of one
// file format has the version field of that file.
const dataLayout = 1

// maxLayoutFile is the largest layout file, in bytes.
const maxLayoutFile = 4 << 10

// layoutFile is the content of paths.Paths.LayoutFile. Each version of
// Sandpit must be able to read it, so its fields never change.
type layoutFile struct {
	// Layout is the version of the layout of the data folder.
	Layout int `json:"layout"`
	// Version is the Sandpit version of the last daemon that used the
	// folder.
	Version string `json:"version"`
}

// checkDataLayout refuses a data folder that a newer version of Sandpit
// changed to a layout that this daemon does not know. Else it records the
// layout and the version of this daemon. The caller holds the lock of the
// data folder. A folder with no layout file is new, or a daemon before this
// file used it: it has the layout 1.
func checkDataLayout(p paths.Paths, log *slog.Logger) error {
	old, err := readLayoutFile(p.LayoutFile())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		// The other files of the folder have their own versions.
		log.Warn("cannot read the layout file of the data folder; the daemon writes it again", "file", p.LayoutFile(), "error", err)
	case old.Layout > dataLayout:
		return fmt.Errorf("a newer version of Sandpit (%s) used the data folder %s: it has the layout %d, and this version (%s) reads the layout %d; "+
			"install the newer version again, or give the daemon another data folder",
			layoutVersion(old), p.DataDir, old.Layout, version.Version, dataLayout)
	}
	now := layoutFile{Layout: dataLayout, Version: version.Version}
	if old == now {
		return nil
	}
	if old.Version != "" {
		log.Info("the last daemon that used the data folder had another version", "last", layoutVersion(old), "version", version.Version)
	}
	data, err := json.Marshal(now)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(p.LayoutFile(), append(data, '\n'), 0o600); err != nil {
		// For example, the disk is full. The daemon can still work.
		log.Warn("cannot write the layout file of the data folder", "file", p.LayoutFile(), "error", err)
	}
	return nil
}

// readLayoutFile reads the layout file path.
func readLayoutFile(path string) (layoutFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return layoutFile{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxLayoutFile))
	if err != nil {
		return layoutFile{}, err
	}
	var l layoutFile
	if err := json.Unmarshal(data, &l); err != nil {
		return layoutFile{}, fmt.Errorf("the file is not valid: %w", err)
	}
	if l.Layout < 1 {
		return layoutFile{}, errors.New("the file has no layout version")
	}
	return l, nil
}

// layoutVersion returns the Sandpit version of l for a message.
func layoutVersion(l layoutFile) string {
	v := l.Version
	if len(v) > 64 {
		v = v[:64]
	}
	for _, r := range v {
		if r <= ' ' || r > '~' {
			return "unknown version"
		}
	}
	if v == "" {
		return "unknown version"
	}
	return v
}
