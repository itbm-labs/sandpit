package builtin

import (
	"bytes"
	"encoding/json"
)

// jsonText returns the value of a JSON value as text: a string as it is,
// and a number, a boolean, an array or an object as compact JSON. null
// gives ok false.
func jsonText(raw json.RawMessage) (text []byte, ok bool, err error) {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0:
		return nil, false, errBadJSON
	case bytes.Equal(raw, []byte("null")):
		return nil, false, nil
	case raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, false, errBadJSON
		}
		return []byte(s), true, nil
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return nil, false, errBadJSON
	}
	return b.Bytes(), true, nil
}

// jsonField returns the field name of the JSON object data as text (see
// jsonText). The error is a *failure: notFound when the object has no
// such field or the field is null, and badRequest when data is not a
// JSON object. The error text has no part of data or of name.
func jsonField(data []byte, name string) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return nil, badRequest("the secret is not a JSON object, so the key cannot have #FIELD")
	}
	defer func() {
		for k, v := range obj {
			clear(v)
			delete(obj, k)
		}
	}()
	raw, ok := obj[name]
	if !ok {
		return nil, notFound("the JSON object of the secret has no such field")
	}
	text, ok, err := jsonText(raw)
	switch {
	case err != nil:
		return nil, failed("the field of the secret is not valid JSON")
	case !ok:
		return nil, notFound("the field of the secret is null")
	}
	return text, nil
}

// errBadJSON is the error of a JSON value that is not valid.
var errBadJSON = failed("the output of the tool is not the JSON that the helper expects")
