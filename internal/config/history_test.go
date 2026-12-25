package config

import (
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestHistory(t *testing.T) {
	for _, tt := range []struct {
		name, yaml string
		want       func(Settings) bool
		err        string
	}{
		{"default", "", func(s Settings) bool {
			return s.HistoryKept() && s.History.MaxSize == 1<<30 && s.History.MaxAge.D() == 720*time.Hour
		}, ""},
		{"all keys", "history:\n  keep: false\n  max_size: 0\n  max_age: 24h\n", func(s Settings) bool {
			return !s.HistoryKept() && s.History.MaxSize == 0 && s.History.MaxAge.D() == 24*time.Hour
		}, ""},
		{"one key", "history:\n  max_age: 0\n", func(s Settings) bool {
			return s.HistoryKept() && s.History.MaxSize == 1<<30 && s.History.MaxAge == 0
		}, ""},
		{"small", "history:\n  max_size: 1MiB\n", nil, "history.max_size must be 0 or at least 16MiB, not 1MiB"},
		{"negative", "history:\n  max_age: -1h\n", nil, "history.max_age must not be negative"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := Defaults()
			if err := yaml.Unmarshal([]byte(tt.yaml), &s); err != nil {
				t.Fatal(err)
			}
			err := s.Validate()
			switch {
			case tt.err != "":
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("Validate = %v, want %q", err, tt.err)
				}
			case err != nil:
				t.Error(err)
			case !tt.want(s):
				t.Errorf("settings = %+v", s.History)
			}
		})
	}
}
