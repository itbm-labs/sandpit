package services

import (
	"context"

	"github.com/itbm/sandpit/pkg/api"
)

// ApprovalService lists and answers the approvals that wait.
type ApprovalService struct {
	d *Deps
}

// List returns the approvals that wait.
func (s *ApprovalService) List(ctx context.Context) ([]api.Approval, error) {
	return s.d.Client.ListApprovals(ctx)
}

// Answer answers an approval. decision is allow or deny. scope is once,
// sandbox or always; empty means once. A deny always has the scope once.
// The daemon also refuses a scope that the kind of approval does not
// allow, for example always for an SSH signature.
func (s *ApprovalService) Answer(ctx context.Context, id, decision, scope string) (*api.Approval, error) {
	if err := checkID("approval", id); err != nil {
		return nil, err
	}
	var a api.ApprovalAnswer
	switch decision {
	case "allow":
		a.Decision = api.ApprovalAnswerDecisionAllow
	case "deny":
		a.Decision = api.ApprovalAnswerDecisionDeny
	default:
		return nil, invalidf("the decision must be allow or deny")
	}
	switch scope {
	case "", "once":
		a.Scope = ptr(api.ApprovalAnswerScopeOnce)
	case "sandbox":
		a.Scope = ptr(api.ApprovalAnswerScopeSandbox)
	case "always":
		a.Scope = ptr(api.ApprovalAnswerScopeAlways)
	default:
		return nil, invalidf("the scope must be once, sandbox or always")
	}
	if a.Decision == api.ApprovalAnswerDecisionDeny && *a.Scope != api.ApprovalAnswerScopeOnce {
		return nil, invalidf("a deny blocks only this request, so its scope must be once")
	}
	return s.d.Client.AnswerApproval(ctx, id, a)
}
