package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/auth"
)

func TestMCPTransportRequiresBearerAndProtocolHeaders(t *testing.T) {
	credential := &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}}
	registry := NewRegistry(Options{ProjectName: "casai", APIVersion: "v1", Authenticator: credential})
	if err := registry.RegisterMCPRoutes(); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`))
	request.Header.Set("Authorization", "Bearer valid")
	request.Header.Set("MCP-Protocol-Version", MCPProtocolVersion)
	request.Header.Set("Mcp-Method", "tools/list")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"tools":[]`) {
		t.Fatalf("tools/list response = %d %s", recorder.Code, recorder.Body.String())
	}
	if credential.header != "Bearer valid" {
		t.Fatalf("authenticator received %q", credential.header)
	}

	credential.err = errors.New("invalid token")
	request = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`))
	request.Header.Set("MCP-Protocol-Version", MCPProtocolVersion)
	request.Header.Set("Mcp-Method", "tools/list")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || !strings.Contains(recorder.Body.String(), `"error":{"code":-32001`) {
		t.Fatalf("unauthenticated response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMCPToolCallDispatchesThroughRegisteredAPIHandler(t *testing.T) {
	credential := &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}}
	registry := NewRegistry(Options{ProjectName: "casai", APIVersion: "v1", Authenticator: credential})
	item := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, ok := ActorFromContext(request.Context()); !ok {
			t.Error("tool dispatch did not preserve authenticated actor")
		}
		_ = WriteSuccess(writer, http.StatusOK, map[string]string{"state": "ready"})
	})
	if err := registry.Register(Route{Path: "/api/v1/items", Method: http.MethodGet, Handler: item, HeadHandler: item, Contract: APIContract{OperationID: "listItems", Summary: "List items", MCPDescription: "List available items", Responses: map[string]ResponseContract{"200": {Description: "items", Schema: DataSchema{Type: "object"}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterMCPRoutes(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":"call-1","method":"tools/call","params":{"name":"listItems","arguments":{}},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`))
	request.Header.Set("Authorization", "Bearer valid")
	request.Header.Set("MCP-Protocol-Version", MCPProtocolVersion)
	request.Header.Set("Mcp-Method", "tools/call")
	request.Header.Set("Mcp-Name", "listItems")
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, request)
	var response struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &response) != nil || len(response.Result.Content) != 1 || !strings.Contains(response.Result.Content[0].Text, `"state": "ready"`) {
		t.Fatalf("tools/call response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestMCPRejectsLegacyInitializeAndMismatchedHeaders(t *testing.T) {
	credential := &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}}
	registry := NewRegistry(Options{Authenticator: credential})
	if err := registry.RegisterMCPRoutes(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, body, methodHeader string
		wantCode                 int
	}{
		{"legacy initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, "initialize", -32000},
		{"mismatched routing header", `{"jsonrpc":"2.0","id":1,"method":"tools/list","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`, "tools/call", -32020},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(test.body))
			request.Header.Set("Authorization", "Bearer valid")
			request.Header.Set("MCP-Protocol-Version", MCPProtocolVersion)
			request.Header.Set("Mcp-Method", test.methodHeader)
			recorder := httptest.NewRecorder()
			registry.Handler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), `"code":`+strconv.Itoa(test.wantCode)) {
				t.Fatalf("response = %d %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestMCPRejectsUntrustedOriginBeforeAuthenticating(t *testing.T) {
	credential := &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}}
	registry := NewRegistry(Options{
		Authenticator: credential,
		PublicURLs:    func(*http.Request) []string { return []string{"https://casai.example.test"} },
	})
	if err := registry.RegisterMCPRoutes(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	request.Header.Set("Origin", "https://attacker.example.test")
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden || credential.header != "" {
		t.Fatalf("untrusted Origin result = %d, authenticator received %q", recorder.Code, credential.header)
	}
}

func TestMCPAliasesMatchCanonicalResponse(t *testing.T) {
	registry := NewRegistry(Options{
		Authenticator: &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}},
	})
	if err := registry.RegisterMCPRoutes(); err != nil {
		t.Fatal(err)
	}
	paths := []string{"/api/v1/server/mcp", "/api/mcp", "/mcp"}
	var canonical *httptest.ResponseRecorder
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`))
		request.Header.Set("Authorization", "Bearer valid")
		request.Header.Set("MCP-Protocol-Version", MCPProtocolVersion)
		request.Header.Set("Mcp-Method", "tools/list")
		request.Header.Set("X-Request-ID", "00000000-0000-4000-8000-000000000001")
		recorder := httptest.NewRecorder()
		registry.Handler().ServeHTTP(recorder, request)
		if canonical == nil {
			canonical = recorder
			continue
		}
		if recorder.Code != canonical.Code || !reflect.DeepEqual(recorder.Header(), canonical.Header()) || recorder.Body.String() != canonical.Body.String() {
			t.Errorf("alias %s differs from canonical: status=%d headers=%#v body=%s", path, recorder.Code, recorder.Header(), recorder.Body.String())
		}
	}
}

func TestMCPNotificationValidatesProtocolBeforeRejectingMessage(t *testing.T) {
	credential := &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}}
	registry := NewRegistry(Options{Authenticator: credential})
	if err := registry.RegisterMCPRoutes(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`))
	request.Header.Set("Authorization", "Bearer valid")
	request.Header.Set("Mcp-Method", "notifications/cancelled")
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "UnsupportedProtocolVersionError") {
		t.Fatalf("notification without protocol version = %d %s", recorder.Code, recorder.Body.String())
	}
	if credential.header != "Bearer valid" {
		t.Fatalf("notification validation ran before bearer authentication: %q", credential.header)
	}
}
