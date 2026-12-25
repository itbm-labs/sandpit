package vmmconf

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
)

// UnpackStack is the standard input of "sandpit-vmm unpack-stack", as JSON.
// The command unpacks the layers of an image into several folders, each
// above the ones before it. A template then shares its lower folders with
// the other templates that have the same lower layers.
type UnpackStack struct {
	// Plan gives the owners of the files.
	Plan userns.Plan `json:"plan"`
	// Folders are all the folders of the image, the lowest first. A folder
	// with no layers is complete. The command only reads it.
	Folders []unpack.Folder `json:"folders"`
	// Work is an empty folder on the file system of the folders, for the
	// mounts. The caller removes it.
	Work string `json:"work"`
}

const (
	// MaxLowerDirs is the largest number of lower folders of one overlay
	// mount. The kernel limit is 500.
	MaxLowerDirs = 128
	// maxStackLayers limits the layers of all the folders.
	maxStackLayers = 1000
	// maxStackInput limits the size of the JSON text.
	maxStackInput = 4 << 20
)

// ReadUnpackStack reads and checks the input of "sandpit-vmm unpack-stack".
func ReadUnpackStack(r io.Reader) (*UnpackStack, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxStackInput+1))
	if err != nil {
		return nil, fmt.Errorf("read the folders: %w", err)
	}
	if len(b) > maxStackInput {
		return nil, fmt.Errorf("the list of the folders is larger than %d bytes", maxStackInput)
	}
	var s UnpackStack
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("read the folders: %w", err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

// Validate checks the paths and the number of the folders.
func (s *UnpackStack) Validate() error {
	if len(s.Folders) == 0 || len(s.Folders) > MaxLowerDirs {
		return fmt.Errorf("%d folders; the limit is 1 to %d", len(s.Folders), MaxLowerDirs)
	}
	if err := absClean("work", s.Work); err != nil {
		return err
	}
	// The overlay mount options cannot carry these characters.
	if strings.ContainsAny(s.Work, ",:\\") {
		return fmt.Errorf("the path %q has a comma, a colon or a backslash; overlayfs cannot use it", s.Work)
	}
	layers := 0
	seen := map[string]bool{s.Work: true}
	for i, f := range s.Folders {
		if err := absClean(fmt.Sprintf("folders[%d].dir", i), f.Dir); err != nil {
			return err
		}
		if strings.ContainsAny(f.Dir, ",:\\") {
			return fmt.Errorf("the path %q has a comma, a colon or a backslash; overlayfs cannot use it", f.Dir)
		}
		if seen[f.Dir] {
			return fmt.Errorf("folders[%d]: %s comes two times", i, f.Dir)
		}
		seen[f.Dir] = true
		for j, l := range f.Layers {
			if err := absClean(fmt.Sprintf("folders[%d].layers[%d]", i, j), l); err != nil {
				return err
			}
		}
		layers += len(f.Layers)
	}
	if layers == 0 {
		return errors.New("no layers to unpack")
	}
	if layers > maxStackLayers {
		return fmt.Errorf("%d layers; the limit is %d", layers, maxStackLayers)
	}
	return nil
}
