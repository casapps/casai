package server

import (
	"fmt"

	"github.com/casapps/casai/src/server/logrotation"
)

func appendGeneratedSecretAudit(path string, keys []string, formats ...string) error {
	format := "ocsf"
	if len(formats) != 0 && formats[0] != "" {
		format = formats[0]
	}
	for _, key := range keys {
		if _, _, err := logrotation.AppendAuditRecordFormat(path, map[string]any{
			"event":    "config.secret_generated",
			"category": "configuration",
			"severity": "info",
			"result":   "success",
			"product":  auditProductMetadata(),
			"details":  map[string]any{"key": key},
		}, format); err != nil {
			return fmt.Errorf("record key %s: %w", key, err)
		}
	}
	return nil
}
