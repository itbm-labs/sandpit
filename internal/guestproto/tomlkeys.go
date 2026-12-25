package guestproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits of the TOML keys.
const (
	// MaxTOMLKeyFiles is the largest number of items in Config.TOMLKeys.
	MaxTOMLKeyFiles = 8
	// MaxTOMLKeys is the largest number of keys of one item.
	MaxTOMLKeys = 32
	// MaxTOMLValue is the largest JSON value of a key, in bytes.
	MaxTOMLValue = 4 << 10
)

// TOMLKeys sets keys in the root table of a TOML file in the home folder of
// the agent user, before the agent starts. An AgentFile of the format
// AgentFileFormatTOMLTable can write only complete tables. The other lines
// of the file do not change.
type TOMLKeys struct {
	// Path is the path of the file, in the form of AgentFile.Path.
	Path string `json:"path"`
	// Set holds the keys. A name has the form of AgentFile.Under with no
	// dot. A value is a JSON string, an integer or a boolean, and it
	// replaces the value of the file.
	Set map[string]json.RawMessage `json:"set"`
}

// Validate checks one item. The error tells the path, but never a value.
func (k TOMLKeys) Validate() error {
	if err := checkAgentFilePath(k.Path); err != nil {
		return err
	}
	if len(k.Set) == 0 || len(k.Set) > MaxTOMLKeys {
		return fmt.Errorf("%q: %d keys; an item has 1 to %d keys", k.Path, len(k.Set), MaxTOMLKeys)
	}
	for name, v := range k.Set {
		if len(name) > maxAgentFileTOMLKey || !isAgentFileName(name) {
			return fmt.Errorf("%q: a key of a TOML file is not a name", k.Path)
		}
		if len(v) > MaxTOMLValue || !isTOMLScalar(v) {
			return fmt.Errorf("%q: a value of a TOML file is not a string, an integer or a boolean", k.Path)
		}
	}
	return nil
}

// isTOMLScalar tells if the JSON value v is a string, an integer or a
// boolean. A string must be valid UTF-8, because the decoder of package
// encoding/json changes other bytes.
func isTOMLScalar(v json.RawMessage) bool {
	if !utf8.Valid(v) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.UseNumber()
	var x any
	if dec.Decode(&x) != nil || dec.More() {
		return false
	}
	switch x := x.(type) {
	case string, bool:
		return true
	case json.Number:
		_, err := x.Int64()
		return err == nil
	}
	return false
}

// ValidateTOMLKeys checks Config.TOMLKeys: at most MaxTOMLKeyFiles items,
// each valid, and no path two times. A path can be the path of an AgentFile
// of the format AgentFileFormatTOMLTable.
func ValidateTOMLKeys(items []TOMLKeys) error {
	if len(items) > MaxTOMLKeyFiles {
		return fmt.Errorf("TOML keys: %d files; the limit is %d", len(items), MaxTOMLKeyFiles)
	}
	var paths []string
	for i, k := range items {
		if err := k.Validate(); err != nil {
			return fmt.Errorf("TOML keys: item %d: %w", i, err)
		}
		if slices.Contains(paths, k.Path) {
			return errors.New("TOML keys: two items have the path " + strings.ToValidUTF8(k.Path, "?"))
		}
		paths = append(paths, k.Path)
	}
	return nil
}
