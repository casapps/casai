package server

import (
	"path/filepath"
	"testing"

	"github.com/casapps/casai/src/server/logrotation"
)

func TestAppendGeneratedSecretAuditNamesKeysWithoutValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := appendGeneratedSecretAudit(path, []string{"contact.admin.webhooks.generic_secret"}); err != nil {
		t.Fatal(err)
	}
	if err := logrotation.VerifyAudit(path); err != nil {
		t.Fatalf("generated-secret audit chain is invalid: %v", err)
	}
	records := readAuditRecordsForTest(t, path)
	if len(records) != 1 || records[0]["event"] != "config.secret_generated" {
		t.Fatalf("generated-secret audit entry is missing its event: %#v", records)
	}
	details, _ := records[0]["details"].(map[string]any)
	if details["key"] != "contact.admin.webhooks.generic_secret" {
		t.Fatalf("generated-secret audit entry omitted its key name: %#v", records[0])
	}
}
