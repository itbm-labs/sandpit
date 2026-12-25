package guestproto

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The environment of new processes.
//
// Config.Env is the environment of each session of the guest. A credential
// that the user sets while the sandbox runs gives a new variable, and the
// removal of a credential takes a variable away. OpAgentEnv changes the
// environment for the sessions that start later: the agent session, the exec
// sessions and the SSH sessions. A process that runs keeps its environment.
// The change stays until the sandbox stops: the next start gets a new
// Config.

const (
	// OpAgentEnv sets the variables Request.Env and removes the variables
	// Request.Unset. Response.Changed tells if a variable changed. Feature:
	// FeatureAgentEnv.
	OpAgentEnv = "agent.env"
	// FeatureAgentEnv is the feature of OpAgentEnv.
	FeatureAgentEnv = "agent-env"
	// MaxAgentEnv is the largest number of variables of one OpAgentEnv
	// request.
	MaxAgentEnv = 1024
)

// CheckAgentEnv checks the variables of an OpAgentEnv request. An error
// never has a value, because a value can be a placeholder.
func CheckAgentEnv(set map[string]string, unset []string) error {
	if len(set)+len(unset) > MaxAgentEnv {
		return fmt.Errorf("the request has more than %d variables", MaxAgentEnv)
	}
	check := func(name string) error {
		if name == "" {
			return errors.New("a variable has no name")
		}
		if strings.ContainsAny(name, "=\x00") {
			return fmt.Errorf("the variable name %q is not valid", name)
		}
		return nil
	}
	for k, v := range set {
		if err := check(k); err != nil {
			return err
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("the value of the variable %s has a NUL byte", k)
		}
		if slices.Contains(unset, k) {
			return fmt.Errorf("the request sets and removes the variable %s", k)
		}
	}
	for _, k := range unset {
		if err := check(k); err != nil {
			return err
		}
	}
	return nil
}
