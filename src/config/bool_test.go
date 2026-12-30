package config

import "testing"

func TestParseBoolVocabulary(t *testing.T) {
	truthy := []string{"1", "yes", "true", "enable", "enabled", "on", "yep", "yup", "yeah", "affirmative", "aye", "si", "oui", "da", "hai", "totally", "sure", "ok", "accept", "allow", "grant", "y", "t", "always", "okay", "ja", "agree", "approve", "permit", "include", "active", "confirm", "YES"}
	falsy := []string{"0", "no", "false", "disable", "disabled", "off", "nope", "nah", "nay", "negative", "nein", "non", "niet", "iie", "lie", "noway", "never", "deny", "reject", "block", "revoke", "n", "f", "none", "nix", "nee", "disagree", "decline", "forbid", "exclude", "inactive", "cancel"}
	for _, value := range truthy {
		got, err := ParseBool(value)
		if err != nil || !got {
			t.Errorf("ParseBool(%q) = %t, %v; want true", value, got, err)
		}
	}
	for _, value := range falsy {
		got, err := ParseBool(value)
		if err != nil || got {
			t.Errorf("ParseBool(%q) = %t, %v; want false", value, got, err)
		}
	}
	if _, err := ParseBool("maybe"); err == nil {
		t.Fatal("ParseBool accepted an unknown value")
	}
	if !ParseBoolOrDefault("maybe", true) {
		t.Fatal("ParseBoolOrDefault did not preserve the fallback")
	}
}
