package vmmconf

import (
	"encoding/json"
	"fmt"
	"path/filepath"
)

// StopFile is the file in the runtime folder that tells why the sandbox
// stopped (StopInfo). The helper writes it at its end, and only when it
// knows a reason. The driver removes it before each start and after a stop
// that the user asked for.
const StopFile = "stopped.json"

// Reasons of a StopInfo.
const (
	// StopMemoryLimit: the sandbox needed more than its memory limit, and
	// the kernel of the host killed it.
	StopMemoryLimit = "memory-limit"
	// StopHostMemory: the host had no free memory, and its kernel killed
	// the sandbox, which was below its own limit.
	StopHostMemory = "host-memory"
)

// MaxStopFile is the largest size of StopFile.
const MaxStopFile = 4 << 10

// StopInfo is the content of StopFile.
type StopInfo struct {
	Reason string `json:"reason"`
}

// Write writes i to StopFile in the runtime folder dir.
func (i StopInfo) Write(dir string) error {
	data, err := json.Marshal(i)
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(dir, StopFile), append(data, '\n'), 0o600)
}

// ParseStopInfo reads the content of StopFile. The guest can attack the
// helper, so the file is untrusted: ParseStopInfo accepts only the reasons
// that this version knows.
func ParseStopInfo(data []byte) (StopInfo, error) {
	if len(data) > MaxStopFile {
		return StopInfo{}, fmt.Errorf("%s is larger than %d bytes", StopFile, MaxStopFile)
	}
	var i StopInfo
	if err := json.Unmarshal(data, &i); err != nil {
		return StopInfo{}, fmt.Errorf("read %s: %w", StopFile, err)
	}
	switch i.Reason {
	case StopMemoryLimit, StopHostMemory:
		return i, nil
	}
	return StopInfo{}, fmt.Errorf("%s has an unknown reason", StopFile)
}
