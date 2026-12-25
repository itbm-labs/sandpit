package guestproto

import (
	"strconv"
	"strings"
	"testing"
)

func TestCheckAgentEnv(t *testing.T) {
	many := map[string]string{}
	for i := range MaxAgentEnv {
		many["V"+strconv.Itoa(i)] = "x"
	}
	tests := []struct {
		name  string
		set   map[string]string
		unset []string
		want  string
	}{
		{"empty", nil, nil, ""},
		{"set and unset", map[string]string{"A": "secret", "b.c": ""}, []string{"D"}, ""},
		{"most", many, nil, ""},
		{"too many", many, []string{"A"}, "more than 1024"},
		{"no name", map[string]string{"": "secret"}, nil, "no name"},
		{"no name to remove", nil, []string{""}, "no name"},
		{"equals sign", map[string]string{"A=B": "secret"}, nil, "not valid"},
		{"NUL in a name", nil, []string{"A\x00"}, "not valid"},
		{"NUL in a value", map[string]string{"A": "secret\x00"}, nil, "variable A has a NUL byte"},
		{"both", map[string]string{"A": "secret"}, []string{"A"}, "sets and removes the variable A"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckAgentEnv(tt.set, tt.unset)
			if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CheckAgentEnv = %v, want %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("the error %q has a value", err)
			}
		})
	}
}
