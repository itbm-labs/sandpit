package config

import (
	"strings"
	"testing"
)

// TestDetachKeysSetting checks the values of detach_keys.
func TestDetachKeysSetting(t *testing.T) {
	s := Defaults()
	if s.DetachKeys != "ctrl-p,ctrl-q" {
		t.Errorf("the default is %q", s.DetachKeys)
	}
	for v, ok := range map[string]bool{"": true, "ctrl-a,d": true, "ctrl-1": false, "a,": false} {
		s.DetachKeys = v
		err := s.Validate()
		if (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "detach_keys: ") {
			t.Errorf("detach_keys %q: %v", v, err)
		}
	}
}
