package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type agentProviderStub struct {
	responses []AgentResponse
	failAt    int
	calls     int
}

func (provider *agentProviderStub) RespondWithTools(context.Context, []AgentMessage, []AgentToolDefinition) (AgentResponse, error) {
	provider.calls++
	if provider.failAt != 0 && provider.calls == provider.failAt {
		return AgentResponse{}, errors.New("provider failed")
	}
	response := provider.responses[0]
	provider.responses = provider.responses[1:]
	return response, nil
}

func TestAgentProviderFailureDiscardsNewProposal(t *testing.T) {
	provider := &agentProviderStub{failAt: 2, responses: []AgentResponse{{ToolCalls: []AgentToolCall{{ID: "call-1", Name: "workspace_propose_file_change", Arguments: json.RawMessage(`{"path":"README.md","content":"updated"}`)}}}}}
	var rejected bool
	service := NewAgentService(provider, func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, true
	}, func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
		switch method {
		case "agent.workspace.propose":
			return json.RawMessage(`{"proposal_id":"proposal-one","path":"README.md","expected_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","before":"old","content":"updated"}`), nil
		case "agent.workspace.reject":
			rejected = true
			return json.RawMessage(`{"rejected":true}`), nil
		default:
			return json.RawMessage(`{"ok":true}`), nil
		}
	})
	conversation := &agentConversation{identity: AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, sessionID: "0123456789abcdef0123456789abcdef", instance: "work", workspace: "/workspace"}
	if err := service.send(context.Background(), conversation, "Update the readme", provider); err == nil {
		t.Fatal("provider failure was not returned")
	}
	if conversation.proposal.ID != "" || !rejected {
		t.Fatalf("failed provider request left a proposal: id=%q rejected=%t", conversation.proposal.ID, rejected)
	}
}

func TestAgentProviderFailurePreservesProposalWhenRejectFails(t *testing.T) {
	provider := &agentProviderStub{failAt: 2, responses: []AgentResponse{{ToolCalls: []AgentToolCall{{ID: "call-1", Name: "workspace_propose_file_change", Arguments: json.RawMessage(`{"path":"README.md","content":"updated"}`)}}}}}
	service := NewAgentService(provider, func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, true
	}, func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == "agent.workspace.propose" {
			return json.RawMessage(`{"proposal_id":"proposal-one","path":"README.md","expected_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","before":"old","content":"updated"}`), nil
		}
		if method == "agent.workspace.reject" {
			return nil, errors.New("relay contains sensitive details")
		}
		return json.RawMessage(`{"ok":true}`), nil
	})
	conversation := &agentConversation{identity: AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, sessionID: "0123456789abcdef0123456789abcdef", instance: "work", workspace: "/workspace"}
	if err := service.send(context.Background(), conversation, "Update the readme", provider); err == nil {
		t.Fatal("provider failure was not returned")
	}
	if conversation.proposal.ID != "proposal-one" {
		t.Fatalf("failed rejection lost proposal state: id=%q", conversation.proposal.ID)
	}
}

func TestAgentDiscardRelayReturnsFailure(t *testing.T) {
	service := NewAgentService(nil, nil, func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("relay contains sensitive details")
	})
	conversation := &agentConversation{
		identity:  AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"},
		sessionID: "0123456789abcdef0123456789abcdef",
		instance:  "work",
	}
	if err := service.discardRelay(context.Background(), conversation); err == nil {
		t.Fatal("discardRelay() did not return the relay failure")
	}
}

func TestAgentSessionHashAndGenerationInvalidation(t *testing.T) {
	identity := AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}
	var discarded int
	service := NewAgentService(nil, func(*http.Request) (AgentIdentity, bool) { return identity, true }, func(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == "agent.workspace.discard" {
			discarded++
		}
		return json.RawMessage(`{"sockets":[{"name":"work","surface":"tui","state":"live"}]}`), nil
	})
	request := httptest.NewRequest("GET", "/server/agent", nil)
	request.AddCookie(&http.Cookie{Name: agentSessionCookieName, Value: "raw-session-cookie-value"})
	first, err := service.conversation(request)
	if err != nil {
		t.Fatal(err)
	}
	if first.cookieHash == "raw-session-cookie-value" || strings.Contains(first.cookieHash, "raw-session-cookie-value") {
		t.Fatal("raw session cookie was stored as the conversation key")
	}
	first.instance = "work"
	identity.TokenGeneration = 2
	second, err := service.conversation(request)
	if err != nil {
		t.Fatal(err)
	}
	if second.sessionID == first.sessionID || discarded != 1 {
		t.Fatalf("generation rotation did not discard old relay state: session changed=%t discarded=%d", second.sessionID != first.sessionID, discarded)
	}
}

func TestAgentSessionRejectsForeignInstance(t *testing.T) {
	service := NewAgentService(nil, func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, true
	}, func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != "socket.list" {
			t.Fatalf("unexpected relay method %q", method)
		}
		return json.RawMessage(`{"sockets":[{"name":"work","surface":"tui","state":"live"}]}`), nil
	})
	request := httptest.NewRequest("GET", "/server/agent", nil)
	request.AddCookie(&http.Cookie{Name: agentSessionCookieName, Value: "cookie"})
	conversation, err := service.conversation(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.selectInstance(context.Background(), conversation, "other"); err == nil {
		t.Fatal("foreign instance selection succeeded")
	}
}

func TestAgentInstancesIncludeServerMachineName(t *testing.T) {
	service := NewAgentService(nil, nil, func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != "socket.list" {
			t.Fatalf("unexpected relay method %q", method)
		}
		return json.RawMessage(`{"sockets":[{"name":"work","title":"Coding","surface":"tui","state":"live"}]}`), nil
	})
	instances, err := service.instances(context.Background(), AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"})
	if err != nil {
		t.Fatal(err)
	}
	machine, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 || instances[0].Machine != machine {
		t.Fatalf("agent instances = %#v, want machine %q", instances, machine)
	}
}

func TestAgentProposalRequiresExplicitApproval(t *testing.T) {
	provider := &agentProviderStub{responses: []AgentResponse{
		{ToolCalls: []AgentToolCall{{ID: "call-1", Name: "workspace_propose_file_change", Arguments: json.RawMessage(`{"path":"README.md","content":"updated"}`)}}},
		{Content: "I prepared a proposal."},
	}}
	var applied bool
	service := NewAgentService(provider, func(*http.Request) (AgentIdentity, bool) {
		return AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, true
	}, func(_ context.Context, relayID, method string, raw json.RawMessage) (json.RawMessage, error) {
		if relayID != "relay-one" {
			t.Fatalf("relay identity = %q", relayID)
		}
		switch method {
		case "agent.workspace.propose":
			return json.RawMessage(`{"proposal_id":"proposal-one","path":"README.md","expected_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","before":"old","content":"updated"}`), nil
		case "agent.workspace.apply":
			applied = true
			return json.RawMessage(`{"applied":true}`), nil
		case "agent.workspace.list":
			return json.RawMessage(`{"files":["README.md"]}`), nil
		default:
			return json.RawMessage(`{"selected":true}`), nil
		}
	})
	conversation := &agentConversation{identity: AgentIdentity{Username: "alice", UID: "1001", TokenGeneration: 1, RelayID: "relay-one"}, sessionID: "0123456789abcdef0123456789abcdef", instance: "work", workspace: "/workspace"}
	if err := service.send(context.Background(), conversation, "Update the readme", provider); err != nil {
		t.Fatal(err)
	}
	if conversation.proposal.ID != "proposal-one" || applied {
		t.Fatal("provider turn applied or lost a proposal before user approval")
	}
	if err := service.approve(context.Background(), conversation, "proposal-one"); err != nil {
		t.Fatal(err)
	}
	if !applied || conversation.proposal.ID != "" {
		t.Fatal("explicit approval did not apply and clear the proposal")
	}
}
