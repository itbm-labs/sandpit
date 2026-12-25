package config

import (
	"fmt"
	"runtime"
)

// Tasks configures the tasks of "sandpit task".
type Tasks struct {
	// Parallel is the largest number of attempts of all tasks that run at
	// the same time, from 1 to MaxTaskParallel. Zero means a number that fits
	// the processors of the host. Use TaskParallel to read it.
	Parallel int `yaml:"parallel" json:"parallel"`
}

// MaxTaskParallel is the highest value of tasks.parallel.
const MaxTaskParallel = 64

// TaskParallel returns tasks.parallel. The default is half of the processors
// of the host, from 1 to 4.
func (s Settings) TaskParallel() int {
	if s.Tasks.Parallel > 0 {
		return s.Tasks.Parallel
	}
	return min(4, max(1, runtime.NumCPU()/2))
}

func (t Tasks) validate() error {
	if t.Parallel < 0 || t.Parallel > MaxTaskParallel {
		return fmt.Errorf("tasks.parallel must be from 0 to %d, not %d", MaxTaskParallel, t.Parallel)
	}
	return nil
}
