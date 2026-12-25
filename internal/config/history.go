package config

import (
	"fmt"
	"time"
)

// History configures the store of the conversations of the agents on the
// host. The daemon copies the conversations of a sandbox to the store before
// a stop and before a forced remove.
type History struct {
	// Keep turns the copies on. Nil means on. Use HistoryKept to read it.
	Keep *bool `yaml:"keep,omitempty" json:"keep,omitempty"`
	// MaxSize is the maximum size of the store: 0, or at least
	// MinHistorySize. The daemon removes the oldest conversations above it.
	// 0 means no limit.
	MaxSize ByteSize `yaml:"max_size" json:"max_size"`
	// MaxAge is the longest time that the daemon keeps a conversation after
	// its last change. 0 means no limit.
	MaxAge Duration `yaml:"max_age" json:"max_age"`
}

const (
	// DefaultHistorySize is the default of history.max_size.
	DefaultHistorySize = 1 << 30
	// MinHistorySize is the lowest value of history.max_size that is not 0.
	MinHistorySize = 16 << 20
	// DefaultHistoryAge is the default of history.max_age: 30 days.
	DefaultHistoryAge = 30 * 24 * time.Hour
)

// HistoryKept tells if the daemon keeps the conversations of the agents.
func (s Settings) HistoryKept() bool { return s.History.Keep == nil || *s.History.Keep }

func (h History) validate() error {
	if h.MaxSize < 0 || h.MaxSize > 0 && h.MaxSize < MinHistorySize {
		return fmt.Errorf("history.max_size must be 0 or at least 16MiB, not %s", formatSize(int64(h.MaxSize)))
	}
	if h.MaxAge < 0 {
		return fmt.Errorf("history.max_age must not be negative, not %s", h.MaxAge.D())
	}
	return nil
}
