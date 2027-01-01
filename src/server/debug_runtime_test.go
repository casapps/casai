package server

import (
	"testing"
)

func TestRedactDebugConfigMasksSecretsWithoutMutatingSnapshot(t *testing.T) {
	values := map[string]any{
		"server":   map[string]any{"operator_token": "operator-secret"},
		"provider": map[string]any{"api_key": "provider-secret", "model": "example-model"},
		"page":     map[string]any{"contact": map[string]any{"captcha_site_key": "public-site-key"}},
	}
	redacted := redactDebugConfig(values)
	if redacted["server"].(map[string]any)["operator_token"] != "xxxxx" {
		t.Fatal("operator token was not redacted")
	}
	provider := redacted["provider"].(map[string]any)
	if provider["api_key"] != "xxxxx" || provider["model"] != "example-model" {
		t.Fatalf("provider config = %#v", provider)
	}
	if redacted["page"].(map[string]any)["contact"].(map[string]any)["captcha_site_key"] != "public-site-key" {
		t.Fatal("public CAPTCHA site key was redacted")
	}
	if values["server"].(map[string]any)["operator_token"] != "operator-secret" {
		t.Fatal("redaction mutated the live configuration snapshot")
	}
}
