package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
)

var (
	// azureVaultRE is the name of a key vault: 3 to 24 characters.
	azureVaultRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]{1,22}[a-zA-Z0-9]$`)
	// azureNameRE is the name of a secret.
	azureNameRE = regexp.MustCompile(`^[0-9a-zA-Z-]{1,127}$`)
	// azureVersionRE is the version of a secret.
	azureVersionRE = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
)

// Limits of the verb list of the helper azure.
const (
	// azureMaxVaults is the largest number of key vaults that list reads.
	azureMaxVaults = 32
	// azureWorkers is the number of runs of az at the same time.
	azureWorkers = 4
)

// azureKey is a key of the helper azure: VAULT/NAME[/VERSION].
type azureKey struct {
	vault, name, version string
}

// parseAzureKey parses a key of the helper azure.
func parseAzureKey(key string) (azureKey, error) {
	p := strings.Split(key, "/")
	if len(p) < 2 || len(p) > 3 {
		return azureKey{}, badRequest("the key must be VAULT/NAME[/VERSION], with the name of the key vault")
	}
	k := azureKey{vault: p[0], name: p[1]}
	if len(p) == 3 {
		k.version = p[2]
	}
	switch {
	case !azureVaultRE.MatchString(k.vault):
		return azureKey{}, badRequest("the vault of the key is not a valid name of a key vault")
	case !azureNameRE.MatchString(k.name):
		return azureKey{}, badRequest("the secret name of the key is not valid: use 1 to 127 characters A-Z, a-z, 0-9 and \"-\"")
	case len(p) == 3 && !azureVersionRE.MatchString(k.version):
		return azureKey{}, badRequest("the version of the key is not valid: use the 32 hexadecimal digits of the version")
	}
	return k, nil
}

// azureGet runs "az keyvault secret show".
func azureGet(ctx context.Context, t *tool, key string) ([]byte, error) {
	k, err := parseAzureKey(key)
	if err != nil {
		return nil, err
	}
	t.hide = []string{key, k.vault, k.name, k.version}
	args := []string{"keyvault", "secret", "show", "--vault-name=" + k.vault, "--name=" + k.name}
	if k.version != "" {
		args = append(args, "--version="+k.version)
	}
	args = append(args, "--output=json")
	res, err := t.run(ctx, maxToolOutput, args...)
	if err != nil {
		return nil, err
	}
	defer res.wipe()
	if res.code != 0 {
		return nil, azureError(t, res)
	}
	return parseAzureValue(res.stdout)
}

// parseAzureValue parses the output of az keyvault secret show.
func parseAzureValue(out []byte) ([]byte, error) {
	var v struct {
		Value *string `json:"value"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	if v.Value == nil {
		return nil, notFound("the secret has no value")
	}
	return []byte(*v.Value), nil
}

// azureError returns the error of a run of az that failed.
func azureError(t *tool, res *result) error {
	switch {
	case stderrHas(res, "az login", "AADSTS", "refresh token", "Interactive authentication is needed",
		"No subscription found", "credentials have expired"):
		return t.errorf(needsLogin, res, "the Azure CLI is not logged in: run az login")
	case stderrHas(res, "SecretNotFound", "was not found in this key vault", "(NotFound)", "SecretDisabled",
		"disabled secret"):
		return t.errorf(notFound, res, "the key vault has no enabled secret for the key")
	case stderrHas(res, "unrecognized arguments", "the following arguments are required", "BadParameter") || res.code == 2:
		return t.errorf(badRequest, res, "the Azure CLI does not accept the key")
	case stderrHas(res, "Failed to resolve", "getaddrinfo", "Name or service not known", "Max retries exceeded"):
		return t.errorf(failed, res, "cannot connect to the key vault: check the name of the vault")
	}
	return t.errorf(failed, res, "az keyvault secret show failed")
}

// azureList runs "az keyvault list", then "az keyvault secret list" for
// each key vault, in the limits of listTime and listCalls.
func azureList(ctx context.Context, t *tool) ([]Key, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	res, err := t.run(ctx, maxToolListOutput, "keyvault", "list", "--output=json")
	if err != nil {
		return nil, err
	}
	if res.code != 0 {
		return nil, azureError(t, res)
	}
	vaults, err := parseAzureVaults(res.stdout)
	if err != nil {
		return nil, err
	}
	vaults = vaults[:min(len(vaults), azureMaxVaults, listCalls-1)]

	type answer struct {
		keys []Key
		err  error
	}
	answers := make([]answer, len(vaults))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(azureWorkers, len(vaults)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				answers[i].keys, answers[i].err = azureVaultSecrets(ctx, t, vaults[i])
			}
		}()
	}
	for i := range vaults {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	var keys []Key
	var firstErr error
	for _, a := range answers {
		keys = append(keys, a.keys...)
		if a.err != nil && !errors.As(a.err, new(*timeoutError)) {
			firstErr = firstOf(firstErr, a.err)
		}
	}
	if len(keys) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return keys, nil
}

// azureVaultSecrets lists the secrets of one key vault.
func azureVaultSecrets(ctx context.Context, t *tool, vault string) ([]Key, error) {
	if ctx.Err() != nil {
		return nil, nil
	}
	res, err := t.run(ctx, maxToolListOutput, "keyvault", "secret", "list", "--vault-name="+vault, "--output=json")
	if err != nil {
		return nil, err
	}
	if res.code != 0 {
		return nil, azureError(t, res)
	}
	return parseAzureSecrets(vault, res.stdout)
}

// parseAzureVaults parses the output of az keyvault list and returns the
// valid names.
func parseAzureVaults(out []byte) ([]string, error) {
	var v []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	var names []string
	for _, s := range v {
		if azureVaultRE.MatchString(s.Name) {
			names = append(names, s.Name)
		}
	}
	return names, nil
}

// parseAzureSecrets parses the output of az keyvault secret list for the
// key vault vault. It drops a disabled secret. An old az gives no name:
// then the name is the last part of the ID.
func parseAzureSecrets(vault string, out []byte) ([]Key, error) {
	var v []struct {
		Name        string  `json:"name"`
		ID          string  `json:"id"`
		ContentType *string `json:"contentType"`
		Attributes  *struct {
			Enabled *bool `json:"enabled"`
		} `json:"attributes"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	keys := make([]Key, 0, min(len(v), maxListKeys))
	for _, s := range v {
		if s.Attributes != nil && s.Attributes.Enabled != nil && !*s.Attributes.Enabled {
			continue
		}
		name := s.Name
		if name == "" {
			name = s.ID[strings.LastIndex(s.ID, "/")+1:]
		}
		if !azureNameRE.MatchString(name) {
			continue
		}
		k := Key{Key: vault + "/" + name}
		if s.ContentType != nil {
			k.Description = *s.ContentType
		}
		keys = append(keys, k)
	}
	return keys, nil
}
