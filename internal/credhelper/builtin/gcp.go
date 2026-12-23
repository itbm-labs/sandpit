package builtin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"hash/crc32"
	"regexp"
	"strconv"
	"strings"
)

var (
	// gcpProjectRE is a project ID, a domain-scoped project ID or a
	// project number.
	gcpProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]{0,99}$`)
	// gcpLocationRE is a location of a regional secret.
	gcpLocationRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	// gcpSecretRE is the ID of a secret of Secret Manager.
	gcpSecretRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	// gcpVersionRE is a version number, latest or another alias of a
	// version. It does not start with "-", so gcloud cannot read it as an
	// option.
	gcpVersionRE = regexp.MustCompile(`^([1-9][0-9]{0,18}|[A-Za-z][A-Za-z0-9_-]{0,62})$`)
)

// gcpKeyFormat is the format of a key of the helper gcp.
const gcpKeyFormat = "projects/PROJECT/[locations/LOCATION/]secrets/SECRET[/versions/VERSION]"

// gcpKey is a key of the helper gcp.
type gcpKey struct {
	project, location, secret, version string
}

// parseGCPKey parses a key
// projects/PROJECT/[locations/LOCATION/]secrets/SECRET[/versions/VERSION].
// The default version is latest.
func parseGCPKey(key string) (gcpKey, error) {
	bad := badRequest("the key must be %s", gcpKeyFormat)
	p := strings.Split(key, "/")
	if len(p) < 4 || p[0] != "projects" {
		return gcpKey{}, bad
	}
	k := gcpKey{project: p[1], version: "latest"}
	p = p[2:]
	if p[0] == "locations" {
		if len(p) < 4 {
			return gcpKey{}, bad
		}
		k.location = p[1]
		p = p[2:]
	}
	switch {
	case len(p) == 2 && p[0] == "secrets":
		k.secret = p[1]
	case len(p) == 4 && p[0] == "secrets" && p[2] == "versions":
		k.secret, k.version = p[1], p[3]
	default:
		return gcpKey{}, bad
	}
	switch {
	case !gcpProjectRE.MatchString(k.project):
		return gcpKey{}, badRequest("the project of the key is not a valid project ID or project number")
	case k.location != "" && !gcpLocationRE.MatchString(k.location):
		return gcpKey{}, badRequest("the location of the key is not valid")
	case !gcpSecretRE.MatchString(k.secret):
		return gcpKey{}, badRequest("the secret ID of the key is not valid: use 1 to 255 characters A-Z, a-z, 0-9, \"_\" and \"-\"")
	case !gcpVersionRE.MatchString(k.version):
		return gcpKey{}, badRequest("the version of the key is not valid: use a number, latest or an alias")
	}
	return k, nil
}

// gcpGet runs "gcloud secrets versions access". gcloud writes the
// payload as base64 in JSON.
func gcpGet(ctx context.Context, t *tool, key string) ([]byte, error) {
	k, err := parseGCPKey(key)
	if err != nil {
		return nil, err
	}
	t.hide = []string{key, k.project, k.location, k.secret, k.version}
	args := []string{"secrets", "versions", "access", k.version, "--secret=" + k.secret, "--project=" + k.project}
	if k.location != "" {
		args = append(args, "--location="+k.location)
	}
	args = append(args, "--format=json")
	res, err := t.run(ctx, maxToolOutput, args...)
	if err != nil {
		return nil, err
	}
	defer res.wipe()
	if res.code != 0 {
		return nil, gcpError(t, res)
	}
	return parseGCPValue(res.stdout)
}

// parseGCPValue parses the output of gcloud secrets versions access
// --format=json. It decodes payload.data and checks payload.dataCrc32c
// when the output has it.
func parseGCPValue(out []byte) ([]byte, error) {
	var v struct {
		Payload *struct {
			Data       *string         `json:"data"`
			DataCrc32c json.RawMessage `json:"dataCrc32c"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	if v.Payload == nil || v.Payload.Data == nil {
		return nil, notFound("the secret version has no data")
	}
	data, ok := decodeBase64(*v.Payload.Data)
	if !ok {
		return nil, failed("the data of the secret version is not valid base64")
	}
	if c := bytes.Trim(bytes.TrimSpace(v.Payload.DataCrc32c), `"`); len(c) > 0 && !bytes.Equal(c, []byte("null")) {
		want, err := strconv.ParseUint(string(c), 10, 32)
		if err != nil || crc32.Checksum(data, crc32.MakeTable(crc32.Castagnoli)) != uint32(want) {
			clear(data)
			return nil, failed("the checksum of the secret version is not correct")
		}
	}
	return data, nil
}

// decodeBase64 decodes base64 with the URL alphabet or the standard
// alphabet, with or without padding. gcloud uses the URL alphabet.
func decodeBase64(s string) ([]byte, bool) {
	for _, enc := range []*base64.Encoding{base64.URLEncoding, base64.StdEncoding, base64.RawURLEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, true
		}
	}
	return nil, false
}

// gcpError returns the error of a run of gcloud that failed.
func gcpError(t *tool, res *result) error {
	switch {
	case stderrHas(res, "do not currently have an active account", "gcloud auth login", "reauthentication",
		"refresh your current auth tokens", "UNAUTHENTICATED", "invalid_grant", "Reauth"):
		return t.errorf(needsLogin, res, "gcloud is not logged in: run gcloud auth login")
	case stderrHas(res, "NOT_FOUND", "not found", "DISABLED state", "DESTROYED state"):
		return t.errorf(notFound, res, "Secret Manager has no enabled version for the key")
	case stderrHas(res, "INVALID_ARGUMENT", "unrecognized arguments", "Invalid value for"):
		return t.errorf(badRequest, res, "Secret Manager does not accept the key")
	case stderrHas(res, "Missing required argument [project]"):
		return t.errorf(failed, res, "gcloud has no default project: run gcloud config set project PROJECT")
	}
	return t.errorf(failed, res, "gcloud secrets versions access failed")
}

// gcpList runs "gcloud secrets list" and gives the secrets of the default
// project of gcloud.
func gcpList(ctx context.Context, t *tool) ([]Key, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	res, err := t.run(ctx, maxToolListOutput, "secrets", "list", "--format=json", "--limit="+strconv.Itoa(maxListKeys))
	if err != nil {
		return nil, err
	}
	if res.code != 0 {
		return nil, gcpError(t, res)
	}
	return parseGCPList(res.stdout)
}

// parseGCPList parses the output of gcloud secrets list --format=json.
// The name of a secret is projects/PROJECT/secrets/SECRET, a valid key.
func parseGCPList(out []byte) ([]Key, error) {
	var v []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	keys := make([]Key, 0, min(len(v), maxListKeys))
	for _, s := range v {
		if _, err := parseGCPKey(s.Name); err == nil {
			keys = append(keys, Key{Key: s.Name})
		}
	}
	return keys, nil
}
