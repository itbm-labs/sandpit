package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// vaultFieldHint is the description of a key that the verb list gives.
// The key of a get needs a field too.
const vaultFieldHint = "Add #FIELD to the key, for example #password"

// parseVaultKey splits a key PATH#FIELD of the helper vault. The path has
// the mount of the KV secrets engine first, for example secret/app/db.
func parseVaultKey(key string) (path, field string, err error) {
	path, field, ok := strings.Cut(key, "#")
	if !ok || field == "" {
		return "", "", badRequest("the key must be PATH#FIELD, for example secret/app/db#password")
	}
	if !validVaultPath(path) {
		return "", "", badRequest("the path of the key is not valid: use parts with no spaces, separated by \"/\", for example secret/app/db")
	}
	return path, field, nil
}

// validVaultPath tells if p is a path of a secret: parts separated by
// "/", with no empty part, no "." or ".." part, no space and no "-" at the
// start.
func validVaultPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "-") || strings.ContainsAny(p, " \t?") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// vaultGet runs "vault kv get -format=json -field=FIELD -- PATH". vault
// writes the value of the field as JSON.
func vaultGet(ctx context.Context, t *tool, key string) ([]byte, error) {
	path, field, err := parseVaultKey(key)
	if err != nil {
		return nil, err
	}
	t.hide = append(strings.Split(path, "/"), key, path, field)
	res, err := t.run(ctx, maxToolOutput, "kv", "get", "-format=json", "-field="+field, "--", path)
	if err != nil {
		return nil, err
	}
	defer res.wipe()
	if res.code != 0 {
		return nil, vaultError(t, res)
	}
	return parseVaultValue(res.stdout)
}

// parseVaultValue parses the output of vault kv get -field.
func parseVaultValue(out []byte) ([]byte, error) {
	v, ok, err := jsonText(out)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, notFound("the field of the secret is null")
	}
	return v, nil
}

// vaultError returns the error of a run of vault that failed.
func vaultError(t *tool, res *result) error {
	switch {
	case stderrHas(res, "no value found at", "no data found at", "not present in secret", "code: 404"):
		return t.errorf(notFound, res, "Vault has no value for the key")
	case stderrHas(res, "invalid token", "missing client token", "permission denied", "token is expired", "code: 403"):
		return t.errorf(needsLogin, res,
			"Vault refused the request: run vault login, or use a token that can read the path")
	case stderrHas(res, "connection refused", "no such host", "server gave http response to https client",
		"certificate", "i/o timeout", "dial tcp"):
		return t.errorf(failed, res,
			"cannot connect to the Vault server: set VAULT_ADDR for the daemon and add VAULT_ADDR to credential_helpers.pass_env")
	case stderrHas(res, "flag provided but not defined", "too many arguments", "not enough arguments"):
		return t.errorf(badRequest, res, "vault does not accept the key")
	}
	return t.errorf(failed, res, "vault kv get failed")
}

// Limits of the verb list of the helper vault.
const (
	// vaultMaxMounts is the largest number of KV mounts that list reads.
	vaultMaxMounts = 32
)

// vaultList lists the secrets of the KV mounts that the token can see.
// It runs "vault read sys/internal/ui/mounts", then "vault kv list" for
// each folder, in the limits of listBudget. A key has no field: the
// description tells the user to add one.
func vaultList(ctx context.Context, t *tool) ([]Key, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	res, err := t.run(ctx, maxToolListOutput, "read", "-format=json", "sys/internal/ui/mounts")
	if err != nil {
		return nil, err
	}
	if res.code != 0 {
		return nil, vaultError(t, res)
	}
	mounts, err := parseVaultMounts(res.stdout)
	if err != nil {
		return nil, err
	}
	w := newWalk(listCalls - 1)
	for _, m := range mounts {
		w.push(m)
	}
	var keys []Key
	var firstErr error
	for prefix, ok := w.next(); ok && len(keys) < maxListKeys; prefix, ok = w.next() {
		if ctx.Err() != nil {
			break
		}
		res, err := t.run(ctx, maxToolListOutput, "kv", "list", "-format=json", "--", prefix)
		if err != nil {
			if errors.As(err, new(*timeoutError)) {
				break
			}
			firstErr = firstOf(firstErr, err)
			continue
		}
		if res.code != 0 {
			// An empty folder gives "{}" and the exit code 2.
			if !stderrHas(res, "no value found at") && strings.TrimSpace(string(res.stdout)) != "{}" {
				firstErr = firstOf(firstErr, vaultError(t, res))
			}
			continue
		}
		names, err := parseVaultKeys(res.stdout)
		if err != nil {
			firstErr = firstOf(firstErr, err)
			continue
		}
		for _, n := range names {
			if strings.HasSuffix(n, "/") {
				w.push(prefix + n)
				continue
			}
			keys = append(keys, Key{Key: prefix + n, Description: vaultFieldHint})
		}
	}
	if len(keys) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return keys, nil
}

// parseVaultMounts parses the output of vault read sys/internal/ui/mounts
// and returns the KV mounts, each with "/" at the end, sorted.
func parseVaultMounts(out []byte) ([]string, error) {
	var v struct {
		Data struct {
			Secret map[string]struct {
				Type string `json:"type"`
			} `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	var mounts []string
	for name, m := range v.Data.Secret {
		if m.Type != "kv" && m.Type != "generic" {
			continue
		}
		if !strings.HasSuffix(name, "/") {
			name += "/"
		}
		if validVaultPath(strings.TrimSuffix(name, "/")) && validKey(name) {
			mounts = append(mounts, name)
		}
	}
	slices.Sort(mounts)
	if len(mounts) > vaultMaxMounts {
		mounts = mounts[:vaultMaxMounts]
	}
	return mounts, nil
}

// parseVaultKeys parses the output of vault kv list: a JSON array of
// names. A folder name has "/" at the end. It drops a name that would
// make a path that is not valid.
func parseVaultKeys(out []byte) ([]string, error) {
	var names []string
	if err := json.Unmarshal(out, &names); err != nil {
		return nil, errBadJSON
	}
	kept := names[:0]
	for _, n := range names {
		if validVaultPath(strings.TrimSuffix(n, "/")) && !strings.Contains(n, "#") && validKey(n) {
			kept = append(kept, n)
		}
	}
	return kept, nil
}
