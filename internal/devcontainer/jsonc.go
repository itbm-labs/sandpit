package devcontainer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

// plainJSON returns JSON with comments (the format of devcontainer.json) as
// plain JSON: it replaces each comment and each comma before a "]" or a "}"
// with spaces. All other bytes stay at their place, so an error of the JSON
// decoder has the position in the file.
func plainJSON(src []byte) ([]byte, error) {
	out := bytes.Clone(src)
	out = bytes.TrimPrefix(out, []byte("\xef\xbb\xbf"))
	// comma is the index of a comma with no value after it, or -1.
	comma := -1
	for i := 0; i < len(out); {
		switch c := out[i]; {
		case c == '"':
			comma = -1
			for i++; i < len(out) && out[i] != '"'; i++ {
				if out[i] == '\\' {
					i++
				}
			}
			i++
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			for ; i < len(out) && out[i] != '\n'; i++ {
				out[i] = ' '
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			end := bytes.Index(out[i+2:], []byte("*/"))
			if end < 0 {
				return nil, fmt.Errorf("line %d: the comment has no end", lineOf(out, i))
			}
			for end += i + 4; i < end; i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		case c == ',':
			comma = i
			i++
		case c == ']' || c == '}':
			if comma >= 0 {
				out[comma] = ' '
			}
			comma = -1
			i++
		default:
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				comma = -1
			}
			i++
		}
	}
	return out, nil
}

// lineOf returns the line of the byte offset off, from 1.
func lineOf(b []byte, off int) int {
	return 1 + bytes.Count(b[:min(max(off, 0), len(b))], []byte("\n"))
}

// field is a key of a JSON object with its value.
type field struct {
	key string
	raw json.RawMessage
}

// object returns the fields of a JSON object in the order of the file. As in
// other readers of the file, the last one of two fields with the same key
// counts.
func object(raw json.RawMessage) ([]field, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if t != json.Delim('{') {
		return nil, errors.New("must be an object")
	}
	var out []field
	at := map[string]int{}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := k.(string)
		if !ok {
			return nil, errors.New("must be an object")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if i, ok := at[key]; ok {
			out[i].raw = v
			continue
		}
		at[key] = len(out)
		out = append(out, field{key, v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

// topObject reads the content of a file: one JSON object with comments.
func topObject(data []byte) ([]field, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("the file is not UTF-8 text")
	}
	plain, err := plainJSON(data)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(plain))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		var se *json.SyntaxError
		switch {
		case errors.As(err, &se):
			return nil, fmt.Errorf("line %d: %s", lineOf(plain, int(se.Offset)-1), se.Error())
		case errors.Is(err, io.EOF):
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("line %d: there is text after the end of the object", lineOf(plain, int(dec.InputOffset())-1))
	}
	fields, err := object(raw)
	if err != nil {
		return nil, fmt.Errorf("the file %w", err)
	}
	return fields, nil
}
