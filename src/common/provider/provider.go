package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxProviderResponseBytes = 4 << 20

var ErrAgentUnavailable = errors.New("coding agent is not configured")

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type AgentResponse struct {
	Content   string
	ToolCalls []ToolCall
}

type Agent interface {
	Respond(context.Context, []Message) (string, error)
}

type ToolCallingAgent interface {
	Respond(context.Context, []Message) (string, error)
	RespondWithTools(context.Context, []Message, []ToolDefinition) (AgentResponse, error)
}

type ProviderConfig struct {
	Type      string
	BaseURL   string
	Model     string
	APIKey    string
	Timeout   time.Duration
	UserAgent string
}

type ProviderAgent struct {
	config ProviderConfig
	client *http.Client
}

func NewProviderAgent(config ProviderConfig) (*ProviderAgent, error) {
	config.Type = strings.TrimSpace(config.Type)
	if config.Type == "" {
		config.Type = "openai-compatible"
	}
	if config.Type != "openai-compatible" && config.Type != "anthropic-compatible" {
		return nil, errors.New("provider type must be openai-compatible or anthropic-compatible")
	}
	config.Model = strings.TrimSpace(config.Model)
	if config.Model == "" {
		return nil, errors.New("provider.model must be configured")
	}
	if config.Timeout <= 0 {
		config.Timeout = 2 * time.Minute
	}
	if config.Timeout > 10*time.Minute {
		return nil, errors.New("provider.timeout must not exceed 10m")
	}
	if strings.TrimSpace(config.UserAgent) == "" {
		config.UserAgent = "casai/devel"
	}
	if config.BaseURL != "" {
		parsed, err := url.Parse(config.BaseURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, errors.New("provider.base_url must be an absolute HTTP(S) URL without credentials, query, or fragment")
		}
		config.BaseURL = strings.TrimRight(config.BaseURL, "/")
	} else if config.Type == "anthropic-compatible" {
		config.BaseURL = "https://api.anthropic.com/v1"
	} else {
		config.BaseURL = "https://api.openai.com/v1"
	}
	return &ProviderAgent{config: config, client: &http.Client{Timeout: config.Timeout}}, nil
}

func (agent *ProviderAgent) Respond(ctx context.Context, messages []Message) (string, error) {
	response, err := agent.RespondWithTools(ctx, messages, nil)
	if err != nil {
		return "", err
	}
	if len(response.ToolCalls) != 0 {
		return "", errors.New("provider requested a tool without an active workspace")
	}
	return response.Content, nil
}

func (agent *ProviderAgent) RespondWithTools(ctx context.Context, messages []Message, tools []ToolDefinition) (AgentResponse, error) {
	if agent == nil || agent.client == nil {
		return AgentResponse{}, ErrAgentUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var endpoint string
	var payload any
	if agent.config.Type == "anthropic-compatible" {
		endpoint = agent.config.BaseURL + "/messages"
		payload = anthropicRequest{Model: agent.config.Model, MaxTokens: 4096, Messages: anthropicMessages(messages), Tools: anthropicTools(tools)}
	} else {
		endpoint = agent.config.BaseURL + "/chat/completions"
		payload = openAIRequest{Model: agent.config.Model, Messages: providerMessages(messages), Tools: openAITools(tools)}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return AgentResponse{}, errors.New("encode provider request")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return AgentResponse{}, errors.New("create provider request")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", agent.config.UserAgent)
	if agent.config.Type == "anthropic-compatible" {
		request.Header.Set("anthropic-version", "2023-06-01")
		if agent.config.APIKey != "" {
			request.Header.Set("x-api-key", agent.config.APIKey)
		}
	} else if agent.config.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+agent.config.APIKey)
	}
	response, err := agent.client.Do(request)
	if err != nil {
		return AgentResponse{}, errors.New("provider request failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return AgentResponse{}, fmt.Errorf("provider returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseBytes+1))
	if err != nil || len(body) > maxProviderResponseBytes {
		return AgentResponse{}, errors.New("provider response could not be read within the size limit")
	}
	result := AgentResponse{}
	if agent.config.Type == "anthropic-compatible" {
		var providerResult anthropicResponse
		if json.Unmarshal(body, &providerResult) != nil {
			return AgentResponse{}, errors.New("provider returned an invalid response")
		}
		for _, block := range providerResult.Content {
			switch block.Type {
			case "text":
				result.Content += block.Text
			case "tool_use":
				result.ToolCalls = append(result.ToolCalls, ToolCall{ID: block.ID, Name: block.Name, Arguments: append(json.RawMessage(nil), block.Input...)})
			}
		}
	} else {
		var providerResult openAIResponse
		if json.Unmarshal(body, &providerResult) != nil {
			return AgentResponse{}, errors.New("provider returned an invalid response")
		}
		if len(providerResult.Choices) > 0 {
			result.Content = providerResult.Choices[0].Message.Content
			for _, call := range providerResult.Choices[0].Message.ToolCalls {
				result.ToolCalls = append(result.ToolCalls, ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments)})
			}
		}
	}
	if strings.TrimSpace(result.Content) == "" && len(result.ToolCalls) == 0 {
		return AgentResponse{}, errors.New("provider returned no text content")
	}
	return result, nil
}

func providerMessages(messages []Message) []providerMessage {
	converted := make([]providerMessage, 0, len(messages))
	for _, message := range messages {
		if message.Role == "user" || message.Role == "assistant" || message.Role == "tool" {
			converted = append(converted, providerMessage{Role: message.Role, Content: message.Content, ToolCallID: message.ToolCallID, ToolCalls: openAIToolCalls(message.ToolCalls)})
		}
	}
	return converted
}

type providerMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
}

type openAIRequest struct {
	Model    string            `json:"model"`
	Messages []providerMessage `json:"messages"`
	Tools    []openAITool      `json:"tools,omitempty"`
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Content   string           `json:"content"`
			ToolCalls []openAIToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
}

type openAITool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

type openAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func openAITools(definitions []ToolDefinition) []openAITool {
	tools := make([]openAITool, 0, len(definitions))
	for _, definition := range definitions {
		tool := openAITool{Type: "function"}
		tool.Function.Name = definition.Name
		tool.Function.Description = definition.Description
		tool.Function.Parameters = definition.Parameters
		tools = append(tools, tool)
	}
	return tools
}

func openAIToolCalls(calls []ToolCall) []openAIToolCall {
	converted := make([]openAIToolCall, 0, len(calls))
	for _, call := range calls {
		item := openAIToolCall{ID: call.ID, Type: "function"}
		item.Function.Name = call.Name
		item.Function.Arguments = string(call.Arguments)
		converted = append(converted, item)
	}
	return converted
}

type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	Messages  []anthropicMessage `json:"messages"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
}

type anthropicResponse struct {
	Content []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type anthropicBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

func anthropicTools(definitions []ToolDefinition) []anthropicTool {
	tools := make([]anthropicTool, 0, len(definitions))
	for _, definition := range definitions {
		tools = append(tools, anthropicTool{Name: definition.Name, Description: definition.Description, InputSchema: definition.Parameters})
	}
	return tools
}

func anthropicMessages(messages []Message) []anthropicMessage {
	converted := make([]anthropicMessage, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case "user":
			converted = append(converted, anthropicMessage{Role: "user", Content: message.Content})
		case "assistant":
			if len(message.ToolCalls) == 0 {
				converted = append(converted, anthropicMessage{Role: "assistant", Content: message.Content})
				continue
			}
			blocks := make([]anthropicBlock, 0, len(message.ToolCalls)+1)
			if message.Content != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: message.Content})
			}
			for _, call := range message.ToolCalls {
				blocks = append(blocks, anthropicBlock{Type: "tool_use", ID: call.ID, Name: call.Name, Input: append(json.RawMessage(nil), call.Arguments...)})
			}
			converted = append(converted, anthropicMessage{Role: "assistant", Content: blocks})
		case "tool":
			if len(converted) > 0 && converted[len(converted)-1].Role == "user" {
				if blocks, ok := converted[len(converted)-1].Content.([]anthropicBlock); ok {
					converted[len(converted)-1].Content = append(blocks, anthropicBlock{Type: "tool_result", ToolUseID: message.ToolCallID, Content: message.Content})
					continue
				}
			}
			converted = append(converted, anthropicMessage{Role: "user", Content: []anthropicBlock{{Type: "tool_result", ToolUseID: message.ToolCallID, Content: message.Content}}})
		}
	}
	return converted
}
