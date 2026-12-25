package config

import "fmt"

// Checkpoints configures the checkpoints that the daemon makes itself. The
// user makes other checkpoints with "sandpit checkpoint create".
type Checkpoints struct {
	// BeforeRun makes a checkpoint of the disk and the workspace before the
	// agent of a sandbox starts.
	BeforeRun bool `yaml:"before_run" json:"before_run"`
	// BeforeApply makes a checkpoint of the host workspace before the
	// changes of a sandbox in review mode go to it. Nil means on. Use
	// CheckpointBeforeApply to read it.
	BeforeApply *bool `yaml:"before_apply,omitempty" json:"before_apply,omitempty"`
	// Keep is the number of the checkpoints of the daemon that a sandbox
	// keeps, from 1 to MaxKeepCheckpoints. The daemon removes the oldest
	// ones. It never removes a checkpoint of the user. Use KeepCheckpoints
	// to read it.
	Keep int `yaml:"keep" json:"keep"`
}

const (
	// DefaultKeepCheckpoints is the default of checkpoints.keep.
	DefaultKeepCheckpoints = 10
	// MaxKeepCheckpoints is the highest value of checkpoints.keep.
	MaxKeepCheckpoints = 100
)

// CheckpointBeforeApply tells if the daemon makes a checkpoint of the host
// workspace before an apply.
func (s Settings) CheckpointBeforeApply() bool {
	return s.Checkpoints.BeforeApply == nil || *s.Checkpoints.BeforeApply
}

// KeepCheckpoints returns checkpoints.keep. Zero gives
// DefaultKeepCheckpoints. Load never gives zero, but a Settings value that
// Load did not make can have it.
func (s Settings) KeepCheckpoints() int {
	if s.Checkpoints.Keep == 0 {
		return DefaultKeepCheckpoints
	}
	return s.Checkpoints.Keep
}

func (c Checkpoints) validate() error {
	if c.Keep < 1 || c.Keep > MaxKeepCheckpoints {
		return fmt.Errorf("checkpoints.keep must be from 1 to %d, not %d", MaxKeepCheckpoints, c.Keep)
	}
	return nil
}
