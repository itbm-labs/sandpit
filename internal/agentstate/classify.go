package agentstate

import "strings"

// classify finds the state in the text of a terminal notification. sure
// is false when the text has no known word: the agent wants the attention
// of the user, but Sandpit does not know why.
func classify(text string) (s State, sure bool) {
	t := strings.ToLower(text)
	for _, c := range []struct {
		state State
		words []string
	}{
		{WaitingPermission, []string{"permission", "approval", "approve", "authoriz", "authoris", "confirm"}},
		{Failed, []string{"failed", "error"}},
		{WaitingInput, []string{"waiting", "waits", "needs your", "need your", "question", "input", "attention", "respond", "reply"}},
		{Finished, []string{"complete", "finished", "done", "ready", "turn ended"}},
	} {
		for _, w := range c.words {
			if strings.Contains(t, w) {
				return c.state, true
			}
		}
	}
	return WaitingInput, false
}
