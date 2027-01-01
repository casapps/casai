package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	servermetrics "github.com/casapps/casai/src/server/metrics"
)

func formatAccessLog(event servermetrics.AccessEvent, format, custom string) string {
	if event.RemoteIP == "" {
		event.RemoteIP = "-"
	}
	if event.RequestID == "" {
		event.RequestID = "-"
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	target := event.Path
	if event.Query != "" {
		target += "?" + event.Query
	}
	request := event.Method + " " + target + " HTTP/1.1"
	timestamp := event.Time.Local().Format("02/Jan/2006:15:04:05 -0700")
	switch format {
	case "json":
		data, _ := json.Marshal(map[string]any{"ip": event.RemoteIP, "time": event.Time.UTC().Format(time.RFC3339), "method": event.Method, "path": target, "status": event.Status, "size": event.Bytes, "ua": event.UserAgent, "request_id": event.RequestID})
		return string(data)
	case "apache_common":
		return strings.Join([]string{accessField(event.RemoteIP), "- -", "[" + timestamp + "]", strconv.Quote(accessField(request)), strconv.Itoa(event.Status), strconv.Itoa(event.Bytes), strconv.Quote(accessField(event.RequestID))}, " ")
	case "apache", "nginx":
		return strings.Join([]string{accessField(event.RemoteIP), "- -", "[" + timestamp + "]", strconv.Quote(accessField(request)), strconv.Itoa(event.Status), strconv.Itoa(event.Bytes), strconv.Quote(accessField("-")), strconv.Quote(accessField(event.UserAgent)), strconv.Quote(accessField(event.RequestID))}, " ")
	case "custom":
		values := map[string]string{
			"{time}": event.Time.Local().Format("15:04:05"), "{date}": event.Time.Local().Format("2006-01-02"),
			"{datetime}": event.Time.Local().Format(time.RFC3339), "{remote_ip}": event.RemoteIP,
			"{method}": event.Method, "{path}": event.Path, "{query}": event.Query,
			"{status}": strconv.Itoa(event.Status), "{bytes}": strconv.Itoa(event.Bytes),
			"{latency}": event.Latency.String(), "{request_id}": event.RequestID,
		}
		line := custom
		for placeholder, value := range values {
			line = strings.ReplaceAll(line, placeholder, accessField(value))
		}
		if !strings.Contains(custom, "{request_id}") {
			line += " request_id=" + accessField(event.RequestID)
		}
		return line
	default:
		return strings.Join([]string{accessField(event.RemoteIP), "- -", "[" + timestamp + "]", strconv.Quote(accessField(request)), strconv.Itoa(event.Status), strconv.Itoa(event.Bytes), strconv.Quote(accessField("-")), strconv.Quote(accessField(event.UserAgent)), strconv.Quote(accessField(event.RequestID))}, " ")
	}
}

func accessField(value string) string {
	return strings.Map(func(character rune) rune {
		if character < 0x20 || character == 0x7f {
			return ' '
		}
		return character
	}, value)
}

func validAccessCustomFormat(format string) bool {
	allowed := map[string]struct{}{
		"time": {}, "date": {}, "datetime": {}, "remote_ip": {}, "method": {},
		"path": {}, "query": {}, "status": {}, "bytes": {}, "latency": {}, "request_id": {},
	}
	for offset := 0; ; {
		start := strings.IndexByte(format[offset:], '{')
		if start < 0 {
			return true
		}
		start += offset
		end := strings.IndexByte(format[start+1:], '}')
		if end < 0 {
			return false
		}
		end += start + 1
		if _, ok := allowed[format[start+1:end]]; !ok {
			return false
		}
		offset = end + 1
	}
}

func redactConfiguredText(value string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "xxxxx")
		}
	}
	return value
}

func safeDatabaseError(err error, values map[string]any) string {
	return safeOperatorError(err, values, "database health probe failed")
}

func safeOperatorError(err error, values map[string]any, fallback string) string {
	if err == nil {
		return fallback
	}
	message := strings.TrimSpace(redactConfiguredText(err.Error(), configuredSecretValues(values)))
	if message == "" {
		return fallback
	}
	return message
}

func safeLogFileName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	if len(name) > 64 || strings.ContainsAny(name, "/\\") || name == "." || name == ".." || strings.HasSuffix(name, ".anchor") || name == "server.log" || name == "error.log" || name == "security.log" || name == "debug.log" {
		return fallback
	}
	for _, character := range name {
		if character != '.' && character != '_' && character != '-' && (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return fallback
		}
	}
	return name
}
