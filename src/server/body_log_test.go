package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBodyLoggingMiddlewareRedactsJSONAndFormSecrets(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	handler := BodyLoggingMiddleware(BodyLogOptions{Enabled: true, Debug: true, MaxSize: 1024, Logger: logger})(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(io.Discard, request.Body)
		_, _ = io.WriteString(writer, `{"password":"response-secret","message":"ok"}`)
	}))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/example", strings.NewReader(`{"nested":{"api_key":"request-secret"},"message":"https://example.test/?token=query-secret&authorization=auth-secret&client_secret=client-secret","path":"/home/alice/private"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "response-secret") {
		t.Fatalf("downstream response changed: %d %q", response.Code, response.Body.String())
	}
	logged := logs.String()
	for _, secret := range []string{"request-secret", "query-secret", "auth-secret", "client-secret", "response-secret", "/home/alice/private"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("log contains sensitive value %q: %s", secret, logged)
		}
	}
	for _, expected := range []string{"request_body", "response_body", "[redacted]"} {
		if !strings.Contains(logged, expected) {
			t.Fatalf("log omitted %q: %s", expected, logged)
		}
	}

	logs.Reset()
	formRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/example", strings.NewReader("prompt=ordinary&csrf_token=form-secret"))
	formRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(httptest.NewRecorder(), formRequest)
	if strings.Contains(logs.String(), "form-secret") || !strings.Contains(logs.String(), "%5Bredacted%5D") {
		t.Fatalf("form body was not safely redacted: %s", logs.String())
	}
}

func TestBodyLoggingMiddlewareRequiresDebugAndExcludesProviderRoutes(t *testing.T) {
	for _, test := range []struct {
		name    string
		options BodyLogOptions
		path    string
	}{
		{name: "disabled", options: BodyLogOptions{Debug: true}},
		{name: "not debug", options: BodyLogOptions{Enabled: true}},
		{name: "provider route", options: BodyLogOptions{Enabled: true, Debug: true}, path: "/server/agent/message"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			test.options.MaxSize = 1024
			test.options.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			path := test.path
			if path == "" {
				path = "/api/v1/server/example"
			}
			handler := BodyLoggingMiddleware(test.options)(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.Copy(io.Discard, request.Body)
				_, _ = io.WriteString(writer, `{"ok":true}`)
			}))
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"prompt":"private prompt"}`))
			request.Header.Set("Content-Type", "application/json")
			handler.ServeHTTP(httptest.NewRecorder(), request)
			if logs.Len() != 0 {
				t.Fatalf("body was logged when it should be excluded: %s", logs.String())
			}
		})
	}
}

func TestBodyLoggingMiddlewareReadsLiveSettingsPerRequest(t *testing.T) {
	var logs bytes.Buffer
	settings := BodyLogSettings{Enabled: false, MaxSize: 1024}
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	handler := BodyLoggingMiddleware(BodyLogOptions{
		Debug:    true,
		Logger:   logger,
		Settings: func() BodyLogSettings { return settings },
	})(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(io.Discard, request.Body)
		_, _ = io.WriteString(writer, `{"ok":true}`)
	}))
	makeRequest := func() {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/server/example", strings.NewReader(`{"prompt":"visible"}`))
		request.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	makeRequest()
	if logs.Len() != 0 {
		t.Fatalf("disabled body logging wrote a log: %s", logs.String())
	}
	settings.Enabled = true
	makeRequest()
	if !strings.Contains(logs.String(), "request_body") || !strings.Contains(logs.String(), "response_body") {
		t.Fatalf("live-enabled body logging was not applied: %s", logs.String())
	}
	logs.Reset()
	settings.MaxSize = 1
	makeRequest()
	if strings.Contains(logs.String(), "request_body") || strings.Contains(logs.String(), "response_body") {
		t.Fatalf("live body-size reduction was not applied: %s", logs.String())
	}
}

func TestSanitizeLoggedBodyOmitsOversizedUnsupportedAndInvalidBodies(t *testing.T) {
	for _, test := range []struct {
		name        string
		body        string
		contentType string
		limit       int
	}{
		{name: "oversized", body: `{"x":"123"}`, contentType: "application/json", limit: 4},
		{name: "unsupported", body: "untrusted contents", contentType: "text/plain", limit: 1024},
		{name: "invalid json", body: "{bad", contentType: "application/json", limit: 1024},
	} {
		t.Run(test.name, func(t *testing.T) {
			if body, ok := sanitizeLoggedBody([]byte(test.body), test.contentType, test.limit); ok || body != "" {
				t.Fatalf("sanitizeLoggedBody() = %q, %v; want omitted", body, ok)
			}
		})
	}
}
