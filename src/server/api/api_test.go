package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/auth"
)

func TestAcceptsExplicit(t *testing.T) {
	tests := []struct {
		name, accept, mediaType string
		want                    bool
	}{
		{"exact", "application/json", "application/json", true},
		{"case insensitive", "Application/JSON; charset=utf-8", "application/json", true},
		{"q zero", "application/json;q=0", "application/json", false},
		{"wildcard", "*/*", "application/json", false},
		{"suffix is not exact", "application/json-seq", "application/json", false},
		{"q malformed", "application/json;q=bad", "application/json", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := AcceptsExplicit(test.accept, test.mediaType); got != test.want {
				t.Fatalf("AcceptsExplicit(%q, %q) = %v, want %v", test.accept, test.mediaType, got, test.want)
			}
		})
	}
}

func TestNegotiateAPIFormatPriority(t *testing.T) {
	tests := []struct {
		name, path, accept, userAgent string
		binary                        bool
		want                          Format
	}{
		{"default browser", "/api/v1/items", "", "Mozilla/5.0", false, FormatJSON},
		{"http tool", "/api/v1/items", "", "curl/8.0", false, FormatText},
		{"text browser", "/api/v1/items", "text/html", "Lynx/2.9", false, FormatText},
		{"explicit json wins", "/api/v1/items", "application/json", "curl/8.0", false, FormatJSON},
		{"explicit plain text", "/api/v1/items", "text/plain", "Mozilla/5.0", false, FormatText},
		{"txt wins", "/api/v1/items.txt", "application/json", "Mozilla/5.0", false, FormatText},
		{"binary ignores negotiation", "/api/v1/files/abc", "text/plain", "curl/8.0", true, FormatBinary},
		{"empty user agent is browser", "/api/v1/items", "", "", false, FormatJSON},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			req.Header.Set("Accept", test.accept)
			req.Header.Set("User-Agent", test.userAgent)
			if got := Negotiate(req, test.binary); got != test.want {
				t.Fatalf("Negotiate() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestWriteSuccessAndErrorEncoding(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		if err := WriteSuccess(recorder, http.StatusCreated, map[string]string{"id": "opaque"}); err != nil {
			t.Fatal(err)
		}
		if recorder.Header().Get("Content-Type") != "application/json; charset=utf-8" || !strings.HasSuffix(recorder.Body.String(), "}\n") {
			t.Fatalf("unexpected response headers or newline: %#v %q", recorder.Header(), recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), "\t") || !strings.Contains(recorder.Body.String(), "  \"ok\"") {
			t.Fatalf("response is not two-space-indented JSON: %q", recorder.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body["ok"] != true || body["data"] == nil {
			t.Fatalf("invalid success envelope: %#v, %v", body, err)
		}
	})
	t.Run("error", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		if err := WriteError(recorder, http.StatusBadRequest, "BAD_REQUEST", "Invalid request", nil); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["ok"] != false || body["error"] != "BAD_REQUEST" || body["message"] != "Invalid request" || body["status"] != nil {
			t.Fatalf("invalid error envelope: %#v", body)
		}
	})
}

func TestCanonicalJSONAndSnapshotComparison(t *testing.T) {
	encoded, err := CanonicalJSON(map[string]any{"name": "casai", "enabled": true})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"enabled\": true,\n  \"name\": \"casai\"\n}\n"
	if string(encoded) != want {
		t.Fatalf("CanonicalJSON() = %q, want %q", encoded, want)
	}
	if err := CompareSnapshot(encoded, []byte(want)); err != nil {
		t.Fatalf("matching snapshot rejected: %v", err)
	}
	if err := CompareSnapshot(encoded, []byte("{}\n")); err == nil {
		t.Fatal("different snapshot accepted")
	}
	if _, err := CanonicalJSON(make(chan int)); err == nil {
		t.Fatal("unsupported JSON value accepted")
	}
}

func TestRegistryPathMethodHelpers(t *testing.T) {
	registry := NewRegistry(Options{})
	registry.routes = []Route{
		{Path: "/api/v1/items/{id}", Method: http.MethodGet},
		{Path: "/api/v1/items/{id}", Method: http.MethodDelete},
	}
	if !matchPath("/api/v1/items/{id}", "/api/v1/items/42") {
		t.Fatal("path parameter did not match")
	}
	for _, path := range []string{"/api/v1/items", "/api/v1/items/42/extra", "/api/v1/items/"} {
		if matchPath("/api/v1/items/{id}", path) {
			t.Errorf("unexpected path match for %q", path)
		}
	}
	want := []string{http.MethodDelete, http.MethodGet, http.MethodHead}
	if got := registry.allowedMethods("/api/v1/items/42"); !reflect.DeepEqual(got, want) {
		t.Fatalf("allowed methods = %v, want %v", got, want)
	}
	if !hasMethod(want, http.MethodHead) || hasMethod(want, http.MethodOptions) {
		t.Fatal("method membership helper returned an unexpected result")
	}
}

func TestGraphQLTypesForJSONSchemas(t *testing.T) {
	tests := []struct {
		name   string
		schema DataSchema
		want   string
	}{
		{"string", DataSchema{Type: "string"}, "String"},
		{"boolean", DataSchema{Type: "boolean"}, "Boolean"},
		{"integer", DataSchema{Type: "integer"}, "Int"},
		{"signed integer", DataSchema{Type: "integer", Format: "int64"}, "Int64"},
		{"unsigned integer", DataSchema{Type: "integer", Format: "uint64"}, "UInt64"},
		{"number", DataSchema{Type: "number"}, "Float"},
		{"array", DataSchema{Type: "array", Items: &DataSchema{Type: "string"}}, "[String]"},
		{"invalid array", DataSchema{Type: "array"}, ""},
		{"unsupported", DataSchema{Type: "unknown"}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := graphQLType(test.schema).Expression; got != test.want {
				t.Fatalf("graphQLType() = %q, want %q", got, test.want)
			}
		})
	}
	if got := schemaTypeSuffix(DataSchema{}); got != "Document" {
		t.Fatalf("empty schema suffix = %q", got)
	}
	if got := schemaTypeSuffix(DataSchema{Type: "integer", Format: "int64"}); got != "Integerint64" {
		t.Fatalf("formatted schema suffix = %q", got)
	}
}

func TestWriteNegotiatedErrorUsesCanonicalEnvelope(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/status.txt", nil)
	response := httptest.NewRecorder()
	if err := WriteNegotiatedError(response, request, http.StatusBadRequest, "INVALID", "Invalid input", nil); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusBadRequest || response.Header().Get("Content-Type") != "application/json; charset=utf-8" || !strings.Contains(response.Body.String(), `"error": "INVALID"`) {
		t.Fatalf("negotiated error response = %d %q %q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestRegisterTemplateRoutesDiscoveryShapeAndAliasParity(t *testing.T) {
	registry := NewRegistry(Options{
		ProjectName: "casai",
		Version:     "1.2.3",
		APIVersion:  "v1",
		PublicURLs:  func(*http.Request) []string { return []string{"https://example.test", "https://alias.test"} },
	})
	if err := registry.RegisterTemplateRoutes(); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	canonical := httptest.NewRecorder()
	canonicalReq := httptest.NewRequest(http.MethodGet, "/api/autodiscover", nil)
	handler.ServeHTTP(canonical, canonicalReq)
	versioned := httptest.NewRecorder()
	versionedReq := httptest.NewRequest(http.MethodGet, "/api/v1", nil)
	handler.ServeHTTP(versioned, versionedReq)
	if canonical.Code != versioned.Code || canonical.Header().Get("Content-Type") != versioned.Header().Get("Content-Type") {
		t.Fatalf("discovery and API root status/header mismatch: %d/%d", canonical.Code, versioned.Code)
	}
	if strings.ReplaceAll(canonical.Body.String(), canonical.Header().Get("X-Request-ID"), "REQUEST-ID") != strings.ReplaceAll(versioned.Body.String(), versioned.Header().Get("X-Request-ID"), "REQUEST-ID") {
		t.Fatalf("discovery and API root body mismatch: %q / %q", canonical.Body.String(), versioned.Body.String())
	}
	var envelope struct {
		OK   bool              `json:"ok"`
		Data discoveryDocument `json:"data"`
	}
	if err := json.Unmarshal(canonical.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	want := discoveryDocument{Name: "casai", Version: "1.2.3", API: "/api/v1", URLs: []string{"https://example.test", "https://alias.test"}}
	if !envelope.OK || !reflect.DeepEqual(envelope.Data, want) {
		t.Fatalf("discovery data = %#v, want %#v", envelope, want)
	}
}

type fakeAuthenticator struct {
	actor  auth.Actor
	err    error
	header string
}

func (fake *fakeAuthenticator) AuthenticateBearer(header string) (auth.Actor, error) {
	fake.header = header
	return fake.actor, fake.err
}

func TestRegistryGETHEADAndBearerRules(t *testing.T) {
	credential := &fakeAuthenticator{actor: auth.Actor{Kind: auth.KindOperator, Subject: "operator"}}
	registry := NewRegistry(Options{ProjectName: "casai", Authenticator: credential})
	var calls int
	get := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if _, ok := ActorFromContext(r.Context()); !ok {
			t.Error("authenticated actor missing from request context")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"data":{}}`))
	})
	head := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
	})
	if err := registry.Register(Route{Path: "/api/v1/server/tokens", Method: http.MethodGet, Handler: get, HeadHandler: head, Auth: AuthBearer}); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req := httptest.NewRequest(method, "/api/v1/server/tokens", nil)
		req.Header.Set("Authorization", "Bearer credential")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK || (method == http.MethodHead && recorder.Body.Len() != 0) {
			t.Fatalf("%s result status/body = %d/%q", method, recorder.Code, recorder.Body.String())
		}
	}
	if credential.header != "Bearer credential" {
		t.Fatalf("auth received %q", credential.header)
	}
	if calls != 1 {
		t.Fatalf("GET handler invocation count = %d, want only the GET request", calls)
	}
	credential.err = errors.New("invalid")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/tokens?token=ignored", nil)
	req.Header.Set("Authorization", "Bearer invalid")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized || recorder.Header().Get("WWW-Authenticate") != `Bearer realm="casai", error="invalid_token"` || strings.Contains(recorder.Body.String(), "Bearer invalid") {
		t.Fatalf("invalid auth result: status=%d header=%q body=%q", recorder.Code, recorder.Header().Get("WWW-Authenticate"), recorder.Body.String())
	}
}

func TestRegistryAppliesAuthenticationRateLimitToBearerFailure(t *testing.T) {
	credential := &fakeAuthenticator{err: auth.ErrInvalidCredential}
	var attempts []bool
	registry := NewRegistry(Options{
		Authenticator: credential,
		AuthenticationAttempt: func(_ *http.Request, failed bool) (bool, int) {
			attempts = append(attempts, failed)
			return failed, 37
		},
	})
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if err := registry.Register(Route{Path: "/api/v1/private", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Auth: AuthBearer}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/private", nil)
	request.Header.Set("Authorization", "Bearer invalid")
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "37" || !strings.Contains(recorder.Body.String(), `"error": "RATE_LIMITED"`) {
		t.Fatalf("rate-limited auth response = %d %q", recorder.Code, recorder.Body.String())
	}
	if !reflect.DeepEqual(attempts, []bool{false, true}) {
		t.Fatalf("authentication callbacks = %#v", attempts)
	}
}

func TestRequestIDMiddleware(t *testing.T) {
	var warnings int
	handler := RequestIDMiddleware(func(string, ...any) { warnings++ })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if RequestID(r.Context()) == "" {
			t.Error("request ID missing from context")
		}
	}))
	t.Run("header priority and propagation", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-ID", "550e8400-e29b-41d4-a716-446655440000")
		req.Header.Set("X-Correlation-ID", "550e8400-e29b-41d4-a716-446655440001")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if got := recorder.Header().Get("X-Request-ID"); got != req.Header.Get("X-Request-ID") {
			t.Fatalf("response request ID = %q", got)
		}
	})
	t.Run("invalid header is replaced", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-ID", "bad")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if !validUUID(recorder.Header().Get("X-Request-ID")) || warnings != 1 {
			t.Fatalf("generated ID=%q warnings=%d", recorder.Header().Get("X-Request-ID"), warnings)
		}
	})
}

func TestMiddlewareExecutionOrder(t *testing.T) {
	var got []MiddlewareName
	options := Options{Middleware: make(map[MiddlewareName]Middleware)}
	for _, name := range middlewareOrder {
		current := name
		if current == MiddlewareRequestID {
			continue
		}
		options.Middleware[current] = func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if current == MiddlewareLogging && RequestID(r.Context()) != "" {
					got = append(got, MiddlewareRequestID)
				}
				got = append(got, current)
				next.ServeHTTP(w, r)
			})
		}
	}
	registry := NewRegistry(options)
	if err := registry.Register(Route{Path: "/api/v1/ok", Method: http.MethodGet, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), HeadHandler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}); err != nil {
		t.Fatal(err)
	}
	registry.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/ok", nil))
	want := append([]MiddlewareName(nil), middlewareOrder...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("middleware order = %#v, want %#v", got, want)
	}
}

func TestStateChangingGetRequiresSafeHeadHandler(t *testing.T) {
	registry := NewRegistry(Options{})
	if err := registry.Register(Route{Path: "/api/v1/preferences/sync/import", Method: http.MethodGet, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), StateChangingGet: true}); !errors.Is(err, ErrInvalidRoute) {
		t.Fatalf("Register() error = %v, want ErrInvalidRoute", err)
	}
}

type fakeHealthProvider struct {
	data any
	text string
	err  error
}

func (fake fakeHealthProvider) PublicHealth(*http.Request) (any, error) { return fake.data, fake.err }
func (fake fakeHealthProvider) PublicHealthText(*http.Request) (string, error) {
	return fake.text, fake.err
}
func (fake fakeHealthProvider) PublicHealthSchema() DataSchema {
	return DataSchema{Type: "object", Title: "Health", Properties: map[string]DataSchema{"status": {Type: "string"}}, Required: []string{"status"}}
}

func TestRegisterHealthRoutesFormatsAndAlias(t *testing.T) {
	registry := NewRegistry(Options{APIVersion: "v1"})
	provider := fakeHealthProvider{data: map[string]string{"status": "healthy"}, text: "status: healthy\n"}
	if err := registry.RegisterHealthRoutes(provider); err != nil {
		t.Fatal(err)
	}
	handler := registry.Handler()
	for _, test := range []struct {
		path, accept, wantType, wantBody string
	}{
		{"/api/v1/server/healthz", "application/json", "application/json; charset=utf-8", "{\n  \"status\": \"healthy\"\n}\n"},
		{"/api/v1/server/healthz.txt", "application/json", "text/plain; charset=utf-8", "status: healthy\n"},
		{"/api/healthz", "application/json", "application/json; charset=utf-8", "{\n  \"status\": \"healthy\"\n}\n"},
	} {
		req := httptest.NewRequest(http.MethodGet, test.path, nil)
		req.Header.Set("Accept", test.accept)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != test.wantType || recorder.Body.String() != test.wantBody {
			t.Fatalf("%s got status=%d content-type=%q body=%q", test.path, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
		}
	}
}

func TestGeneratedOpenAPIAndGraphQLProjection(t *testing.T) {
	registry := NewRegistry(Options{ProjectName: "casai", Version: "1.2.3", APIVersion: "v1"})
	if err := registry.RegisterTemplateRoutes(); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterHealthRoutes(fakeHealthProvider{data: map[string]string{"status": "healthy"}, text: "status: healthy"}); err != nil {
		t.Fatal(err)
	}
	routes := registry.Routes()
	openAPI, err := BuildOpenAPI(routes, OpenAPIOptions{Title: "casai", Version: "1.2.3", ServerURL: "https://example.test", APIVersion: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatal(err)
	}
	paths := document["paths"].(map[string]any)
	if paths["/api/v1/server/healthz"] == nil || paths["/api/healthz"] == nil || paths["/api/v1/server/healthz.txt"] == nil {
		t.Fatalf("generated OpenAPI missing template paths: %#v", paths)
	}
	fields, err := BuildGraphQLFields(routes)
	if err != nil {
		t.Fatal(err)
	}
	fieldNames := make([]string, 0, len(fields))
	for _, field := range fields {
		fieldNames = append(fieldNames, field.Name)
	}
	if !reflect.DeepEqual(fieldNames, []string{"apiRoot", "autodiscover", "health"}) {
		t.Fatalf("GraphQL fields = %#v", fieldNames)
	}
	schema, err := RenderGraphQLSchema(fields)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(schema, "health: Health") || !strings.Contains(schema, "type DiscoveryData") || strings.Contains(schema, "healthText") {
		t.Fatalf("unexpected generated GraphQL schema: %s", schema)
	}
}

func TestGraphQLNestedObjectNamesAreContextualAndCollisionsFail(t *testing.T) {
	data := DataSchema{Type: "object", Title: "SampleData", Properties: map[string]DataSchema{
		"first":  {Type: "object", Properties: map[string]DataSchema{"detail": {Type: "object", Properties: map[string]DataSchema{"value": {Type: "string"}}}}},
		"second": {Type: "object", Properties: map[string]DataSchema{"detail": {Type: "object", Properties: map[string]DataSchema{"active": {Type: "boolean"}}}}},
	}}
	route := Route{Path: "/api/v1/sample", Method: http.MethodGet, Handler: http.NotFoundHandler(), HeadHandler: http.NotFoundHandler(), Contract: APIContract{
		OperationID: "getSample",
		Responses:   map[string]ResponseContract{"200": {Schema: DataSchema{Type: "object", Properties: map[string]DataSchema{"data": data}}}},
	}}
	fields, err := BuildGraphQLFields([]Route{route})
	if err != nil {
		t.Fatal(err)
	}
	schema, err := RenderGraphQLSchema(fields)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"type SampleDataFirst {", "type SampleDataFirstDetail {", "type SampleDataSecond {", "type SampleDataSecondDetail {"} {
		if !strings.Contains(schema, name) {
			t.Errorf("generated GraphQL schema lacks contextual type %q: %s", name, schema)
		}
	}
	if strings.Contains(schema, "type Object {") {
		t.Fatalf("generated GraphQL schema contains generic nested type: %s", schema)
	}

	conflicting := data
	conflicting.Properties = map[string]DataSchema{
		"first":  {Type: "object", Title: "Shared", Properties: map[string]DataSchema{"value": {Type: "string"}}},
		"second": {Type: "object", Title: "Shared", Properties: map[string]DataSchema{"active": {Type: "boolean"}}},
	}
	route.Contract.Responses["200"] = ResponseContract{Schema: DataSchema{Type: "object", Properties: map[string]DataSchema{"data": conflicting}}}
	fields, err = BuildGraphQLFields([]Route{route})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = RenderGraphQLSchema(fields); err == nil {
		t.Fatal("conflicting GraphQL type names were accepted")
	}
}

func TestFilterServedOpenAPI(t *testing.T) {
	source := []byte(`{"openapi":"3.1.0","info":{"title":"x","version":"1"},"paths":{"/always":{"get":{"operationId":"getAlways","responses":{"200":{"description":"ok"}}}},"/conditional":{"get":{"operationId":"getConditional","x-mounted-when":"feature.enabled","responses":{"200":{"description":"ok"}}}},"/private":{"get":{"operationId":"getPrivate","x-listed":false,"responses":{"200":{"description":"ok"}}}}}}`)
	filtered, err := FilterServedOpenAPI(source, map[string]bool{"feature.enabled": true})
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Paths map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(filtered, &document); err != nil {
		t.Fatal(err)
	}
	if document.Paths["/always"] == nil || document.Paths["/conditional"] == nil || document.Paths["/private"] != nil {
		t.Fatalf("incorrect served path set: %#v", document.Paths)
	}
}

func TestBuildMCPToolsUsesRouteContracts(t *testing.T) {
	get := Route{Path: "/api/v1/items", Method: http.MethodGet, Contract: APIContract{OperationID: "listItems", MCPDescription: "List items"}}
	deleteRoute := Route{Path: "/api/v1/items/{item_id}", Method: http.MethodDelete, Auth: AuthBearer, Contract: APIContract{OperationID: "deleteItem"}}
	importRoute := Route{Path: "/api/v1/server/preferences/sync/import", Method: http.MethodGet, StateChangingGet: true, Contract: APIContract{OperationID: "importPreferences"}}
	tools, err := BuildMCPTools([]Route{get, deleteRoute, importRoute})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[0].Name != "deleteItem" || !tools[0].Destructive || !tools[0].Idempotent || !tools[0].RequiresAuth || tools[1].Name != "listItems" || !tools[1].ReadOnly {
		t.Fatalf("MCP tools = %#v", tools)
	}
}
