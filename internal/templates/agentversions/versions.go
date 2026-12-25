package agentversions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const (
	recordVersion = 1
	// maxRecordFile limits the size of the record file.
	maxRecordFile = 8 << 20
	// maxReleases is the number of releases that the record keeps for one
	// agent. A new release then replaces the oldest one.
	maxReleases = 50
)

// Versions gives the templates of the agent versions. It asks the vendors
// with a Source, and keeps a record in a file: the newest version of each
// agent, and the checksums of each version that this computer used. A
// version in the record needs no request, and always has the same
// checksums.
type Versions struct {
	src  *Source
	path string
	log  *slog.Logger
	now  func() time.Time

	mu     sync.Mutex
	agents map[string]*agentRecord
}

// recordFile is the content of the record file.
type recordFile struct {
	Version int `json:"version"`
	// Agents has the name of the template as the key.
	Agents map[string]*agentRecord `json:"agents"`
}

type agentRecord struct {
	// Latest is the newest version at the time CheckedAt.
	Latest    string    `json:"latest,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// Releases are in the order of their first use.
	Releases []recordedRelease `json:"releases,omitempty"`
}

type recordedRelease struct {
	officialtemplates.Release
	RecordedAt time.Time `json:"recorded_at"`
}

// Open returns the versions with the record of the file path. A missing
// file is an empty record. When the file is not valid, Open renames it to
// path + ".bad", writes a warning to log and starts with an empty record:
// Sandpit can get each value again from the vendor.
func Open(path string, src *Source, log *slog.Logger) *Versions {
	v := &Versions{src: src, path: path, log: log, now: time.Now, agents: map[string]*agentRecord{}}
	rf, err := readRecord(path)
	if err != nil {
		log.Warn("the record of the agent versions is not valid; the daemon starts a new one", "file", path, "err", err)
		if err := os.Rename(path, path+".bad"); err != nil {
			log.Warn("cannot rename the record of the agent versions", "file", path, "err", err)
		}
		return v
	}
	if rf != nil {
		v.agents = rf.Agents
	}
	return v
}

// readRecord reads the record file. The result is nil for a missing file.
func readRecord(path string) (*recordFile, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecordFile+1))
	if err != nil {
		return nil, err
	}
	return parseRecord(b)
}

func parseRecord(b []byte) (*recordFile, error) {
	if len(b) > maxRecordFile {
		return nil, fmt.Errorf("the file is larger than %d bytes", maxRecordFile)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var rf recordFile
	if err := dec.Decode(&rf); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file has more than one JSON value")
	}
	if rf.Version != recordVersion {
		return nil, fmt.Errorf("the version %d of the file is not known", rf.Version)
	}
	if rf.Agents == nil {
		rf.Agents = map[string]*agentRecord{}
	}
	for name, a := range rf.Agents {
		tp, ok := officialtemplates.Lookup(name)
		if !ok || a == nil {
			// An agent of another Sandpit version.
			delete(rf.Agents, name)
			continue
		}
		if got, err := tp.ParseVersion(a.Latest); err != nil || got != a.Latest {
			a.Latest, a.CheckedAt = "", time.Time{}
		}
		// With checks a release at each use, so that a release that does
		// not fit the template of this Sandpit version is no error here.
		a.Releases = a.Releases[max(0, len(a.Releases)-maxReleases):]
	}
	return &rf, nil
}

// Known returns the newest version of the agent of tp at the time of the
// last check, and this time. The version is empty before the first check.
// It sends no request.
func (v *Versions) Known(tp officialtemplates.Template) (version string, checked time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if a := v.agents[tp.Name]; a != nil {
		return a.Latest, a.CheckedAt
	}
	return "", time.Time{}
}

// Latest asks the vendor for the newest version of the agent of tp, and
// records it.
func (v *Versions) Latest(ctx context.Context, tp officialtemplates.Template) (string, error) {
	latest, err := v.src.Latest(ctx, tp)
	if err != nil {
		return "", err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	a := v.agent(tp)
	a.Latest, a.CheckedAt = latest, v.now().UTC()
	if err := v.save(); err != nil {
		// The next check asks the vendor again.
		v.log.Warn("cannot write the record of the agent versions", "file", v.path, "err", err)
	}
	return latest, nil
}

// Recorded returns the template with a version of the agent that needs no
// request: the pinned version, or a version of the record. version has the
// form of ParseVersion.
func (v *Versions) Recorded(tp officialtemplates.Template, version string) (officialtemplates.Template, bool) {
	tp = tp.Pinned()
	if r, err := tp.Release(); err == nil && r.Version == version {
		return tp, true
	}
	v.mu.Lock()
	r, ok := v.release(tp, version)
	v.mu.Unlock()
	if !ok {
		return officialtemplates.Template{}, false
	}
	out, err := tp.With(r)
	return out, err == nil
}

// All returns the pinned template of tp, and then the template of each
// release in the record, the last recorded one first.
func (v *Versions) All(tp officialtemplates.Template) []officialtemplates.Template {
	tp = tp.Pinned()
	out := []officialtemplates.Template{tp}
	v.mu.Lock()
	var rs []recordedRelease
	if a := v.agents[tp.Name]; a != nil {
		rs = slices.Clone(a.Releases)
	}
	v.mu.Unlock()
	for _, r := range slices.Backward(rs) {
		if t, err := tp.With(r.Release); err == nil {
			out = append(out, t)
		}
	}
	return out
}

// Template returns the template with a version of the agent. It asks the
// vendor for a version that is not in the record, and records its
// checksums. version has the form of ParseVersion.
func (v *Versions) Template(ctx context.Context, tp officialtemplates.Template, version string) (officialtemplates.Template, error) {
	none := officialtemplates.Template{}
	tp = tp.Pinned()
	if t, ok := v.Recorded(tp, version); ok {
		return t, v.keepPinned(tp, version)
	}
	v.mu.Lock()
	var known []officialtemplates.Release
	if a := v.agents[tp.Name]; a != nil {
		for _, r := range a.Releases {
			known = append(known, r.Release)
		}
	}
	v.mu.Unlock()
	r, err := v.src.Release(ctx, tp, version, known)
	if err != nil {
		return none, err
	}
	if err := v.record(tp, r); err != nil {
		var e *Error
		if errors.As(err, &e) {
			return none, err
		}
		return none, fmt.Errorf("cannot record the version %s of %s: %w", version, tp.Agent, err)
	}
	return tp.With(r)
}

// keepPinned records the pinned release of tp when it has the version. An
// upgrade of Sandpit changes the pinned version, and the record then still
// has the checksums of this one.
func (v *Versions) keepPinned(tp officialtemplates.Template, version string) error {
	v.mu.Lock()
	_, ok := v.release(tp, version)
	v.mu.Unlock()
	if ok {
		return nil
	}
	r, err := tp.Release()
	if err != nil {
		return err
	}
	if err := v.record(tp, r); err != nil {
		v.log.Warn("cannot write the record of the agent versions", "file", v.path, "err", err)
	}
	return nil
}

// record adds r to the record. A release in the record does not change:
// when r has other values, record returns an error.
func (v *Versions) record(tp officialtemplates.Template, r officialtemplates.Release) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	a := v.agent(tp)
	i := slices.IndexFunc(a.Releases, func(old recordedRelease) bool { return old.Version == r.Version })
	if i >= 0 {
		if maps.Equal(a.Releases[i].Args, r.Args) {
			return nil
		}
		if _, err := tp.With(a.Releases[i].Release); err == nil {
			return named(fail(ReasonChanged, "another request gave other checksums"), tp, r.Version)
		}
		// The release does not fit the template of this Sandpit version.
		a.Releases = slices.Delete(a.Releases, i, i+1)
	}
	old := slices.Clone(a.Releases)
	a.Releases = append(a.Releases, recordedRelease{Release: r, RecordedAt: v.now().UTC()})
	if n := len(a.Releases); n > maxReleases {
		a.Releases = slices.Delete(a.Releases, 0, n-maxReleases)
	}
	if err := v.save(); err != nil {
		a.Releases = old
		return err
	}
	return nil
}

// release returns the release of the record with the version.
func (v *Versions) release(tp officialtemplates.Template, version string) (officialtemplates.Release, bool) {
	if a := v.agents[tp.Name]; a != nil {
		for _, r := range a.Releases {
			if r.Version == version {
				return r.Release, true
			}
		}
	}
	return officialtemplates.Release{}, false
}

func (v *Versions) agent(tp officialtemplates.Template) *agentRecord {
	a := v.agents[tp.Name]
	if a == nil {
		a = &agentRecord{}
		v.agents[tp.Name] = a
	}
	return a
}

// save writes the record file. The caller holds mu.
func (v *Versions) save() error {
	b, err := json.MarshalIndent(recordFile{Version: recordVersion, Agents: v.agents}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(v.path, append(b, '\n'))
}

// writeFileAtomic writes a file with mode 0600: it writes a temporary file
// in the same folder, syncs it and renames it. It makes the folder when
// necessary.
func writeFileAtomic(name string, data []byte) (err error) {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(name)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}
