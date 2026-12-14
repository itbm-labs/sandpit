package server

import (
	"net/http"

	"github.com/itbm/sandpit/internal/approvals"
	"github.com/itbm/sandpit/pkg/api"
)

// The kit grants and the kit approvals. Kits are not available yet, so
// each endpoint answers 501 not_implemented, and the hooks change
// nothing.

// KitGrantStore holds the kit grants (Options.KitGrants).
type KitGrantStore interface{}

// ListKitGrants implements api.ServerInterface.
func (s *server) ListKitGrants(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// PutKitGrant implements api.ServerInterface.
func (s *server) PutKitGrant(w http.ResponseWriter, r *http.Request, _ api.PutKitGrantParams) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// DeleteKitGrant implements api.ServerInterface.
func (s *server) DeleteKitGrant(w http.ResponseWriter, r *http.Request, _ string) {
	s.writeError(w, r, phaseError("Kit support", 4))
}

// answerKitApproval answers the approval id when it is a kit approval.
// It returns true when it wrote the answer. AnswerApproval calls it
// after it reads the body. No kit approval exists yet, so it returns
// false.
func (s *server) answerKitApproval(_ http.ResponseWriter, _ *http.Request, _ string, _ api.ApprovalAnswer) bool {
	traceHook("answerKitApproval")
	return false
}

// fillApprovalKit sets the kit fields of an approval. apiApproval calls
// it. No kit approval exists yet, so it changes nothing.
func fillApprovalKit(_ *api.Approval, _ approvals.Pending) {
	traceHook("fillApprovalKit")
}
