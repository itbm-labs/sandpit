package vmm

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// maxStateBytes limits the size of a runsc state file that the helper reads.
const maxStateBytes = 4 << 20

// runscPIDs are the host processes of a runsc container.
type runscPIDs struct {
	Sandbox int
	Gofer   int
}

// parseRunscState reads the process IDs from a runsc state file.
func parseRunscState(data []byte) (runscPIDs, error) {
	var st struct {
		GoferPID int `json:"goferPid"`
		Sandbox  *struct {
			PID int `json:"pid"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return runscPIDs{}, err
	}
	var p runscPIDs
	if st.Sandbox != nil && st.Sandbox.PID > 0 {
		p.Sandbox = st.Sandbox.PID
	}
	if st.GoferPID > 0 {
		p.Gofer = st.GoferPID
	}
	return p, nil
}

// readRunscState finds the state file of container id in the runsc root
// folder and returns its process IDs. It returns an error when the file
// does not exist yet.
func readRunscState(root, id string) (runscPIDs, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return runscPIDs{}, err
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, id+"_sandbox:") || !strings.HasSuffix(name, ".state") {
			continue
		}
		f, err := os.Open(filepath.Join(root, name))
		if err != nil {
			return runscPIDs{}, err
		}
		data, err := io.ReadAll(io.LimitReader(f, maxStateBytes))
		f.Close()
		if err != nil {
			return runscPIDs{}, err
		}
		return parseRunscState(data)
	}
	return runscPIDs{}, errors.New("no runsc state file yet")
}

// clearDir removes all entries of dir, but not dir.
func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var first error
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	return first
}
