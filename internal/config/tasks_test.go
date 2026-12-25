package config

import "testing"

func TestTaskParallel(t *testing.T) {
	if n := (Settings{}).TaskParallel(); n < 1 || n > 4 {
		t.Errorf("default %d", n)
	}
	if n := (Settings{Tasks: Tasks{Parallel: 9}}).TaskParallel(); n != 9 {
		t.Errorf("parallel %d, want 9", n)
	}
	for n, ok := range map[int]bool{-1: false, 0: true, 1: true, MaxTaskParallel: true, MaxTaskParallel + 1: false} {
		if err := (Tasks{Parallel: n}).validate(); (err == nil) != ok {
			t.Errorf("validate %d: %v", n, err)
		}
	}
}
