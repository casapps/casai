package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewProviderAgentValidatesAndDefaultsConfiguration(t *testing.T) {
	tests := []struct {
		name        string
		config      ProviderConfig
		wantURL     string
		wantTimeout time.Duration
		wantErr     string
	}{
		{name: "default protocol", config: ProviderConfig{Model: " model "}, wantURL: "https://api.openai.com/v1"},
		{name: "anthropic endpoint", config: ProviderConfig{Type: "anthropic-compatible", Model: "model"}, wantURL: "https://api.anthropic.com/v1"},
		{name: "custom endpoint", config: ProviderConfig{Type: "openai-compatible", BaseURL: "http://provider.test/v1/", Model: "model", Timeout: 30 * time.Second}, wantURL: "http://provider.test/v1", wantTimeout: 30 * time.Second},
		{name: "unsupported protocol", config: ProviderConfig{Type: "other", Model: "model"}, wantErr: "provider type"},
		{name: "missing model", config: ProviderConfig{}, wantErr: "provider.model"},
		{name: "long timeout", config: ProviderConfig{Model: "model", Timeout: 10*time.Minute + time.Second}, wantErr: "provider.timeout"},
		{name: "relative endpoint", config: ProviderConfig{Model: "model", BaseURL: "/v1"}, wantErr: "provider.base_url"},
		{name: "credential in endpoint", config: ProviderConfig{Model: "model", BaseURL: "https:" + "//user:secret@provider.test/v1"}, wantErr: "provider.base_url"},
		{name: "query in endpoint", config: ProviderConfig{Model: "model", BaseURL: "https://provider.test/v1?key=secret"}, wantErr: "provider.base_url"},
		{name: "fragment in endpoint", config: ProviderConfig{Model: "model", BaseURL: "https://provider.test/v1#fragment"}, wantErr: "provider.base_url"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agent, err := NewProviderAgent(test.config)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("NewProviderAgent() error = %v, want text %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if agent.config.BaseURL != test.wantURL {
				t.Fatalf("base URL = %q, want %q", agent.config.BaseURL, test.wantURL)
			}
			if test.wantTimeout == 0 {
				test.wantTimeout = 2 * time.Minute
			}
			if agent.config.Timeout != test.wantTimeout {
				t.Fatalf("timeout = %s, want %s", agent.config.Timeout, test.wantTimeout)
			}
			if agent.config.UserAgent != "casai/devel" {
				t.Fatalf("default user agent = %q", agent.config.UserAgent)
			}
		})
	}
}

func TestOpenAIProviderSendsToolRequestAndDecodesToolResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/chat/completions" {
			t.Errorf("provider request = %s %s", request.Method, request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer provider-secret" || request.Header.Get("User-Agent") != "casai/test" {
			t.Errorf("provider headers = %v", request.Header)
		}
		var payload openAIRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode provider request: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		if payload.Model != "test-model" || len(payload.Messages) != 2 || len(payload.Tools) != 1 {
			t.Errorf("provider request payload = %+v", payload)
		}
		if payload.Messages[0].Role != "user" || payload.Messages[1].Role != "assistant" {
			t.Errorf("provider messages = %+v", payload.Messages)
		}
		if payload.Tools[0].Type != "function" || payload.Tools[0].Function.Name != "read_file" {
			t.Errorf("provider tools = %+v", payload.Tools)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"choices":[{"message":{"content":"reviewing","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]}}]}`)
	}))
	defer server.Close()

	agent, err := NewProviderAgent(ProviderConfig{BaseURL: server.URL + "/v1", Model: "test-model", APIKey: "provider-secret", UserAgent: "casai/test"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.RespondWithTools(context.Background(), []Message{
		{Role: "system", Content: "ignored by the provider adapter"},
		{Role: "user", Content: "inspect README"},
		{Role: "developer", Content: "ignored"},
		{Role: "assistant", Content: "I will inspect it."},
	}, []ToolDefinition{{Name: "read_file", Description: "Read one workspace file", Parameters: map[string]any{"type": "object"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "reviewing" || len(result.ToolCalls) != 1 || result.ToolCalls[0].Name != "read_file" || string(result.ToolCalls[0].Arguments) != `{"path":"README.md"}` {
		t.Fatalf("provider response = %+v", result)
	}
}

func TestAnthropicProviderConvertsToolMessagesAndDecodesResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/messages" {
			t.Errorf("provider request = %s %s", request.Method, request.URL.Path)
		}
		if request.Header.Get("x-api-key") != "anthropic-secret" || request.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("provider headers = %v", request.Header)
		}
		var payload anthropicRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode provider request: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		if payload.Model != "claude-test" || payload.MaxTokens != 4096 || len(payload.Tools) != 1 || len(payload.Messages) != 3 {
			t.Errorf("provider request payload = %+v", payload)
		}
		assistantBlocks, ok := payload.Messages[1].Content.([]any)
		if !ok || len(assistantBlocks) != 2 {
			t.Errorf("assistant tool blocks = %#v", payload.Messages[1].Content)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"content":[{"type":"text","text":"done"},{"type":"tool_use","id":"tool-1","name":"read_file","input":{"path":"README.md"}}]}`)
	}))
	defer server.Close()

	agent, err := NewProviderAgent(ProviderConfig{Type: "anthropic-compatible", BaseURL: server.URL + "/v1", Model: "claude-test", APIKey: "anthropic-secret"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.RespondWithTools(context.Background(), []Message{
		{Role: "user", Content: "inspect README"},
		{Role: "assistant", Content: "I will inspect it.", ToolCalls: []ToolCall{{ID: "tool-1", Name: "read_file", Arguments: json.RawMessage(`{"path":"README.md"}`)}}},
		{Role: "tool", ToolCallID: "tool-1", Content: "file contents"},
		{Role: "tool", ToolCallID: "tool-2", Content: "another result"},
	}, []ToolDefinition{{Name: "read_file", Description: "Read one workspace file", Parameters: map[string]any{"type": "object"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "done" || len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "tool-1" {
		t.Fatalf("provider response = %+v", result)
	}
}

func TestProviderFailuresAreGenericAndBounded(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantErr    string
		oversized  bool
		cancelCall bool
	}{
		{name: "HTTP error", status: http.StatusUnauthorized, body: `{"error":"private detail"}`, wantErr: "provider returned HTTP 401"},
		{name: "invalid JSON", status: http.StatusOK, body: "not-json", wantErr: "provider returned an invalid response"},
		{name: "empty response", status: http.StatusOK, body: `{"choices":[]}`, wantErr: "provider returned no text content"},
		{name: "oversized response", status: http.StatusOK, oversized: true, wantErr: "provider response could not be read within the size limit"},
		{name: "request failure", cancelCall: true, wantErr: "provider request failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(test.status)
				if test.oversized {
					_, _ = writer.Write([]byte(strings.Repeat("x", maxProviderResponseBytes+1)))
					return
				}
				_, _ = fmt.Fprint(writer, test.body)
			}))
			defer server.Close()
			agent, err := NewProviderAgent(ProviderConfig{BaseURL: server.URL, Model: "test-model"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if test.cancelCall {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			_, err = agent.RespondWithTools(ctx, []Message{{Role: "user", Content: "test"}}, nil)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("provider error = %v, want %q", err, test.wantErr)
			}
			if strings.Contains(err.Error(), "private detail") || strings.Contains(err.Error(), "provider-secret") {
				t.Fatalf("provider error exposed response content: %v", err)
			}
		})
	}
}

func TestProviderRespondRejectsToolCallsWithoutWorkspace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(writer, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_file","arguments":"{}"}}]}}]}`)
	}))
	defer server.Close()
	agent, err := NewProviderAgent(ProviderConfig{BaseURL: server.URL, Model: "test-model"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Respond(context.Background(), []Message{{Role: "user", Content: "inspect"}}); err == nil || !strings.Contains(err.Error(), "without an active workspace") {
		t.Fatalf("Respond() error = %v", err)
	}
	if _, err := (*ProviderAgent)(nil).RespondWithTools(context.Background(), nil, nil); !errors.Is(err, ErrAgentUnavailable) {
		t.Fatalf("unavailable provider error = %v", err)
	}
}
