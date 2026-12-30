package config

import (
	"fmt"
	"strings"
)

var truthyValues = map[string]struct{}{
	"1": {}, "yes": {}, "true": {}, "enable": {}, "enabled": {}, "on": {},
	"yep": {}, "yup": {}, "yeah": {}, "affirmative": {}, "aye": {}, "si": {},
	"oui": {}, "da": {}, "hai": {}, "totally": {}, "sure": {}, "ok": {},
	"accept": {}, "allow": {}, "grant": {}, "y": {}, "t": {},
	"always": {}, "okay": {}, "ja": {}, "agree": {}, "approve": {},
	"permit": {}, "include": {}, "active": {}, "confirm": {},
}

var falsyValues = map[string]struct{}{
	"0": {}, "no": {}, "false": {}, "disable": {}, "disabled": {}, "off": {},
	"nope": {}, "nah": {}, "nay": {}, "negative": {}, "nein": {}, "non": {},
	"niet": {}, "iie": {}, "lie": {}, "noway": {}, "never": {}, "deny": {},
	"reject": {}, "block": {}, "revoke": {}, "n": {}, "f": {},
	"none": {}, "nix": {}, "nee": {}, "disagree": {}, "decline": {},
	"forbid": {}, "exclude": {}, "inactive": {}, "cancel": {},
}

// ParseBool accepts the complete configuration and request boolean vocabulary.
func ParseBool(value string) (bool, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if _, ok := truthyValues[normalized]; ok {
		return true, nil
	}
	if _, ok := falsyValues[normalized]; ok {
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean value")
}

// IsTruthy reports whether a value is a recognized truthy value.
func IsTruthy(value string) bool {
	parsed, err := ParseBool(value)
	return err == nil && parsed
}

// ParseBoolOrDefault ignores invalid configuration values and returns the lower-layer value.
func ParseBoolOrDefault(value string, fallback bool) bool {
	parsed, err := ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}
