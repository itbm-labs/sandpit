package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The kit grants and the kit approvals. As in the daemon, each endpoint
// answers 501 not_implemented with the text of the daemon, and the hook
// changes nothing.

// ListKitGrants implements api.ServerInterface.
func (s *Server) ListKitGrants(w http.ResponseWriter, _ *http.Request) {
	phaseError(w, "Kit support", 4)
}

// PutKitGrant implements api.ServerInterface.
func (s *Server) PutKitGrant(w http.ResponseWriter, _ *http.Request, _ api.PutKitGrantParams) {
	phaseError(w, "Kit support", 4)
}

// DeleteKitGrant implements api.ServerInterface.
func (s *Server) DeleteKitGrant(w http.ResponseWriter, _ *http.Request, _ string) {
	phaseError(w, "Kit support", 4)
}

// answerKitApproval answers the approval id when it is a kit approval, and
// returns true when it wrote the answer. AnswerApproval calls it with s.mu
// held, after it reads the body. No kit approval exists yet, so it returns
// false.
func (s *Server) answerKitApproval(_ http.ResponseWriter, _ string, _ api.ApprovalAnswer) bool {
	return false
}
