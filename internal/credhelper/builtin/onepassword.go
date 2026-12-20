package builtin

import (
	"bytes"
	"context"
	"strings"
)

// opPrefix is the start of a 1Password secret reference.
const opPrefix = "op://"

// opListHint tells how to find a key for the helper 1password, which
// cannot list keys.
const opListHint = "In the 1Password app, open the item, select the arrow of a field and select Copy Secret Reference. Use that text as the key"

// parseOPKey checks a 1Password secret reference,
// op://VAULT/ITEM/[SECTION/]FIELD with an optional query, and returns
// its parts for the summary of an error.
func parseOPKey(key string) ([]string, error) {
	rest, ok := strings.CutPrefix(key, opPrefix)
	if !ok {
		return nil, badRequest("the key must be a 1Password secret reference: op://VAULT/ITEM/[SECTION/]FIELD")
	}
	ref, query, _ := strings.Cut(rest, "?")
	parts := strings.Split(ref, "/")
	if len(parts) < 3 || len(parts) > 4 {
		return nil, badRequest("the key must be a 1Password secret reference: op://VAULT/ITEM/[SECTION/]FIELD")
	}
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			return nil, badRequest("a part of the secret reference is empty")
		}
	}
	return append(parts, key, ref, query), nil
}

// opGet runs "op read REFERENCE". op writes the value and a new line.
func opGet(ctx context.Context, t *tool, key string) ([]byte, error) {
	parts, err := parseOPKey(key)
	if err != nil {
		return nil, err
	}
	t.hide = parts
	res, err := t.run(ctx, maxToolOutput, "read", "--", key)
	if err != nil {
		return nil, err
	}
	if res.code != 0 {
		defer res.wipe()
		return nil, opError(t, res)
	}
	return bytes.TrimSuffix(res.stdout, []byte("\n")), nil
}

// opError returns the error of a run of op that failed.
func opError(t *tool, res *result) error {
	switch {
	case stderrHas(res, "no accounts configured", "not currently signed in", "you are not signed in",
		"session expired", "sign in again", "authorization prompt dismissed", "authorization timeout",
		"account is not signed in", "error initializing client", "is locked", "unlock 1password",
		"service account token", "connect_token", "invalid token"):
		return t.errorf(needsLogin, res,
			"op is not signed in: unlock the 1Password app with the CLI integration on, run op signin, or give a service account token")
	case stderrHas(res, "invalid secret reference", "too few '/'", "too many '/'"):
		return t.errorf(badRequest, res, "1Password does not accept the secret reference")
	case stderrHas(res, "isn't a vault", "isn't an item", "isn't a field", "isn't a section",
		"could not find", "no item found", "not found", "more than one item matches", "more than one vault matches"):
		return t.errorf(notFound, res, "1Password has no single field for the secret reference")
	}
	return t.errorf(failed, res, "op read failed")
}
