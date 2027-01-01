package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testOpenAIRequest struct {
	Model    string              `json:"model"`
	Messages []testOpenAIMessage `json:"messages"`
	Tools    []json.RawMessage   `json:"tools"`
}

type testOpenAIMessage struct {
	Role       string            `json:"role"`
	Content    string            `json:"content"`
	ToolCallID string            `json:"tool_call_id"`
	ToolCalls  []json.RawMessage `json:"tool_calls"`
}

type testAnthropicRequest struct {
	Model    string                 `json:"model"`
	Messages []testAnthropicMessage `json:"messages"`
	Tools    []json.RawMessage      `json:"tools"`
}

type testAnthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func TestProviderAgentOpenAICompatibleRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/chat/completions" || request.Header.Get("Authorization") != "Bearer test-key" || request.Header.Get("User-Agent") != "casai/devel" {
			t.Errorf("request path/headers = %q/%v", request.URL.Path, request.Header)
		}
		var payload testOpenAIRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Model != "test-model" || len(payload.Messages) != 1 || payload.Messages[0].Content != "hello" {
			t.Errorf("request payload = %+v", payload)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hello back"}}]}`))
	}))
	defer server.Close()
	agent, err := NewProviderAgent(ProviderConfig{Type: "openai-compatible", BaseURL: server.URL + "/v1", Model: "test-model", APIKey: "test-key", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	got, err := agent.Respond(context.Background(), []Message{{Role: "user", Content: "hello"}})
	if err != nil || got != "hello back" {
		t.Fatalf("Respond() = %q, %v", got, err)
	}
}

func TestProviderAgentAnthropicCompatibleRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/messages" || request.Header.Get("x-api-key") != "test-key" || request.Header.Get("anthropic-version") == "" {
			t.Errorf("request path/headers = %q/%v", request.URL.Path, request.Header)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"content":[{"type":"text","text":"anthropic answer"}]}`))
	}))
	defer server.Close()
	agent, err := NewProviderAgent(ProviderConfig{Type: "anthropic-compatible", BaseURL: server.URL + "/v1", Model: "test-model", APIKey: "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := agent.Respond(context.Background(), []Message{{Role: "assistant", Content: "prior"}, {Role: "user", Content: "hello"}})
	if err != nil || got != "anthropic answer" {
		t.Fatalf("Respond() = %q, %v", got, err)
	}
}

func TestProviderAgentRejectsIncompleteOrUnsafeConfiguration(t *testing.T) {
	for _, config := range []ProviderConfig{
		{Type: "unsupported", Model: "m"},
		{Type: "openai-compatible"},
		{Type: "openai-compatible", Model: "m", BaseURL: "https://user:password@example.com/v1"},
		{Type: "openai-compatible", Model: "m", BaseURL: "file:///etc/passwd"},
		{Type: "openai-compatible", Model: "m", Timeout: 11 * time.Minute},
	} {
		if _, err := NewProviderAgent(config); err == nil {
			t.Errorf("NewProviderAgent(%+v) succeeded", config)
		}
	}
}

func TestProviderAgentDoesNotExposeProviderErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "secret-provider-response", http.StatusUnauthorized)
	}))
	defer server.Close()
	agent, err := NewProviderAgent(ProviderConfig{Type: "openai-compatible", BaseURL: server.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = agent.Respond(context.Background(), []Message{{Role: "user", Content: "hello"}})
	if err == nil || strings.Contains(err.Error(), "secret-provider-response") {
		t.Fatalf("provider error = %v; response body must not be exposed", err)
	}
}

func TestProviderAgentExecutesOpenAIWorkspaceToolRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		var payload testOpenAIRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		if requests == 1 {
			if len(payload.Tools) != 3 || len(payload.Messages) != 1 {
				t.Errorf("first OpenAI request tools/messages = %d/%d", len(payload.Tools), len(payload.Messages))
			}
			_, _ = writer.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call-read","type":"function","function":{"name":"workspace_read_file","arguments":"{\"path\":\"main.go\"}"}}]}}]}`))
			return
		}
		if len(payload.Messages) != 3 || payload.Messages[1].Role != "assistant" || len(payload.Messages[1].ToolCalls) != 1 || payload.Messages[2].Role != "tool" || payload.Messages[2].ToolCallID != "call-read" || !strings.Contains(payload.Messages[2].Content, "package main") {
			t.Errorf("OpenAI tool continuation messages = %#v", payload.Messages)
		}
		_, _ = writer.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"The file is the main package."}}]}`))
	}))
	defer server.Close()
	agent, err := NewProviderAgent(ProviderConfig{Type: "openai-compatible", BaseURL: server.URL + "/v1", Model: "test-model"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := NewWorkspaceSession(agent, workspace, nil).Send(context.Background(), "Inspect main.go")
	if err != nil || answer != "The file is the main package." || requests != 2 {
		t.Fatalf("workspace provider round trip = %q, requests=%d, err=%v", answer, requests, err)
	}
}

func TestProviderAgentSerializesAnthropicToolResults(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		var payload testAnthropicRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		if requests == 1 {
			if len(payload.Tools) != 3 || len(payload.Messages) != 1 {
				t.Errorf("first Anthropic request tools/messages = %d/%d", len(payload.Tools), len(payload.Messages))
			}
			_, _ = writer.Write([]byte(`{"content":[{"type":"tool_use","id":"tool-read","name":"workspace_read_file","input":{"path":"main.go"}}]}`))
			return
		}
		if len(payload.Messages) != 3 || payload.Messages[2].Role != "user" {
			t.Errorf("Anthropic continuation messages = %#v", payload.Messages)
		} else {
			var blocks []struct {
				Type      string `json:"type"`
				ToolUseID string `json:"tool_use_id"`
			}
			if json.Unmarshal(payload.Messages[2].Content, &blocks) != nil || len(blocks) != 1 || blocks[0].Type != "tool_result" || blocks[0].ToolUseID != "tool-read" {
				t.Errorf("Anthropic tool-result content = %s", payload.Messages[2].Content)
			}
		}
		_, _ = writer.Write([]byte(`{"content":[{"type":"text","text":"Reviewed."}]}`))
	}))
	defer server.Close()
	agent, err := NewProviderAgent(ProviderConfig{Type: "anthropic-compatible", BaseURL: server.URL + "/v1", Model: "test-model"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := NewWorkspaceSession(agent, workspace, nil).Send(context.Background(), "Inspect")
	if err != nil || answer != "Reviewed." || requests != 2 {
		t.Fatalf("Anthropic tool round trip = %q, requests=%d, err=%v", answer, requests, err)
	}
}
