package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

var ErrAgentUnavailable = errors.New("coding agent is not configured")

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

type Agent interface {
	Respond(context.Context, []Message) (string, error)
}

type ToolCallingAgent interface {
	RespondWithTools(context.Context, []Message, []ToolDefinition) (AgentResponse, error)
}

type ChangeApproval func(FileChange, []byte) bool

type Session struct {
	mu        sync.Mutex
	agent     Agent
	messages  []Message
	workspace *Workspace
	approve   ChangeApproval
}

func NewSession(agent Agent) *Session {
	return &Session{agent: agent}
}

func NewWorkspaceSession(agent Agent, workspace *Workspace, approve ChangeApproval) *Session {
	return &Session{agent: agent, workspace: workspace, approve: approve}
}

func (s *Session) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneMessages(s.messages)
}

func cloneMessages(messages []Message) []Message {
	cloned := make([]Message, len(messages))
	copy(cloned, messages)
	for index := range cloned {
		if messages[index].ToolCalls == nil {
			continue
		}
		cloned[index].ToolCalls = make([]ToolCall, len(messages[index].ToolCalls))
		for callIndex, call := range messages[index].ToolCalls {
			cloned[index].ToolCalls[callIndex] = ToolCall{ID: call.ID, Name: call.Name, Arguments: append([]byte(nil), call.Arguments...)}
		}
	}
	return cloned
}

func (s *Session) Send(ctx context.Context, content string) (string, error) {
	if s == nil {
		return "", ErrAgentUnavailable
	}
	if strings.TrimSpace(content) == "" {
		return "", errors.New("message is empty")
	}
	if s.agent == nil {
		return "", ErrAgentUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.messages = append(s.messages, Message{Role: "user", Content: content})
	var reply string
	var err error
	if agent, ok := s.agent.(ToolCallingAgent); ok && s.workspace != nil {
		reply, err = s.sendWithTools(ctx, agent)
	} else {
		reply, err = s.agent.Respond(ctx, append([]Message(nil), s.messages...))
	}
	if err != nil {
		return "", fmt.Errorf("get agent response: %w", err)
	}
	if len(s.messages) == 0 || s.messages[len(s.messages)-1].Role != "assistant" {
		s.messages = append(s.messages, Message{Role: "assistant", Content: reply})
	}
	return reply, nil
}

func (s *Session) sendWithTools(ctx context.Context, agent ToolCallingAgent) (string, error) {
	var pending *FileChange
	for round := 0; round < maxToolRounds; round++ {
		response, err := agent.RespondWithTools(ctx, cloneMessages(s.messages), workspaceToolDefinitions())
		if err != nil {
			return "", err
		}
		if len(response.ToolCalls) > maxToolCallsPerResponse {
			return "", errors.New("provider exceeded the workspace tool-call limit")
		}
		if len(response.ToolCalls) == 0 {
			if pending != nil {
				if err := s.workspace.ApplyFileChange(*pending, true); err != nil {
					return "", err
				}
			}
			s.messages = append(s.messages, Message{Role: "assistant", Content: response.Content})
			return response.Content, nil
		}
		s.messages = append(s.messages, Message{Role: "assistant", Content: response.Content, ToolCalls: response.ToolCalls})
		for _, call := range response.ToolCalls {
			if pending != nil && call.Name == "workspace_propose_file_change" {
				s.messages = append(s.messages, Message{Role: "tool", ToolCallID: call.ID, Content: "Only one file change can be approved in a session turn. Ask before proposing another file."})
				continue
			}
			result, change := s.runWorkspaceTool(call)
			if change != nil {
				pending = change
			}
			s.messages = append(s.messages, Message{Role: "tool", ToolCallID: call.ID, Content: result})
		}
	}
	return "", errors.New("agent exceeded the workspace tool-call limit")
}
