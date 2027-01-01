package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

func securityEventLogger(path, format string, forward func(time.Time, string, string, bool), configuredSecrets ...[]string) func(string, ...any) {
	return func(event string, attributes ...any) {
		now := time.Now().UTC()
		entry := map[string]any{"time": now.Format(time.RFC3339Nano), "event": event}
		for index := 0; index+1 < len(attributes); index += 2 {
			key, ok := attributes[index].(string)
			if ok && key != "event" && key != "time" {
				entry[key] = attributes[index+1]
			}
		}
		var line string
		if format == "" {
			format = "fail2ban"
		}
		line = formatSecurityEvent(entry, format, now)
		if len(configuredSecrets) > 0 {
			line = redactConfiguredText(line, configuredSecrets[0])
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
		data := []byte(line + "\n")
		if _, err := file.Write(data); err != nil {
			slog.Default().Error("security log write failed")
		}
		if err := file.Close(); err != nil {
			slog.Default().Error("security log close failed")
		}
		if forward != nil {
			forward(now, line, "warn", false)
		}
	}
}

func formatSecurityEvent(entry map[string]any, format string, now time.Time) string {
	event, _ := entry["event"].(string)
	ip, _ := entry["ip"].(string)
	if ip == "" {
		ip = "unknown"
	}
	switch format {
	case "json":
		data, err := json.Marshal(entry)
		if err == nil {
			return string(data)
		}
	case "syslog":
		return fmt.Sprintf("<134>1 %s - casai - security - %s", now.Format(time.RFC3339Nano), sanitizeLogField(event))
	case "cef":
		return fmt.Sprintf("CEF:0|casapps|casai|1.0.0|%s|%s|6|src=%s", cefHeader(event), cefHeader(event), cefExtension(ip))
	case "text":
		return fmt.Sprintf("%s [SECURITY] %s ip=%s", now.Format(time.RFC3339Nano), sanitizeLogField(event), sanitizeLogField(ip))
	default:
		return fmt.Sprintf("%s [security] %s from %s", now.Format(time.RFC3339Nano), sanitizeLogField(event), sanitizeLogField(ip))
	}
	return "{}"
}

func sanitizeLogField(value string) string {
	return strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return ' '
		}
		return character
	}, value)
}

func cefHeader(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "|", "\\|")
	return sanitizeLogField(value)
}

func cefExtension(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "=", "\\=")
	return sanitizeLogField(value)
}
