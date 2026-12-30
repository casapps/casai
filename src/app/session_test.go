package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type toolTestAgent struct {
	responses   []AgentResponse
	responseErr error
	failAt      int
	calls       int
	definitions [][]ToolDefinition
}

func (agent *toolTestAgent) Respond(context.Context, []Message) (string, error) {
	return "legacy response", nil
}

func (agent *toolTestAgent) RespondWithTools(_ context.Context, _ []Message, definitions []ToolDefinition) (AgentResponse, error) {
	agent.calls++
	agent.definitions = append(agent.definitions, definitions)
	if agent.responseErr != nil && agent.calls == agent.failAt {
		return AgentResponse{}, agent.responseErr
	}
	response := agent.responses[0]
	agent.responses = agent.responses[1:]
	return response, nil
}

type testAgent struct {
	response string
	err      error
	input    []Message
}

func (a *testAgent) Respond(_ context.Context, messages []Message) (string, error) {
	a.input = append([]Message(nil), messages...)
	return a.response, a.err
}

func TestSessionSendMaintainsConversationHistory(t *testing.T) {
	agent := &testAgent{response: "answer"}
	session := NewSession(agent)

	reply, err := session.Send(context.Background(), "question")
	if err != nil {
		t.Fatal(err)
	}
	if reply != "answer" {
		t.Fatalf("Send() = %q, want answer", reply)
	}
	want := []Message{{Role: "user", Content: "question"}, {Role: "assistant", Content: "answer"}}
	if got := session.Messages(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Messages() = %#v, want %#v", got, want)
	}
	if got := agent.input; !reflect.DeepEqual(got, want[:1]) {
		t.Fatalf("agent input = %#v, want %#v", got, want[:1])
	}
}

func TestSessionSendDoesNotRecordFailedAssistantResponse(t *testing.T) {
	wantErr := errors.New("provider unavailable")
	session := NewSession(&testAgent{err: wantErr})
	if _, err := session.Send(context.Background(), "question"); !errors.Is(err, wantErr) {
		t.Fatalf("Send() error = %v, want wrapped provider error", err)
	}
	want := []Message{{Role: "user", Content: "question"}}
	if got := session.Messages(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Messages() = %#v, want %#v", got, want)
	}
}

func TestSessionSendRejectsEmptyInputAndMissingAgent(t *testing.T) {
	if _, err := NewSession(nil).Send(context.Background(), "question"); !errors.Is(err, ErrAgentUnavailable) {
		t.Fatalf("Send() error = %v, want ErrAgentUnavailable", err)
	}
	if _, err := NewSession(&testAgent{}).Send(context.Background(), ""); err == nil {
		t.Fatal("Send(empty) error = nil, want an error")
	}
}

func TestWorkspaceSessionRunsReadToolThenReturnsProviderAnswer(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	arguments, err := json.Marshal(map[string]string{"path": "main.go"})
	if err != nil {
		t.Fatal(err)
	}
	agent := &toolTestAgent{responses: []AgentResponse{
		{ToolCalls: []ToolCall{{ID: "call-read", Name: "workspace_read_file", Arguments: arguments}}},
		{Content: "The file declares the main package."},
	}}
	session := NewWorkspaceSession(agent, workspace, nil)
	answer, err := session.Send(context.Background(), "Inspect main.go")
	if err != nil || answer != "The file declares the main package." {
		t.Fatalf("Send() = %q, %v", answer, err)
	}
	messages := session.Messages()
	if len(messages) != 4 || messages[2].Role != "tool" || messages[2].ToolCallID != "call-read" || !strings.Contains(messages[2].Content, "package main") {
		t.Fatalf("tool messages = %#v", messages)
	}
	if len(agent.definitions) != 2 || len(agent.definitions[0]) != 3 {
		t.Fatalf("tool definitions sent to provider = %#v", agent.definitions)
	}
}

func TestWorkspaceSessionAppliesOnlyApprovedProposalAfterSuccessfulProviderResponse(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	arguments, err := json.Marshal(map[string]string{"path": "notes.txt", "content": "after"})
	if err != nil {
		t.Fatal(err)
	}
	agent := &toolTestAgent{responses: []AgentResponse{
		{ToolCalls: []ToolCall{{ID: "call-write", Name: "workspace_propose_file_change", Arguments: arguments}}},
		{Content: "The approved change is complete."},
	}}
	approved := false
	session := NewWorkspaceSession(agent, workspace, func(change FileChange, before []byte) bool {
		approved = change.Path == "notes.txt" && string(before) == "before" && string(change.Content) == "after"
		return approved
	})
	if _, err := session.Send(context.Background(), "Replace notes.txt"); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil || !approved || string(content) != "after" {
		t.Fatalf("approved file = %q, approval=%v, err=%v", content, approved, err)
	}
}

func TestWorkspaceSessionProviderFailureDoesNotApplyApprovedChange(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	arguments, err := json.Marshal(map[string]string{"path": "notes.txt", "content": "after"})
	if err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("provider request failed")
	agent := &toolTestAgent{responses: []AgentResponse{{ToolCalls: []ToolCall{{ID: "call-write", Name: "workspace_propose_file_change", Arguments: arguments}}}}, responseErr: wantErr, failAt: 2}
	session := NewWorkspaceSession(agent, workspace, func(FileChange, []byte) bool { return true })
	if _, err := session.Send(context.Background(), "Replace notes.txt"); !errors.Is(err, wantErr) {
		t.Fatalf("Send() error = %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "before" {
		t.Fatalf("file after failed provider response = %q, %v", content, err)
	}
}
