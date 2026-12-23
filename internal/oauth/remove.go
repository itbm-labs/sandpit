package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The removal of the secret of an OAuth service.
//
// RemoveRecord removes the secret of a credential service in a secret
// scope, for "sandpit secret rm". When the secret is an OAuth record and
// its provider has a revoke endpoint (openai), the Manager then revokes
// the record at the provider, on the host: it sends the refresh token of
// the record (else its access token) to Provider.RevokeURL. The revoke is
// best effort. Its result goes only to the log, and the record is gone in
// each case. The log line never has a token.

// RemoveRecord removes the secret of the credential service in the secret
// scope: an OAuth record or an API key. It takes the lock of the record,
// so that a refresh that runs at the same time does not write the record
// again. Then it revokes an OAuth record at the provider, as the comment
// at the top of this file tells. The revoke takes at most 15 seconds. It
// goes on when ctx ends, so that a client that goes away does not stop
// it. A missing secret gives an error that wraps secrets.ErrNotFound, and
// nothing changes.
func (m *Manager) RemoveRecord(ctx context.Context, scope, service string) error {
	if !validRecordScope(scope) || !secrets.ValidName(service) {
		return errRefreshScope
	}
	rs := m.refresher.record(scope, service)
	rs.write.Lock()
	v, err := m.store.Get(scope, service)
	if err != nil {
		rs.write.Unlock()
		return err
	}
	var tok Token
	isToken := IsToken(v)
	var perr error
	if isToken {
		tok, perr = ParseToken(v)
	}
	clear(v)
	if err := m.store.Delete(scope, service); err != nil {
		rs.write.Unlock()
		return err
	}
	rs.write.Unlock()
	if !isToken {
		return nil
	}
	if perr != nil {
		m.log.Warn("oauth: removed an OAuth record that does not parse, with no revoke", "scope", scope, "service", service,
			"error", cleanText(perr.Error(), maxBrowserText))
		return nil
	}
	if err := m.revokeHost(ctx, service, tok); err != nil {
		m.log.Warn("oauth: the revoke of the removed login at the provider failed", "scope", scope, "service", service,
			"provider", tok.Provider, "error", cleanText(err.Error(), maxBrowserText))
		return nil
	}
	if p, ok := m.providers.Lookup(tok.Provider); ok && p.RevokeURL != "" {
		m.log.Info("oauth: revoked the removed login at the provider", "scope", scope, "service", service, "provider", tok.Provider)
	}
	return nil
}

// errRevokeAnswer tells that the provider refused the revoke.
var errRevokeAnswer = errors.New("the provider refused the revoke")

// revokeHost sends a revoke of the record to its provider (RFC 7009). It
// does nothing when the provider has no revoke endpoint. The request has
// only token, token_type_hint and client_id, in the refresh encoding of
// the provider. The text of an error has no token.
func (m *Manager) revokeHost(ctx context.Context, service string, tok Token) error {
	p, ok := m.providers.Lookup(tok.Provider)
	if !ok || p.Service != service || p.RevokeURL == "" {
		return nil
	}
	token, hint := tok.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = tok.AccessToken, "access_token"
	}
	if token == "" {
		return nil
	}
	clientID := tok.ClientID
	if clientID == "" {
		clientID = p.ClientID
	}
	encoding := p.RefreshEncoding
	if encoding == "" {
		encoding = p.TokenEncoding
	}
	var ct string
	var body []byte
	switch encoding {
	case EncodingForm:
		v := url.Values{}
		v.Set("token", token)
		v.Set("token_type_hint", hint)
		v.Set("client_id", clientID)
		ct, body = ContentTypeForm, []byte(v.Encode())
	default:
		b, err := json.Marshal(map[string]string{"token": token, "token_type_hint": hint, "client_id": clientID})
		if err != nil {
			return errors.New("cannot encode the revoke request")
		}
		ct, body = ContentTypeJSON, b
	}
	defer clear(body)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	_, status, err := m.post(ctx, p.RevokeURL, ct, body, MaxTokenResponse)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("%w with HTTP status %d", errRevokeAnswer, status)
	}
	return nil
}
