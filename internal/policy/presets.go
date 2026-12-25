package policy

import (
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"go.yaml.in/yaml/v3"
)

//go:embed presets/balanced.yaml
var balancedYAML []byte

// presetSet is a parsed preset file.
type presetSet struct {
	version string
	rules   []*cRule
}

var (
	balancedOnce sync.Once
	balancedSet  *presetSet
	balancedErr  error
)

// balancedPreset returns the rules of the balanced preset. The file is
// embedded in the binary, and a test checks it, so an error is a build
// defect.
func balancedPreset() *presetSet {
	balancedOnce.Do(func() {
		balancedSet, balancedErr = parsePresetFile(string(PresetBalanced), balancedYAML)
	})
	if balancedErr != nil {
		panic(fmt.Sprintf("policy: the embedded balanced preset is not valid: %v", balancedErr))
	}
	return balancedSet
}

func presetVersion() string { return balancedPreset().version }

// allowAllRule is the implicit rule of the allow-all preset.
var allowAllRule = Rule{
	ID:     RulePresetAllowAll,
	Action: Allow,
	Kind:   KindNetwork,
	Hosts:  []string{wildAll},
	Source: SourcePreset,
}

// parsePresetFile parses a preset file:
//
//	version: "1"
//	rules:
//	  - id: npm
//	    allow: network
//	    hosts: ["registry.npmjs.org:443"]
//
// Each rule gets the ID "<preset>:<id>", or "<preset>:<n>" when it has no
// id. A preset rule can only allow: it opens hosts with allow: network, or it
// narrows an open host to some methods and paths with allow: http. The two
// rules of a narrowed host are bounded (see groups.go).
func parsePresetFile(name string, data []byte) (*presetSet, error) {
	root, err := decodeOneDocument(data)
	if err != nil {
		return nil, err
	}
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, errors.New("a preset file must be a mapping with the keys version and rules")
	}
	set := &presetSet{}
	seen := map[string]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], resolve(root.Content[i+1])
		key, err := keyOf(k, seen)
		if err != nil {
			return nil, err
		}
		switch key {
		case "version":
			if set.version, err = scalar(v, key); err != nil {
				return nil, err
			}
		case "rules":
			if set.rules, err = parseRuleList(v, ruleFilePreset); err != nil {
				return nil, err
			}
		default:
			return nil, nodeErr(k, "unknown key %q", key)
		}
	}
	if set.version == "" {
		return nil, errors.New("a preset file needs a version")
	}
	ids := map[string]bool{}
	for i, r := range set.rules {
		if r.Action != Allow {
			return nil, fmt.Errorf("rule %d: a preset rule can only allow", i+1)
		}
		local := strconv.Itoa(i + 1)
		if r.explicitID {
			if err := validateRuleID(r.ID); err != nil {
				return nil, fmt.Errorf("rule %d: %v", i+1, err)
			}
			local = r.ID
		}
		r.ID = name + ":" + local
		r.explicitID = true
		if ids[r.ID] {
			return nil, fmt.Errorf("rule %d: duplicate ID %q", i+1, r.ID)
		}
		ids[r.ID] = true
	}
	if err := markBounded(set.rules); err != nil {
		return nil, err
	}
	return set, nil
}
