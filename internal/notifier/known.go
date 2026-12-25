package notifier

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
)

// The states that the user knows, in a file.
//
// After a start, the daemon gets the state of each running agent again. A
// state of the last minute (oldState) can be new for the user: it can have
// started while no daemon ran. The file (Options.File) tells which of these
// states had a notification. It has no text of the agent.

// maxKnownFile is the largest file that the Notifier reads.
const maxKnownFile = 1 << 20

// knownFile is the content of the file.
type knownFile struct {
	// Agents has the last state of each sandbox, by the sandbox name.
	Agents map[string]knownState `json:"agents"`
}

type knownState struct {
	State agentstate.State `json:"state"`
	Since time.Time        `json:"since"`
	Seq   uint64           `json:"seq"`
}

// readKnown reads the file at path. A file that does not exist gives an
// empty map.
func readKnown(path string) (map[string]knownState, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]knownState{}, nil
	}
	if err != nil {
		return map[string]knownState{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxKnownFile+1))
	if err == nil && len(data) > maxKnownFile {
		err = errors.New("the file is too large")
	}
	var k knownFile
	if err == nil {
		err = json.Unmarshal(data, &k)
	}
	if err != nil || k.Agents == nil {
		return map[string]knownState{}, err
	}
	return k.Agents, nil
}

// writeKnown replaces the file at path.
func writeKnown(path string, known map[string]knownState) error {
	data, err := json.Marshal(knownFile{Agents: known})
	if err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600.
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// know records that the user needs no notification for the state st any
// more.
func (n *Notifier) know(name string, b *box, st agentstate.Status, now time.Time) {
	b.last = st
	if n.o.File == "" {
		return
	}
	// The first look knows an older state with no file.
	maps.DeleteFunc(n.known, func(_ string, k knownState) bool { return now.Sub(k.Since).Abs() > oldState })
	n.known[name] = knownState{State: st.State, Since: st.Since, Seq: st.Seq}
	n.fileError(writeKnown(n.o.File, n.known))
}

// fileError logs the first error of the file. The notifications work with
// no file.
func (n *Notifier) fileError(err error) {
	if err == nil || n.toldFile {
		return
	}
	n.toldFile = true
	n.o.Logger.Warn("cannot keep the last notifications; a start of the daemon can repeat a notification", "err", fmt.Sprint(err))
}
