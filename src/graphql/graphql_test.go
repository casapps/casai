package graphql

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/api"
)

func TestExecutorRunsPublicQueryWithArgumentsAndMapEntries(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/v1/items/42" {
			t.Errorf("resolved path = %q", request.URL.Path)
		}
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]interface{}{
			"name": "sample", "metadata": map[string]string{"z": "last", "a": "first"},
		})
	})
	responseSchema := api.DataSchema{Type: "object", Required: []string{"ok", "data"}, Properties: map[string]api.DataSchema{
		"ok": {Type: "boolean"},
		"data": {Type: "object", Title: "Item", Required: []string{"name", "metadata"}, Properties: map[string]api.DataSchema{
			"name":     {Type: "string"},
			"metadata": {Type: "object", AdditionalProperties: &api.DataSchema{Type: "string"}},
		}},
	}}
	if err := registry.Register(api.Route{Path: "/api/v1/items/{id}", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "getItem", Parameters: []api.Parameter{{Name: "id", In: "path", Required: true, Schema: api.DataSchema{Type: "string"}}},
		Responses: map[string]api.ResponseContract{"200": {Schema: responseSchema}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", nil)
	result, err := executor.ExecuteQuery(request, api.GraphQLRequest{
		Query:     "query Item($id: String!) { item(id: $id) { name metadata { key value } } }",
		Variables: map[string]interface{}{"id": "42"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if execution, ok := result.(interface{ HasGraphQLErrors() bool }); !ok || execution.HasGraphQLErrors() {
		t.Fatalf("successful GraphQL execution did not expose an empty error state: %#v", result)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"name":"sample"`) || !strings.Contains(string(encoded), `"key":"a","value":"first"`) || !strings.Contains(string(encoded), `"key":"z","value":"last"`) {
		t.Fatalf("unexpected GraphQL result: %s", encoded)
	}
}

func TestExecutorPreservesInt64JSONNumber(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]interface{}{"total": json.Number("9223372036854775807")})
	})
	schema := api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{
		"data": {Type: "object", Title: "Statistics", Properties: map[string]api.DataSchema{"total": {Type: "integer", Format: "int64"}}},
	}}
	if err := registry.Register(api.Route{Path: "/api/v1/stats", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "getStats", Responses: map[string]api.ResponseContract{"200": {Schema: schema}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: "{ stats { total } }"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"total":9223372036854775807`) {
		t.Fatalf("int64 was not serialized as an exact JSON number: %s", encoded)
	}
}

func TestExecutorRejectsPathSegmentInjection(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		t.Error("handler ran for a path argument containing a slash")
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]string{"value": "unexpected"})
	})
	responseSchema := api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{
		"data": {Type: "object", Title: "PathResult", Properties: map[string]api.DataSchema{"value": {Type: "string"}}},
	}}
	if err := registry.Register(api.Route{Path: "/api/v1/items/{id}", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "getItem", Parameters: []api.Parameter{{Name: "id", In: "path", Required: true, Schema: api.DataSchema{Type: "string"}}},
		Responses: map[string]api.ResponseContract{"200": {Schema: responseSchema}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: `{ item(id: "one/two") { value } }`})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"status":400`) {
		t.Fatalf("path segment injection was not rejected: %s", encoded)
	}
}

func TestExecutorUsesDistinctMapValueSchemaTypes(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]interface{}{"text": map[string]interface{}{"one": map[string]string{"label": "first"}}, "count": map[string]int{"two": 2}})
	})
	responseSchema := api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{
		"data": {Type: "object", Title: "MapCollections", Properties: map[string]api.DataSchema{
			"text":  {Type: "object", AdditionalProperties: &api.DataSchema{Type: "object", Title: "TextValue", Properties: map[string]api.DataSchema{"label": {Type: "string"}}}},
			"count": {Type: "object", AdditionalProperties: &api.DataSchema{Type: "integer"}},
		}},
	}}
	if err := registry.Register(api.Route{Path: "/api/v1/maps", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "getMaps", Responses: map[string]api.ResponseContract{"200": {Schema: responseSchema}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: `{ maps { text { key value { label } } count { key value } } }`})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"label":"first"`) || !strings.Contains(string(encoded), `"value":2`) {
		t.Fatalf("distinct map value schemas were not executable: %s", encoded)
	}
}

func TestExecutorNormalizesHealthMapsToNamedEntries(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	dataSchema := api.DataSchema{Type: "object", Title: "HealthResponse", Properties: map[string]api.DataSchema{
		"checks": {Type: "object", AdditionalProperties: &api.DataSchema{Type: "string"}},
		"stats": {Type: "object", Properties: map[string]api.DataSchema{
			"requests_total": {Type: "integer", Format: "int64"}, "active_connections": {Type: "integer"},
		}},
	}}
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_ = api.WriteJSON(writer, http.StatusOK, map[string]interface{}{
			"checks": map[string]interface{}{"database": "ok", "cache": "degraded"},
			"stats":  map[string]interface{}{"requests_total": int64(12), "active_connections": 3},
		})
	})
	if err := registry.Register(api.Route{Path: "/api/v1/server/healthz", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "getHealth", Responses: map[string]api.ResponseContract{"200": {Schema: dataSchema}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: "{ health { checks { name status message } stats { name value } } }"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"name":"cache"`) || !strings.Contains(string(encoded), `"status":"degraded"`) || !strings.Contains(string(encoded), `"message":""`) || !strings.Contains(string(encoded), `"name":"requests_total"`) || !strings.Contains(string(encoded), `"value":12`) {
		t.Fatalf("health maps were not normalized: %s", encoded)
	}
}

func TestExecutorIntrospectionAndMutationRejection(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_ = api.WriteSuccess(writer, http.StatusOK, map[string]string{"status": "ok"})
	})
	if err := registry.Register(api.Route{Path: "/api/v1/status", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "getStatus", Responses: map[string]api.ResponseContract{"200": {Schema: api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{"data": {Type: "object", Title: "Status", Properties: map[string]api.DataSchema{"status": {Type: "string"}}}}}}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: "{ __schema { queryType { name fields { name } } } }"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"name":"status"`) {
		t.Fatalf("introspection did not expose the query field: %s", encoded)
	}
	result, err = executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: "mutation { status { status } }"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"status":400`) || !strings.Contains(string(encoded), "query operations only") {
		t.Fatalf("mutation was not rejected with the required extension: %s", encoded)
	}
	if execution, ok := result.(interface{ HasGraphQLErrors() bool }); !ok || !execution.HasGraphQLErrors() {
		t.Fatalf("GraphQL errors were not exposed to the transport: %#v", result)
	}
}

func TestExecutorMapsRESTErrorsToGraphQLExtensions(t *testing.T) {
	registry := api.NewRegistry(api.Options{APIVersion: "v1"})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_ = api.WriteError(writer, http.StatusNotFound, "NOT_FOUND", "Record not found", nil)
	})
	if err := registry.Register(api.Route{Path: "/api/v1/items", Method: http.MethodGet, Handler: handler, HeadHandler: handler, Contract: api.APIContract{
		OperationID: "listItems", Responses: map[string]api.ResponseContract{"200": {Schema: api.DataSchema{Type: "object", Properties: map[string]api.DataSchema{"data": {Type: "object", Title: "Items", Properties: map[string]api.DataSchema{"count": {Type: "integer"}}}}}}},
	}}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(registry)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.ExecuteQuery(httptest.NewRequest(http.MethodPost, "/graphql", nil), api.GraphQLRequest{Query: "{ items { count } }"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"code":"NOT_FOUND"`) || !strings.Contains(string(encoded), `"status":404`) {
		t.Fatalf("REST error extensions were lost: %s", encoded)
	}
}

func TestParseSignedRejectsInvalidNumber(t *testing.T) {
	if _, ok := parseSigned(errors.New("invalid")); ok {
		t.Fatal("non-numeric signed scalar input was accepted")
	}
}
