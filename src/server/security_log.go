package server

import (
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"time"
)

func securityEventLogger(path string, forward func(time.Time, string, string, bool), configuredSecrets ...[]string) func(string, ...any) {
	return func(event string, attributes ...any) {
		entry := map[string]any{"time": time.Now().UTC().Format(time.RFC3339Nano), "event": event}
		for index := 0; index+1 < len(attributes); index += 2 {
			key, ok := attributes[index].(string)
			if ok && key != "event" && key != "time" {
				entry[key] = attributes[index+1]
			}
		}
		data, err := json.Marshal(entry)
		if err != nil {
			slog.Default().Error("security log event encoding failed")
			return
		}
		if len(configuredSecrets) > 0 {
			data = []byte(redactConfiguredText(string(data), configuredSecrets[0]))
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			slog.Default().Error("security log append failed")
			return
		}
		if err := file.Chmod(0o600); err != nil {
			_ = file.Close()
			slog.Default().Error("security log permission check failed")
			return
		}
		data = append(data, '\n')
		if _, err := file.Write(data); err != nil {
			slog.Default().Error("security log write failed")
		}
		if err := file.Close(); err != nil {
			slog.Default().Error("security log close failed")
		}
		if forward != nil {
			forward(time.Now().UTC(), strings.TrimSpace(string(data)), "warn", false)
		}
	}
}
