package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/atomicfile"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The file of the texts that the CLI showed already (paths.CLIShownFile).
// Some warnings tell a fact about this computer. The user must know it, but
// not at each create.

const (
	// maxShown is the most texts in the file. The CLI drops the oldest one.
	maxShown = 64
	// maxShownFile is the largest file that the CLI reads.
	maxShownFile = 64 << 10
)

type shownFile struct {
	Version int      `json:"version"`
	Shown   []string `json:"shown"`
}

// firstTime tells if the CLI did not show the text key before, and records
// it. When the file cannot be read or written, the text is new: it is better
// to show a warning two times than never.
func (a *app) firstTime(key string) bool {
	p, err := a.d.Paths()
	if err != nil {
		return true
	}
	file := p.CLIShownFile()
	sf := readShown(file)
	if slices.Contains(sf.Shown, key) {
		return false
	}
	sf.Shown = append(sf.Shown, key)
	if n := len(sf.Shown) - maxShown; n > 0 {
		sf.Shown = sf.Shown[n:]
	}
	if b, err := json.MarshalIndent(sf, "", "  "); err == nil && paths.MakeDir(p.StateDir) == nil {
		_ = atomicfile.Write(file, append(b, '\n'), 0o600)
	}
	return true
}

// wasShown tells if firstTime recorded the text key.
func (a *app) wasShown(key string) bool {
	p, err := a.d.Paths()
	return err == nil && slices.Contains(readShown(p.CLIShownFile()).Shown, key)
}

func readShown(file string) shownFile {
	none := shownFile{Version: 1}
	f, err := os.Open(file)
	if err != nil {
		return none
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxShownFile+1))
	var sf shownFile
	if err != nil || len(b) > maxShownFile || json.Unmarshal(bytes.TrimSpace(b), &sf) != nil || sf.Version != 1 {
		return none
	}
	return sf
}

// docsLimited is the page about the features that work only partly.
const docsLimited = "https://github.com/itbm-labs/sandpit/blob/main/docs/troubleshooting.md#a-feature-works-only-partly"

// warnLimited tells the features that work only partly for a new sandbox. The
// list comes from the backend and the host, so it is the same for the next
// sandbox: the CLI shows it one time.
func (a *app) warnLimited(sb *api.Sandbox) {
	l := slices.Clone(strs(sb.Limited))
	if len(l) == 0 {
		return
	}
	slices.Sort(l)
	list := oneLine(strings.Join(l, ", "))
	if !a.firstTime("limited " + truncate(oneLine(sb.Backend)+": "+list, 1024)) {
		return
	}
	a.warnf("these features work only partly on the %s backend: %s. See %s. Sandpit shows this warning one time; sandpit inspect shows the list of each sandbox.", clean(sb.Backend), list, docsLimited)
}
