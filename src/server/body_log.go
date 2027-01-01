package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// BodyLogOptions configures bounded, sanitized HTTP body logging.
type BodyLogOptions struct {
	Enabled  bool
	Debug    bool
	MaxSize  int
	Logger   *slog.Logger
	Settings func() BodyLogSettings
}

// BodyLogSettings contains the values that may change during live reload.
type BodyLogSettings struct {
	Enabled bool
	MaxSize int
}

var (
	sensitiveBodyField = regexp.MustCompile(`(?i)(token|secret|password|passwd|credential|authorization|api[_-]?key|private[_-]?key|session|cookie|csrf|bearer|access[_-]?key)`)
	sensitiveQuery     = regexp.MustCompile(`(?i)([?&](?:token|session|code|key|password|passwd|secret|credential|authorization|auth|pwd|cookie|csrf|bearer|api_key|api-key|apikey|client_secret|private_key|access_key|access_token|refresh_token)=)[^&#\s"']*`)
	privatePath        = regexp.MustCompile(`(?:/root/|/home/|/tmp/|/etc/|/var/|/workspace/)[^\s"']*`)
	privateAddress     = regexp.MustCompile(`(?:10\.(?:\d{1,3}\.){2}\d{1,3}|192\.168\.(?:\d{1,3}\.)\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.(?:\d{1,3}\.)\d{1,3}|127\.(?:\d{1,3}\.){2}\d{1,3}|169\.254\.(?:\d{1,3}\.)\d{1,3})`)
)

// BodyLoggingMiddleware records bounded, sanitized JSON and form bodies only
// when body logging is explicitly enabled in debug mode.
func BodyLoggingMiddleware(options BodyLogOptions) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			current := options
			if options.Settings != nil {
				settings := options.Settings()
				current.Enabled = settings.Enabled
				current.MaxSize = settings.MaxSize
			}
			if !current.Enabled || !current.Debug || current.MaxSize <= 0 || current.Logger == nil || isModelProviderPath(request.URL.Path) {
				next.ServeHTTP(writer, request)
				return
			}
			requestCapture := &boundedCapture{limit: current.MaxSize}
			if request.Body != nil {
				request.Body = &teeReadCloser{reader: io.TeeReader(request.Body, requestCapture), closer: request.Body}
			}
			responseCapture := &bodyCaptureWriter{ResponseWriter: writer, capture: &boundedCapture{limit: current.MaxSize}}
			next.ServeHTTP(responseCapture, request)
			status := responseCapture.status
			if status == 0 {
				status = http.StatusOK
			}
			attrs := []any{"method", request.Method, "status", status}
			if body, ok := sanitizeLoggedBody(requestCapture.bytes(), request.Header.Get("Content-Type"), current.MaxSize); ok {
				attrs = append(attrs, "request_body", body)
			}
			if body, ok := sanitizeLoggedBody(responseCapture.capture.bytes(), writer.Header().Get("Content-Type"), current.MaxSize); ok {
				attrs = append(attrs, "response_body", body)
			}
			current.Logger.Debug("http.body", attrs...)
		})
	}
}

func isModelProviderPath(path string) bool {
	return path == "/server/agent" || strings.HasPrefix(path, "/server/agent/") || path == "/api/v1/server/agent" || strings.HasPrefix(path, "/api/v1/server/agent/")
}

type boundedCapture struct {
	limit int
	body  bytes.Buffer
	large bool
}

func (capture *boundedCapture) Write(data []byte) (int, error) {
	if capture.large {
		return len(data), nil
	}
	remaining := capture.limit + 1 - capture.body.Len()
	if remaining <= 0 {
		capture.large = true
		return len(data), nil
	}
	if len(data) > remaining {
		_, _ = capture.body.Write(data[:remaining])
		capture.large = true
		return len(data), nil
	}
	_, _ = capture.body.Write(data)
	return len(data), nil
}

func (capture *boundedCapture) bytes() []byte {
	if capture.large || capture.body.Len() > capture.limit {
		return nil
	}
	return capture.body.Bytes()
}

type teeReadCloser struct {
	reader io.Reader
	closer io.Closer
}

func (body *teeReadCloser) Read(data []byte) (int, error) { return body.reader.Read(data) }
func (body *teeReadCloser) Close() error                  { return body.closer.Close() }

type bodyCaptureWriter struct {
	http.ResponseWriter
	capture *boundedCapture
	status  int
}

func (writer *bodyCaptureWriter) WriteHeader(status int) {
	if writer.status == 0 {
		writer.status = status
	}
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *bodyCaptureWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	_, _ = writer.capture.Write(data)
	return writer.ResponseWriter.Write(data)
}

func (writer *bodyCaptureWriter) Flush() {
	if flusher, ok := writer.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (writer *bodyCaptureWriter) Unwrap() http.ResponseWriter { return writer.ResponseWriter }

func sanitizeLoggedBody(body []byte, contentType string, maxSize int) (string, bool) {
	if len(body) == 0 || len(body) > maxSize {
		return "", false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", false
	}
	switch mediaType {
	case "application/json", "application/problem+json", "application/csp-report":
		var value any
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil {
			return "", false
		}
		if decoder.Decode(new(any)) != io.EOF {
			return "", false
		}
		value = redactBodyValue(value)
		redacted, err := json.Marshal(value)
		if err != nil {
			return "", false
		}
		return cleanBodyString(string(redacted)), true
	case "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return "", false
		}
		for key := range values {
			if sensitiveBodyField.MatchString(key) {
				values[key] = []string{"[redacted]"}
			}
		}
		return cleanBodyString(values.Encode()), true
	default:
		return "", false
	}
}

func redactBodyValue(value any) any {
	switch current := value.(type) {
	case map[string]any:
		redacted := make(map[string]any, len(current))
		for key, item := range current {
			if sensitiveBodyField.MatchString(key) {
				redacted[key] = "[redacted]"
				continue
			}
			redacted[key] = redactBodyValue(item)
		}
		return redacted
	case []any:
		redacted := make([]any, len(current))
		for index, item := range current {
			redacted[index] = redactBodyValue(item)
		}
		return redacted
	case string:
		return cleanBodyString(current)
	default:
		return current
	}
}

func cleanBodyString(value string) string {
	value = sensitiveQuery.ReplaceAllString(value, "${1}[redacted]")
	value = privatePath.ReplaceAllString(value, "[redacted]")
	value = privateAddress.ReplaceAllString(value, "[redacted]")
	return value
}
