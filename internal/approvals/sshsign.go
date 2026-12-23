package approvals

import (
	"context"

	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// SignConfirmer returns a Confirmer of package sshagent for the sandbox
// with this name. Its ConfirmSign calls AskSignature. Give it to each
// Filter of the sandbox in sshagent.Options.Confirmer.
//
// An answer gives no error, also a deny and the timeout. An error from
// AskSignature (for example ErrTooManyPending, or the end of ctx) is an
// error of ConfirmSign, so that the Filter can report the reason. The
// Filter keeps the grant of a "sandbox" answer in its Grants.
func (m *Manager) SignConfirmer(sandbox string) sshagent.Confirmer {
	return sshagent.ConfirmFunc(func(ctx context.Context, req sshagent.SignRequest) (sshagent.Answer, error) {
		allow, scope, err := m.AskSignature(ctx, signRequest(sandbox, req))
		if err != nil {
			return sshagent.Answer{}, err
		}
		return sshagent.Answer{Allow: allow, Scope: scope}, nil
	})
}

// signRequest converts a question of package sshagent to a Request for
// AskSignature. AskSignature cleans the text again.
func signRequest(sandbox string, req sshagent.SignRequest) Request {
	out := Request{
		Kind:    KindSSHSign,
		Sandbox: sandbox,
		SSH: &SSHSign{
			KeyFingerprint:        req.Fingerprint,
			KeyType:               req.KeyType,
			KeyComment:            req.Comment,
			Purpose:               req.Purpose,
			User:                  req.User,
			Namespace:             req.Namespace,
			ServerHostKey:         req.ServerHostKey,
			ServerHostKeyVerified: req.ServerHostKeyVerified,
		},
	}
	if p := req.Process; p != nil {
		out.Process = &ProcessInfo{PID: p.PID, Command: p.Command, User: p.User}
	}
	return out
}
