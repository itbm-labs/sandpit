package builtin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

var (
	// awsNameRE is the name of a secret of AWS Secrets Manager.
	awsNameRE = regexp.MustCompile(`^[A-Za-z0-9/_+=.@-]{1,512}$`)
	// awsARNRE is the ARN of a secret:
	// arn:PARTITION:secretsmanager:REGION:ACCOUNT:secret:NAME.
	awsARNRE = regexp.MustCompile(`^arn:(aws[a-z-]{0,20}):secretsmanager:([a-z0-9-]{1,32}):([0-9]{12}):secret:([A-Za-z0-9/_+=.@-]{1,512})$`)
)

// awsKey is a key of the helper aws: NAME_OR_ARN[#FIELD].
type awsKey struct {
	// id is the name or the ARN of the secret.
	id string
	// region is the region of an ARN, or "".
	region string
	// field is the field of a JSON secret, or "".
	field string
	// hide are the parts of the key for the summary of an error.
	hide []string
}

// parseAWSKey parses a key of the helper aws.
func parseAWSKey(key string) (awsKey, error) {
	id, field, hasField := strings.Cut(key, "#")
	if hasField && field == "" {
		return awsKey{}, badRequest("the field after \"#\" is empty")
	}
	k := awsKey{id: id, field: field, hide: []string{key, id, field}}
	if m := awsARNRE.FindStringSubmatch(id); m != nil {
		k.region = m[2]
		k.hide = append(k.hide, m[3], m[4])
		return k, nil
	}
	if strings.HasPrefix(id, "arn:") {
		return awsKey{}, badRequest("the key is not the ARN of a secret of AWS Secrets Manager")
	}
	if !awsNameRE.MatchString(id) {
		return awsKey{}, badRequest("the key must be the name or the ARN of a secret, with an optional #FIELD; a name has the characters A-Z, a-z, 0-9 and /_+=.@-")
	}
	return k, nil
}

// awsGet runs "aws secretsmanager get-secret-value". For a key with
// #FIELD, the secret must be a JSON object.
func awsGet(ctx context.Context, t *tool, key string) ([]byte, error) {
	k, err := parseAWSKey(key)
	if err != nil {
		return nil, err
	}
	t.hide = k.hide
	args := []string{"secretsmanager", "get-secret-value", "--secret-id=" + k.id, "--output=json"}
	if k.region != "" {
		args = append(args, "--region="+k.region)
	}
	res, err := t.run(ctx, maxToolOutput, args...)
	if err != nil {
		return nil, err
	}
	defer res.wipe()
	if res.code != 0 {
		return nil, awsError(t, res)
	}
	v, err := parseAWSValue(res.stdout)
	if err != nil || k.field == "" {
		return v, err
	}
	defer clear(v)
	return jsonField(v, k.field)
}

// parseAWSValue parses the output of aws secretsmanager
// get-secret-value. It returns SecretString, or SecretBinary decoded.
func parseAWSValue(out []byte) ([]byte, error) {
	var v struct {
		SecretString *string `json:"SecretString"`
		SecretBinary *string `json:"SecretBinary"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	switch {
	case v.SecretString != nil:
		return []byte(*v.SecretString), nil
	case v.SecretBinary != nil:
		b, err := base64.StdEncoding.DecodeString(*v.SecretBinary)
		if err != nil {
			return nil, failed("the binary secret is not valid base64")
		}
		return b, nil
	}
	return nil, notFound("the secret has no value")
}

// awsError returns the error of a run of aws that failed.
func awsError(t *tool, res *result) error {
	switch {
	case stderrHas(res, "ResourceNotFoundException", "InvalidRequestException"):
		return t.errorf(notFound, res, "AWS Secrets Manager has no current value for the key")
	case stderrHas(res, "Unable to locate credentials", "ExpiredToken", "UnrecognizedClientException",
		"InvalidClientTokenId", "security token included in the request is invalid", "Token has expired",
		"SSO session", "aws sso login", "Error loading SSO Token", "InvalidSignatureException",
		"SignatureDoesNotMatch"):
		return t.errorf(needsLogin, res,
			"the AWS CLI has no valid credentials: run aws sso login or aws configure, or check AWS_PROFILE")
	case stderrHas(res, "You must specify a region"):
		return t.errorf(failed, res,
			"the AWS CLI has no region: set region in ~/.aws/config, or use the ARN of the secret as the key")
	case stderrHas(res, "Could not connect to the endpoint URL", "EndpointConnectionError"):
		return t.errorf(failed, res, "the AWS CLI cannot connect to AWS Secrets Manager")
	case stderrHas(res, "InvalidParameterException", "ValidationException", "the following arguments are required",
		"Unknown options", "Invalid choice") || res.code == 252:
		return t.errorf(badRequest, res, "AWS Secrets Manager does not accept the key")
	}
	return t.errorf(failed, res, "aws secretsmanager get-secret-value failed")
}

// awsList runs "aws secretsmanager list-secrets" and gives the names of
// the secrets of the default region.
func awsList(ctx context.Context, t *tool) ([]Key, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	res, err := t.run(ctx, maxToolListOutput, "secretsmanager", "list-secrets", "--output=json",
		"--max-items="+strconv.Itoa(maxListKeys))
	if err != nil {
		return nil, err
	}
	if res.code != 0 {
		return nil, awsError(t, res)
	}
	return parseAWSList(res.stdout)
}

// parseAWSList parses the output of aws secretsmanager list-secrets.
func parseAWSList(out []byte) ([]Key, error) {
	var v struct {
		SecretList []struct {
			Name        string `json:"Name"`
			Description string `json:"Description"`
		} `json:"SecretList"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errBadJSON
	}
	keys := make([]Key, 0, min(len(v.SecretList), maxListKeys))
	for _, s := range v.SecretList {
		if awsNameRE.MatchString(s.Name) {
			keys = append(keys, Key{Key: s.Name, Description: s.Description})
		}
	}
	return keys, nil
}
