package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The state of a secret.
//
// A sandbox has only placeholders, so an agent cannot tell the user that a
// key is old or that a password manager is locked. The server collects what
// the daemon knows: the last refusal of a server (credentials.Rejections),
// the last call of a credential helper (secrets.HelperChecker), and the last
// check with POST /v1/secrets/{scope}/{name}/verify. All of it is in memory.

// helperChecker returns the states of the helper secrets, or nil when the
// store has none.
func (s *server) helperChecker() secrets.HelperChecker {
	h, _ := s.opts.Secrets.(secrets.HelperChecker)
	return h
}

// secretStatus returns the state of the value of a secret, or nil when the
// daemon knows nothing. It reads no value and runs no helper.
func (s *server) secretStatus(e secrets.Entry) *api.SecretStatus {
	var helper *secrets.HelperStatus
	if hc := s.helperChecker(); e.Helper != "" && hc != nil {
		if st, ok := hc.HelperStatus(e.Scope, e.Name); ok {
			if st.Err != nil {
				return helperFailedStatus(e.Helper, st, false)
			}
			helper = &st
		}
	}
	if r, ok := s.opts.Rejections.Get(e.Scope, e.Name, e.UpdatedAt); ok {
		return &api.SecretStatus{
			State:      api.SecretStateRejected,
			Message:    r.Text() + ".",
			Hint:       ptr(r.Advice(e.Helper)),
			Time:       timePtr(r.Time),
			Host:       ptrIf(r.Host),
			Sandbox:    ptrIf(r.Sandbox),
			HttpStatus: ptr(r.Status),
		}
	}
	if host, at, ok := s.opts.Rejections.Accepted(e.Scope, e.Name, e.UpdatedAt); ok {
		return &api.SecretStatus{State: api.SecretStateOk, Message: host + " accepted the credential in a check.", Time: timePtr(at), Host: ptr(host)}
	}
	if helper != nil {
		return &api.SecretStatus{State: api.SecretStateOk, Message: "The credential helper " + e.Helper + " gave the value.", Time: timePtr(helper.Time)}
	}
	return nil
}

// helperFailedStatus is the state of a secret whose credential helper
// failed. With detail, the message has the cleaned error text of the helper:
// only the client that set the helper gets it.
func helperFailedStatus(helper string, st secrets.HelperStatus, detail bool) *api.SecretStatus {
	msg := "The credential helper " + helper + " did not give the value: " + st.Err.Error() + "."
	hint := ""
	var he *secrets.HelperError
	if errors.As(st.Err, &he) {
		msg = "The credential helper " + helper + " did not give the value: " + he.Err.Error() + "."
		hint = he.ErrorHint()
	}
	var ce *credhelper.Error
	if errors.As(st.Err, &ce) {
		msg = "The credential helper " + helper + " did not give the value: " + ce.ShortError() + "."
		if detail && ce.Stderr != "" {
			msg += " Its error text: " + ce.Stderr
		}
	}
	return &api.SecretStatus{State: api.SecretStateHelperFailed, Message: msg, Hint: ptrIf(hint), Time: timePtr(st.Time)}
}

// checkHelper runs the helper of a new helper secret one time, and checks
// the value. It returns the state when the helper failed, or nil. The caller
// must not hold s.customMu: a helper can wait for the user.
func (s *server) checkHelper(e secrets.Entry, custom bool) (*api.SecretStatus, []string) {
	hc := s.helperChecker()
	if hc == nil {
		return nil, nil
	}
	v, err := hc.CheckHelper(e.Scope, e.Name)
	defer clear(v)
	if err != nil {
		return helperFailedStatus(e.Helper, secrets.HelperStatus{Time: time.Now(), Err: err}, true), nil
	}
	if custom {
		if err := credentials.ValidateCustomValue(v); err != nil {
			return nil, []string{"The value of the helper does not work: " + err.Error() + "."}
		}
		return nil, nil
	}
	if svc, ok := credentials.LookupService(e.Name); ok && svc.ValueFormat == credentials.ValueAWS {
		if _, err := credentials.ParseAWSSecret(v); err != nil {
			return nil, []string{"The value of the helper does not work: " + err.Error() + "."}
		}
		return nil, nil
	}
	warnings, err := credentials.CheckValue(e.Name, v)
	if err != nil {
		warnings = []string{"The value of the helper does not work: " + err.Error() + "."}
	}
	return nil, warnings
}

// VerifySecret implements api.ServerInterface: it asks the server of a
// service if it accepts the stored value.
func (s *server) VerifySecret(w http.ResponseWriter, r *http.Request, scope string, name string) {
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	custom, err := secretName(name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if custom || !credentials.CanVerify(name) {
		s.writeError(w, r, errNoVerify("Sandpit cannot check the secret "+name+": it knows no request for it that costs nothing"))
		return
	}
	if s.opts.VerifyClient == nil {
		s.writeError(w, r, errNoVerify("this daemon cannot check a secret"))
		return
	}
	loaded := time.Now()
	v, err := s.opts.Secrets.Get(sc, name)
	if errors.Is(err, secrets.ErrNotFound) && !s.isHelperSecret(sc, name) {
		s.writeError(w, r, notFound("the %s has no secret %s", secrets.ScopeText(sc), name).
			withHint("Set it with: sandpit secret set "+name+scopeFlag(sc)))
		return
	}
	if err != nil {
		s.writeError(w, r, helperAPIError(err))
		return
	}
	defer clear(v)
	res, err := credentials.Verify(r.Context(), s.opts.VerifyClient, name, v)
	switch {
	case errors.Is(err, credentials.ErrNoVerify):
		s.writeError(w, r, errNoVerify(err.Error()))
		return
	case err != nil:
		s.writeError(w, r, invalid("%s", err.Error()))
		return
	}
	s.opts.Rejections.Verified(sc, name, res, v, loaded)
	s.log.Info("secret checked", "scope", sc, "name", name, "host", res.Host, "result", res.Result, "status", res.Status)
	out := api.SecretVerification{Result: api.SecretVerificationResult(res.Result), Message: res.Message, Host: ptrIf(res.Host)}
	if res.Status != 0 {
		out.HttpStatus = &res.Status
	}
	if res.Result == credentials.VerifyRefused {
		if rej, ok := s.opts.Rejections.Get(sc, name, time.Time{}); ok {
			helper := ""
			if hs := s.helperStore(); hs != nil {
				ref, _ := hs.HelperRef(sc, name)
				helper = ref.Helper
			}
			out.Hint = ptr(rej.Advice(helper))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// errNoVerify is the answer for a secret with no check.
func errNoVerify(text string) *apiError {
	return newError(http.StatusNotImplemented, "not_implemented", "%s", text).
		withHint("To see if a server refuses the secret later, run: sandpit secret ls")
}
