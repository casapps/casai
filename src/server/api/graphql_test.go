package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type recordingGraphQLExecutor struct {
	request GraphQLRequest
	err     error
	result  any
	calls   int
}

func (executor *recordingGraphQLExecutor) ExecuteQuery(_ *http.Request, request GraphQLRequest) (any, error) {
	executor.calls++
	executor.request = request
	if executor.err != nil {
		return nil, executor.err
	}
	if executor.result != nil {
		return executor.result, nil
	}
	return map[string]any{"data": map[string]any{"health": map[string]string{"status": "ok"}}}, nil
}

type graphQLResultWithErrors struct {
	Data   map[string]any `json:"data"`
	Errors []string       `json:"errors"`
}

func (result graphQLResultWithErrors) HasGraphQLErrors() bool { return len(result.Errors) > 0 }

func TestRegisterGraphQLRoutesPOSTAndGET(t *testing.T) {
	executor := &recordingGraphQLExecutor{}
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(executor); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	post := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"query Health { health { status } }","variables":{"n":2},"operationName":"Health"}`))
	post.Header.Set("Content-Type", "application/json")
	postResponse := httptest.NewRecorder()
	handler.ServeHTTP(postResponse, post)
	if postResponse.Code != http.StatusOK || executor.calls != 1 || executor.request.OperationName != "Health" || executor.request.Variables["n"].(json.Number) != "2" {
		t.Fatalf("POST status=%d calls=%d request=%#v", postResponse.Code, executor.calls, executor.request)
	}
	if postResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST GraphQL response cache policy = %q, want no-store", postResponse.Header().Get("Cache-Control"))
	}
	get := httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?query=query+Health+%7B+health+%7B+status+%7D+%7D&variables=%7B%22n%22%3A2%7D&operationName=Health", nil)
	getResponse := httptest.NewRecorder()
	handler.ServeHTTP(getResponse, get)
	if getResponse.Code != http.StatusOK || executor.calls != 2 || executor.request.OperationName != "Health" || executor.request.Variables["n"].(json.Number) != "2" {
		t.Fatalf("GET status=%d calls=%d request=%#v", getResponse.Code, executor.calls, executor.request)
	}
	if getResponse.Header().Get("Cache-Control") != "public, max-age=30" {
		t.Fatalf("GET GraphQL response cache policy = %q, want public, max-age=30", getResponse.Header().Get("Cache-Control"))
	}
}

func TestGraphQLDoesNotPublicCacheCredentialedRequests(t *testing.T) {
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(&recordingGraphQLExecutor{}); err != nil {
		t.Fatal(err)
	}
	for _, credential := range []struct {
		name   string
		cookie string
	}{
		{name: "authorization", cookie: ""},
		{name: "cookie", cookie: "session=opaque"},
	} {
		t.Run(credential.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ health { status } }"}`))
			if credential.cookie == "" {
				request.Header.Set("Authorization", "Bearer present")
			} else {
				request.Header.Set("Cookie", credential.cookie)
			}
			response := httptest.NewRecorder()
			registry.Handler().ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("credentialed response status=%d cache-control=%q", response.Code, response.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestGraphQLDoesNotPublicCacheFieldErrors(t *testing.T) {
	executor := &recordingGraphQLExecutor{result: graphQLResultWithErrors{
		Data:   map[string]any{"about": nil},
		Errors: []string{"field failed"},
	}}
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(executor); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ about { title } }"}`))
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GraphQL field error response status=%d cache-control=%q", response.Code, response.Header().Get("Cache-Control"))
	}
}

func TestGraphQLAliasParityAndSharedExecution(t *testing.T) {
	executor := &recordingGraphQLExecutor{}
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(executor); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	canonical := httptest.NewRecorder()
	alias := httptest.NewRecorder()
	for _, item := range []struct {
		path string
		out  *httptest.ResponseRecorder
	}{{"/api/v1/server/graphql", canonical}, {"/api/graphql", alias}} {
		req := httptest.NewRequest(http.MethodPost, item.path, strings.NewReader(`{"query":"{ health { status } }"}`))
		req.Header.Set("X-Request-ID", "550e8400-e29b-41d4-a716-446655440000")
		handler.ServeHTTP(item.out, req)
	}
	if canonical.Code != alias.Code || !reflect.DeepEqual(canonical.Header(), alias.Header()) || canonical.Body.String() != alias.Body.String() {
		t.Fatalf("canonical/alias mismatch: %d %q / %d %q", canonical.Code, canonical.Body.String(), alias.Code, alias.Body.String())
	}
	if executor.calls != 2 {
		t.Fatalf("executor calls = %d, want both routes to dispatch", executor.calls)
	}
}

func TestGraphQLRejectsMissingQueryMutationAndMalformedRequest(t *testing.T) {
	executor := &recordingGraphQLExecutor{}
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(executor); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	for _, item := range []struct {
		method, target, body string
	}{
		{http.MethodGet, "/api/v1/server/graphql", ""},
		{http.MethodGet, "/api/v1/server/graphql?query=mutation+%7B+change+%7D", ""},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"mutation { change }"}`},
		{http.MethodPost, "/api/v1/server/graphql", `{not-json}`},
	} {
		req := httptest.NewRequest(item.method, item.target, strings.NewReader(item.body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code < 400 || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s status=%d content-type=%q", item.method, item.target, response.Code, response.Header().Get("Content-Type"))
		}
	}
	if executor.calls != 0 {
		t.Fatalf("executor called for rejected operations: %d", executor.calls)
	}
}

func TestGraphQLVariablesMustBeJSONObjectAndBodyIsBounded(t *testing.T) {
	if _, err := decodeVariables(`[1,2]`); err == nil {
		t.Fatal("expected non-object variables to be rejected")
	}
	executor := &recordingGraphQLExecutor{}
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(executor); err != nil {
		t.Fatal(err)
	}
	body := `{"query":"{ health { status } }","variables":{}}` + strings.Repeat(" ", int(graphQLMaxBodyBytes))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(body))
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusRequestEntityTooLarge || executor.calls != 0 {
		t.Fatalf("oversized request status=%d executor calls=%d", response.Code, executor.calls)
	}
}

func TestGraphQLExecutorErrorIsSafe(t *testing.T) {
	executor := &recordingGraphQLExecutor{err: GraphQLExecutionError{Code: "NOT_FOUND", Message: "Field not found", Status: http.StatusNotFound}}
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(executor); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?query=%7B+missing+%7D", nil))
	var body struct {
		Errors []struct {
			Message    string         `json:"message"`
			Extensions map[string]any `json:"extensions"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusNotFound || len(body.Errors) != 1 || body.Errors[0].Message != "Field not found" || body.Errors[0].Extensions["code"] != "NOT_FOUND" || body.Errors[0].Extensions["status"] != float64(http.StatusNotFound) {
		t.Fatalf("invalid GraphQL execution error: status=%d body=%#v", response.Code, body)
	}
}

func TestGraphQLRouteContractsHaveUniqueOperations(t *testing.T) {
	registry := NewRegistry(Options{APIVersion: "v1"})
	if err := registry.RegisterGraphQLRoutes(&recordingGraphQLExecutor{}); err != nil {
		t.Fatal(err)
	}
	routes := registry.Routes()
	ids := map[string]bool{}
	for _, route := range routes {
		if ids[route.Contract.OperationID] {
			t.Fatalf("duplicate operation id %q", route.Contract.OperationID)
		}
		ids[route.Contract.OperationID] = true
	}
	methods := map[string]bool{}
	for _, route := range routes {
		methods[route.Method] = true
	}
	if !methods[http.MethodGet] || !methods[http.MethodPost] {
		t.Fatalf("canonical methods = %#v", methods)
	}
}
